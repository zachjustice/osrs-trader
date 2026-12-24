package journal

import (
	"context"
	"database/sql"
	"maps"
	"testing"
)

// holdingsFixture seeds raw Offer and observation rows for one Account, so
// each case states exactly the evidence HoldingQuantities reads.
type holdingsFixture struct {
	t     *testing.T
	j     *Journal
	u     *UserJournal
	owner string
}

func newHoldingsFixture(t *testing.T) *holdingsFixture {
	t.Helper()
	return holdingsFixtureFor(t, newTestJournal(t), "operator")
}

// holdingsFixtureFor is owner's main Character in j.
func holdingsFixtureFor(t *testing.T, j *Journal, owner string) *holdingsFixture {
	t.Helper()
	u := newTestAccount(t, j, owner)
	portfolioOf(t, u)
	return &holdingsFixture{t: t, j: j, u: u, owner: owner}
}

// heldOffer is one ge_offers row; completedAt 0 means not completed, and a
// non-empty duplicateOf pairs the row under that counted Offer.
type heldOffer struct {
	uuid        string
	isBuy       bool
	filled      int64
	state       string
	postedAt    int64
	completedAt int64
	pairing     string
	duplicateOf string
}

func (f *holdingsFixture) offers(rows ...heldOffer) {
	f.t.Helper()
	for _, o := range rows {
		pairing := o.pairing
		if pairing == "" {
			pairing = "none"
		}
		completed := sql.NullInt64{Int64: o.completedAt, Valid: o.completedAt != 0}
		duplicateOf := sql.NullString{String: o.duplicateOf, Valid: o.duplicateOf != ""}
		if _, err := f.j.db.Exec(`INSERT INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price,
			qty_filled, qty_total, state, posted_at_ms, completed_at_ms, imported_at_ms, pairing, duplicate_of)
			VALUES (?, ?, ?, 561, 'Nature rune', ?, 100, ?, 100, ?, ?, ?, 1, ?, ?)`,
			f.owner, mainCharacter(f.owner), o.uuid, o.isBuy, o.filled, o.state, o.postedAt, completed, pairing, duplicateOf); err != nil {
			f.t.Fatalf("seed Offer %s: %v", o.uuid, err)
		}
	}
}

// observe records one cumulative observation; a non-empty unresolved reason
// keeps it as untrusted evidence.
func (f *holdingsFixture) observe(eventID, uuid string, seq, observedAt, filled int64, kind, unresolved string) {
	f.t.Helper()
	f.observeReceived(eventID, uuid, seq, observedAt, observedAt+1, filled, kind, unresolved)
}

// observeReceived is observe with the server receipt time stated, for cases
// where receipt order disagrees with the devices' observed order.
func (f *holdingsFixture) observeReceived(eventID, uuid string, seq, observedAt, receivedAt, filled int64, kind, unresolved string) {
	f.t.Helper()
	reason := sql.NullString{String: unresolved, Valid: unresolved != ""}
	if _, err := f.j.db.Exec(`INSERT INTO ge_offer_observations
		(user_id, character_id, event_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, state, kind, unresolved_reason, received_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, 'BUYING', ?, ?, ?)`,
		f.owner, mainCharacter(f.owner), eventID, uuid, seq, observedAt, filled, kind, reason, receivedAt); err != nil {
		f.t.Fatalf("seed observation %s: %v", eventID, err)
	}
}

// want checks HoldingQuantities and the PersonalHistory advice reads, which
// may answer from an earlier read of the same Character.
func (f *holdingsFixture) want(want map[int64]int64) {
	f.t.Helper()
	got, err := portfolioOf(f.t, f.u).Offers().HoldingQuantities()
	if err != nil {
		f.t.Fatalf("HoldingQuantities: %v", err)
	}
	if !maps.Equal(got, want) {
		f.t.Fatalf("HoldingQuantities = %v, want %v", got, want)
	}
	history, err := portfolioOf(f.t, f.u).Offers().PersonalHistory(context.Background(), 0)
	if err != nil {
		f.t.Fatalf("PersonalHistory: %v", err)
	}
	if !maps.Equal(history.Held, want) {
		f.t.Fatalf("PersonalHistory.Held = %v, want %v", history.Held, want)
	}
}

