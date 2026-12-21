package backtest

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
)

// The shadow fixture's items. 1-3 are the export fixture's: they pass the
// Prefilter, ranked by edge flow. 558 (Mind rune, Tax-exempt) asks about 15
// over a bid near 1,000 on heavy volume: the Prefilter's approximate Tax, 2%
// of the ask, exceeds the spread, so it fails every hour, while exact Tax
// is zero and its edge flow would rank first. 5 trades one unit a side, and 6
// trades like 1 but is blacklisted.
const (
	shadowExempt      int64 = 558
	shadowThin        int64 = 5
	shadowBlacklisted int64 = 6
)

func seedShadowStore(t *testing.T) string {
	t.Helper()
	st, path := newTestStore(t)
	const first = int64(1500 * 3600)
	for b := int64(0); b < 174*12; b++ {
		window := map[int64]store.Row{}
		add := func(id, low, spread, vol int64) {
			high := low + spread
			window[id] = store.Row{AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: vol, LowPriceVolume: vol}
		}
		for id := int64(1); id <= 3; id++ {
			add(id, 1000*id+int64(25*math.Sin(2*math.Pi*float64(b)/float64(4+id))), 90, 300*id)
		}
		add(shadowExempt, 1000+int64(2*math.Sin(2*math.Pi*float64(b)/7)), 15, 10000)
		add(shadowThin, 1000+int64(25*math.Sin(2*math.Pi*float64(b)/9)), 90, 1)
		add(shadowBlacklisted, 1000+int64(25*math.Sin(2*math.Pi*float64(b)/5)), 90, 300)
		if _, err := st.InsertWindow(first+b*bucketSeconds5m, window); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func serveShadowMapping(t *testing.T) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mapping" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		var rows []string
		for _, id := range []int64{1, 2, 3, shadowExempt, shadowThin, shadowBlacklisted} {
			rows = append(rows, fmt.Sprintf(`{"id":%d,"name":"item %d","limit":5000,"members":false}`, id, id))
		}
		_, _ = fmt.Fprint(w, "["+strings.Join(rows, ",")+"]")
	}))
	t.Cleanup(server.Close)
	t.Setenv("FLIP_API_BASE", server.URL)
}

func shadowCfg(t *testing.T, path string) *config.Config {
	cfg := clockCfg(t, path, 1, 1)
	cfg.BlacklistIDs = []int64{shadowBlacklisted}
	return cfg
}

func runShadow(t *testing.T, cfg *config.Config, opts Options) *Result {
	t.Helper()
	opts.Source, opts.Universe, opts.RankByScore = SourceDB, UniversePrefilter, true
	if opts.TopN == 0 {
		opts.TopN = 2
	}
	res, err := Run(context.Background(), cfg, opts)
	if err != nil {
		t.Fatalf("prefilter replay: %v", err)
	}
	return res
}

var shadowCauses = map[string]bool{
	CauseQuoted: true, CausePrefilter: true, CauseTaxApproximation: true, CauseTruncation: true,
	CauseDataQuality: true, CauseQuoteFeasibility: true, CauseCycleProfit: true, CauseDrift: true, CauseHalfLife: true,
}

