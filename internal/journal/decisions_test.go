package journal

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"
)

// -- decisions ---------------------------------------------------------------

// backfill runs backfillDecisionOffer in its own write transaction, as an
// upload's linkAcceptedDecisions does.
func backfill(t *testing.T, acct *UserJournal, itemID int64, offerUUID string) (bool, error) {
	t.Helper()
	u := portfolioOf(t, acct)
	updated := false
	err := u.withImmediateTx(context.Background(), func(ctx context.Context, conn *sql.Conn) error {
		var err error
		updated, err = u.Offers().backfillDecisionOffer(ctx, conn, itemID, offerUUID)
		return err
	})
	return updated, err
}

func mkDecision(runID, itemID int64, action string) Decision {
	return Decision{
		DecidedAtMs:      1_700_000_000_000,
		RecommendationID: runID,
		ItemID:           itemID,
		Action:           action,
		Buy:              100,
		Sell:             110,
		Qty:              10,
		NetUnit:          8,
	}
}

func TestInsertDecisionAndAllDecisions(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")
	runID := mustRecordRecommendation(t, u, mkRun(1_000))

	skip := mkDecision(runID, 554, "skip")
	accept := mkDecision(runID, 561, "accept")
	accept.DecidedAtMs = 1_700_000_000_500
	accept.Buy, accept.Sell, accept.Qty, accept.NetUnit = 200, 210, 5, 9.5

	if err := portfolioOf(t, u).InsertDecision(skip); err != nil {
		t.Fatalf("InsertDecision skip: %v", err)
	}
	if err := portfolioOf(t, u).InsertDecision(accept); err != nil {
		t.Fatalf("InsertDecision accept: %v", err)
	}

	got, err := portfolioOf(t, u).AllDecisions()
	if err != nil {
		t.Fatalf("AllDecisions: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 decisions, got %d: %+v", len(got), got)
	}
	if got[0].Action != "skip" || got[0].ItemID != 554 {
		t.Errorf("decisions[0] = %+v, want the skip row (earlier decided_at_ms)", got[0])
	}
	if got[1].Action != "accept" || got[1].ItemID != 561 || got[1].Buy != 200 || got[1].NetUnit != 9.5 {
		t.Errorf("decisions[1] = %+v, want the accept row with its on-screen numbers", got[1])
	}
	if got[0].OfferUUID != nil || got[1].OfferUUID != nil {
		t.Errorf("expected offer_uuid to be NULL for both rows before any backfill, got %+v / %+v", got[0].OfferUUID, got[1].OfferUUID)
	}
	if got[0].DeviceID != nil || got[1].DeviceID != nil {
		t.Errorf("expected NULL device provenance for decisions written without a device, got %+v / %+v", got[0].DeviceID, got[1].DeviceID)
	}
}

// TestDecisionsWithoutAClientIdentityGetOneMinted pins the NOT NULL
// decision_id against clients that have no identity of their own to send:
// the row still gets a stable per-Account id, rather than the write being
// refused or the column being left nullable forever.
func TestDecisionsWithoutAClientIdentityGetOneMinted(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")
	runID := mustRecordRecommendation(t, u, mkRun(1_000))

	first := mkDecision(runID, 554, "skip")
	second := mkDecision(runID, 561, "skip")
	for _, d := range []Decision{first, second} {
		if err := portfolioOf(t, u).InsertDecision(d); err != nil {
			t.Fatalf("InsertDecision: %v", err)
		}
	}
	got, err := portfolioOf(t, u).AllDecisions()
	if err != nil {
		t.Fatalf("AllDecisions: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 decisions, got %d", len(got))
	}
	if got[0].DecisionID == nil || got[1].DecisionID == nil {
		t.Fatalf("expected a minted decision id on both rows, got %+v / %+v", got[0].DecisionID, got[1].DecisionID)
	}
	if *got[0].DecisionID == *got[1].DecisionID {
		t.Errorf("minted decision ids collided: %q", *got[0].DecisionID)
	}
}

