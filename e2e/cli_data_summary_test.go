package e2e

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// data-summary reports the market's covered period with its exact gaps, each
// item's per-side usable share, and the Account's journal counts split by
// origin, semantics and tier, with a checksum of every input file.

const summaryBase = int64(1_700_001_600)

type summaryContextJSON struct {
	Semantics   *int64 `json:"semantics"`
	TierMinutes *int   `json:"tier_minutes"`
}

type summaryCountsJSON struct {
	Total int `json:"total"`
	Split []struct {
		summaryContextJSON
		Origin     string `json:"origin"`
		Action     string `json:"action"`
		BuyOrigin  string `json:"buy_origin"`
		SellOrigin string `json:"sell_origin"`
		Count      int    `json:"count"`
	} `json:"split"`
}

type summaryOutJSON struct {
	Inputs []struct {
		Role   string `json:"role"`
		Path   string `json:"path"`
		Bytes  int64  `json:"bytes"`
		SHA256 string `json:"sha256"`
	} `json:"inputs"`
	Market struct {
		FirstTS   *int64 `json:"first_ts"`
		LastTS    *int64 `json:"last_ts"`
		Expected  int64  `json:"expected_timestamps"`
		Collected int64  `json:"collected_timestamps"`
		Gaps      []struct {
			FromTS  int64 `json:"from_ts"`
			ToTS    int64 `json:"to_ts"`
			Missing int64 `json:"missing_timestamps"`
		} `json:"gaps"`
		Items []struct {
			ItemID int64   `json:"item_id"`
			Side   string  `json:"side"`
			Rows   int64   `json:"rows"`
			Usable int64   `json:"usable"`
			Share  float64 `json:"share"`
		} `json:"items"`
	} `json:"market"`
	Journal struct {
		UserID      string            `json:"user_id"`
		Characters  []string          `json:"characters"`
		Quotes      summaryCountsJSON `json:"quotes"`
		Exposures   summaryCountsJSON `json:"exposures"`
		Decisions   summaryCountsJSON `json:"decisions"`
		Offers      summaryCountsJSON `json:"offers"`
		MatchedLots summaryCountsJSON `json:"matched_lots"`
	} `json:"journal"`
}

// seedDataSummaryFixture collects ten buckets from summaryBase with buckets 4
// and 5 missing. Item 7301 trades both sides at every collected bucket except
// bucket 1, where its ask has no volume; item 7302 has a row only at bucket 0.
// Three served polls of one Market snapshot save 7301 (3 Quotes, 1 Exposure);
// one is accepted, linking the posted buy, which an imported sell matches.
// An adopted buy stays unmatched.
func seedDataSummaryFixture(t *testing.T, w *harness.Workdir) {
	t.Helper()
	price := int64(100)
	var rows []harness.FiveMinuteRow
	for i := int64(0); i < 10; i++ {
		if i == 4 || i == 5 {
			continue
		}
		askVol := int64(3)
		if i == 1 {
			askVol = 0
		}
		rows = append(rows, harness.FiveMinuteRow{TS: summaryBase + i*300, ItemID: 7301,
			AvgLowPrice: &price, LowPriceVolume: 5, AvgHighPrice: &price, HighPriceVolume: askVol})
		if i == 0 {
			rows = append(rows, harness.FiveMinuteRow{TS: summaryBase, ItemID: 7302, AvgLowPrice: &price, LowPriceVolume: 1})
		}
	}
	w.SeedMarket(t, rows)

	at := summaryBase * 1000
	sold := at + 600_000
	w.SeedOffers(t, []harness.GEOffer{
		{UUID: "buy-posted", ItemID: 7301, ItemName: "A", IsBuy: true, Price: 100, QtyFilled: 10, QtyTotal: 10,
			State: "BOUGHT", PostedAtMs: &at, CompletedAtMs: &at, ImportedAtMs: at, Origin: "posted"},
		{UUID: "sell-imported", ItemID: 7301, ItemName: "A", Price: 120, QtyFilled: 10, QtyTotal: 10,
			State: "SOLD", PostedAtMs: &sold, CompletedAtMs: &sold, ImportedAtMs: sold},
		{UUID: "buy-adopted", ItemID: 7301, ItemName: "A", IsBuy: true, Price: 100, QtyFilled: 0, QtyTotal: 10,
			State: "BUYING", PostedAtMs: &sold, ImportedAtMs: sold, Origin: "adopted"},
	})
	snapshot := at - 60_000
	var recs []harness.Recommendation
	var sugs []harness.Suggestion
	for id := int64(1); id <= 3; id++ {
		recs = append(recs, harness.Recommendation{RecommendationID: id, CreatedAtMs: snapshot + id*5_000,
			ScoreGeneratedAtMs: &snapshot, Source: "recommendation", Semantics: 15, ConfigJSON: map[string]any{"horizon_hours": 2}})
		sugs = append(sugs, harness.Suggestion{RecommendationID: id, ItemID: 7301, Name: "A", BuyPrice: 100, SellPrice: 120, Qty: 10, HorizonHours: 2})
	}
	w.SeedRecommendations(t, recs)
	w.SeedSuggestions(t, sugs)
	linkedOffer := "buy-posted"
	w.SeedDecisions(t, []harness.Decision{
		{DecidedAtMs: snapshot + 5_000, RecommendationID: 1, ItemID: 7301, Action: "accept", Buy: 100, Sell: 120, Qty: 10, OfferUUID: &linkedOffer, DecisionID: "d-1"},
		{DecidedAtMs: snapshot + 10_000, RecommendationID: 2, ItemID: 7301, Action: "skip", Buy: 100, Sell: 120, Qty: 10, DecisionID: "d-2"},
	})
}