// TestShadowAuditAttributesEveryCandidateOnce: at every decision the shadow
// lists exactly the candidates the decision export lists, in its order and
// with its fate, each with one known cause, and it evaluates the rejected
// and truncated ones too. An admitted candidate's evaluation is the
// replay's own. The exempt item, which only the Tax approximation keeps
// out, is attributed to it.
func TestShadowAuditAttributesEveryCandidateOnce(t *testing.T) {
	serveShadowMapping(t)
	res := runShadow(t, shadowCfg(t, seedShadowStore(t)), Options{ShadowAudit: true, ExportDecisions: true})
	audit := res.ShadowAudit
	if audit == nil || audit.Population != ShadowPopulationBasis {
		t.Fatalf("no shadow audit, or no population basis: %+v", audit)
	}
	if len(audit.Decisions) != len(res.Decisions) || len(audit.Decisions) == 0 {
		t.Fatalf("shadow has %d decisions, the export %d", len(audit.Decisions), len(res.Decisions))
	}
	fates, causes := map[string]int{}, map[string]int{}
	seen := map[string]bool{}
	candidates, missed := 0, 0
	for i, d := range audit.Decisions {
		exported := res.Decisions[i]
		if d.TS != exported.TS || d.Epoch != exported.Epoch || len(d.Candidates) != len(exported.Items) {
			t.Fatalf("decision %d: shadow %d/%d with %d candidates, export %d/%d with %d items",
				i, d.TS, d.Epoch, len(d.Candidates), exported.TS, exported.Epoch, len(exported.Items))
		}
		for j, c := range d.Candidates {
			row := exported.Items[j]
			if c.ItemID != row.ItemID || c.Fate != row.Admission || c.Rank != row.Rank {
				t.Errorf("decision %d: candidate %+v is not export row %+v", d.TS, c, row)
			}
			if !shadowCauses[c.Cause] || (c.Check == "") != (c.Cause == CauseQuoted) {
				t.Errorf("decision %d: candidate %d has cause %q check %q", d.TS, c.ItemID, c.Cause, c.Check)
			}
			if c.Evaluation != "quoted" && c.Evaluation != "rejected" {
				t.Errorf("decision %d: candidate %d was not evaluated: %+v", d.TS, c.ItemID, c)
			}
			if c.Fate == AdmissionAdmitted && (c.Evaluation != row.Evaluation || c.EvaluationReason != row.EvaluationReason) {
				t.Errorf("decision %d: admitted %d evaluated %s/%s, the replay %s/%s",
					d.TS, c.ItemID, c.Evaluation, c.EvaluationReason, row.Evaluation, row.EvaluationReason)
			}
			if c.Missed != (c.Fate != AdmissionAdmitted && c.Evaluation == "quoted") {
				t.Errorf("decision %d: candidate %d missed=%t", d.TS, c.ItemID, c.Missed)
			}
			if c.Persistence.ObservedHours != c.Floors.Edge.ObservedHours || c.Persistence.WindowHours != int(evaluate.PrefilterWindowHours) {
				t.Errorf("decision %d: candidate %d persistence basis %+v", d.TS, c.ItemID, c.Persistence)
			}
			candidates++
			fates[c.Fate]++
			causes[c.Cause]++
			if c.Missed {
				missed++
			}
			seen[c.Fate+"/"+c.Cause+"/"+c.Check] = true
			switch c.ItemID {
			case shadowExempt:
				if c.Fate != AdmissionRejected || c.Cause != CauseTaxApproximation || c.Check != evaluate.GatePersistence ||
					c.Tax.Rule != "exempt" || c.Tax.ExactGP != 0 || c.Tax.ApproxGP <= 0 || c.Tax.Approx.Passes ||
					!c.Tax.Exact.Passes || c.Tax.Exact.Rank != 1 || !c.Tax.Exact.Admitted {
					t.Errorf("decision %d: exempt item = %+v, want rejected for the Tax approximation", d.TS, c)
				}
			case shadowThin:
				if c.Cause != CausePrefilter || c.Check != evaluate.GatePersistence || c.Tax.Exact.Admitted {
					t.Errorf("decision %d: thin item = %+v, want a persistence rejection", d.TS, c)
				}
			case shadowBlacklisted:
				if c.Cause != CausePrefilter || c.Check != evaluate.CheckBlacklist {
					t.Errorf("decision %d: blacklisted item = %+v", d.TS, c)
				}
			}
		}
	}
	if audit.Candidates != candidates || audit.Missed != missed || !reflect.DeepEqual(audit.Fates, fates) || !reflect.DeepEqual(audit.Causes, causes) {
		t.Errorf("summary %d/%d %v %v, rows %d/%d %v %v", audit.Candidates, audit.Missed, audit.Fates, audit.Causes,
			candidates, missed, fates, causes)
	}
	for _, want := range []string{
		"truncated/truncation/top-n",
		"rejected/tax-approximation/persistence",
		"rejected/prefilter/persistence",
		"rejected/prefilter/blacklist",
	} {
		if !seen[want] {
			t.Errorf("no candidate is %s, so the fixture does not exercise it: %v", want, seen)
		}
	}
	if fates[AdmissionAdmitted] == 0 {
		t.Error("no candidate was admitted")
	}
}