// TestDecisionIDsAreIndependentAcrossAccounts pins user story 12 for
// decisions: two Accounts may send the same client-chosen decision id, and
// neither blocks the other; a repeat within one Account is deduplicated.
func TestDecisionIDsAreIndependentAcrossAccounts(t *testing.T) {
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	bob := newTestAccount(t, j, "bob")
	aliceRun := mustRecordRecommendation(t, alice, mkRun(1_000))
	bobRun := mustRecordRecommendation(t, bob, mkRun(1_000))

	shared := "shared-decision"
	aliceDecision := mkDecision(aliceRun, 554, "accept")
	aliceDecision.DecisionID = &shared
	bobDecision := mkDecision(bobRun, 554, "accept")
	bobDecision.DecisionID = &shared

	for _, step := range []struct {
		name string
		u    *UserJournal
		d    Decision
	}{
		{"alice", alice, aliceDecision},
		{"bob", bob, bobDecision},
		{"alice repeat", alice, aliceDecision},
	} {
		if err := portfolioOf(t, step.u).InsertDecision(step.d); err != nil {
			t.Fatalf("%s InsertDecision: %v", step.name, err)
		}
	}

	aliceRows, err := portfolioOf(t, alice).AllDecisions()
	if err != nil {
		t.Fatalf("alice AllDecisions: %v", err)
	}
	if len(aliceRows) != 1 {
		t.Errorf("alice sees %d decisions, want only her own, with the repeat deduplicated", len(aliceRows))
	}
	bobRows, err := portfolioOf(t, bob).AllDecisions()
	if err != nil {
		t.Fatalf("bob AllDecisions: %v", err)
	}
	if len(bobRows) != 1 {
		t.Errorf("bob sees %d decisions, want only his own", len(bobRows))
	}
}

func TestInsertDecisionSerializesDuplicateDecisionIDs(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")
	runID := mustRecordRecommendation(t, u, mkRun(1_000))

	id := "same-decision"
	const workers = 16
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d := mkDecision(runID, 554, "accept")
			d.DecisionID = &id
			errs <- portfolioOf(t, u).InsertDecision(d)
		}()
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent InsertDecision: %v", err)
		}
	}
	decisions, err := portfolioOf(t, u).AllDecisions()
	if err != nil {
		t.Fatalf("AllDecisions: %v", err)
	}
	if len(decisions) != 1 {
		t.Fatalf("decisions=%d, want one row: %+v", len(decisions), decisions)
	}
}

func TestInsertDecisionRejectsInvalidDecisionIDs(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")
	runID := mustRecordRecommendation(t, u, mkRun(1_000))

	cases := []struct {
		name string
		id   string
	}{
		{name: "empty", id: ""},
		{name: "unicode whitespace", id: "  \n"},
		{name: "invalid utf8", id: string([]byte{0xff, 0xfe})},
		{name: "over 128 bytes", id: strings.Repeat("x", 129)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := tc.id
			d := mkDecision(runID, 554, "skip")
			d.DecisionID = &id
			if err := portfolioOf(t, u).InsertDecision(d); err == nil {
				t.Fatal("accepted invalid decision ID")
			}
		})
	}
}

// TestInsertDecisionRefusesAnUnknownRecommendation pins that a decision
// naming no Recommendation of this Account is refused with
// ErrRecommendationNotFound, and writes no orphan row.
func TestInsertDecisionRefusesAnUnknownRecommendation(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")

	err := portfolioOf(t, u).InsertDecision(mkDecision(999999, 554, "skip"))
	if !errors.Is(err, ErrRecommendationNotFound) {
		t.Fatalf("expected ErrRecommendationNotFound for an unknown Recommendation, got: %v", err)
	}

	decisions, allErr := portfolioOf(t, u).AllDecisions()
	if allErr != nil {
		t.Fatalf("AllDecisions: %v", allErr)
	}
	if len(decisions) != 0 {
		t.Errorf("expected no decisions row to have been written, got %+v", decisions)
	}
}