func TestHoldingsCountCumulativeProgressOnce(t *testing.T) {
	f := newHoldingsFixture(t)
	f.offers(heldOffer{uuid: "buy", isBuy: true, filled: 50, state: "BUYING", postedAt: 100})
	// A retry and a later snapshot repeat the cumulative 50; neither adds.
	f.observe("fill", "buy", 0, 100, 50, "fill_change", "")
	f.observe("snapshot", "buy", 1, 200, 50, "snapshot", "")
	f.want(map[int64]int64{561: 50})
}

func TestHoldingsCountAPairedDuplicateUnderItsCountedOffer(t *testing.T) {
	f := newHoldingsFixture(t)
	f.offers(
		heldOffer{uuid: "posted", isBuy: true, filled: 5, state: "BUYING", postedAt: 1000},
		heldOffer{uuid: "adopted", isBuy: true, filled: 7, state: "BOUGHT", postedAt: 1100, completedAt: 3000,
			pairing: "paired", duplicateOf: "posted"},
		heldOffer{uuid: "ambiguous", isBuy: true, filled: 3, state: "BUYING", postedAt: 2000, pairing: "ambiguous"},
	)
	f.observe("on-posted", "posted", 0, 1000, 2, "fill_change", "")
	f.observe("on-adopted", "adopted", 0, 1100, 7, "terminal", "")
	f.observe("on-ambiguous", "ambiguous", 0, 2000, 3, "fill_change", "")
	// One physical Offer reached 7; the ambiguous row never counts.
	f.want(map[int64]int64{561: 7})
	evidence, err := portfolioOf(t, f.u).ReadHistory(context.Background(), true)
	held := evidence.HeldPurchases(nil)
	if err != nil || len(held) != 1 || held[0].Buy.QtyFilled != 7 || held[0].Buy.Spent != nil {
		t.Fatalf("paired purchase: %v %v", evidence.HeldPurchases(nil), err)
	}
}

func TestHoldingsIgnoreUnresolvedAndDepartedObservations(t *testing.T) {
	f := newHoldingsFixture(t)
	f.offers(heldOffer{uuid: "buy", isBuy: true, filled: 10, state: "BUYING", postedAt: 100})
	f.observe("trusted", "buy", 0, 100, 10, "fill_change", "")
	f.observe("untrusted", "buy", 1, 200, 30, "fill_change", "identity_mismatch")
	if _, err := f.j.db.Exec(`INSERT INTO ge_offer_observations
		(user_id, character_id, event_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, state, kind, received_at_ms)
		VALUES ('operator', 'operator-main', 'departed', 'buy', 2, 300, NULL, 'EMPTY', 'departed', 301)`); err != nil {
		t.Fatal(err)
	}
	// Departure says nothing about ownership: the 10 bought units remain.
	f.want(map[int64]int64{561: 10})
}

func TestHoldingsFillLegacyOffersFromTheirRecordedOutcome(t *testing.T) {
	f := newHoldingsFixture(t)
	f.offers(heldOffer{uuid: "imported", isBuy: true, filled: 40, state: "BOUGHT", postedAt: 400, completedAt: 500})
	f.want(map[int64]int64{561: 40})
}

func TestHoldingsSalesConsumeOnlyEarlierPurchases(t *testing.T) {
	f := newHoldingsFixture(t)
	f.offers(
		heldOffer{uuid: "unrelated-sale", filled: 20, state: "SOLD", postedAt: 900, completedAt: 1000},
		heldOffer{uuid: "partial-buy", isBuy: true, filled: 8, state: "CANCELLED_BUY", postedAt: 1500, completedAt: 2000},
		heldOffer{uuid: "partial-sale", filled: 3, state: "SOLD", postedAt: 2500, completedAt: 3000},
	)
	// The earlier sale cannot cancel the later buy; the partial sale keeps
	// the remainder held.
	f.want(map[int64]int64{561: 5})

	f.offers(heldOffer{uuid: "remaining-sale", filled: 5, state: "SOLD", postedAt: 3500, completedAt: 4000})
	f.want(map[int64]int64{})
}

