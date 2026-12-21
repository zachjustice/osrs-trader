package calibrate

import (
	"database/sql"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
)

const strataOtherAccount = auth.UserID("88888888-8888-4888-8888-888888888888")

// strataBase is a five-minute bucket boundary; every fixture time below is an
// offset from it in minutes.
const strataBase = int64(1_700_001_600)

func strataAt(minutes int64) int64 { return strataBase*1000 + minutes*60_000 }

// strataOffer is one ge_offers row written as stored, origin and pairing
// included: posted and adopted Offers only arrive through authenticated
// plugin uploads, which a calibration fixture cannot drive.
type strataOffer struct {
	uuid, origin, state  string
	item                 int64
	isBuy                bool
	price, filled, total int64
	postedMin            *int64
	completedMin         *int64
	spent                *int64
	duplicateOf          string
}

type strataObservation struct {
	event, uuid, device, kind, state, unresolved string
	seq, atMin, qty                              int64
}

func minutes(v int64) *int64 { return &v }

func seedStrataRows(t *testing.T, path string, owner auth.UserID, offers []strataOffer, observations []strataObservation) {
	t.Helper()
	db, err := sql.Open("sqlite", path+"?_foreign_keys=on&_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	character := string(owner) + "-main"
	for _, o := range offers {
		var posted, completed any
		if o.postedMin != nil {
			posted = strataAt(*o.postedMin)
		}
		if o.completedMin != nil {
			completed = strataAt(*o.completedMin)
		}
		var firstState, firstQty, duplicateOf any
		if o.origin == "adopted" {
			firstState, firstQty = "BUYING", 0
		}
		pairing := "none"
		if o.duplicateOf != "" {
			pairing, duplicateOf = "paired", o.duplicateOf
		}
		isBuy := 0
		if o.isBuy {
			isBuy = 1
		}
		if _, err := db.Exec(`INSERT INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price,
			qty_filled, qty_total, state, completed_at_ms, posted_at_ms, imported_at_ms, spent, origin, pairing,
			duplicate_of, first_state, first_qty_filled) VALUES (?, ?, ?, ?, 'Item', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			string(owner), character, o.uuid, o.item, isBuy, o.price, o.filled, o.total, o.state, completed, posted,
			strataAt(0), o.spent, o.origin, pairing, duplicateOf, firstState, firstQty); err != nil {
			t.Fatalf("seed offer %s: %v", o.uuid, err)
		}
	}
	for _, o := range observations {
		var device any
		if o.device != "" {
			device = o.device
			if _, err := db.Exec(`INSERT OR IGNORE INTO plugin_devices (device_id, user_id, name, created_at_ms) VALUES (?, ?, ?, 1)`,
				o.device, string(owner), o.device); err != nil {
				t.Fatal(err)
			}
		}
		var unresolved any
		if o.unresolved != "" {
			unresolved = o.unresolved
		}
		if _, err := db.Exec(`INSERT INTO ge_offer_observations (user_id, character_id, event_id, device_id, offer_uuid,
			offer_seq, observed_at_ms, qty_filled, state, kind, unresolved_reason, received_at_ms)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			string(owner), character, o.event, device, o.uuid, o.seq, strataAt(o.atMin), o.qty, o.state, o.kind,
			unresolved, strataAt(o.atMin)); err != nil {
			t.Fatalf("seed observation %s: %v", o.event, err)
		}
	}
}

// seedStrataMarket covers 30 buckets from strataBase. Items 501-506 trade at
// or below 100 on the buy side and at 210 on the sell side; item 507's lowest
// sell is 90, above its 50 buy, so its window has zero eligible flow.
func seedStrataMarket(t *testing.T, path string) {
	t.Helper()
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for i := int64(0); i < 30; i++ {
		rows := map[int64]store.Row{}
		for item := int64(501); item <= 507; item++ {
			rows[item] = store.Row{AvgLowPrice: ptrI(90), LowPriceVolume: 10, AvgHighPrice: ptrI(210), HighPriceVolume: 5}
		}
		if _, err := st.InsertWindow(strataBase+i*store.BucketSeconds, rows); err != nil {
			t.Fatal(err)
		}
	}
}

// strataFixtureOffers is one Character's ledger, one Offer per stratum the
// report must keep apart. Spent is exact on the matched pair (p-exact,
// s-exact) so its money has a hand-computable production answer.
func strataFixtureOffers() ([]strataOffer, []strataObservation) {
	offers := []strataOffer{
		{uuid: "p-exact", origin: "posted", state: "BOUGHT", item: 501, isBuy: true, price: 100, filled: 10, total: 10,
			postedMin: minutes(0), completedMin: minutes(10), spent: minutes(1000)},
		{uuid: "p-bounded", origin: "posted", state: "BUYING", item: 502, isBuy: true, price: 100, filled: 6, total: 10,
			postedMin: minutes(0), spent: minutes(600)},
		{uuid: "p-cancel", origin: "posted", state: "CANCELLED_BUY", item: 506, isBuy: true, price: 100, filled: 0, total: 10,
			postedMin: minutes(0), completedMin: minutes(10)},
		{uuid: "p-reprice", origin: "posted", state: "BOUGHT", item: 506, isBuy: true, price: 105, filled: 10, total: 10,
			postedMin: minutes(11), completedMin: minutes(20)},
		{uuid: "a-exact", origin: "adopted", state: "BOUGHT", item: 503, isBuy: true, price: 100, filled: 10, total: 10,
			postedMin: minutes(0), completedMin: minutes(20)},
		{uuid: "i-exact", origin: "imported", state: "BOUGHT", item: 504, isBuy: true, price: 100, filled: 10, total: 10,
			postedMin: minutes(0), completedMin: minutes(15), spent: minutes(900)},
		{uuid: "i-bounded", origin: "imported", state: "BUYING", item: 505, isBuy: true, price: 100, filled: 3, total: 10,
			postedMin: minutes(0)},
		{uuid: "i-zero", origin: "imported", state: "BUYING", item: 507, isBuy: true, price: 50, filled: 0, total: 10,
			postedMin: minutes(0)},
		{uuid: "i-gap", origin: "imported", state: "BUYING", item: 508, isBuy: true, price: 100, filled: 0, total: 10,
			postedMin: minutes(20 * 60)},
		{uuid: "i-missing", origin: "imported", state: "BOUGHT", item: 509, isBuy: true, price: 100, filled: 10, total: 10},
		// Another device adopted p-exact; production pairs it as a duplicate.
		{uuid: "p-dup", origin: "adopted", state: "BOUGHT", item: 501, isBuy: true, price: 100, filled: 10, total: 10,
			postedMin: minutes(0), completedMin: minutes(10), spent: minutes(1000), duplicateOf: "p-exact"},
		{uuid: "s-exact", origin: "posted", state: "SOLD", item: 501, isBuy: false, price: 200, filled: 10, total: 10,
			postedMin: minutes(12), completedMin: minutes(30), spent: minutes(2050)},
	}
	observations := []strataObservation{
		{event: "pe-0", uuid: "p-exact", device: "dev-a", kind: "posted", state: "BUYING", seq: 0, atMin: 0, qty: 0},
		{event: "pe-1", uuid: "p-exact", device: "dev-a", kind: "snapshot", state: "BUYING", seq: 1, atMin: 5, qty: 0},
		{event: "pe-2", uuid: "p-exact", device: "dev-a", kind: "terminal", state: "BOUGHT", seq: 2, atMin: 10, qty: 10},
		{event: "pb-0", uuid: "p-bounded", device: "dev-a", kind: "posted", state: "BUYING", seq: 0, atMin: 0, qty: 0},
		// Untrusted: if it counted, the bounds would start at 9 units.
		{event: "pb-x", uuid: "p-bounded", device: "dev-a", kind: "fill_change", state: "BUYING", seq: 1, atMin: 30, qty: 9,
			unresolved: journal.UnresolvedInconsistentProgress},
		{event: "pb-1", uuid: "p-bounded", device: "dev-a", kind: "fill_change", state: "BUYING", seq: 2, atMin: 55, qty: 4},
		{event: "pb-2", uuid: "p-bounded", device: "dev-a", kind: "fill_change", state: "BUYING", seq: 3, atMin: 65, qty: 6},
		{event: "pc-0", uuid: "p-cancel", device: "dev-a", kind: "posted", state: "BUYING", seq: 0, atMin: 0, qty: 0},
		{event: "pc-1", uuid: "p-cancel", device: "dev-a", kind: "terminal", state: "CANCELLED_BUY", seq: 1, atMin: 10, qty: 0},
		{event: "pr-0", uuid: "p-reprice", device: "dev-a", kind: "posted", state: "BUYING", seq: 0, atMin: 11, qty: 0},
		{event: "pr-1", uuid: "p-reprice", device: "dev-a", kind: "terminal", state: "BOUGHT", seq: 1, atMin: 20, qty: 10},
		{event: "pd-0", uuid: "p-dup", device: "dev-b", kind: "snapshot", state: "BUYING", seq: 0, atMin: 1, qty: 10},
		{event: "se-0", uuid: "s-exact", device: "dev-a", kind: "posted", state: "SELLING", seq: 0, atMin: 12, qty: 0},
		{event: "se-1", uuid: "s-exact", device: "dev-a", kind: "terminal", state: "SOLD", seq: 1, atMin: 30, qty: 10},
	}
	return offers, observations
}

// seedStrataSuggestions links p-exact (at the suggested price and size) and
// p-bounded (above the suggested price, below its size) through accepted
// Decisions on one semantics-7, 240-minute Recommendation. A later accept
// linked to p-exact again must not count it twice.
func seedStrataSuggestions(t *testing.T, pf *journal.Portfolio) {
	t.Helper()
	id, err := pf.RecordRecommendation(journal.RecommendationRecord{
		CreatedAtMs: strataAt(-1), Source: "cli", Semantics: 7, Config: map[string]any{"horizon_hours": 2.0},
	}, []journal.Suggestion{
		{ItemID: 501, Name: "Item", BuyPrice: 100, SellPrice: 200, Qty: 10, HorizonHours: 2},
		{ItemID: 502, Name: "Item", BuyPrice: 95, SellPrice: 200, Qty: 12, HorizonHours: 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []journal.Decision{
		{DecidedAtMs: strataAt(-1), RecommendationID: id, ItemID: 501, Action: "accept", Buy: 100, Sell: 200, Qty: 10, OfferUUID: strPtr("p-exact"), DecisionID: strPtr("d-1")},
		{DecidedAtMs: strataAt(-1), RecommendationID: id, ItemID: 502, Action: "accept", Buy: 95, Sell: 200, Qty: 12, OfferUUID: strPtr("p-bounded"), DecisionID: strPtr("d-2")},
		{DecidedAtMs: strataAt(5), RecommendationID: id, ItemID: 501, Action: "accept", Buy: 1, Sell: 2, Qty: 1, OfferUUID: strPtr("p-exact"), DecisionID: strPtr("d-3")},
	} {
		if err := pf.InsertDecision(d); err != nil {
			t.Fatal(err)
		}
	}
}

func strPtr(s string) *string { return &s }

// seedOverlappingAccount gives a second Account the same Offer UUIDs, Decision
// ids and a not_flip override on the matched sell, all with different values.
// Any read that dropped the owner would change the first Account's strata.
func seedOverlappingAccount(t *testing.T, j *journal.Journal, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path+"?_foreign_keys=on&_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO users (user_id, email, email_key, display_name, status, role, email_verified_at_ms, created_at_ms, updated_at_ms)
		VALUES (?, 'other@example.com', 'other@example.com', 'Other', 'active', 'user', 1, 1, 1)`, string(strataOtherAccount)); err != nil {
		t.Fatal(err)
	}
	db.Close()
	seedCalibrateCharacter(t, path, strataOtherAccount)
	seedStrataRows(t, path, strataOtherAccount, []strataOffer{
		{uuid: "p-exact", origin: "imported", state: "BOUGHT", item: 501, isBuy: true, price: 7, filled: 999, total: 1000,
			postedMin: minutes(0), completedMin: minutes(10), spent: minutes(10)},
		{uuid: "s-exact", origin: "posted", state: "SOLD", item: 501, isBuy: false, price: 9, filled: 999, total: 1000,
			postedMin: minutes(12), completedMin: minutes(30), spent: minutes(99_999)},
	}, []strataObservation{
		{event: "pe-0", uuid: "p-exact", device: "dev-other", kind: "posted", state: "BUYING", seq: 0, atMin: 0, qty: 500},
		{event: "pb-x", uuid: "s-exact", device: "dev-other", kind: "posted", state: "SELLING", seq: 0, atMin: 12, qty: 0,
			unresolved: journal.UnresolvedInconsistentProgress},
	})
	other, err := j.ForUser(strataOtherAccount)
	if err != nil {
		t.Fatal(err)
	}
	pf := mustTestPortfolio(t, other)
	id, err := pf.RecordRecommendation(journal.RecommendationRecord{
		CreatedAtMs: strataAt(-1), Source: "cli", Semantics: 99, Config: map[string]any{"horizon_hours": 0.25},
	}, []journal.Suggestion{{ItemID: 501, Name: "Item", BuyPrice: 1, SellPrice: 2, Qty: 1, HorizonHours: 0.25}})
	if err != nil {
		t.Fatal(err)
	}
	if err := pf.InsertDecision(journal.Decision{DecidedAtMs: strataAt(-1), RecommendationID: id, ItemID: 501,
		Action: "accept", Buy: 1, Sell: 2, Qty: 1, OfferUUID: strPtr("p-exact"), DecisionID: strPtr("d-1")}); err != nil {
		t.Fatal(err)
	}
	if err := pf.Overrides().SetOverride("s-exact", strPtr("not_flip"), strataAt(40)); err != nil {
		t.Fatal(err)
	}
}

func runStrataFixture(t *testing.T, withOtherAccount bool) Result {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Default()
	cfg.DBPath = filepath.Join(dir, "market.db")
	cfg.JournalPath = filepath.Join(dir, "journal.db")
	seedStrataMarket(t, cfg.DBPath)
	j, owner := newOwnedJournal(t, cfg.JournalPath)
	offers, observations := strataFixtureOffers()
	seedStrataRows(t, cfg.JournalPath, testOwnerID, offers, observations)
	seedStrataSuggestions(t, mustTestPortfolio(t, owner))
	if withOtherAccount {
		seedOverlappingAccount(t, j, cfg.JournalPath)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := Run(&cfg, testPortfolioOwner(testOwnerID), 1, 1, Selection{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return got
}

func stratum(t *testing.T, l LegResult, origin, outcome string) Stratum {
	t.Helper()
	for _, s := range l.Strata {
		if s.Origin == origin && s.Outcome == outcome {
			return s
		}
	}
	t.Fatalf("no %s/%s stratum in %+v", origin, outcome, l.Strata)
	return Stratum{}
}

// TestRunStratifiesEveryOfferByOriginAndOutcome: every counted Offer lands in
// exactly one origin/outcome row, so posted, adopted and imported Offers,
// exact and bounded fills, early cancellations, zero eligible flow, coverage
// gaps and missing posted times each keep their own count. The paired
// duplicate is in no row.
func TestRunStratifiesEveryOfferByOriginAndOutcome(t *testing.T) {
	got := runStrataFixture(t, false)

	want := map[[2]string]int{
		{"posted", OutcomeExact}:              2, // p-exact, p-reprice
		{"posted", OutcomeBounded}:            1,
		{"posted", OutcomeEarlyCancellation}:  1,
		{"adopted", OutcomeExact}:             1,
		{"imported", OutcomeExact}:            1,
		{"imported", OutcomeBounded}:          1,
		{"imported", OutcomeZeroEligibleFlow}: 1,
		{"imported", OutcomeCoverageGap}:      1,
		{"imported", OutcomeMissingPostedAt}:  1,
	}
	gotCounts := map[[2]string]int{}
	for _, s := range got.Buy.Strata {
		gotCounts[[2]string{s.Origin, s.Outcome}] += s.Offers
	}
	if !reflect.DeepEqual(gotCounts, want) {
		t.Fatalf("buy strata counts = %v, want %v", gotCounts, want)
	}
	if len(got.Sell.Strata) != 1 || got.Sell.Strata[0].Origin != "posted" || got.Sell.Strata[0].Outcome != OutcomeExact || got.Sell.Strata[0].Offers != 1 {
		t.Fatalf("sell strata = %+v, want one posted exact Offer", got.Sell.Strata)
	}

	bounded := stratum(t, got.Buy, "posted", OutcomeBounded)
	if bounded.ObservationGaps != 1 {
		t.Errorf("posted bounded observation gaps = %d, want 1 (no snapshot in the 60-65 minute bucket)", bounded.ObservationGaps)
	}
	// The unresolved 9-unit observation is excluded: the trusted bracket is 4..6.
	if bounded.Fill.N != 1 || !almostEqual(bounded.Fill.Low, 0.4, 1e-12) || !almostEqual(bounded.Fill.High, 0.6, 1e-12) {
		t.Errorf("posted bounded fill = %+v, want one Offer at 0.4..0.6", bounded.Fill)
	}
	if got.Evidence.Unresolved != 1 || got.Evidence.Duplicate != 1 {
		t.Errorf("evidence = %+v, want one unresolved and one duplicate observation", got.Evidence)
	}

	cancel := stratum(t, got.Buy, "posted", OutcomeEarlyCancellation)
	if cancel.Repriced != 1 || cancel.Fill.N != 0 {
		t.Errorf("early cancellation = repriced %d fill %+v, want the repriced Offer with no horizon fill", cancel.Repriced, cancel.Fill)
	}
	if exact := stratum(t, got.Buy, "posted", OutcomeExact); exact.Repriced != 0 || exact.Fill.N != 2 || exact.Fill.Low != 1 || exact.Fill.High != 1 {
		t.Errorf("posted exact = repriced %d fill %+v, want the replacement unflagged and both filled", exact.Repriced, exact.Fill)
	}

	zero := stratum(t, got.Buy, "imported", OutcomeZeroEligibleFlow)
	if zero.Fill.N != 1 || zero.Fill.High != 0 || zero.LegacyEvidence != 1 {
		t.Errorf("zero eligible flow = %+v, want one legacy unfilled Offer", zero)
	}
	if gap := stratum(t, got.Buy, "imported", OutcomeCoverageGap); gap.Offers != 1 {
		t.Errorf("coverage gap = %+v", gap)
	}
	if a := stratum(t, got.Buy, "adopted", OutcomeExact); a.LegacyEvidence != 1 {
		t.Errorf("adopted exact legacy evidence = %d, want 1", a.LegacyEvidence)
	}

	// The estimator population is unchanged by stratification.
	if got.Buy.Horizon.Exact != 4 || got.Buy.Horizon.Bounded != 2 || got.Buy.Horizon.EarlyCancellations != 1 ||
		got.Buy.Discards[ReasonZeroTouchedVolume] != 1 || got.Buy.Discards[ReasonOutsideCoverage] != 1 ||
		got.Buy.Discards[ReasonMissingPostedAt] != 1 {
		t.Errorf("estimator cohorts = %+v discards %+v", got.Buy.Horizon, got.Buy.Discards)
	}
}

// TestRunStrataReportExecutionEvidenceAndSuggestedPrices: passive or
// marketable status needs contemporaneous evidence, and suggested prices come
// only from the Offer's own linked accepted Decision.
func TestRunStrataReportExecutionEvidenceAndSuggestedPrices(t *testing.T) {
	got := runStrataFixture(t, false)

	exact := stratum(t, got.Buy, "posted", OutcomeExact)
	// p-exact rested unfilled five minutes after posting; p-reprice's first
	// later evidence already shows a fill, which proves neither status.
	if exact.Execution != (ExecutionCounts{Passive: 1, Unknown: 1}) {
		t.Errorf("posted exact execution = %+v, want one passive, one unknown", exact.Execution)
	}
	if s := exact.Suggested; s.Linked != 1 || s.Unlinked != 1 || s.PriceAt != 1 || s.QtyAt != 1 ||
		s.SuggestedPriceMean != 100 || s.ActualPriceMean != 102.5 {
		t.Errorf("posted exact suggested comparison = %+v", s)
	}
	wantContexts := []RecommendationContext{{Linked: true, Semantics: 7, TierMinutes: 240, Offers: 1}, {Offers: 1}}
	if !reflect.DeepEqual(exact.Contexts, wantContexts) {
		t.Errorf("posted exact contexts = %+v, want %+v", exact.Contexts, wantContexts)
	}
	if c := exact.Concentration; c.Items != 2 || c.ItemDays != 2 || c.TopItemShare != 0.5 || c.TopDayShare != 1 {
		t.Errorf("posted exact concentration = %+v", c)
	}
	if exact.OrderSize != (OrderSize{Min: 10, Median: 10, Max: 10}) {
		t.Errorf("posted exact order size = %+v", exact.OrderSize)
	}

	bounded := stratum(t, got.Buy, "posted", OutcomeBounded)
	if s := bounded.Suggested; s.Linked != 1 || s.PriceAbove != 1 || s.QtyBelow != 1 ||
		s.SuggestedPriceMean != 95 || s.LinkedActualPriceMean != 100 {
		t.Errorf("posted bounded suggested comparison = %+v, want actual 100 above suggested 95", s)
	}
	if bounded.Execution != (ExecutionCounts{Unknown: 1}) {
		t.Errorf("posted bounded execution = %+v, want unknown", bounded.Execution)
	}
	if c := stratum(t, got.Buy, "posted", OutcomeEarlyCancellation); c.Execution != (ExecutionCounts{Passive: 1}) {
		t.Errorf("early cancellation execution = %+v, want passive (still unfilled at its cancellation)", c.Execution)
	}
	// Price improvement on exact spent proves the Offer crossed the book.
	if i := stratum(t, got.Buy, "imported", OutcomeExact); i.Execution != (ExecutionCounts{Marketable: 1}) || i.Suggested.Unlinked != 1 {
		t.Errorf("imported exact = %+v, want marketable and unlinked", i)
	}
	// No posted observation and no improvement: unknown, never assumed passive.
	if a := stratum(t, got.Buy, "adopted", OutcomeExact); a.Execution != (ExecutionCounts{Unknown: 1}) {
		t.Errorf("adopted exact execution = %+v, want unknown", a.Execution)
	}
	if s := got.Sell.Strata[0]; s.Execution != (ExecutionCounts{Marketable: 1}) || s.Suggested.Unlinked != 1 {
		t.Errorf("sell stratum = %+v, want marketable (received above its price) and unlinked", s)
	}
}

// TestRunStrataObservedMoneyMatchesProductionMatchedLots: p-exact (spent
// 1000) pairs with s-exact (received 2050). Production rules give one
// 10-unit lot: sell basis 205/unit, Tax floor(205*0.02)=4/unit = 40, net
// revenue 2050-40 = 2010, profit 2010-1000 = 1010. The paired duplicate
// would otherwise win the FIFO tie on UUID order and take the lot.
func TestRunStrataObservedMoneyMatchesProductionMatchedLots(t *testing.T) {
	got := runStrataFixture(t, false)
	want := ObservedMoney{MatchedQty: 10, BuyCost: 1000, SellRevenueNet: 2010, Tax: 40, Profit: 1010}
	for name, l := range map[string]LegResult{"buy": got.Buy, "sell": got.Sell} {
		var total ObservedMoney
		for _, s := range l.Strata {
			total = total.add(s.Money)
		}
		if total != want {
			t.Errorf("%s leg money = %+v, want %+v", name, total, want)
		}
		if m := stratum(t, l, "posted", OutcomeExact).Money; m != want {
			t.Errorf("%s posted exact money = %+v, want %+v", name, m, want)
		}
	}
}

// TestRunStrataIsolateOverlappingIdentifiersAcrossAccounts: a second Account
// holding the same Offer UUIDs, Decision ids, device-less and device-backed
// observations and a not_flip override changes nothing in any stratum.
func TestRunStrataIsolateOverlappingIdentifiersAcrossAccounts(t *testing.T) {
	alone := runStrataFixture(t, false)
	shared := runStrataFixture(t, true)
	if !reflect.DeepEqual(alone.Buy.Strata, shared.Buy.Strata) || !reflect.DeepEqual(alone.Sell.Strata, shared.Sell.Strata) {
		t.Fatalf("strata changed when another Account shared identifiers:\nalone  buy=%+v sell=%+v\nshared buy=%+v sell=%+v",
			alone.Buy.Strata, alone.Sell.Strata, shared.Buy.Strata, shared.Sell.Strata)
	}
	if alone.Evidence != shared.Evidence {
		t.Fatalf("evidence changed: %+v vs %+v", alone.Evidence, shared.Evidence)
	}
}

func TestExecutionStatusNeedsContemporaneousEvidence(t *testing.T) {
	posted := strataAt(0)
	buy := journal.Offer{OfferRecord: journal.OfferRecord{IsBuy: true, Price: 100, QtyFilled: 4, QtyTotal: 10, PostedAtMs: &posted}}
	sell := buy
	sell.IsBuy = false
	row := func(atMS, qty int64, kind string) journal.Observation {
		return journal.Observation{ObservationRecord: journal.ObservationRecord{ObservedAtMs: atMS, QtyFilled: qty, Kind: kind}}
	}
	withSpent := func(o journal.Offer, spent int64) journal.Offer {
		o.Spent = &spent
		return o
	}
	for _, tc := range []struct {
		name  string
		offer journal.Offer
		rows  []journal.Observation
		want  string
	}{
		{"no evidence", buy, nil, ExecutionUnknown},
		{"buy paid less than its price", withSpent(buy, 390), nil, ExecutionMarketable},
		{"buy paid exactly its price", withSpent(buy, 400), nil, ExecutionUnknown},
		{"sell received more than its price", withSpent(sell, 401), nil, ExecutionMarketable},
		{"sell received exactly its price", withSpent(sell, 400), nil, ExecutionUnknown},
		{"filled when first seen placed", buy, []journal.Observation{row(posted, 2, "posted")}, ExecutionMarketable},
		{"rested unfilled after placement", buy, []journal.Observation{row(posted, 0, "posted"), row(posted+restingEvidenceMillis, 0, "snapshot")}, ExecutionPassive},
		{"unfilled only within the matching grace", buy, []journal.Observation{row(posted, 0, "posted"), row(posted+restingEvidenceMillis-1, 0, "snapshot")}, ExecutionUnknown},
		{"first later evidence already filled", buy, []journal.Observation{row(posted, 0, "posted"), row(posted+60_000, 4, "fill_change")}, ExecutionUnknown},
		{"adopted series has no placement", buy, []journal.Observation{row(posted, 0, "snapshot"), row(posted+60_000, 0, "snapshot")}, ExecutionUnknown},
	} {
		if got := executionStatus(tc.offer, tc.rows); got != tc.want {
			t.Errorf("%s: executionStatus = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestRepricedNeedsAPromptDifferentPriceReplacement(t *testing.T) {
	offer := func(uuid string, item int64, isBuy bool, price int64, state string, postedMin int64, completedMin *int64) journal.Offer {
		posted := strataAt(postedMin)
		o := journal.Offer{OfferRecord: journal.OfferRecord{UUID: uuid, ItemID: item, IsBuy: isBuy, Price: price, State: state, PostedAtMs: &posted}}
		if completedMin != nil {
			c := strataAt(*completedMin)
			o.CompletedAtMs = &c
		}
		return o
	}
	got := repricedOffers([]journal.Offer{
		offer("repriced", 1, true, 100, "CANCELLED_BUY", 0, minutes(10)),
		offer("replacement", 1, true, 101, "BUYING", 12, nil),
		offer("same-price", 2, true, 100, "CANCELLED_BUY", 0, minutes(10)),
		offer("same-price-again", 2, true, 100, "BUYING", 11, nil),
		offer("other-side", 3, true, 100, "CANCELLED_BUY", 0, minutes(10)),
		offer("sell-after", 3, false, 120, "SELLING", 11, nil),
		offer("late", 4, true, 100, "CANCELLED_BUY", 0, minutes(10)),
		offer("late-replacement", 4, true, 90, "BUYING", 10+repriceWindowMillis/60_000+1, nil),
		offer("completed", 5, true, 100, "BOUGHT", 0, minutes(10)),
		offer("completed-next", 5, true, 110, "BUYING", 11, nil),
	})
	want := map[string]bool{"repriced": true}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("repricedOffers = %v, want %v", got, want)
	}
}

// TestPlacementCheckGivesTheFillAuditRestingEvidence: the Plugin's placement
// check, a zero-fill snapshot three seconds after posting, turns a posted Offer
// whose first later evidence is a fill from unknown into passive, read back
// from a journal. A snapshot short of three seconds, or a fill inside them,
// stays unknown, and a second Offer reusing the Slot is timed from its own
// posting. The example matches OfferTrackerTest's.
func TestPlacementCheckGivesTheFillAuditRestingEvidence(t *testing.T) {
	_, u := newOwnedJournal(t, filepath.Join(t.TempDir(), "journal.db"))
	offers := mustTestPortfolio(t, u).Offers()
	slot := int64(0)
	parent := func(uuid string, isBuy bool, posted, filled int64) journal.OfferRecord {
		state := "SELLING"
		if isBuy {
			state = "BUYING"
		}
		spent := 5 * filled
		return journal.OfferRecord{UUID: uuid, ItemID: 554, ItemName: "Fire rune", IsBuy: isBuy, Price: 5,
			QtyFilled: filled, QtyTotal: 10, Slot: &slot, State: state, PostedAtMs: &posted, Spent: &spent}
	}
	row := func(uuid string, seq, atMS, filled int64, state, kind string) journal.ObservationRecord {
		spent := 5 * filled
		return journal.ObservationRecord{EventID: uuid + "-" + strconv.FormatInt(seq, 10), OfferUUID: uuid,
			OfferSeq: seq, ObservedAtMs: atMS, QtyFilled: filled, Spent: &spent, State: state, Kind: kind}
	}
	// checkAt is the zero-fill snapshot's time, or 0 for none.
	series := func(uuid string, isBuy bool, posted, checkAt, fillAt int64) {
		state := parent(uuid, isBuy, posted, 0).State
		rows := []journal.ObservationRecord{row(uuid, 0, posted, 0, state, "posted")}
		if checkAt > 0 {
			rows = append(rows, row(uuid, 1, checkAt, 0, state, "snapshot"))
		}
		rows = append(rows, row(uuid, int64(len(rows)), fillAt, 4, state, "fill_change"))
		if _, err := offers.UpsertObservationBatch([]journal.OfferRecord{parent(uuid, isBuy, posted, 4)}, rows, 1); err != nil {
			t.Fatal(err)
		}
	}
	series("buy-checked", true, 10_000, 13_000, 60_000)
	series("sell-checked", false, 10_000, 13_000, 60_000)
	series("buy-unchecked", true, 10_000, 0, 60_000)
	series("buy-checked-early", true, 10_000, 12_999, 60_000)
	series("buy-fast-fill", true, 10_000, 0, 12_000)
	series("reuse-checked", false, 70_000, 73_000, 90_000)
	series("reuse-early", false, 70_000, 72_999, 90_000)

	all, err := offers.AllOffers()
	if err != nil {
		t.Fatal(err)
	}
	byOffer, err := offers.AllObservationsByOffer()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, o := range all {
		got[o.UUID] = executionStatus(o, byOffer[o.UUID])
	}
	want := map[string]string{
		"buy-checked":       ExecutionPassive,
		"sell-checked":      ExecutionPassive,
		"buy-unchecked":     ExecutionUnknown,
		"buy-checked-early": ExecutionUnknown,
		"buy-fast-fill":     ExecutionUnknown,
		"reuse-checked":     ExecutionPassive,
		"reuse-early":       ExecutionUnknown,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("execution = %v, want %v", got, want)
	}
}