// TestInsertDecisionRefusesAnotherAccountsRun pins that the Recommendation
// check is scoped to the Account: a Recommendation id that exists for
// somebody else is not this Account's.
func TestInsertDecisionRefusesAnotherAccountsRun(t *testing.T) {
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	bob := newTestAccount(t, j, "bob")
	aliceRun := mustRecordRecommendation(t, alice, mkRun(1_000))

	if err := portfolioOf(t, bob).InsertDecision(mkDecision(aliceRun, 554, "accept")); !errors.Is(err, ErrRecommendationNotFound) {
		t.Fatalf("expected ErrRecommendationNotFound for another account's run, got: %v", err)
	}
}

// TestInsertDecisionLinksAnOfferOnlyToAnAccept pins that an Offer is
// evidence for an accepted Decision only: a skip naming one is refused at the
// boundary and by storage itself, while an ordinary skip, an accepted
// attribution and its idempotent retry still pass.
func TestInsertDecisionLinksAnOfferOnlyToAnAccept(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")
	runID := mustRecordRecommendation(t, u, mkRun(1_000))
	seedOffer(t, j, "u1", "offer-1")
	offer := "offer-1"

	linkedSkip := mkDecision(runID, 554, "skip")
	linkedSkip.OfferUUID = &offer
	if err := portfolioOf(t, u).InsertDecision(linkedSkip); !errors.Is(err, ErrSkipWithOffer) {
		t.Fatalf("InsertDecision skip with offer = %v, want ErrSkipWithOffer", err)
	}

	if err := portfolioOf(t, u).InsertDecision(mkDecision(runID, 554, "skip")); err != nil {
		t.Fatalf("InsertDecision skip: %v", err)
	}
	acceptID := "accept-1"
	accept := mkDecision(runID, 554, "accept")
	accept.OfferUUID, accept.DecisionID = &offer, &acceptID
	for i := 0; i < 2; i++ {
		if err := portfolioOf(t, u).InsertDecision(accept); err != nil {
			t.Fatalf("InsertDecision accept attempt %d: %v", i+1, err)
		}
	}
	got := dumpRows(t, j, `SELECT action, coalesce(offer_uuid, '-') FROM decisions ORDER BY row_id`)
	if got != "skip -|accept offer-1" {
		t.Fatalf("decisions = %q", got)
	}

	if _, err := j.db.Exec(`INSERT INTO decisions (user_id, character_id, decided_at_ms, recommendation_id, item_id, action,
		buy, sell, qty, net_unit, offer_uuid, decision_id) VALUES (?, ?, 1, ?, 554, 'skip', 1, 1, 1, 1, 'offer-1', 'raw-skip')`,
		"u1", mainCharacter("u1"), runID); err == nil {
		t.Error("storage accepted a skip with an offer_uuid")
	}
	if _, err := j.db.Exec(`UPDATE decisions SET offer_uuid = 'offer-1' WHERE action = 'skip'`); err == nil {
		t.Error("storage let a skip gain an offer_uuid")
	}
	if _, err := j.db.Exec(`UPDATE decisions SET action = 'skip' WHERE decision_id = 'accept-1'`); err == nil {
		t.Error("storage let a linked accept become a skip")
	}
}