func runDataSummaryJSON(t *testing.T, w *harness.Workdir) summaryOutJSON {
	t.Helper()
	res := w.MustRun(t, "", 0, "data-summary", "--market-db", w.DBPath(), "--journal-db", w.JournalPath(), "--user", harness.DefaultOwnerID, "--json")
	var out summaryOutJSON
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Fatalf("data-summary --json did not parse: %v\nstdout: %s", err, res.Stdout)
	}
	return out
}

type summaryRow struct {
	Origin, Action, Buy, Sell string
	Semantics                 int64
	Tier                      int
	Count                     int
}

func summaryRows(c summaryCountsJSON) []summaryRow {
	var out []summaryRow
	for _, s := range c.Split {
		r := summaryRow{Origin: s.Origin, Action: s.Action, Buy: s.BuyOrigin, Sell: s.SellOrigin, Count: s.Count, Semantics: -1}
		if s.Semantics != nil {
			r.Semantics, r.Tier = *s.Semantics, *s.TierMinutes
		}
		out = append(out, r)
	}
	return out
}

func TestDataSummaryJSONReportsCoverageAndJournalCounts(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedDataSummaryFixture(t, w)

	out := runDataSummaryJSON(t, w)
	m := out.Market
	if m.FirstTS == nil || *m.FirstTS != summaryBase || *m.LastTS != summaryBase+9*300 || m.Expected != 10 || m.Collected != 8 {
		t.Fatalf("market period = %+v, want 10 buckets from %d with 8 collected", m, summaryBase)
	}
	if len(m.Gaps) != 1 || m.Gaps[0].FromTS != summaryBase+1200 || m.Gaps[0].ToTS != summaryBase+1500 || m.Gaps[0].Missing != 2 {
		t.Errorf("gaps = %+v, want buckets 4 and 5", m.Gaps)
	}
	type side struct {
		item         int64
		side         string
		rows, usable int64
	}
	var gotItems []side
	for _, it := range m.Items {
		gotItems = append(gotItems, side{it.ItemID, it.Side, it.Rows, it.Usable})
	}
	wantItems := []side{{7301, "bid", 8, 8}, {7301, "ask", 8, 7}, {7302, "bid", 1, 1}, {7302, "ask", 1, 0}}
	if !reflect.DeepEqual(gotItems, wantItems) {
		t.Errorf("items = %+v, want %+v", gotItems, wantItems)
	}
	if m.Items[1].Share != 0.7 {
		t.Errorf("7301 ask share = %v, want 7 of 10 timestamps", m.Items[1].Share)
	}

	j := out.Journal
	if j.UserID != harness.DefaultOwnerID || len(j.Characters) != 1 {
		t.Errorf("journal owner = %s characters %v", j.UserID, j.Characters)
	}
	served := []summaryRow{{Semantics: 15, Tier: 240, Count: 3}}
	if j.Quotes.Total != 3 || !reflect.DeepEqual(summaryRows(j.Quotes), served) {
		t.Errorf("quotes = %+v, want 3 served at 240m", j.Quotes)
	}
	if j.Exposures.Total != 1 || !reflect.DeepEqual(summaryRows(j.Exposures), []summaryRow{{Semantics: 15, Tier: 240, Count: 1}}) {
		t.Errorf("exposures = %+v, want three polls of one snapshot as 1 Exposure", j.Exposures)
	}
	wantDecisions := []summaryRow{{Action: "accept", Semantics: 15, Tier: 240, Count: 1}, {Action: "skip", Semantics: 15, Tier: 240, Count: 1}}
	if j.Decisions.Total != 2 || !reflect.DeepEqual(summaryRows(j.Decisions), wantDecisions) {
		t.Errorf("decisions = %+v, want %+v", j.Decisions, wantDecisions)
	}
	wantOffers := []summaryRow{
		{Origin: "posted", Semantics: 15, Tier: 240, Count: 1},
		{Origin: "adopted", Semantics: -1, Count: 1},
		{Origin: "imported", Semantics: -1, Count: 1},
	}
	if j.Offers.Total != 3 || !reflect.DeepEqual(summaryRows(j.Offers), wantOffers) {
		t.Errorf("offers = %+v, want %+v", summaryRows(j.Offers), wantOffers)
	}
	wantLots := []summaryRow{{Buy: "posted", Sell: "imported", Semantics: 15, Tier: 240, Count: 1}}
	if j.MatchedLots.Total != 1 || !reflect.DeepEqual(summaryRows(j.MatchedLots), wantLots) {
		t.Errorf("matched lots = %+v, want %+v", summaryRows(j.MatchedLots), wantLots)
	}
}

