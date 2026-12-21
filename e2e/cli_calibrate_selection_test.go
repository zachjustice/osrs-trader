package e2e

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

type selectedLeg struct {
	Counts    map[string]int      `json:"selection_counts"`
	Estimates []calibEstimateJSON `json:"estimates"`
	Strata    []calibStratumJSON  `json:"strata"`
}

func TestCalibrateFillSelection(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedCalibrateStrataFixture(t, w)
	// Two accepted Decisions at the same posting time. The tier alone
	// distinguishes one and the semantics alone distinguish the other.
	for i, tc := range []struct {
		uuid      string
		hours     float64
		semantics int
	}{
		{"different-tier", 4, 7}, {"different-version", 2, 8},
	} {
		id := int64(i + 10)
		w.SeedOffers(t, []harness.GEOffer{{UUID: tc.uuid, Origin: "posted", ItemID: 7101, ItemName: "A",
			IsBuy: true, Price: 100, QtyTotal: 10, QtyFilled: 10, State: "BOUGHT",
			PostedAtMs: strataMinute(0), CompletedAtMs: strataMinute(10), ImportedAtMs: *strataMinute(11)}})
		w.SeedRecommendations(t, []harness.Recommendation{{RecommendationID: id, CreatedAtMs: *strataMinute(-2) + id,
			Semantics: tc.semantics, ConfigJSON: map[string]any{"horizon_hours": tc.hours}}})
		w.SeedSuggestions(t, []harness.Suggestion{{RecommendationID: id, ItemID: 7101, Name: "A", BuyPrice: 100, SellPrice: 200, Qty: 10, HorizonHours: tc.hours}})
		w.SeedDecisions(t, []harness.Decision{{DecidedAtMs: *strataMinute(-1) + id, RecommendationID: id, ItemID: 7101,
			Action: "accept", Buy: 100, Sell: 200, Qty: 10, OfferUUID: &tc.uuid, DecisionID: tc.uuid}})
	}
	db := harness.OpenJournalDB(t, w.JournalPath())
	const alt = "11111111-1111-4111-8111-111111111111"
	if _, err := db.Exec(`INSERT INTO characters(character_id,user_id,account_hash,membership,linked_at_ms) VALUES(?,?,2,'unknown',2)`, alt, harness.DefaultOwnerID); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	args := []string{"calibrate-fill", "--horizon", "1", "--origin", "posted", "--tier-minutes", "240", "--semantics", "7", "--start-ts", fmt.Sprint(calibrateBase), "--end-ts", fmt.Sprint(calibrateBase + 3600)}
	read := func(character string) selectedLeg {
		t.Helper()
		res := w.MustRun(t, "", 0, append(args, "--character", character, "--json")...)
		var out struct {
			Selection struct {
				Origin    string
				Tier      int `json:"tier_minutes"`
				Semantics int
			}
			Buy, Sell selectedLeg
		}
		if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
			t.Fatal(err)
		}
		if out.Selection.Origin != "posted" || out.Selection.Tier != 240 || out.Selection.Semantics != 7 ||
			out.Sell.Counts["included"] != 0 || len(out.Sell.Estimates) != 1 || out.Sell.Estimates[0].Offers != 0 {
			t.Fatalf("unexpected selection or empty sell leg: %+v", out)
		}
		return out.Buy
	}
	main := harness.CharacterOf(harness.DefaultOwnerID)
	// The 480-minute Decision has no excluded evidence. The other
	// contexts contain an unresolved observation and a duplicate.
	filtered := w.MustRun(t, "", 0, "calibrate-fill", "--character", main, "--tier-minutes", "480", "--json")
	var evidence struct {
		Excluded map[string]int `json:"evidence_exclusions"`
		Buy      selectedLeg
	}
	if err := json.Unmarshal([]byte(filtered.Stdout), &evidence); err != nil {
		t.Fatal(err)
	}
	if evidence.Excluded["unresolved"] != 0 || evidence.Excluded["duplicate"] != 0 || evidence.Buy.Counts["included"] != 1 {
		t.Fatalf("tier selection: %+v", evidence)
	}
	buy := read(main)
	if buy.Counts["included"] != 2 || buy.Counts["missing_link"] != 1 || buy.Counts["other_tier"] != 1 ||
		buy.Counts["other_semantics"] != 1 || buy.Counts["other_origin"] == 0 ||
		len(buy.Estimates) != 2 || buy.Estimates[0].Offers != 2 || buy.Estimates[1].Offers != 2 || len(buy.Strata) != 2 {
		t.Fatalf("buy = %+v", buy)
	}
	if other := read(alt); len(other.Strata) != 0 || other.Estimates[0].Offers != 0 || other.Counts["other_origin"] != 0 {
		t.Fatalf("another Character saw Offers: %+v", other)
	}
	report := w.MustRun(t, "", 0, append(args, "--character", main)...).Stdout
	for _, want := range []string{"origin=posted tier=240m semantics=7", "selection included=2", "missing_link=1", "empty selection", "execution passive=", "pooled semantics=7/tier=240m:2"} {
		if !strings.Contains(report, want) {
			t.Fatalf("missing %q in %s", want, report)
		}
	}
}

func TestCalibrateFillFullDeadlineAndSampling(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedCalibrateUncertaintyFixture(t, w)
	// The final Offer ends exactly at the cutoff. One millisecond
	// later still has the same last complete market bucket.
	last := calibrateBase + 11*86400
	read := func() selectedLeg {
		t.Helper()
		res := w.MustRun(t, "", 0, "calibrate-fill", "--horizon", "1", "--json", "--start-ts", fmt.Sprint(calibrateBase), "--end-ts", fmt.Sprint(last+3600))
		var out struct{ Buy selectedLeg }
		if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
			t.Fatal(err)
		}
		return out.Buy
	}
	before := read()
	if len(before.Estimates) != 3 || before.Estimates[0].Offers != 24 {
		t.Fatalf("inclusive bounds: %+v", before)
	}
	pooled := before.Estimates[0]
	day, week := estimateSampling(t, pooled, "item_day"), estimateSampling(t, pooled, "time_block")
	if pooled.Censoring == nil || !day.Supported || day.Clusters != 12 || week.Supported || week.UnsupportedReason == nil || *week.UnsupportedReason != "too_few_clusters" {
		t.Fatalf("sampling: %+v", pooled)
	}
	for i, posted := range []*int64{nil, i64p(calibrateBase*1000 - 1), i64p(last*1000 + 1)} {
		w.SeedOffers(t, []harness.GEOffer{{UUID: fmt.Sprintf("excluded-%d", i), ItemID: 7201, ItemName: "A",
			IsBuy: true, Price: 100, QtyTotal: 1000, State: "BUYING", PostedAtMs: posted, ImportedAtMs: last * 1000}})
	}
	after := read()
	if after.Counts["missing_posted_at"] != 1 || after.Counts["before_start_ts"] != 1 || after.Counts["window_exceeds_end_ts"] != 1 ||
		!reflect.DeepEqual(before.Estimates, after.Estimates) {
		t.Fatalf("excluded Offers affected results: %+v", after)
	}
}

func TestCalibrateFillInvalidSelection(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	for _, args := range [][]string{{"--start-ts", "2", "--end-ts", "1"}, {"--end-ts", "-1"}, {"--origin", "unknown"}, {"--tier-minutes", "0"}, {"--semantics", "-1"}} {
		res := w.Run(t, "", 0, append([]string{"calibrate-fill"}, args...)...)
		if res.ExitCode == 0 || !strings.Contains(res.Stderr, args[0]) {
			t.Errorf("%v: %+v", args, res)
		}
	}
}
