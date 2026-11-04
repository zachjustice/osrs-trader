package snapshot

import (
	"fmt"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/estimators"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/preferences"
)

// productionItems is how many items the global Prefilter admits into one
// tier's production Snapshot (ADR 0021). Every tenth is a thin-margin item
// that clears the global zero floor but not the default one, so the default
// floor admits about nine in ten.
const productionItems = 1100

// productionSnapshot is a Snapshot shaped like one production tier: every
// measurement on the multi-hour path with a week of hours, and every
// Evaluation passing with a selected Quote carrying both 33-point Fill
// ladders and the evaluator's full check table. Prices, volumes and buy
// limits vary by item so admission, ranking and the capped walk each have
// real work to do.
func productionSnapshot() *Snapshot {
	hours := int(evaluate.PrefilterWindowHours)
	ms := make([]evaluate.PrefilterMeasurement, productionItems)
	evs := make([]evaluate.Evaluation, productionItems)
	for i := range productionItems {
		id := int64(i + 1)
		members := i%3 == 0
		low := float64(200 + (i*7919)%60_000)
		// Dear items carry small buy limits, as in the game, so a full
		// order costs a few million gp at most.
		limit := min(int64(5_000_000/low)+int64(i%50), 25_000)
		markup, vol := 1.04+float64(i%17)/200, 2_000.0
		if i%10 == 9 {
			markup, vol = 1.025, 50_000
		}

		m := evaluate.PrefilterMeasurement{
			ID: id, Name: fmt.Sprintf("item-%d", id), Limit: limit, Members: members,
			PrefilterPath: "multi",
			Hours:         make([]evaluate.HourMeasurement, hours),
		}
		for h := range m.Hours {
			hl := low * (1 + float64((h+i)%11)/1000)
			hh := hl * markup
			hv := vol + float64((h*13+i)%500)
			if (h+i)%7 == 0 {
				hv = 1 // a dead hour: fails the fixed volume gate
			}
			m.Hours[h] = evaluate.MeasureHour(&hh, &hl, hv)
		}
		ms[i] = m

		buy := int(low)
		sell := int(low * markup)
		evs[i] = productionEvaluation(id, members, limit, buy, sell)
	}
	return New(30, 1_700_000_000_000, ms, evs)
}

// productionEvaluation is one passing Evaluation as the scorer writes it.
func productionEvaluation(id int64, members bool, limit int64, buy, sell int) evaluate.Evaluation {
	netUnit := float64(sell-buy) - 0.02*float64(sell)
	qty := int(min(limit, 5_000))
	ladder := func(depth float64) estimators.FillLadder {
		captured := make([]float64, estimators.FillLadderPoints)
		for j := range captured {
			captured[j] = depth * float64(j+1) / float64(len(captured))
		}
		return estimators.FillLadder{Captured: captured}
	}
	best := &evaluate.Quote{
		Q: 0.3, Buy: buy, Sell: sell, NetUnit: netUnit, Qty: qty,
		PBuy:        estimators.Estimate{P: 0.9, NEff: 80},
		BuyWaitH:    f64(0.2),
		RT:          estimators.RoundTripResult{Est: estimators.Estimate{P: 0.8, NEff: 70}, HoldH: f64(0.4), NConditioning: 40},
		HorizonH:    0.5,
		SellWindowH: 0.5,
		Fill:        ladder(float64(qty) * 1.5),
		FillH:       f64(0.3),
		FullFlow:    float64(limit) * 2,
		SellFill:    ladder(float64(qty) * 1.2),
		SellH:       f64(0.35),
	}
	ev := evaluate.Evaluation{
		Item:            evaluate.ItemMeta{ID: id, Name: fmt.Sprintf("item-%d", id), Limit: limit, Members: members},
		HalfLifeH:       f64(1.5),
		OUSource:        "5m",
		DriftPerHorizon: f64(0.01),
		CoverageBid:     0.9,
		CoverageAsk:     0.95,
		Best:            best,
		LatestHigh:      i64(int64(sell)),
		LatestLow:       i64(int64(buy)),
	}
	ev.Checks = []evaluate.Check{
		{Name: "coverage", Passed: true, Detail: "bid=0.90 ask=0.95 (min 0.5)"},
		{Name: "staleness", Passed: true, Detail: "oldest side 3m ago (max 30m)"},
		{Name: "volume_concentration", Passed: true, Detail: "max bucket = 12% of window volume"},
		{Name: "mean_reversion", Passed: true, Detail: "half-life 1.50h (5m fit)"},
		{Name: "half_life", Passed: true, Detail: "1.50h vs sell window 0.5h"},
		{Name: "positive_net", Passed: true, Detail: fmt.Sprintf("q=0.30 buy=%d sell=%d net=%.0f", buy, sell, netUnit)},
		{Name: "liquidity", Passed: true, Detail: fmt.Sprintf("fillable %.1f/horizon (min 1)", best.FullFlow)},
		{Name: "min_qty", Passed: true, Detail: fmt.Sprintf("qty=%d", qty)},
		{Name: "expected_fill", Passed: true, Detail: "expect units"},
		evaluate.MinProfitCheck(*best, limit, evaluate.GlobalAdmissionProfile()),
		{Name: "drift_guard", Passed: true, Detail: "drift +0.0 gp/horizon"},
	}
	return ev
}

