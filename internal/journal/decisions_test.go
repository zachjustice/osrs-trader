package journal

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// -- decisions ---------------------------------------------------------------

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

	if err := u.InsertDecision(skip); err != nil {
		t.Fatalf("InsertDecision skip: %v", err)
	}
	if err := u.InsertDecision(accept); err != nil {
		t.Fatalf("InsertDecision accept: %v", err)
	}

	got, err := u.AllDecisions()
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
		t.Errorf("expected NULL device provenance for locally recorded decisions, got %+v / %+v", got[0].DeviceID, got[1].DeviceID)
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
		if err := u.InsertDecision(d); err != nil {
			t.Fatalf("InsertDecision: %v", err)
		}
	}
	got, err := u.AllDecisions()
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

	if recorded, err := alice.InsertDecisionRecorded(aliceDecision); err != nil || !recorded {
		t.Fatalf("alice InsertDecisionRecorded = %v, %v; want recorded", recorded, err)
	}
	if recorded, err := bob.InsertDecisionRecorded(bobDecision); err != nil || !recorded {
		t.Fatalf("bob InsertDecisionRecorded = %v, %v; want recorded", recorded, err)
	}
	if recorded, err := alice.InsertDecisionRecorded(aliceDecision); err != nil || recorded {
		t.Fatalf("alice repeat InsertDecisionRecorded = %v, %v; want deduplicated", recorded, err)
	}

	aliceRows, err := alice.AllDecisions()
	if err != nil {
		t.Fatalf("alice AllDecisions: %v", err)
	}
	if len(aliceRows) != 1 {
		t.Errorf("alice sees %d decisions, want only her own", len(aliceRows))
	}
	bobRows, err := bob.AllDecisions()
	if err != nil {
		t.Fatalf("bob AllDecisions: %v", err)
	}
	if len(bobRows) != 1 {
		t.Errorf("bob sees %d decisions, want only his own", len(bobRows))
	}
}

func TestInsertDecisionRecordedSerializesDuplicateDecisionIDs(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")
	runID := mustRecordRecommendation(t, u, mkRun(1_000))

	id := "same-decision"
	const workers = 16
	results := make(chan struct {
		recorded bool
		err      error
	}, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d := mkDecision(runID, 554, "accept")
			d.DecisionID = &id
			recorded, err := u.InsertDecisionRecorded(d)
			results <- struct {
				recorded bool
				err      error
			}{recorded, err}
		}()
	}
	wg.Wait()
	close(results)

	recorded := 0
	for result := range results {
		if result.err != nil {
			t.Fatalf("concurrent InsertDecisionRecorded: %v", result.err)
		}
		if result.recorded {
			recorded++
		}
	}
	if recorded != 1 {
		t.Fatalf("recorded=%d, want exactly one successful insertion", recorded)
	}
	decisions, err := u.AllDecisions()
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
			if _, err := u.InsertDecisionRecorded(d); err == nil {
				t.Fatal("accepted invalid decision ID")
			}
		})
	}
}

// TestInsertDecisionWaitsOutTheNarrowRunPublishRace pins the hazard the
// recommendation scheduler creates: it publishes the shortlist (and the run
// id the plugin will echo back) around the same moment it journals that
// tick's `recommendations` row. A decision naming that run can therefore arrive at
// InsertDecision just before the row lands -- this must not be treated as a
// permanent, unrecoverable orphan.
func TestInsertDecisionWaitsOutTheNarrowRunPublishRace(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")

	// Allocate the id the racing decision will name, then delete the run so
	// it can be re-created late: this reproduces "the decision arrives
	// before its run row exists" without guessing at an id.
	runID := mustRecordRecommendation(t, u, mkRun(1_000))
	if _, err := j.db.Exec("DELETE FROM recommendations WHERE user_id = 'u1' AND recommendation_id = ?", runID); err != nil {
		t.Fatalf("clear the run row: %v", err)
	}
	// The run row lands during InsertDecision's first wait, as it does when
	// the scheduler's journal write trails its publish by a few milliseconds.
	// Landing it from the wait itself, rather than from a goroutine on a
	// timer, keeps the test independent of how busy the machine is.
	pauses := 0
	restore := pauseForDecisionRun
	t.Cleanup(func() { pauseForDecisionRun = restore })
	pauseForDecisionRun = func(d time.Duration) {
		pauses++
		if pauses != 1 {
			return
		}
		if _, err := j.db.Exec(
			`INSERT INTO recommendations (recommendation_id, user_id, created_at_ms, source, git_sha, semantics, config_json)
			 VALUES (?, 'u1', 1000, 'recommendation', 'sha', 6, '{}')`, runID,
		); err != nil {
			t.Errorf("late run insert: %v", err)
		}
	}

	if err := u.InsertDecision(mkDecision(runID, 554, "accept")); err != nil {
		t.Fatalf("InsertDecision should have waited for the racing run row to land, got: %v", err)
	}
	if pauses != 1 {
		t.Errorf("InsertDecision paused %d times, want exactly 1: it must wait for the missing run row, then stop once it lands", pauses)
	}
}