// TestBackfillDecisionOffer exercises the precision the match rule calls
// for: the newest unmatched accept row for the given item gains the uuid; a
// different item's accept row, an already-filled accept row, and a skip row
// must all be left untouched.
func TestBackfillDecisionOffer(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")
	runID := mustRecordRecommendation(t, u, mkRun(1_000))
	seedOffer(t, j, "u1", "already-filled-uuid")
	seedOffer(t, j, "u1", "fresh-uuid")
	seedOffer(t, j, "u1", "second-uuid")
	seedOffer(t, j, "u1", "third-uuid")

	otherItemAccept := mkDecision(runID, 999, "accept")
	otherItemAccept.DecidedAtMs = 1_700_000_000_100
	alreadyFilled := mkDecision(runID, 554, "accept")
	alreadyFilled.DecidedAtMs = 1_700_000_000_200
	existingUUID := "already-filled-uuid"
	alreadyFilled.OfferUUID = &existingUUID
	skipRow := mkDecision(runID, 554, "skip")
	skipRow.DecidedAtMs = 1_700_000_000_300
	olderAccept := mkDecision(runID, 554, "accept")
	olderAccept.DecidedAtMs = 1_700_000_000_400
	newestAccept := mkDecision(runID, 554, "accept")
	newestAccept.DecidedAtMs = 1_700_000_000_500

	for _, d := range []Decision{otherItemAccept, alreadyFilled, skipRow, olderAccept, newestAccept} {
		if err := portfolioOf(t, u).InsertDecision(d); err != nil {
			t.Fatalf("InsertDecision %+v: %v", d, err)
		}
	}
	if updated, err := backfill(t, u, 554, existingUUID); err != nil {
		t.Fatalf("backfillDecisionOffer duplicate UUID: %v", err)
	} else if updated {
		t.Fatal("reused offer UUID should not attach to another decision")
	}

	updated, err := backfill(t, u, 554, "fresh-uuid")
	if err != nil {
		t.Fatalf("backfillDecisionOffer: %v", err)
	}
	if !updated {
		t.Fatal("expected backfillDecisionOffer to report a row updated")
	}

	got, err := portfolioOf(t, u).AllDecisions()
	if err != nil {
		t.Fatalf("AllDecisions: %v", err)
	}
	if len(got) != 5 {
		t.Fatalf("expected 5 decisions, got %d", len(got))
	}

	var filledCount int
	for _, d := range got {
		switch {
		case d.ItemID == 999:
			if d.OfferUUID != nil {
				t.Errorf("a different item's accept row must never be touched, got offer_uuid=%v", *d.OfferUUID)
			}
		case d.Action == "skip":
			if d.OfferUUID != nil {
				t.Errorf("a skip row must never gain an offer_uuid, got %v", *d.OfferUUID)
			}
		case d.DecidedAtMs == alreadyFilled.DecidedAtMs:
			if d.OfferUUID == nil || *d.OfferUUID != existingUUID {
				t.Errorf("an already-filled accept row must not be overwritten, got %v", d.OfferUUID)
			}
		case d.DecidedAtMs == olderAccept.DecidedAtMs:
			if d.OfferUUID != nil {
				t.Errorf("the OLDER unmatched accept row must not be filled while a newer one is available, got %v", *d.OfferUUID)
			}
		case d.DecidedAtMs == newestAccept.DecidedAtMs:
			if d.OfferUUID == nil || *d.OfferUUID != "fresh-uuid" {
				t.Errorf("expected the newest unmatched accept row to gain offer_uuid=fresh-uuid, got %v", d.OfferUUID)
			}
			filledCount++
		}
	}
	if filledCount != 1 {
		t.Errorf("expected exactly 1 row freshly filled by this backfill call, got %d", filledCount)
	}

	// A second backfill call for the same item must match the next-newest
	// remaining unmatched row (olderAccept), not report "nothing to do" and
	// not re-touch newestAccept.
	updated2, err := backfill(t, u, 554, "second-uuid")
	if err != nil {
		t.Fatalf("second backfillDecisionOffer: %v", err)
	}
	if !updated2 {
		t.Fatal("expected the second backfill call to match olderAccept")
	}
	got2, err := portfolioOf(t, u).AllDecisions()
	if err != nil {
		t.Fatalf("AllDecisions: %v", err)
	}
	for _, d := range got2 {
		if d.DecidedAtMs == olderAccept.DecidedAtMs {
			if d.OfferUUID == nil || *d.OfferUUID != "second-uuid" {
				t.Errorf("expected olderAccept to gain offer_uuid=second-uuid on the second call, got %v", d.OfferUUID)
			}
		}
		if d.DecidedAtMs == newestAccept.DecidedAtMs && (d.OfferUUID == nil || *d.OfferUUID != "fresh-uuid") {
			t.Errorf("the second backfill call must not re-touch the already-filled newestAccept row, got %v", d.OfferUUID)
		}
	}

	// No unmatched accept rows remain for item 554 now -- a third call must
	// report no update.
	updated3, err := backfill(t, u, 554, "third-uuid")
	if err != nil {
		t.Fatalf("third backfillDecisionOffer: %v", err)
	}
	if updated3 {
		t.Error("expected the third backfill call to find nothing left to match for item 554")
	}
}

