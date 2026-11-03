package e2e

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// `flip grade` and `flip calibrate-fill` over a journal holding
// Recommendations served by POST /api/recommendations. Those rows carry
// their own semantics (journal.SemanticsServedRecommendation, mirrored as
// servedSemantics because this module imports no repo package), a request
// time (created_at_ms) and a separate Market Snapshot time
// (score_generated_at_ms). A client polling one snapshot saves the same
// Suggestion over and over; grading reports every copy but calibrates each
// exposure once, and keeps every distinct Decision.

const servedSemantics = 15

// servedBase is a five-minute boundary three hours before gradeNow, so every
// fixture below is past its window.
const servedBase = (gradeNow - 3*3600) / 300 * 300

type servedGradeOut struct {
	Rows []struct {
		RecommendationID   int64  `json:"run_id"`
		CreatedAtMs        int64  `json:"created_at_ms"`
		ScoreGeneratedAtMs *int64 `json:"score_generated_at_ms"`
		ScoreAgeMs         *int64 `json:"score_age_ms"`
		Semantics          int    `json:"semantics"`
		PollingCopy        bool   `json:"polling_copy"`
		ID                 int    `json:"id"`
		TierMinutes        int    `json:"tier_minutes"`
		Status             string `json:"status"`
	} `json:"rows"`
	Calibration []struct {
		Semantics     int     `json:"semantics"`
		TierMinutes   int     `json:"tier_minutes"`
		Scored        int     `json:"scored"`
		PollingCopies int     `json:"polling_copies"`
		PBuyReal      float64 `json:"p_buy_real"`
	} `json:"calibration"`
	DecisionCalibration []struct {
		Semantics      int      `json:"semantics"`
		TierMinutes    int      `json:"tier_minutes"`
		Action         string   `json:"action"`
		Samples        int      `json:"samples"`
		Linked         int      `json:"linked"`
		BuyPredSamples int      `json:"buy_pred_samples"`
		BuyRealized    *float64 `json:"buy_realized"`
	} `json:"decision_calibration"`
}

// seedServedJournal seeds one Account's polls -- ids deliberately far from
// any time and running against it -- plus imported history and a second
// Account polling the same snapshot, and Decisions on three of the polls.
func seedServedJournal(t *testing.T, w *harness.Workdir, other string) {
	t.Helper()
	at := servedBase * 1000
	snap1, snap2 := (servedBase-600)*1000, (servedBase+900)*1000
	tier := func(h float64) map[string]any { return map[string]any{"horizon_hours": h, "sell_window_hours": h} }
	served := func(owner string, id, createdAtMs, scoreMs int64, h float64) harness.Recommendation {
		key, hash, resp, version := fmt.Sprintf("00000000-0000-4000-8000-%012d", id%1_000_000_000_000), "hash", "{}", int64(1)
		return harness.Recommendation{Owner: owner, RecommendationID: id, CreatedAtMs: createdAtMs, ScoreGeneratedAtMs: &scoreMs,
			Source: "recommendation", GitSHA: "sha", Semantics: servedSemantics, ConfigJSON: tier(h),
			RequestKey: &key, RequestHash: &hash, ResponseJSON: &resp, PreferencesVersion: &version}
	}
	w.SeedRecommendations(t, []harness.Recommendation{
		served("", 5_000_000_009, at, snap1, 0.25),
		served("", 5_000_000_008, at+20_000, snap1, 0.25),
		served("", 5_000_000_007, at+40_000, snap1, 0.25),
		served("", 5_000_000_006, (servedBase+1200)*1000, snap2, 0.25),
		served("", 5_000_000_005, at+60_000, snap1, 0.5),
		{RecommendationID: 5_000_000_004, CreatedAtMs: at, Source: "import", GitSHA: "old", Semantics: 6, ConfigJSON: tier(0.25)},
		{RecommendationID: 5_000_000_003, CreatedAtMs: at, Source: "import", GitSHA: "old", Semantics: 6, ConfigJSON: tier(0.25)},
		served(other, 5_000_000_002, at+10_000, snap1, 0.25),
	})
	lcb := 0.6
	sug := func(owner string, id int64, item int, h float64) harness.Suggestion {
		sw := h
		return harness.Suggestion{Owner: owner, RecommendationID: id, ItemID: item, Name: fmt.Sprintf("Item %d", item),
			BuyPrice: 100, SellPrice: 110, Qty: 10, NetUnit: 8, EProfit: 80, PBuy: 0.9, PSell: 0.9,
			PBuyLCB: &lcb, PSellLCB: &lcb, Q: 0.1, HorizonHours: h, SellWindowHours: &sw}
	}
	w.SeedSuggestions(t, []harness.Suggestion{
		sug("", 5_000_000_009, 701, 0.25),
		sug("", 5_000_000_008, 701, 0.25),
		sug("", 5_000_000_007, 701, 0.25),
		sug("", 5_000_000_007, 702, 0.25),
		sug("", 5_000_000_006, 701, 0.25),
		sug("", 5_000_000_005, 701, 0.5),
		sug("", 5_000_000_004, 701, 0.25),
		sug("", 5_000_000_003, 701, 0.25),
		sug(other, 5_000_000_002, 701, 0.25),
	})
	w.SeedDecisions(t, []harness.Decision{
		{DecidedAtMs: at + 1_000, RecommendationID: 5_000_000_009, ItemID: 701, Action: "accept", Buy: 100, Sell: 110, Qty: 10, NetUnit: 8, DecisionID: "accept-1"},
		{DecidedAtMs: at + 21_000, RecommendationID: 5_000_000_008, ItemID: 701, Action: "accept", Buy: 100, Sell: 110, Qty: 4, NetUnit: 8, DecisionID: "accept-2"},
		{DecidedAtMs: at + 41_000, RecommendationID: 5_000_000_007, ItemID: 702, Action: "skip", Buy: 100, Sell: 110, Qty: 10, NetUnit: 8, DecisionID: "skip-1"},
	})
}