// TestShadowAuditReportsTheCycleFloorBasis: every candidate with a Quote
// reports the hypothetical order min_profit judges -- min(buy limit, full
// flow), over the buy and sell windows -- beside the order Evaluate sized,
// and the floor's verdict is the check's own.
func TestShadowAuditReportsTheCycleFloorBasis(t *testing.T) {
	serveShadowMapping(t)
	cfg := shadowCfg(t, seedShadowStore(t))
	res := runShadow(t, cfg, Options{ShadowAudit: true})
	floors := 0
	for _, d := range res.ShadowAudit.Decisions {
		for _, c := range d.Candidates {
			f := c.Floors.Cycle
			if f == nil {
				continue
			}
			floors++
			if f.FloorGP != cfg.MinProfitPerSlot || f.BuyLimit != 5000 || f.BuyWindowH != 1 || f.SellWindowH != 1 ||
				f.BasisQty != math.Min(5000, f.FullFlow) || f.SelectedQty <= 0 {
				t.Errorf("decision %d: item %d cycle floor = %+v", d.TS, c.ItemID, *f)
			}
			if want := map[bool]string{true: "full_flow", false: "buy_limit"}[f.FullFlow < 5000]; f.BasisQtySource != want {
				t.Errorf("decision %d: item %d basis source %q, want %q", d.TS, c.ItemID, f.BasisQtySource, want)
			}
			if f.Passed != (f.ProfitGP >= float64(f.FloorGP)) || f.PassesAtSelected != (f.SelectedProfitGP >= float64(f.FloorGP)) {
				t.Errorf("decision %d: item %d floor verdicts disagree with their profits: %+v", d.TS, c.ItemID, *f)
			}
			if !f.Passed && c.Evaluation == "quoted" {
				t.Errorf("decision %d: item %d quoted under a failed min_profit floor: %+v", d.TS, c.ItemID, *f)
			}
		}
	}
	if floors == 0 {
		t.Fatal("no candidate priced a Quote, so no cycle floor was reported")
	}
}

// TestShadowAuditIgnoresSelection: the shadow audit is a function of the
// market and the strategy alone. Replays that select differently -- one
// whose initial Personal context holds the item the first decision
// allocated and has bought the others, one with almost no gold, and one
// with fewer Slots -- report the identical audit, though what they allocate
// differs. Nothing the journal records reaches it either: the replay never
// opens journal.db (the e2e test seeds one to show it).
func TestShadowAuditIgnoresSelection(t *testing.T) {
	serveShadowMapping(t)
	path := seedShadowStore(t)
	base := runShadow(t, shadowCfg(t, path), Options{ShadowAudit: true, ExportDecisions: true})
	first := base.Decisions[0].TS
	held := allocatedAt(base, first)
	if held == 0 {
		t.Fatalf("the first decision allocated nothing, so selection cannot vary: %+v", base.Decisions[0])
	}
	variants := map[string]*PersonalContext{
		"held": {Gold: 10_000_000, Slots: 8, Holdings: []ContextHolding{{ItemID: held, Units: 10}},
			RecentBuys: []ContextBuy{{ItemID: 1, TS: first - 600, Units: 4000}, {ItemID: 2, TS: first - 600, Units: 4000}}},
		"poor": {Gold: 1, Slots: 8},
		"one":  {Gold: 10_000_000, Slots: 1},
	}
	for name, personal := range variants {
		res := runShadow(t, shadowCfg(t, path), Options{ShadowAudit: true, ExportDecisions: true, Personal: personal})
		if !reflect.DeepEqual(res.ShadowAudit, base.ShadowAudit) {
			t.Errorf("%s: the shadow audit changed with the Personal context", name)
		}
		if reflect.DeepEqual(res.Trace, base.Trace) && reflect.DeepEqual(selectionsThrough(res, math.MaxInt64), selectionsThrough(base, math.MaxInt64)) {
			t.Errorf("%s: the replay selected exactly as the base did, so the variant proves nothing", name)
		}
	}
}