// TestInsertDecisionGivesUpWhenRunNeverAppears pins the other side of the
// same hazard: if the run never gains a row at all, InsertDecision must give
// up with ErrRecommendationNotFound rather than waiting forever or inserting an orphan.
func TestInsertDecisionGivesUpWhenRunNeverAppears(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")

	pauses := 0
	restore := pauseForDecisionRun
	t.Cleanup(func() { pauseForDecisionRun = restore })
	pauseForDecisionRun = func(d time.Duration) {
		pauses++
		if d != decisionRunWaitInterval {
			t.Errorf("paused %v, want %v", d, decisionRunWaitInterval)
		}
	}

	err := u.InsertDecision(mkDecision(999999, 554, "skip"))
	if !errors.Is(err, ErrRecommendationNotFound) {
		t.Fatalf("expected ErrRecommendationNotFound for a run that never appears, got: %v", err)
	}
	if want := decisionRunWaitAttempts - 1; pauses != want {
		t.Errorf("InsertDecision paused %d times before giving up, want the bounded %d", pauses, want)
	}

	decisions, allErr := u.AllDecisions()
	if allErr != nil {
		t.Fatalf("AllDecisions: %v", allErr)
	}
	if len(decisions) != 0 {
		t.Errorf("expected no decisions row to have been written, got %+v", decisions)
	}
}

// TestInsertDecisionRefusesAnotherAccountsRun pins that the bounded wait is
// scoped too: a run id that exists for SOMEBODY ELSE is not this Account's
// run, and waiting for it would be waiting forever.
func TestInsertDecisionRefusesAnotherAccountsRun(t *testing.T) {
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	bob := newTestAccount(t, j, "bob")
	aliceRun := mustRecordRecommendation(t, alice, mkRun(1_000))

	if err := bob.InsertDecision(mkDecision(aliceRun, 554, "accept")); !errors.Is(err, ErrRecommendationNotFound) {
		t.Fatalf("expected ErrRecommendationNotFound for another account's run, got: %v", err)
	}
}

// TestBackfillDecisionOfferUUID exercises the precision the match rule calls
// for: the newest unmatched accept row for the given item gains the uuid; a
// different item's accept row, an already-filled accept row, and a skip row
// must all be left untouched.
func TestBackfillDecisionOfferUUID(t *testing.T) {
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
		if err := u.InsertDecision(d); err != nil {
			t.Fatalf("InsertDecision %+v: %v", d, err)
		}
	}
	if updated, err := u.BackfillDecisionOfferUUID(554, existingUUID); err != nil {
		t.Fatalf("BackfillDecisionOfferUUID duplicate UUID: %v", err)
	} else if updated {
		t.Fatal("reused offer UUID should not attach to another decision")
	}

	updated, err := u.BackfillDecisionOfferUUID(554, "fresh-uuid")
	if err != nil {
		t.Fatalf("BackfillDecisionOfferUUID: %v", err)
	}
	if !updated {
		t.Fatal("expected BackfillDecisionOfferUUID to report a row updated")
	}

	got, err := u.AllDecisions()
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
	updated2, err := u.BackfillDecisionOfferUUID(554, "second-uuid")
	if err != nil {
		t.Fatalf("second BackfillDecisionOfferUUID: %v", err)
	}
	if !updated2 {
		t.Fatal("expected the second backfill call to match olderAccept")
	}
	got2, err := u.AllDecisions()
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
	updated3, err := u.BackfillDecisionOfferUUID(554, "third-uuid")
	if err != nil {
		t.Fatalf("third BackfillDecisionOfferUUID: %v", err)
	}
	if updated3 {
		t.Error("expected the third backfill call to find nothing left to match for item 554")
	}
}

// TestBackfillDecisionOfferUUIDStaysWithinOneAccount pins that the search,
// the already-linked check, and the update all carry the owner: two
// Accounts holding the same offer uuid for the same item must not fill each
// other's decision rows.
func TestBackfillDecisionOfferUUIDStaysWithinOneAccount(t *testing.T) {
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	bob := newTestAccount(t, j, "bob")
	aliceRun := mustRecordRecommendation(t, alice, mkRun(1_000))
	bobRun := mustRecordRecommendation(t, bob, mkRun(1_000))
	seedOffer(t, j, "alice", "shared-uuid")
	seedOffer(t, j, "bob", "shared-uuid")

	if err := alice.InsertDecision(mkDecision(aliceRun, 554, "accept")); err != nil {
		t.Fatalf("alice InsertDecision: %v", err)
	}
	if err := bob.InsertDecision(mkDecision(bobRun, 554, "accept")); err != nil {
		t.Fatalf("bob InsertDecision: %v", err)
	}

	if updated, err := alice.BackfillDecisionOfferUUID(554, "shared-uuid"); err != nil || !updated {
		t.Fatalf("alice backfill = %v, %v; want a row updated", updated, err)
	}

	bobRows, err := bob.AllDecisions()
	if err != nil {
		t.Fatalf("bob AllDecisions: %v", err)
	}
	if len(bobRows) != 1 || bobRows[0].OfferUUID != nil {
		t.Errorf("bob's decision was touched by alice's backfill: %+v", bobRows)
	}

	// Bob's own backfill still has a row to match, even though alice already
	// used that uuid within her own Portfolio.
	if updated, err := bob.BackfillDecisionOfferUUID(554, "shared-uuid"); err != nil || !updated {
		t.Fatalf("bob backfill = %v, %v; want a row updated", updated, err)
	}
}