func TestGradeServedRecommendations(t *testing.T) {
	t.Parallel()
	const other = "33333333-3333-4333-8333-333333333333"
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	// 701 fills both legs immediately; 702 never fills.
	w.SeedMarket(t, genGradeRows(701, servedBase-1800, servedBase+3*3600, 95, 115, 0))
	w.SeedMarket(t, genGradeRows(702, servedBase-1800, servedBase+3*3600, 1000, 1000, 0))
	seedServedJournal(t, w, other)

	res := w.MustRun(t, "", float64(gradeNow), "grade", "--json")
	var out servedGradeOut
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Fatalf("parse grade --json: %v\nstdout: %s", err, res.Stdout)
	}

	// Every saved Suggestion is graded and reported; only the two repeat
	// polls of snapshot 1 for item 701 at 30 minutes are copies.
	if len(out.Rows) != 8 {
		t.Fatalf("rows = %d, want all 8 of this Account's saved Suggestions: %+v", len(out.Rows), out.Rows)
	}
	copies := map[int64]bool{}
	for _, r := range out.Rows {
		if r.PollingCopy {
			copies[r.RecommendationID] = true
		}
		if r.Status == "no_data" {
			t.Errorf("run %d item %d: no_data; a window read from the id instead of created_at_ms finds no market", r.RecommendationID, r.ID)
		}
		if r.RecommendationID == 5_000_000_009 {
			if r.CreatedAtMs != servedBase*1000 || r.ScoreAgeMs == nil || *r.ScoreAgeMs != 600_000 || r.Semantics != servedSemantics {
				t.Errorf("first poll row = %+v, want created %d, score age 600000 (created - score time), semantics %d",
					r, servedBase*1000, servedSemantics)
			}
		}
		if r.Semantics == 6 && (r.ScoreGeneratedAtMs != nil || r.ScoreAgeMs != nil || r.PollingCopy) {
			t.Errorf("imported row %+v: score time and age must stay null, and it is never a polling copy", r)
		}
	}
	if len(copies) != 2 || !copies[5_000_000_008] || !copies[5_000_000_007] {
		t.Errorf("polling copies = %v, want the two later polls of snapshot 1 (ids 5000000008 and 5000000007)", copies)
	}

	type stratum struct{ sem, tier int }
	cal := map[stratum][2]int{}
	for _, c := range out.Calibration {
		cal[stratum{c.Semantics, c.TierMinutes}] = [2]int{c.Scored, c.PollingCopies}
	}
	want := map[stratum][2]int{
		{servedSemantics, 30}: {3, 2}, // item 701 at snapshots 1 and 2, item 702
		{servedSemantics, 60}: {1, 0}, // another Horizon is another exposure
		{6, 30}:               {2, 0}, // imported history: no snapshot, never collapsed
	}
	if len(cal) != len(want) {
		t.Errorf("calibration strata = %v, want %v", cal, want)
	}
	for k, v := range want {
		if cal[k] != v {
			t.Errorf("stratum %+v: scored/polling_copies = %v, want %v", k, cal[k], v)
		}
	}

	// Decisions are each their own sample, even on polls of one snapshot.
	dec := map[string]int{}
	for _, d := range out.DecisionCalibration {
		if d.Semantics != servedSemantics || d.TierMinutes != 30 {
			t.Errorf("decision cohort %+v, want semantics %d at 30 minutes", d, servedSemantics)
		}
		if d.Linked != d.Samples || d.BuyPredSamples != d.Samples || d.BuyRealized == nil {
			t.Errorf("decision cohort %+v: every sample links a Suggestion with a stored LCB", d)
		}
		dec[d.Action] = d.Samples
	}
	if dec["accept"] != 2 || dec["skip"] != 1 {
		t.Errorf("decision samples = %v, want accept 2 and skip 1", dec)
	}

	text := w.MustRun(t, "", float64(gradeNow), "grade").Stdout
	for _, line := range []string{
		"Calibration (semantics 15, 30m tier) over 3 scored exposures (0 lacked data, 2 polling copies not counted):",
		"Calibration (semantics 15, 60m tier) over 1 scored exposures (0 lacked data, 0 polling copies not counted):",
		"Calibration (semantics 6, 30m tier) over 2 scored exposures (0 lacked data, 0 polling copies not counted):",
		"Decision calibration (semantics 15, 30m tier, accept; 2 samples",
	} {
		if !contains(text, line) {
			t.Errorf("grade report is missing %q:\n%s", line, text)
		}
	}

	// The other Account polled the same snapshot: its own exposure, alone.
	res = w.MustRun(t, "", float64(gradeNow), "grade", "--json", "--user", other)
	var theirs servedGradeOut
	if err := json.Unmarshal([]byte(res.Stdout), &theirs); err != nil {
		t.Fatalf("parse grade --json --user other: %v\nstdout: %s", err, res.Stdout)
	}
	if len(theirs.Rows) != 1 || theirs.Rows[0].PollingCopy || len(theirs.Calibration) != 1 ||
		theirs.Calibration[0].Scored != 1 || theirs.Calibration[0].PollingCopies != 0 || len(theirs.DecisionCalibration) != 0 {
		t.Errorf("other Account = %+v, want one exposure of its own and no Decisions", theirs)
	}
}

