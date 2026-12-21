package evaluate

import (
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
	"github.com/zachjustice/quality-flipping-algorithm/internal/taxes"
)

func gp(v float64) *float64 { return &v }

// shadowFixture is a mapping whose one-hour snapshot puts one item on each
// side of every exact-Tax rule, plus the gate failures and the structural
// checks. With the margin floor at 0.005:
//
//   - 554 asks 149 over 140 on 4,000 traded: approximate Tax 2.98 leaves
//     24,080 edge flow, under MinHourlyEdgeGP; exact Tax rounds down to 2,
//     leaving 28,000.
//   - 558 (Mind rune, exempt) asks 1,000 over 975 on 2,000: 10,000 against
//     50,000 untaxed.
//   - 557 asks 300M over 293M on 6: 2% is 6M, so its margin is 0.0034,
//     under the floor; exact Tax is capped at 5M, margin 0.0068.
//   - 555 asks 49 over 45 on 7,000: 21,140 against 28,000, because a sell
//     under 50 coins owes nothing.
//   - 4 asks 2,000 over 1,000 on 100 and passes either way; 6 would too, but
//     is blacklisted, and 7 reports a buy limit of zero.
//   - 1 is one-sided, 2 trades 4 units, 3 is absent from the snapshot, and 5
//     has a day of hourly history in which no hour passes.
func shadowFixture() ([]MappingItem, map[int64]OneHourSnapshot, *config.Config, map[int64][]store.HourlyMetric) {
	zero := int64(0)
	mapping := []MappingItem{
		{ID: 554, Name: "rounded"}, {ID: 558, Name: "exempt"}, {ID: 557, Name: "capped"},
		{ID: 555, Name: "below-min"}, {ID: 1, Name: "one-sided"}, {ID: 2, Name: "thin"},
		{ID: 3, Name: "absent"}, {ID: 4, Name: "clear"}, {ID: 5, Name: "persistent"},
		{ID: 6, Name: "blacklisted"}, {ID: 7, Name: "no-limit", Limit: &zero},
	}
	snap := func(ask, bid *float64, vol float64) OneHourSnapshot {
		return OneHourSnapshot{AvgHighPrice: ask, AvgLowPrice: bid, HighPriceVolume: vol / 2, LowPriceVolume: vol / 2}
	}
	oneHour := map[int64]OneHourSnapshot{
		554: snap(gp(149), gp(140), 4000),
		558: snap(gp(1000), gp(975), 2000),
		557: snap(gp(300_000_000), gp(293_000_000), 6),
		555: snap(gp(49), gp(45), 7000),
		1:   snap(gp(2000), nil, 100),
		2:   snap(gp(2000), gp(1000), 4),
		4:   snap(gp(2000), gp(1000), 100),
		6:   snap(gp(2000), gp(1000), 100),
		7:   snap(gp(2000), gp(1000), 100),
	}
	hourly := map[int64][]store.HourlyMetric{}
	for h := int64(0); h < PrefilterMinHistoryHours; h++ {
		hourly[5] = append(hourly[5], store.HourlyMetric{TS: h * 3600, AskQ: gp(2000), BidQ: gp(1000), Volume: 1})
	}
	cfg := &config.Config{Members: true, MinNetMargin: 0.005, BlacklistIDs: []int64{6}}
	return mapping, oneHour, cfg, hourly
}