func TestDataSummaryChecksumsRepeatAndFollowTheFiles(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedDataSummaryFixture(t, w)

	first := runDataSummaryJSON(t, w)
	roles := map[string]string{}
	for _, in := range first.Inputs {
		if len(in.SHA256) != 64 || in.Bytes == 0 {
			t.Errorf("input %+v has no checksum", in)
		}
		roles[in.Role] = in.SHA256
	}
	if roles["market"] == "" || roles["journal"] == "" {
		t.Fatalf("inputs = %+v, want market and journal", first.Inputs)
	}
	again := runDataSummaryJSON(t, w)
	if !reflect.DeepEqual(again.Inputs, first.Inputs) {
		t.Errorf("rerun inputs = %+v, want %+v", again.Inputs, first.Inputs)
	}

	price := int64(1)
	w.SeedMarket(t, []harness.FiveMinuteRow{{TS: summaryBase + 9*300, ItemID: 7303, AvgLowPrice: &price, LowPriceVolume: 1}})
	changed := runDataSummaryJSON(t, w)
	for _, in := range changed.Inputs {
		switch in.Role {
		case "market":
			if in.SHA256 == roles["market"] {
				t.Errorf("market checksum unchanged after a new row")
			}
		case "journal":
			if in.SHA256 != roles["journal"] {
				t.Errorf("journal checksum changed though the journal did not")
			}
		}
	}
}

func TestDataSummaryTextReport(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedDataSummaryFixture(t, w)

	out := w.MustRun(t, "", 0, "data-summary", "--market-db", w.DBPath(), "--journal-db", w.JournalPath(), "--user", harness.DefaultOwnerID).Stdout
	for _, want := range []string{
		"period 2023-11-14T22:40:00Z .. 2023-11-14T23:25:00Z",
		"timestamps expected=10 collected=8 missing=2",
		"2023-11-14T23:00:00Z .. 2023-11-14T23:05:00Z (1700002800..1700003100) missing=2",
		"    7301 ask         8        7   70.0%",
		"exposures total=1",
		"posted   semantics=15 tier=240m",
		"buy=posted   sell=imported semantics=15 tier=240m",
		"sha256=",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report lacks %q:\n%s", want, out)
		}
	}
}

func TestDataSummaryRequiresAnAccount(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedDataSummaryFixture(t, w)

	res := w.RunRaw(t, "", 0, "data-summary", "--market-db", w.DBPath(), "--journal-db", w.JournalPath())
	if res.ExitCode == 0 || !strings.Contains(res.Stderr, "--user is required") {
		t.Errorf("data-summary without --user = exit %d stderr %q, want the --user refusal", res.ExitCode, res.Stderr)
	}
	unknown := w.RunRaw(t, "", 0, "data-summary", "--market-db", w.DBPath(), "--journal-db", w.JournalPath(), "--user", "99999999-9999-4999-8999-999999999999")
	if unknown.ExitCode == 0 || !strings.Contains(unknown.Stderr, "no account") {
		t.Errorf("data-summary for an unknown Account = exit %d stderr %q", unknown.ExitCode, unknown.Stderr)
	}
}