// TestCalibrateFillIgnoresServedPolls: calibrate-fill measures Offers, and
// polls of one Market snapshot are one Exposure however many suggested its
// item. Adding request-derived Recommendations, their copies and two
// Decisions linked to the Offer moves nothing but the Offer's own
// suggested-price comparison and context labels, which count it, and its
// link, once.
func TestCalibrateFillIgnoresServedPolls(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedCalibrateFixture(t, w)
	args := []string{"calibrate-fill", "--horizon", "1", "--json"}
	before := w.MustRun(t, "", 0, args...).Stdout
	beforeText := w.MustRun(t, "", 0, args[:3]...).Stdout

	at, snap := calibrateBase*1000-60_000, calibrateBase*1000-300_000
	h := 0.5
	var recs []harness.Recommendation
	var sugs []harness.Suggestion
	for i := range int64(5) {
		id := 8_000_000_000 - i
		scoreMs := snap
		recs = append(recs, harness.Recommendation{RecommendationID: id, CreatedAtMs: at + i*5_000, ScoreGeneratedAtMs: &scoreMs,
			Source: "recommendation", GitSHA: "sha", Semantics: servedSemantics,
			ConfigJSON: map[string]any{"horizon_hours": h, "sell_window_hours": h}})
		sugs = append(sugs, harness.Suggestion{RecommendationID: id, ItemID: 2001, Name: "BuyClean", BuyPrice: 100, SellPrice: 110,
			Qty: 1000, NetUnit: 8, EProfit: 80, PBuy: 0.9, PSell: 0.9, Q: 0.1, HorizonHours: h, SellWindowHours: &h})
	}
	w.SeedRecommendations(t, recs)
	w.SeedSuggestions(t, sugs)
	offer := "buy-clean"
	w.SeedDecisions(t, []harness.Decision{
		{DecidedAtMs: at + 1_000, RecommendationID: 8_000_000_000, ItemID: 2001, Action: "accept", Buy: 100, Sell: 110, Qty: 1000, NetUnit: 8, OfferUUID: &offer, DecisionID: "accept-a"},
		{DecidedAtMs: at + 6_000, RecommendationID: 7_999_999_999, ItemID: 2001, Action: "accept", Buy: 100, Sell: 110, Qty: 1000, NetUnit: 8, OfferUUID: &offer, DecisionID: "accept-b"},
	})

	after := w.MustRun(t, "", 0, args...).Stdout
	if withoutSuggestions(t, after) != withoutSuggestions(t, before) {
		t.Errorf("calibrate-fill --json changed after saving served polls:\nbefore %s\nafter  %s", before, after)
	}
	var out calibStrataOutJSON
	if err := json.Unmarshal([]byte(after), &out); err != nil {
		t.Fatal(err)
	}
	clean := out.Buy.Strata[0]
	if clean.Origin != "imported" || clean.Outcome != "exact" || clean.Offers != 1 || clean.Suggested.Linked != 1 ||
		len(clean.Contexts) != 1 || clean.Contexts[0].Offers != 1 {
		t.Errorf("linked stratum = %+v, want the one Offer linked once", clean)
	}
	var est calibEstimatesOutJSON
	if err := json.Unmarshal([]byte(after), &est); err != nil {
		t.Fatal(err)
	}
	if len(est.Buy.Estimates) == 0 || est.Buy.Estimates[0].Exposures != 1 || est.Buy.Estimates[0].Decisions != 1 {
		t.Errorf("pooled estimate = %+v, want the Offer's one Exposure and its earliest linked Decision", est.Buy.Estimates)
	}
	afterText := w.MustRun(t, "", 0, args[:3]...).Stdout
	if textWithoutSuggestions(afterText) != textWithoutSuggestions(beforeText) {
		t.Errorf("calibrate-fill report changed after saving served polls:\nbefore\n%s\nafter\n%s", beforeText, afterText)
	}
}