// The sale's IDs sort first and it arrives first, so only the buy-first rule
// makes the simultaneous purchase available to it.
func TestHoldingsLetASaleAtTheSameTimeConsumeTheBuy(t *testing.T) {
	f := newHoldingsFixture(t)
	f.offers(
		heldOffer{uuid: "a-sale", filled: 10, state: "SELLING", postedAt: 1000},
		heldOffer{uuid: "b-buy", isBuy: true, filled: 10, state: "BUYING", postedAt: 1000},
	)
	f.observeReceived("a-sold", "a-sale", 0, 1000, 1100, 10, "fill_change", "")
	f.observeReceived("b-bought", "b-buy", 0, 1000, 1200, 10, "fill_change", "")
	f.want(map[int64]int64{})
}

// Ordering uses each device's own clock, as Flip matching does. A sale
// stamped before the purchase it sold, by a device whose clock runs behind,
// is an unrelated earlier sale and cannot consume it, even when the server
// receives the sale last.
func TestHoldingsOrderEvidenceByClientTime(t *testing.T) {
	f := newHoldingsFixture(t)
	f.offers(
		heldOffer{uuid: "buy", isBuy: true, filled: 10, state: "BUYING", postedAt: 2000},
		heldOffer{uuid: "sale", filled: 10, state: "SELLING", postedAt: 1500},
	)
	f.observeReceived("sold-behind", "sale", 0, 1500, 3000, 10, "fill_change", "")
	f.observeReceived("bought", "buy", 0, 2000, 2100, 10, "fill_change", "")
	f.want(map[int64]int64{561: 10})
}

func TestHeldPurchasesGroupProgressAndRetireSoldUnits(t *testing.T) {
	f := newHoldingsFixture(t)
	f.offers(heldOffer{uuid: "buy", isBuy: true, filled: 60, state: "BOUGHT", completedAt: 300})
	f.observe("first", "buy", 0, 100, 30, "fill_change", "")
	f.offers(heldOffer{uuid: "partial", filled: 20, state: "SOLD", completedAt: 200})
	pf := portfolioOf(t, f.u)
	got, err := pf.ReadHistory(context.Background(), true)
	held := got.HeldPurchases(nil)
	if err != nil || len(held) != 1 || held[0].Remaining != 40 || held[0].Buy.QtyFilled != 60 {
		t.Fatalf("partial: %v %v", got, err)
	}
	f.offers(heldOffer{uuid: "rest", filled: 40, state: "SOLD", completedAt: 400})
	if got, err = pf.ReadHistory(context.Background(), true); err != nil || len(got.HeldPurchases(nil)) != 0 {
		t.Fatalf("final: %v %v", got, err)
	}
}

func TestHeldPurchasesReserveMatchedLegsBeforeEarlyFills(t *testing.T) {
	f := newHoldingsFixture(t)
	f.offers(heldOffer{uuid: "slow", isBuy: true, filled: 2, state: "BOUGHT", completedAt: 300},
		heldOffer{uuid: "fast", isBuy: true, filled: 1, state: "BOUGHT", completedAt: 200},
		heldOffer{uuid: "sale", filled: 1, state: "SOLD", completedAt: 400})
	f.observe("early", "slow", 0, 100, 1, "fill_change", "")
	evidence, err := portfolioOf(t, f.u).ReadHistory(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	held := evidence.HeldPurchases(map[string]int64{"fast": 1, "sale": 1})
	if len(held) != 1 || held[0].Buy.UUID != "slow" || held[0].Remaining != 2 {
		t.Fatalf("held = %v", held)
	}
}