// TestShadowAuditLeavesTheControlUnchanged: asking for the audit changes
// nothing else in the report.
func TestShadowAuditLeavesTheControlUnchanged(t *testing.T) {
	serveShadowMapping(t)
	path := seedShadowStore(t)
	plain := runShadow(t, shadowCfg(t, path), Options{Trace: true, ExportDecisions: true})
	audited := runShadow(t, shadowCfg(t, path), Options{Trace: true, ExportDecisions: true, ShadowAudit: true})
	if audited.ShadowAudit == nil || plain.ShadowAudit != nil {
		t.Fatal("the audit is present only when asked for")
	}
	audited.ShadowAudit = nil
	if !reflect.DeepEqual(plain, audited) {
		t.Error("asking for the shadow audit changed the replay's report")
	}
}

// TestShadowCandidateAttribution pins the attribution rule on literal
// admissions: a candidate the control did not admit is charged to its
// first failed cut, unless exact Tax would have admitted it; an admitted
// one to its evaluation.
func TestShadowCandidateAttribution(t *testing.T) {
	gate := func(admits bool, failed string, rank int) evaluate.ShadowGate {
		return evaluate.ShadowGate{Admits: admits, Failed: failed, Rank: rank}
	}
	rejected := func(reason string) DecisionItem {
		return DecisionItem{ItemID: 7, Admission: AdmissionRejected, AdmissionReason: reason}
	}
	truncated := func(reason string, rank int) DecisionItem {
		return DecisionItem{ItemID: 7, Admission: AdmissionTruncated, AdmissionReason: reason, Rank: rank}
	}
	admitted := DecisionItem{ItemID: 7, Admission: AdmissionAdmitted, Rank: 1}
	cases := []struct {
		name             string
		decision         DecisionItem
		structural       string
		approx, exact    evaluate.ShadowGate
		verdict, reason  string
		cause, check     string
		missed, exactAdm bool
	}{
		{"structural", rejected("members"), "members", gate(true, "", 0), gate(true, "", 0), "quoted", "",
			CausePrefilter, "members", true, false},
		{"gate", rejected(evaluate.CheckPrefilter), "", gate(false, evaluate.GatePersistence, 0), gate(false, evaluate.GatePersistence, 0),
			"rejected", "coverage", CausePrefilter, evaluate.GatePersistence, false, false},
		{"gate, exact admits", rejected(evaluate.CheckPrefilter), "", gate(false, evaluate.GateMinHourlyEdge, 0), gate(true, "", 2),
			"quoted", "", CauseTaxApproximation, evaluate.GateMinHourlyEdge, true, true},
		{"gate, exact truncates", rejected(evaluate.CheckPrefilter), "", gate(false, evaluate.CheckMinNetMargin, 0), gate(true, "", 3),
			"quoted", "", CausePrefilter, evaluate.CheckMinNetMargin, true, false},
		{"top-n", truncated(ReasonTopN, 3), "", gate(true, "", 3), gate(true, "", 3), "rejected", "min_profit",
			CauseTruncation, ReasonTopN, false, false},
		{"top-n, exact admits", truncated(ReasonTopN, 3), "", gate(true, "", 3), gate(true, "", 1), "quoted", "",
			CauseTaxApproximation, ReasonTopN, true, true},
		{"admitted, quoted", admitted, "", gate(true, "", 1), gate(true, "", 1), "quoted", "", CauseQuoted, "", false, true},
		{"admitted, min_profit", admitted, "", gate(true, "", 1), gate(true, "", 1), "rejected", "min_profit",
			CauseCycleProfit, "min_profit", false, true},
		{"admitted, drift", admitted, "", gate(true, "", 1), gate(true, "", 1), "rejected", "drift_guard",
			CauseDrift, "drift_guard", false, true},
		{"admitted, half-life", admitted, "", gate(true, "", 1), gate(true, "", 1), "rejected", "half_life",
			CauseHalfLife, "half_life", false, true},
		{"admitted, mean reversion", admitted, "", gate(true, "", 1), gate(true, "", 1), "rejected", "mean_reversion",
			CauseHalfLife, "mean_reversion", false, true},
		{"admitted, liquidity", admitted, "", gate(true, "", 1), gate(true, "", 1), "rejected", "liquidity",
			CauseQuoteFeasibility, "liquidity", false, true},
		{"admitted, no quote", admitted, "", gate(true, "", 1), gate(true, "", 1), "rejected", ReasonNoQuote,
			CauseQuoteFeasibility, ReasonNoQuote, false, true},
		{"admitted, no history", admitted, "", gate(true, "", 1), gate(true, "", 1), "rejected", ReasonNoHistory,
			CauseDataQuality, ReasonNoHistory, false, true},
	}
	for _, c := range cases {
		a := shadowAdmission{decision: c.decision, prefilter: evaluate.PrefilterShadow{
			ItemID: 7, Structural: c.structural, Approx: c.approx, Exact: c.exact}}
		got, err := shadowCandidate(a, 2, c.verdict, c.reason, evaluate.Evaluation{}, &config.Config{})
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got.Fate != c.decision.Admission || got.Cause != c.cause || got.Check != c.check || got.Missed != c.missed ||
			got.Tax.Exact.Admitted != c.exactAdm {
			t.Errorf("%s: fate %s cause %s check %s missed %t exact admitted %t, want %s %s %s %t %t", c.name,
				got.Fate, got.Cause, got.Check, got.Missed, got.Tax.Exact.Admitted,
				c.decision.Admission, c.cause, c.check, c.missed, c.exactAdm)
		}
	}

	unknown := shadowAdmission{decision: admitted, prefilter: evaluate.PrefilterShadow{ItemID: 7, Approx: gate(true, "", 1)}}
	if _, err := shadowCandidate(unknown, 2, "rejected", "brand_new_check", evaluate.Evaluation{}, &config.Config{}); err == nil {
		t.Error("an evaluation check with no cause must be refused, not guessed")
	}
	skewed := shadowAdmission{decision: admitted, prefilter: evaluate.PrefilterShadow{ItemID: 7, Approx: gate(true, "", 2)}}
	if _, err := shadowCandidate(skewed, 2, "quoted", "", evaluate.Evaluation{}, &config.Config{}); err == nil {
		t.Error("a shadow whose rank disagrees with the control's must be refused")
	}
}

func TestShadowAuditRequiresTheHistoricalPrefilter(t *testing.T) {
	for _, opts := range []Options{
		{Source: SourceDB, TopN: 3, ShadowAudit: true},
		{Source: SourceDB, ItemIDs: []int64{1}, TopN: 3, ShadowAudit: true},
	} {
		_, err := Run(context.Background(), &config.Config{}, opts)
		if err == nil || !strings.Contains(err.Error(), "shadow admission audit requires source db and prefilter universe") {
			t.Errorf("Run(%+v) = %v, want the shadow audit refused", opts, err)
		}
	}
}
