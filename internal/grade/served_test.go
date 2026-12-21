package grade

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
)

// Served-Recommendation fixtures. Every time here is in unix
// seconds on the five-minute grid; servedAt is the request moment the
// windows are measured from.
const servedAt = int64(1_800_000)

// servedTier30 is the 30-minute tier: 0.25h on each leg.
const servedTier30 = 0.25

// unrelatedIDBase is where these fixtures start the database's own id
// allocation: a value that is no time anywhere near the fixtures, so a
// reader that treated an id as a timestamp would find no market data at all.
const unrelatedIDBase = 9_000_000_000

// startIDsAt makes the journal's next allocated Recommendation id base+1.
func startIDsAt(t *testing.T, journalPath string, base int64) {
	t.Helper()
	db := openJournalFile(t, journalPath)
	if _, err := db.Exec(`DELETE FROM sqlite_sequence WHERE name = 'recommendations'`); err != nil {
		t.Fatalf("reset id sequence: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO sqlite_sequence (name, seq) VALUES ('recommendations', ?)`, base); err != nil {
		t.Fatalf("seed id sequence: %v", err)
	}
}

// recordServed records one Recommendation the way POST /api/recommendations
// saves it: source recommendation, the served semantics, the request time
// and the separate snapshot time.
func recordServed(t *testing.T, u *journal.UserJournal, createdAtMs, scoreMs int64, horizonH float64, rows ...journal.Suggestion) int64 {
	t.Helper()
	return recordWith(t, u, journal.RecommendationRecord{
		CreatedAtMs: createdAtMs, ScoreGeneratedAtMs: &scoreMs,
		Source: journal.SourceRecommendation, GitSHA: "sha", Semantics: journal.SemanticsServedRecommendation,
		Config: map[string]any{"horizon_hours": horizonH, "sell_window_hours": horizonH},
	}, horizonH, rows...)
}

func recordWith(t *testing.T, u *journal.UserJournal, rec journal.RecommendationRecord, horizonH float64, rows ...journal.Suggestion) int64 {
	t.Helper()
	for i := range rows {
		sw := horizonH
		rows[i].HorizonHours, rows[i].SellWindowHours = horizonH, &sw
	}
	id, err := mustTestPortfolio(t, u).RecordRecommendation(rec, rows)
	if err != nil {
		t.Fatalf("RecordRecommendation: %v", err)
	}
	return id
}

func servedSug(itemID int64) journal.Suggestion {
	return journal.Suggestion{ItemID: itemID, Name: "item", BuyPrice: 100, SellPrice: 110,
		Qty: 10, NetUnit: 8, EProfit: 100, PBuy: 0.9, PSell: 0.8}
}

// seedDenseMarket writes one row per five-minute bucket over [from, to] for
// each item, with bid(ts) as the low price and an ask that always reaches
// the 110 sell price.
func seedDenseMarket(t *testing.T, dbPath string, items []int64, from, to int64, bid func(ts int64) int64) {
	t.Helper()
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for ts := from; ts <= to; ts += store.BucketSeconds {
		rows := map[int64]store.Row{}
		for _, id := range items {
			low, high := bid(ts), int64(300)
			rows[id] = store.Row{AvgLowPrice: &low, AvgHighPrice: &high, LowPriceVolume: 100, HighPriceVolume: 100}
		}
		if _, err := st.InsertWindow(ts, rows); err != nil {
			t.Fatalf("insert market window %d: %v", ts, err)
		}
	}
}

func neverTouches(int64) int64 { return 200 }

// TestServedWindowsStartAtRequestTime grades two polls of one snapshot whose
// database ids are deliberately unrelated to time: they start far from any
// fixture time and run opposite to it (the later request is saved first).
// The market touches the buy price only up to the request moment, so a
// window opened at the snapshot time would fill and one opened at the
// request time cannot. Freshness is the snapshot's age at the request, and
// the earlier request -- not the lower id -- is the exposure.
func TestServedWindowsStartAtRequestTime(t *testing.T) {
	jPath := filepath.Join(t.TempDir(), "journal.db")
	dbPath := filepath.Join(t.TempDir(), "market.db")
	_, u := newOwnedJournal(t, jPath)
	startIDsAt(t, jPath, unrelatedIDBase)

	scoreMs := (servedAt - 600) * 1000
	laterID := recordServed(t, u, (servedAt+300)*1000, scoreMs, servedTier30, servedSug(42))
	earlierID := recordServed(t, u, servedAt*1000, scoreMs, servedTier30, servedSug(42))
	if laterID <= unrelatedIDBase || earlierID <= laterID {
		t.Fatalf("ids = later %d, earlier %d; the fixture needs database ids above %d running against time",
			laterID, earlierID, int64(unrelatedIDBase))
	}

	seedDenseMarket(t, dbPath, []int64{42}, servedAt-1800, servedAt+7200, func(ts int64) int64 {
		if ts <= servedAt {
			return 90 // touches the 100 buy price, but only before the request
		}
		return 200
	})

	graded, pending, err := GradeAll(pathsConfig(jPath, dbPath), testPortfolioOwner(auth.UserID(testOwnerID)), nil, float64(servedAt+10_000))
	if err != nil {
		t.Fatal(err)
	}
	if len(graded) != 2 || len(pending) != 0 {
		t.Fatalf("graded %d pending %d, want 2 and 0", len(graded), len(pending))
	}
	byID := map[int64]GradedSuggestion{}
	for _, g := range graded {
		byID[g.Sug.RecommendationID] = g
	}
	cases := []struct {
		id          int64
		createdAtMs int64
		ageMs       int64
		copy        bool
	}{
		{earlierID, servedAt * 1000, 600_000, false},
		{laterID, (servedAt + 300) * 1000, 900_000, true},
	}
	for _, c := range cases {
		g := byID[c.id]
		if g.Status != StatusNoFill || g.Coverage != 1 {
			t.Errorf("recommendation %d: status %s coverage %v, want no_fill at full coverage (window from created_at_ms)", c.id, g.Status, g.Coverage)
		}
		if g.RecommendationCreatedAtMs != c.createdAtMs || g.Semantics != journal.SemanticsServedRecommendation {
			t.Errorf("recommendation %d: created %d semantics %d, want %d and %d", c.id, g.RecommendationCreatedAtMs,
				g.Semantics, c.createdAtMs, journal.SemanticsServedRecommendation)
		}
		if g.ScoreGeneratedAtMs == nil || *g.ScoreGeneratedAtMs != scoreMs {
			t.Errorf("recommendation %d: score_generated_at_ms = %v, want %d", c.id, g.ScoreGeneratedAtMs, scoreMs)
		}
		if age := g.ScoreAgeMs(); age == nil || *age != c.ageMs {
			t.Errorf("recommendation %d: score age = %v, want %d", c.id, age, c.ageMs)
		}
		if g.PollingCopy != c.copy {
			t.Errorf("recommendation %d: PollingCopy = %v, want %v (the earlier request is the exposure)", c.id, g.PollingCopy, c.copy)
		}
	}

	// The control: the same market graded from the snapshot time fills, so
	// the no_fill above can only come from the request time.
	if g := GradeSuggestion(byID[earlierID].Sug, scoreMs, loadSeries(t, dbPath, 42)); g.Status != StatusFilled {
		t.Errorf("control from the snapshot time: status %s, want filled", g.Status)
	}
}

func loadSeries(t *testing.T, dbPath string, itemID int64) []store.SeriesPoint {
	t.Helper()
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	all, err := st.LoadAllSeries([]int64{itemID}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return all[itemID]
}

// TestCalibrationCountsServedExposuresOnce is the deduplication contract:
// repeated polls of one Character, item, tier and snapshot are one exposure,
// while a different item, tier, snapshot, semantics or Character is another.
// Imported rows carry no snapshot identity and legacy scheduler rows are not
// served semantics, so neither is ever collapsed even when identical.
func TestCalibrationCountsServedExposuresOnce(t *testing.T) {
	const otherAccount = auth.UserID("77777777-7777-4777-8777-777777777777")
	jPath := filepath.Join(t.TempDir(), "journal.db")
	dbPath := filepath.Join(t.TempDir(), "market.db")
	j, u := newOwnedJournal(t, jPath)
	if _, err := openJournalFile(t, jPath).Exec(
		`INSERT INTO users (user_id, email, email_key, display_name, status, role, email_verified_at_ms, created_at_ms, updated_at_ms)
		 VALUES (?, 'other@example.com', 'other@example.com', 'Other', 'active', 'user', 1, 1, 1)`, string(otherAccount),
	); err != nil {
		t.Fatal(err)
	}
	seedGradeCharacter(t, jPath, otherAccount)
	u2, err := j.ForUser(otherAccount)
	if err != nil {
		t.Fatal(err)
	}
	startIDsAt(t, jPath, unrelatedIDBase)

	at := servedAt * 1000
	snap1, snap2 := (servedAt-600)*1000, (servedAt+1200)*1000
	// Three polls of snapshot 1; the third also returns a second item.
	recordServed(t, u, at, snap1, servedTier30, servedSug(42))
	recordServed(t, u, at+30_000, snap1, servedTier30, servedSug(42))
	recordServed(t, u, at+60_000, snap1, servedTier30, servedSug(42), servedSug(43))
	// The same item from a later snapshot, and from snapshot 1 at 60 minutes.
	recordServed(t, u, (servedAt+1500)*1000, snap2, servedTier30, servedSug(42))
	recordServed(t, u, at+90_000, snap1, 0.5, servedSug(42))
	// Two identical imported rows: no snapshot time, so nothing makes them one.
	for range 2 {
		recordWith(t, u, journal.RecommendationRecord{CreatedAtMs: at, Source: journal.SourceImport,
			GitSHA: "old", Semantics: 6, Config: map[string]any{}}, servedTier30, servedSug(42))
	}
	// Two legacy scheduler rows stamped with one moment: not served semantics.
	for range 2 {
		recordWith(t, u, journal.RecommendationRecord{CreatedAtMs: at, ScoreGeneratedAtMs: &at,
			Source: journal.SourceRecommendation, GitSHA: "sha", Semantics: 14, Config: map[string]any{}},
			servedTier30, servedSug(42))
	}
	// Another Account polling the very same snapshot.
	recordServed(t, u2, at+10_000, snap1, servedTier30, servedSug(42))
	// Another Character of the first Account polls the same snapshot twice.
	const altCharacter = "33333333-3333-4333-8333-333333333333"
	if _, err := openJournalFile(t, jPath).Exec(`INSERT INTO characters
		(character_id, user_id, account_hash, display_name, membership, linked_at_ms)
		VALUES (?, ?, 2, 'Alt', 'unknown', 1)`, altCharacter, testOwnerID); err != nil {
		t.Fatal(err)
	}
	alt, err := u.CharacterPortfolio(context.Background(), altCharacter)
	if err != nil {
		t.Fatal(err)
	}
	for _, when := range []int64{at + 10_000, at + 40_000} {
		suggestion := servedSug(42)
		suggestion.HorizonHours = servedTier30
		suggestion.SellWindowHours = &suggestion.HorizonHours
		if _, err := alt.RecordRecommendation(journal.RecommendationRecord{
			CreatedAtMs: when, ScoreGeneratedAtMs: &snap1,
			Source: journal.SourceRecommendation, GitSHA: "sha", Semantics: journal.SemanticsServedRecommendation,
			Config: map[string]any{"horizon_hours": servedTier30, "sell_window_hours": servedTier30},
		}, []journal.Suggestion{suggestion}); err != nil {
			t.Fatal(err)
		}
	}

	seedDenseMarket(t, dbPath, []int64{42, 43}, servedAt-1800, servedAt+10_800, neverTouches)
	cfg := pathsConfig(jPath, dbPath)
	now := float64(servedAt + 20_000)

	type want struct{ n, copies int }
	for _, c := range []struct {
		owner  journal.PortfolioOwner
		graded int
		strata map[CalibrationKey]want
	}{
		{testPortfolioOwner(auth.UserID(testOwnerID)), 10, map[CalibrationKey]want{
			{Semantics: journal.SemanticsServedRecommendation, TierMinutes: 30}: {3, 2},
			{Semantics: journal.SemanticsServedRecommendation, TierMinutes: 60}: {1, 0},
			{Semantics: 6, TierMinutes: 30}:                                     {2, 0},
			{Semantics: 14, TierMinutes: 30}:                                    {2, 0},
		}},
		{testPortfolioOwner(otherAccount), 1, map[CalibrationKey]want{
			{Semantics: journal.SemanticsServedRecommendation, TierMinutes: 30}: {1, 0},
		}},
		{alt.Owner(), 2, map[CalibrationKey]want{
			{Semantics: journal.SemanticsServedRecommendation, TierMinutes: 30}: {1, 1},
		}},
	} {
		graded, _, err := GradeAll(cfg, c.owner, nil, now)
		if err != nil {
			t.Fatal(err)
		}
		if len(graded) != c.graded {
			t.Fatalf("%s: graded %d rows, want every saved Suggestion (%d)", c.owner, len(graded), c.graded)
		}
		got, err := CalibrationByStratum(cfg, c.owner, graded)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(c.strata) {
			t.Errorf("%s: strata %v, want %v", c.owner, got, c.strata)
		}
		for k, w := range c.strata {
			s := got[k]
			if s.N != w.n || s.PollingCopies != w.copies {
				t.Errorf("%s %+v: N %d copies %d, want %d and %d", c.owner, k, s.N, s.PollingCopies, w.n, w.copies)
			}
			if s.ExpectedProfit != float64(100*w.n) {
				t.Errorf("%s %+v: expected profit %v, want %d (one e_profit per exposure, not per poll)", c.owner, k, s.ExpectedProfit, 100*w.n)
			}
		}
	}
}

// TestDecisionsOnSharedSnapshotPollsAllCount: polls collapse, Decisions do
// not. Each distinct Decision on any poll of one snapshot is its own sample,
// and only a stored LCB is a predicted LCB -- an imported Suggestion without
// one stays linked and realized, with no prediction.
func TestDecisionsOnSharedSnapshotPollsAllCount(t *testing.T) {
	jPath := filepath.Join(t.TempDir(), "journal.db")
	dbPath := filepath.Join(t.TempDir(), "market.db")
	_, u := newOwnedJournal(t, jPath)
	startIDsAt(t, jPath, unrelatedIDBase)

	at, snap := servedAt*1000, (servedAt-600)*1000
	lcbBuy, lcbSell := 0.6, 0.5
	withLCB := servedSug(42)
	withLCB.PBuyLCB, withLCB.PSellLCB = &lcbBuy, &lcbSell
	poll1 := recordServed(t, u, at, snap, servedTier30, withLCB)
	poll2 := recordServed(t, u, at+20_000, snap, servedTier30, withLCB)
	imported := recordWith(t, u, journal.RecommendationRecord{CreatedAtMs: at, Source: journal.SourceImport,
		GitSHA: "old", Semantics: 6, Config: map[string]any{"horizon_hours": servedTier30, "sell_window_hours": servedTier30}},
		servedTier30, servedSug(42))

	id := func(s string) *string { return &s }
	for _, d := range []journal.Decision{
		{DecidedAtMs: at + 1_000, RecommendationID: poll1, ItemID: 42, Action: "accept", Buy: 100, Sell: 110, Qty: 10, NetUnit: 8, DecisionID: id("accept-1")},
		{DecidedAtMs: at + 21_000, RecommendationID: poll2, ItemID: 42, Action: "accept", Buy: 100, Sell: 110, Qty: 5, NetUnit: 8, DecisionID: id("accept-2")},
		{DecidedAtMs: at + 22_000, RecommendationID: poll2, ItemID: 42, Action: "skip", Buy: 100, Sell: 110, Qty: 10, NetUnit: 8, DecisionID: id("skip-1")},
		{DecidedAtMs: at + 2_000, RecommendationID: imported, ItemID: 42, Action: "accept", Buy: 100, Sell: 110, Qty: 10, NetUnit: 8, DecisionID: id("accept-old")},
	} {
		if err := mustTestPortfolio(t, u).InsertDecision(d); err != nil {
			t.Fatal(err)
		}
	}
	seedDenseMarket(t, dbPath, []int64{42}, servedAt-1800, servedAt+7200, neverTouches)

	got, err := DecisionCalibration(pathsConfig(jPath, dbPath), testPortfolioOwner(auth.UserID(testOwnerID)))
	if err != nil {
		t.Fatal(err)
	}
	served := journal.SemanticsServedRecommendation
	for _, c := range []struct {
		key           DecisionCalibrationKey
		n, linked     int
		buyN, buyPred int
	}{
		{DecisionCalibrationKey{served, 30, "accept"}, 2, 2, 2, 2},
		{DecisionCalibrationKey{served, 30, "skip"}, 1, 1, 1, 1},
		{DecisionCalibrationKey{6, 30, "accept"}, 1, 1, 1, 0},
	} {
		s, ok := got[c.key]
		if !ok {
			t.Fatalf("missing cohort %+v; have %v", c.key, got)
		}
		if s.N != c.n || s.Linked != c.linked || s.BuyN != c.buyN || s.BuyPredN() != c.buyPred {
			t.Errorf("%+v: N %d linked %d buyN %d buyPred %d, want %d %d %d %d", c.key, s.N, s.Linked, s.BuyN, s.BuyPredN(),
				c.n, c.linked, c.buyN, c.buyPred)
		}
		if s.BuyRealized != 0 {
			t.Errorf("%+v: realized buy rate %v, want 0 (the market never touched)", c.key, s.BuyRealized)
		}
	}
	if s := got[DecisionCalibrationKey{served, 30, "accept"}]; !almostEqual(s.BuyPredLCB, lcbBuy, eps) {
		t.Errorf("served accept predicted LCB %v, want the stored %v", s.BuyPredLCB, lcbBuy)
	}
	if s := got[DecisionCalibrationKey{6, 30, "accept"}]; s.BuyPredLCB != 0 || s.BuyGap != 0 {
		t.Errorf("imported accept predicted LCB %v gap %v; its p_buy is not an LCB and must not stand in for one", s.BuyPredLCB, s.BuyGap)
	}
	if len(got) != 3 {
		t.Errorf("cohorts %v, want exactly the three above", got)
	}
}