func TestDataSummaryBackupFromWAL(t *testing.T) {
	w := harness.NewWorkdir(t)
	seedDataSummaryFixture(t, w)
	db := harness.OpenMarketDB(t, w.DBPath())
	defer db.Close()
	price := int64(55)
	harness.SeedMarketRows(t, db, []harness.FiveMinuteRow{{TS: summaryBase + 10*300, ItemID: 7304, AvgLowPrice: &price, LowPriceVolume: 1}})
	backup := w.Path("backup.db")
	if _, err := db.Exec("VACUUM INTO ?", backup); err != nil {
		t.Fatal(err)
	}
	harness.SeedMarketRows(t, db, []harness.FiveMinuteRow{{TS: summaryBase + 11*300, ItemID: 7305, AvgLowPrice: &price, LowPriceVolume: 1}})
	before, err := os.ReadFile(backup)
	if err != nil {
		t.Fatal(err)
	}
	journalBefore, err := os.ReadFile(w.JournalPath())
	if err != nil {
		t.Fatal(err)
	}
	journalEntriesBefore, err := os.ReadDir(filepath.Dir(w.JournalPath()))
	if err != nil {
		t.Fatal(err)
	}
	entriesBefore, err := os.ReadDir(filepath.Dir(backup))
	if err != nil {
		t.Fatal(err)
	}
	res := w.MustRun(t, "", 0, "data-summary", "--market-db", backup, "--journal-db", w.JournalPath(), "--user", harness.DefaultOwnerID, "--json")
	var out summaryOutJSON
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Fatal(err)
	}
	sum := fmt.Sprintf("%x", sha256.Sum256(before))
	if out.Inputs[0].SHA256 != sum || out.Inputs[0].Path != backup || out.Inputs[0].Bytes != int64(len(before)) {
		t.Errorf("backup identity = %+v", out.Inputs[0])
	}
	if out.Market.LastTS == nil || *out.Market.LastTS != summaryBase+10*300 {
		t.Errorf("backup last timestamp = %v", out.Market.LastTS)
	}
	seen := map[int64]bool{}
	for _, row := range out.Market.Items {
		seen[row.ItemID] = true
	}
	if !seen[7304] || seen[7305] {
		t.Errorf("backup items = %v", seen)
	}
	after, err := os.ReadFile(backup)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Error("backup changed")
	}
	journalAfter, err := os.ReadFile(w.JournalPath())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(journalBefore, journalAfter) {
		t.Error("journal changed")
	}
	entriesAfter, err := os.ReadDir(filepath.Dir(backup))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(entriesBefore, entriesAfter) {
		t.Error("backup directory changed")
	}
	journalEntriesAfter, err := os.ReadDir(filepath.Dir(w.JournalPath()))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(journalEntriesBefore, journalEntriesAfter) {
		t.Error("journal directory changed")
	}
}

func TestDataSummaryRejectsSidecarsAndOldSchema(t *testing.T) {
	w := harness.NewWorkdir(t)
	seedDataSummaryFixture(t, w)
	for _, path := range []string{w.DBPath(), w.JournalPath()} {
		for _, suffix := range []string{"-wal", "-journal"} {
			sidecar := path + suffix
			if err := os.WriteFile(sidecar, []byte("sidecar"), 0600); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			res := w.Run(t, "", 0, "data-summary", "--market-db", w.DBPath(), "--journal-db", w.JournalPath(), "--user", harness.DefaultOwnerID)
			if res.ExitCode == 0 || !strings.Contains(res.Stderr, sidecar) || !strings.Contains(res.Stderr, "self-contained SQLite backup") {
				t.Errorf("sidecar refusal: %s", res.Stderr)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, after) {
				t.Error("input changed on refusal")
			}
			data, err := os.ReadFile(sidecar)
			if err != nil || string(data) != "sidecar" {
				t.Errorf("sidecar changed: %q %v", data, err)
			}
			if err := os.Remove(sidecar); err != nil {
				t.Fatal(err)
			}
		}
	}
	link := w.Path("market-link.db")
	if err := os.Symlink(w.DBPath(), link); err != nil {
		t.Fatal(err)
	}
	sidecar := w.DBPath() + "-wal"
	if err := os.WriteFile(sidecar, []byte("sidecar"), 0600); err != nil {
		t.Fatal(err)
	}
	resLink := w.Run(t, "", 0, "data-summary", "--market-db", link, "--journal-db", w.JournalPath(), "--user", harness.DefaultOwnerID)
	if resLink.ExitCode == 0 || !strings.Contains(resLink.Stderr, sidecar) {
		t.Errorf("symlink sidecar refusal: %s", resLink.Stderr)
	}
	if err := os.Remove(sidecar); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", w.JournalPath())
	if err != nil {
		t.Fatal(err)
	}
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version=%d", version-1)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(w.JournalPath())
	if err != nil {
		t.Fatal(err)
	}
	res := w.Run(t, "", 0, "data-summary", "--market-db", w.DBPath(), "--journal-db", w.JournalPath(), "--user", harness.DefaultOwnerID)
	for _, want := range []string{fmt.Sprintf("version %d", version), fmt.Sprintf("version %d", version-1), "upgrade a working copy"} {
		if !strings.Contains(res.Stderr, want) {
			t.Errorf("schema refusal lacks %q: %s", want, res.Stderr)
		}
	}
	if res.ExitCode == 0 {
		t.Error("old schema accepted")
	}
	after, err := os.ReadFile(w.JournalPath())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Error("old journal changed")
	}
}