// TestPrefilterShadowRecordsExactTaxBesideTheApproximation: every literal
// case reports its representative sell price with both Taxes and the rule
// that set the exact one, and the gate verdict under each.
func TestPrefilterShadowRecordsExactTaxBesideTheApproximation(t *testing.T) {
	mapping, oneHour, cfg, hourly := shadowFixture()
	byID := map[int64]PrefilterShadow{}
	for _, s := range PrefilterShadows(mapping, oneHour, cfg, hourly) {
		byID[s.ItemID] = s
	}
	cases := []struct {
		id             int64
		sell           int
		approx         float64
		exact          int
		rule           string
		approxFailed   string
		exactEdgeFlow  float64
		exactRank      int
		approxAdmitted bool
	}{
		{554, 149, 2.98, 2, taxes.RuleRounded, GateMinHourlyEdge, 28_000, 4, false},
		{558, 1000, 20, 0, taxes.RuleExempt, GateMinHourlyEdge, 50_000, 3, false},
		{557, 300_000_000, 6_000_000, 5_000_000, taxes.RuleCapped, CheckMinNetMargin, 12_000_000, 1, false},
		{555, 49, 0.98, 0, taxes.RuleBelowMinPrice, GateMinHourlyEdge, 28_000, 5, false},
		{4, 2000, 40, 40, taxes.RuleRounded, "", 96_000, 2, true},
	}
	for _, c := range cases {
		s, ok := byID[c.id]
		if !ok {
			t.Fatalf("item %d has no shadow row", c.id)
		}
		if s.SellGP != c.sell || !almostEqual(s.ApproxTaxGP, c.approx, 1e-6) || s.ExactTaxGP != c.exact || s.TaxRule != c.rule {
			t.Errorf("item %d Tax = sell %d approx %v exact %d rule %q, want %d %v %d %q",
				c.id, s.SellGP, s.ApproxTaxGP, s.ExactTaxGP, s.TaxRule, c.sell, c.approx, c.exact, c.rule)
		}
		if s.Approx.Admits != c.approxAdmitted || s.Approx.Failed != c.approxFailed {
			t.Errorf("item %d approximate gate = %+v, want admits=%t failed=%q", c.id, s.Approx, c.approxAdmitted, c.approxFailed)
		}
		if !s.Exact.Admits || s.Exact.Failed != "" || !almostEqual(s.Exact.EdgeFlow, c.exactEdgeFlow, 1e-6) || s.Exact.Rank != c.exactRank {
			t.Errorf("item %d exact gate = %+v, want admitted at edge flow %v rank %d", c.id, s.Exact, c.exactEdgeFlow, c.exactRank)
		}
	}
	if s := byID[4]; s.Approx.Rank != 1 {
		t.Errorf("item 4 is the only approximate survivor, rank %d", s.Approx.Rank)
	}
}

// TestPrefilterShadowNamesTheGateFailure: the single-hour gate names the
// first floor the hour missed, the multi-hour gate its persistence count,
// and a structural rejection keeps its gate evidence but no rank.
func TestPrefilterShadowNamesTheGateFailure(t *testing.T) {
	mapping, oneHour, cfg, hourly := shadowFixture()
	byID := map[int64]PrefilterShadow{}
	for _, s := range PrefilterShadows(mapping, oneHour, cfg, hourly) {
		byID[s.ItemID] = s
	}
	for id, want := range map[int64]string{1: GateOneSided, 2: GateMinHourlyVolume, 3: GateNoSnapshot, 5: GatePersistence} {
		s := byID[id]
		if s.Approx.Failed != want || s.Exact.Failed != want || s.Approx.Admits || s.Approx.Rank != 0 {
			t.Errorf("item %d gates = %+v / %+v, want both failed at %q", id, s.Approx, s.Exact, want)
		}
	}
	if s := byID[5]; s.Path != prefilterPathMulti || s.ObservedHours != PrefilterMinHistoryHours ||
		s.Approx.PassingHours != 0 || s.MedianHourVolume != 1 || s.EdgeFloorHours != 0 {
		t.Errorf("item 5 persistence = %+v, want 0 of %d observed hours", s, PrefilterMinHistoryHours)
	}
	for id, want := range map[int64]string{6: CheckBlacklist, 7: CheckLimit} {
		s := byID[id]
		if s.Structural != want || s.Approx.Rank != 0 || s.Exact.Rank != 0 {
			t.Errorf("item %d = %+v, want structural %q and no rank", id, s, want)
		}
	}
	if s := byID[6]; !s.Approx.Admits {
		t.Errorf("blacklisted item 6 should still report that its gate passes: %+v", s.Approx)
	}
}

// TestPrefilterShadowApproximationIsThePrefilter: the approximate side is
// the shipped Prefilter's own verdict, item by item.
func TestPrefilterShadowApproximationIsThePrefilter(t *testing.T) {
	mapping, oneHour, cfg, hourly := shadowFixture()
	auditIDs := map[int64]struct{}{}
	for _, m := range mapping {
		auditIDs[m.ID] = struct{}{}
	}
	_, audits := PrefilterFromMetrics(mapping, oneHour, cfg, hourly, auditIDs)
	shadows := PrefilterShadows(mapping, oneHour, cfg, hourly)
	if len(shadows) != len(audits) {
		t.Fatalf("%d shadow rows for %d audited items", len(shadows), len(audits))
	}
	for i, a := range audits {
		s := shadows[i]
		if s.ItemID != a.ItemID || s.Structural != a.StructuralReason || s.Path != a.PrefilterPath ||
			s.HistoryHours != a.HistoryHours || s.ObservedHours != a.Denominator ||
			s.Approx.PassingHours != a.PassingHours || s.Approx.EdgeFlow != a.EdgeFlow || s.Approx.Rank != a.PreMaxRank {
			t.Errorf("shadow %+v disagrees with the Prefilter's audit %+v", s, a)
		}
	}
}
