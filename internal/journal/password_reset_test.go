package journal

import (
	"errors"
	"testing"
	"testing/synctest"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

func TestPasswordResetWaitingForWriteCannotSupersedeNewMailboxReset(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		requester := newTestJournal(t)
		seedUser(t, requester, "u1", "Old@example.com", "Owner", "active", "user", 1)
		changer, err := Open(requester.JournalPath)
		if err != nil {
			t.Fatal(err)
		}
		defer changer.Close()
		ctx := t.Context()
		change := mustIssue(t, changer.AccountActions(), NewAction{
			UserID: "u1", Purpose: auth.ActionChangeEmail, Target: verifyTarget(t, "New@example.com"), NowMs: 100,
		})

		// Stop the older request at the write queue. A lookup done before
		// joining this queue would still have seen the former address.
		var stale, current *PasswordReset
		var staleErr error
		func() {
			if err := requester.db.writes.join(ctx); err != nil {
				t.Fatal(err)
			}
			defer requester.db.writes.leave()
			go func() {
				stale, staleErr = requester.Accounts().RequestPasswordReset(ctx, "old@example.com", 200)
			}()
			synctest.Wait()
			if _, err := changer.AccountActions().ConfirmEmailChange(ctx, string(change.Token), 300); err != nil {
				t.Fatal(err)
			}
			current, err = changer.Accounts().RequestPasswordReset(ctx, "new@example.com", 400)
		}()
		synctest.Wait()
		if err != nil || current == nil || current.Address != "New@example.com" {
			t.Fatalf("current reset did not use the stored address: %v", err)
		}
		if staleErr != nil || stale != nil {
			t.Fatalf("former address returned a delivery or error: issued=%v err=%v", stale != nil, staleErr)
		}
		// This verified Account has no credential row yet. A successful
		// reset must still establish one for the new mailbox owner.
		_, err = requester.AccountActions().Redeem(ctx, auth.ActionResetPassword, string(current.Action.Token), 500,
			RevokingEveryCredential{Mutation: ReplacePasswordHash{Hash: "current"}, Event: EventTypeAccountPasswordReset})
		if err != nil || passwordHash(t, requester, "u1") != "current" {
			t.Fatalf("current reset failed after delayed request: %v", err)
		}
	})
}

func TestEmailChangePermanentlyRetiresEarlierResets(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "old@example.com", "Owner", "active", "user", 1)
	ctx, actions := t.Context(), j.AccountActions()
	request := func(nowMs int64) IssuedAction {
		t.Helper()
		reset, err := j.Accounts().RequestPasswordReset(ctx, "old@example.com", nowMs)
		if err != nil || reset == nil {
			t.Fatalf("request reset: %v", err)
		}
		return reset.Action
	}
	first, second := request(1_000), request(1_100)

	change := func(address string, nowMs int64) {
		t.Helper()
		link := mustIssue(t, actions, NewAction{
			UserID: "u1", Purpose: auth.ActionChangeEmail, Target: verifyTarget(t, address), NowMs: nowMs,
		})
		if _, err := actions.ConfirmEmailChange(ctx, string(link.Token), nowMs); err != nil {
			t.Fatal(err)
		}
	}
	change("new@example.com", 2_000)
	change("old@example.com", 3_000)
	// A redemption that sampled its clock before either change can still
	// be waiting on the write lock when the mailbox returns.
	if _, err := actions.Redeem(ctx, second.Purpose, string(second.Token), 1_200, ReplacePasswordHash{Hash: "stale"}); !errors.Is(err, ErrInvalidAction) {
		t.Fatalf("delayed redemption of the former reset: %v", err)
	}
	// Even a late refusal that undoes supersession cannot bring back
	// the first link after returning to its original mailbox.
	if err := actions.WithdrawUndelivered(ctx, second.Action, 3_100); err != nil {
		t.Fatal(err)
	}
	for _, link := range []IssuedAction{first, second} {
		_, err := actions.Redeem(ctx, link.Purpose, string(link.Token), 3_200, ReplacePasswordHash{Hash: "replacement"})
		if !errors.Is(err, ErrInvalidAction) {
			t.Errorf("former reset issued at %d redeemed, got %v", link.CreatedAtMs, err)
		}
	}
}

func TestPasswordResetRefusesAMismatchedStoredAddress(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "owner@example.com", "Owner", "active", "user", 1)
	// An inconsistent stored address must never redirect recovery mail.
	if _, err := j.db.Exec(`UPDATE users SET email = 'elsewhere@example.com' WHERE user_id = 'u1'`); err != nil {
		t.Fatal(err)
	}
	reset, err := j.Accounts().RequestPasswordReset(t.Context(), "owner@example.com", 100)
	if err != nil || reset != nil {
		t.Fatalf("mismatched address: issued=%v err=%v", reset != nil, err)
	}
	if n := countWhere(t, j, `SELECT count(*) FROM account_actions`); n != 0 {
		t.Errorf("wrote %d actions for an inconsistent address", n)
	}
}

func TestFailedPasswordResetRequestPreservesThePreviousLink(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "owner@example.com", "Owner", "active", "user", 1)
	ctx := t.Context()
	first, err := j.Accounts().RequestPasswordReset(ctx, "owner@example.com", 100)
	if err != nil || first == nil {
		t.Fatalf("initial reset: %v", err)
	}
	failure := errors.New("forced failure after inserting the replacement")
	failActionStage(t, actionStageAfterInsert, failure)
	next, err := j.Accounts().RequestPasswordReset(ctx, "owner@example.com", 200)
	if !errors.Is(err, failure) || next != nil {
		t.Fatalf("failed replacement: issued=%v err=%v", next != nil, err)
	}
	if _, err := j.AccountActions().Redeem(ctx, auth.ActionResetPassword, string(first.Action.Token), 300, ConsumeOnly{}); err != nil {
		t.Fatalf("rolled-back replacement retired the previous link: %v", err)
	}
}