// TestBackfillDecisionOfferStaysWithinOneAccount pins that the search,
// the already-linked check, and the update all carry the owner: two
// Accounts holding the same offer uuid for the same item must not fill each
// other's decision rows.
func TestBackfillDecisionOfferStaysWithinOneAccount(t *testing.T) {
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	bob := newTestAccount(t, j, "bob")
	aliceRun := mustRecordRecommendation(t, alice, mkRun(1_000))
	bobRun := mustRecordRecommendation(t, bob, mkRun(1_000))
	seedOffer(t, j, "alice", "shared-uuid")
	seedOffer(t, j, "bob", "shared-uuid")

	if err := portfolioOf(t, alice).InsertDecision(mkDecision(aliceRun, 554, "accept")); err != nil {
		t.Fatalf("alice InsertDecision: %v", err)
	}
	if err := portfolioOf(t, bob).InsertDecision(mkDecision(bobRun, 554, "accept")); err != nil {
		t.Fatalf("bob InsertDecision: %v", err)
	}

	if updated, err := backfill(t, alice, 554, "shared-uuid"); err != nil || !updated {
		t.Fatalf("alice backfill = %v, %v; want a row updated", updated, err)
	}

	bobRows, err := portfolioOf(t, bob).AllDecisions()
	if err != nil {
		t.Fatalf("bob AllDecisions: %v", err)
	}
	if len(bobRows) != 1 || bobRows[0].OfferUUID != nil {
		t.Errorf("bob's decision was touched by alice's backfill: %+v", bobRows)
	}

	// Bob's own backfill still has a row to match, even though alice already
	// used that uuid within her own Portfolio.
	if updated, err := backfill(t, bob, 554, "shared-uuid"); err != nil || !updated {
		t.Fatalf("bob backfill = %v, %v; want a row updated", updated, err)
	}
}

// The choice is one variant in Go and round trips through the existing SQL columns.
func TestDecisionStateTransitionsAndRoundTrip(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "state-owner")
	runID := mustRecordRecommendation(t, u, mkRun(1_000))
	seedOffer(t, j, "state-owner", "state-offer")
	states := []DecisionState{SkippedDecision{}, AcceptedAwaitingOffer{}, AcceptedWithOffer{OfferUUID: "state-offer"}}
	for i, state := range states {
		d := mkDecision(runID, int64(600+i), "")
		d.State = state
		if err := portfolioOf(t, u).InsertDecision(d); err != nil {
			t.Fatalf("insert state %T: %v", state, err)
		}
	}
	rows, err := portfolioOf(t, u).AllDecisions()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != len(states) {
		t.Fatalf("got %d rows", len(rows))
	}
	if _, ok := rows[0].State.(SkippedDecision); !ok {
		t.Fatalf("skip round trip: %T", rows[0].State)
	}
	if _, ok := rows[1].State.(AcceptedAwaitingOffer); !ok {
		t.Fatalf("awaiting round trip: %T", rows[1].State)
	}
	if linked, ok := rows[2].State.(AcceptedWithOffer); !ok || linked.OfferUUID != "state-offer" {
		t.Fatalf("linked round trip: %#v", rows[2].State)
	}
	if _, ok := linkAcceptedOffer(rows[0].State, "new-offer"); ok {
		t.Fatal("skip linked")
	}
	if _, ok := linkAcceptedOffer(rows[2].State, "new-offer"); ok {
		t.Fatal("linked offer replaced")
	}
	linked, ok := linkAcceptedOffer(rows[1].State, "new-offer")
	if !ok {
		t.Fatal("awaiting offer did not link")
	}
	if value, ok := linked.(AcceptedWithOffer); !ok || value.OfferUUID != "new-offer" {
		t.Fatalf("transition = %#v", linked)
	}
}