// withoutSuggestions drops the fields a linked Decision legitimately
// supplies -- strata comparisons and contexts, estimate labels and Exposure
// counts, and the per-context estimates -- leaving every other count and the
// pooled estimate's censoring bounds and sampling.
func withoutSuggestions(t *testing.T, raw string) string {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	for _, leg := range []string{"buy", "sell"} {
		for _, s := range out[leg].(map[string]any)["strata"].([]any) {
			delete(s.(map[string]any), "actual_vs_suggested")
			delete(s.(map[string]any), "recommendation_contexts")
		}
		legOut := out[leg].(map[string]any)
		pooled := legOut["estimates"].([]any)[0].(map[string]any)
		for _, k := range []string{"recommendation_contexts", "exposures", "decisions", "unlinked"} {
			delete(pooled, k)
		}
		legOut["estimates"] = pooled
	}
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func textWithoutSuggestions(report string) string {
	var kept []string
	inContext := false
	for _, line := range strings.Split(report, "\n") {
		if !strings.HasPrefix(line, "    ") {
			inContext = strings.HasPrefix(line, "  context ")
		}
		if inContext || strings.HasPrefix(line, "  pooled ") ||
			strings.HasPrefix(line, "    actual price mean=") || strings.HasPrefix(line, "    order size ") {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}