// BenchmarkRecommend is the personal overlay on a production-sized
// Snapshot: one Recommendation for an Account on the default Personal
// preferences, whose floor admits most of the market, with gold enough to
// fill all 8 Slots. Three of the items it would otherwise pick are held, in
// an Active Offer or partly bought, and its last pick is capped to the gold
// left. It covers ForProfile's admission and copying, the min_profit
// re-check, Allocate's capped ranking and AllocateLive's walk.
//
// A Snapshot shares each floor's ranked admission between Recommendations
// (Snapshot.admissions): "shared admission" is every Recommendation after
// the first at the default floor, "first at floor" the one that ranks it.
func BenchmarkRecommend(b *testing.B) {
	snap := productionSnapshot()
	profile, err := evaluate.PersonalProfile(preferences.FallbackTemplate())
	if err != nil {
		b.Fatal(err)
	}
	if err := productionAdmissionGuard(snap, profile); err != nil {
		b.Fatal(err)
	}

	l := Live{Profile: profile, Personal: evaluate.PersonalContext{
		Gold:         52_000_000,
		Slots:        8,
		ActiveOffers: map[int64]struct{}{493: {}},
		Holdings:     map[int64]int64{697: 100},
		Skip:         map[int64]struct{}{},
		RecentBuys:   map[int64]int64{849: 100},
	}}
	recommend := func(b *testing.B, s *Snapshot) {
		if got := s.Recommend(l); len(got) != 8 {
			b.Fatalf("Recommend returned %d picks, want all 8 Slots filled", len(got))
		}
	}

	b.Run("shared admission", func(b *testing.B) {
		recommend(b, snap)
		b.ReportAllocs()
		for b.Loop() {
			recommend(b, snap)
		}
	})
	b.Run("first at floor", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			cold := *snap
			cold.admissions = &admissions{byFloor: map[float64]*admission{}}
			recommend(b, &cold)
		}
	})
}

// productionAdmissionGuard makes the benchmark's population assumption
// explicit. A passing measurement without an Evaluation cannot reach
// Recommend, so it must not count toward the production-sized overlay.
func productionAdmissionGuard(snap *Snapshot, profile evaluate.Profile) error {
	admitted := 0
	for _, m := range snap.Measurements() {
		if _, ok := snap.byID[m.ID]; ok && passesAll(evaluate.AdmissionChecks(m, profile)) {
			admitted++
		}
	}
	if admitted < 900 || admitted > 1100 {
		return fmt.Errorf("the default floor admits %d of %d Evaluations, want about 1,000", admitted, snap.Len())
	}
	return nil
}

func TestProductionAdmissionGuardRequiresEvaluations(t *testing.T) {
	snap := productionSnapshot()
	profile, err := evaluate.PersonalProfile(preferences.FallbackTemplate())
	if err != nil {
		t.Fatal(err)
	}
	if err := productionAdmissionGuard(snap, profile); err != nil {
		t.Fatalf("complete production fixture failed admission guard: %v", err)
	}

	live := Live{Profile: profile, Personal: evaluate.PersonalContext{
		Gold:         52_000_000,
		Slots:        8,
		ActiveOffers: map[int64]struct{}{493: {}},
		Holdings:     map[int64]int64{697: 100},
		Skip:         map[int64]struct{}{},
		RecentBuys:   map[int64]int64{849: 100},
	}}
	// Keep enough viable Evaluations to fill all Slots, but no longer pretend
	// their missing peers exercise a production-sized personal overlay.
	picks := snap.Recommend(live)
	if len(picks) != 8 {
		t.Fatalf("production fixture recommends %d viable Evaluations, want 8", len(picks))
	}
	viable := make([]evaluate.Evaluation, len(picks))
	for i, pick := range picks {
		viable[i] = pick.Eval
	}
	sparse := New(snap.Tier(), snap.GeneratedAtMs(), snap.Measurements(), viable)
	if got := len(sparse.Recommend(live)); got != 8 {
		t.Fatalf("sparse fixture admits %d viable Evaluations, want 8", got)
	}
	if err := productionAdmissionGuard(sparse, profile); err == nil {
		t.Fatal("sparse fixture passed the production admission guard")
	}
}

func passesAll(checks []evaluate.Check) bool {
	for _, c := range checks {
		if !c.Passed {
			return false
		}
	}
	return true
}
