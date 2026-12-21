package journal

// email_change_test.go covers ConfirmEmailChange -- the one way this
// codebase commits a proven email change. The surrounding pieces (the
// mutation, the revoking wrapper, supersession) have their own tests in
// actions_test.go and revocation_test.go; what is tested here is the
// composition: that one call does all of it, reports the address it
// replaced, and commits nothing at all when any part of it is refused.

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

func TestConfirmEmailChangeReportsTheAddressItReplaced(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "Before@example.com", "Owner", "active", "user", 1)
	actions := j.AccountActions()
	issued := mustIssue(t, actions, NewAction{
		UserID: "u1", Purpose: auth.ActionChangeEmail,
		Target: verifyTarget(t, "After@example.com"), NowMs: 1_000,
	})

	change, err := actions.ConfirmEmailChange(context.Background(), string(issued.Token), 1_500)
	if err != nil {
		t.Fatalf("ConfirmEmailChange: %v", err)
	}
	if change.UserID != "u1" {
		t.Errorf("UserID = %q, want u1", change.UserID)
	}
	if change.FormerAddress != "Before@example.com" {
		t.Errorf("FormerAddress = %q, want the display form stored before the change", change.FormerAddress)
	}
	if change.NewAddress.Display != "After@example.com" || change.NewAddress.Key != "after@example.com" {
		t.Errorf("NewAddress = %+v, want the normalized proven target", change.NewAddress)
	}

	var email, emailKey string
	if err := j.db.QueryRow(
		`SELECT email, email_key FROM users WHERE user_id = 'u1'`).Scan(&email, &emailKey); err != nil {
		t.Fatalf("read identity: %v", err)
	}
	if email != "After@example.com" || emailKey != "after@example.com" {
		t.Errorf("stored identity = (%q, %q), want the proven target", email, emailKey)
	}
}

// TestConfirmEmailChangeClosesEveryAccessPath is the composition this
// function exists to guarantee: a caller cannot obtain the identity change
// without the revocation and the audit event, because there is no call that
// does one without the others.
func TestConfirmEmailChangeClosesEveryAccessPath(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "old@example.com", "Owner", "active", "user", 1)
	const farFuture = int64(999_999_999_999)
	seedSession(t, j, "u1", "old-identity-session", 1_000, farFuture)
	actions := j.AccountActions()
	ctx := context.Background()

	// A second, unrelated live action: a reset link somebody requested
	// before the identity moved must not outlive it.
	reset := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 1_000})
	issued := mustIssue(t, actions, NewAction{
		UserID: "u1", Purpose: auth.ActionChangeEmail,
		Target: verifyTarget(t, "new@example.com"), NowMs: 1_000,
	})

	if _, err := actions.ConfirmEmailChange(ctx, string(issued.Token), 2_000); err != nil {
		t.Fatalf("ConfirmEmailChange: %v", err)
	}

	if revokedAtMs := sessionRevokedAtMs(t, j, "old-identity-session"); !revokedAtMs.Valid {
		t.Error("a session established under the former identity survived the change")
	}
	if _, err := actions.Redeem(ctx, auth.ActionResetPassword, string(reset.Token), 2_001,
		ReplacePasswordHash{Hash: "argon2id$whatever"}); !errors.Is(err, ErrInvalidAction) {
		t.Errorf("the outstanding reset action = %v, want ErrInvalidAction after the identity moved", err)
	}
	if got := countEventsOfType(t, j, string(EventTypeAccountEmailChanged)); got != 1 {
		t.Errorf("%d email-change security events, want exactly 1", got)
	}
}

// TestConfirmEmailChangeTreatsEveryUnusableTokenAlike walks the ways a
// confirmation can fail for a bearer and pins that all of them answer
// ErrInvalidAction and leave the Account exactly as it was -- token
// unconsumed, identity intact.
func TestConfirmEmailChangeTreatsEveryUnusableTokenAlike(t *testing.T) {
	ctx := context.Background()
	// A clock far enough from zero that a case can place an action's whole
	// lifetime BEFORE the confirmation without a negative timestamp, which
	// the schema refuses outright.
	const confirmAtMs = 10 * halfHour

	cases := map[string]func(t *testing.T, j *Journal, actions *AccountActions) string{
		"malformed": func(*testing.T, *Journal, *AccountActions) string {
			return "not-a-token"
		},
		"unknown": func(t *testing.T, _ *Journal, _ *AccountActions) string {
			tok, err := auth.NewActionToken()
			if err != nil {
				t.Fatal(err)
			}
			return string(tok)
		},
		"wrong purpose": func(t *testing.T, _ *Journal, actions *AccountActions) string {
			issued := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: confirmAtMs - 1})
			return string(issued.Token)
		},
		"expired": func(t *testing.T, _ *Journal, actions *AccountActions) string {
			issued := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionChangeEmail,
				Target: verifyTarget(t, "expired@example.com"), NowMs: confirmAtMs - 2*halfHour})
			return string(issued.Token)
		},
		"superseded by a later request for another address": func(t *testing.T, _ *Journal, actions *AccountActions) string {
			first := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionChangeEmail,
				Target: verifyTarget(t, "first@example.com"), NowMs: confirmAtMs - 200})
			mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionChangeEmail,
				Target: verifyTarget(t, "second@example.com"), NowMs: confirmAtMs - 150})
			return string(first.Token)
		},
		"already consumed": func(t *testing.T, _ *Journal, actions *AccountActions) string {
			issued := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionChangeEmail,
				Target: verifyTarget(t, "once@example.com"), NowMs: confirmAtMs - 200})
			if _, err := actions.ConfirmEmailChange(ctx, string(issued.Token), confirmAtMs-150); err != nil {
				t.Fatalf("first confirmation: %v", err)
			}
			return string(issued.Token)
		},
	}

	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			j := newTestJournal(t)
			seedUser(t, j, "u1", "owner@example.com", "Owner", "active", "user", 1)
			actions := j.AccountActions()
			token := setup(t, j, actions)

			// "already consumed" deliberately changed the identity once
			// already; every other case must leave it untouched.
			var before string
			if err := j.db.QueryRow(`SELECT email FROM users WHERE user_id = 'u1'`).Scan(&before); err != nil {
				t.Fatalf("read identity: %v", err)
			}

			_, err := actions.ConfirmEmailChange(ctx, token, confirmAtMs)
			if !errors.Is(err, ErrInvalidAction) {
				t.Fatalf("ConfirmEmailChange = %v, want ErrInvalidAction", err)
			}
			if strings.Contains(err.Error(), token) {
				t.Errorf("error %q echoes the presented token", err)
			}
			var after string
			if err := j.db.QueryRow(`SELECT email FROM users WHERE user_id = 'u1'`).Scan(&after); err != nil {
				t.Fatalf("read identity: %v", err)
			}
			if after != before {
				t.Errorf("identity changed from %q to %q on a refused confirmation", before, after)
			}
		})
	}
}

func TestConfirmEmailChangeRefusesAnIneligibleAccount(t *testing.T) {
	for _, status := range []string{"disabled", "deactivated"} {
		t.Run(status, func(t *testing.T) {
			j := newTestJournal(t)
			seedUser(t, j, "u1", "owner@example.com", "Owner", "active", "user", 1)
			actions := j.AccountActions()
			issued := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionChangeEmail,
				Target: verifyTarget(t, "new@example.com"), NowMs: 1_000})

			// The status changes AFTER the link was issued, which is the
			// case a check at issue time could not catch.
			if _, err := j.db.Exec(`UPDATE users SET status = ? WHERE user_id = 'u1'`, status); err != nil {
				t.Fatalf("set status: %v", err)
			}
			if _, err := actions.ConfirmEmailChange(context.Background(), string(issued.Token), 1_100); !errors.Is(err, ErrInvalidAction) {
				t.Fatalf("ConfirmEmailChange for a %s Account = %v, want ErrInvalidAction", status, err)
			}
			var email string
			if err := j.db.QueryRow(`SELECT email FROM users WHERE user_id = 'u1'`).Scan(&email); err != nil {
				t.Fatalf("read identity: %v", err)
			}
			if email != "owner@example.com" {
				t.Errorf("email = %q, want the untouched former address", email)
			}
		})
	}
}

// TestConfirmEmailChangeRefusesAStoredTargetThatNoLongerNormalizes covers
// the revalidation ReplaceEmailWithTarget performs inside the transaction:
// a target_email/target_email_key pair that disagree could only arrive
// through a hand-written row, and installing it would leave an Account
// whose stored key nothing can log in with.
func TestConfirmEmailChangeRefusesAStoredTargetThatNoLongerNormalizes(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "owner@example.com", "Owner", "active", "user", 1)
	actions := j.AccountActions()
	issued := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionChangeEmail,
		Target: verifyTarget(t, "new@example.com"), NowMs: 1_000})

	if _, err := j.db.Exec(
		`UPDATE account_actions SET target_email = 'not an address' WHERE action_id = ?`, issued.ID,
	); err != nil {
		t.Fatalf("corrupt the stored target: %v", err)
	}
	if _, err := actions.ConfirmEmailChange(context.Background(), string(issued.Token), 1_100); !errors.Is(err, ErrInvalidAction) {
		t.Fatalf("ConfirmEmailChange = %v, want ErrInvalidAction", err)
	}
	var email string
	if err := j.db.QueryRow(`SELECT email FROM users WHERE user_id = 'u1'`).Scan(&email); err != nil {
		t.Fatalf("read identity: %v", err)
	}
	if email != "owner@example.com" {
		t.Errorf("email = %q, want the untouched former address", email)
	}
}

// TestTwoAccountsRacingForOneAddressProduceExactlyOneWinner is the
// synchronized claim race. Both confirmations are
// released at the same instant against the same free address; the database's
// UNIQUE constraint is what decides, and the loser must come away with its
// former identity, its unconsumed token, and no security event.
func TestTwoAccountsRacingForOneAddressProduceExactlyOneWinner(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "a", "a@example.com", "A", "active", "user", 1)
	seedUser(t, j, "b", "b@example.com", "B", "active", "user", 1)
	actions := j.AccountActions()
	ctx := context.Background()

	target := verifyTarget(t, "contested@example.com")
	tokens := map[string]IssuedAction{
		"a": mustIssue(t, actions, NewAction{UserID: "a", Purpose: auth.ActionChangeEmail, Target: target, NowMs: 1_000}),
		"b": mustIssue(t, actions, NewAction{UserID: "b", Purpose: auth.ActionChangeEmail, Target: target, NowMs: 1_000}),
	}

	var (
		start   = make(chan struct{})
		wg      sync.WaitGroup
		mu      sync.Mutex
		winners []string
		losers  []string
	)
	for owner, issued := range tokens {
		wg.Add(1)
		go func(owner string, token string) {
			defer wg.Done()
			<-start
			change, err := actions.ConfirmEmailChange(ctx, token, 1_100)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				winners = append(winners, string(change.UserID))
			case errors.Is(err, ErrInvalidAction):
				losers = append(losers, owner)
			default:
				t.Errorf("%s: unexpected error %v, want nil or ErrInvalidAction", owner, err)
			}
		}(owner, string(issued.Token))
	}
	close(start)
	wg.Wait()

	if len(winners) != 1 || len(losers) != 1 {
		t.Fatalf("winners = %v, losers = %v; want exactly one of each", winners, losers)
	}
	winner, loser := winners[0], losers[0]

	var winnerEmail, loserEmail string
	if err := j.db.QueryRow(`SELECT email FROM users WHERE user_id = ?`, winner).Scan(&winnerEmail); err != nil {
		t.Fatalf("read the winner's identity: %v", err)
	}
	if err := j.db.QueryRow(`SELECT email FROM users WHERE user_id = ?`, loser).Scan(&loserEmail); err != nil {
		t.Fatalf("read the loser's identity: %v", err)
	}
	if winnerEmail != "contested@example.com" {
		t.Errorf("winner %s email = %q, want the contested address", winner, winnerEmail)
	}
	if loserEmail != loser+"@example.com" {
		t.Errorf("loser %s email = %q, want its former address", loser, loserEmail)
	}
	if got := countEventsOfType(t, j, string(EventTypeAccountEmailChanged)); got != 1 {
		t.Errorf("%d email-change security events, want exactly 1 -- the loser recorded one too", got)
	}

	// The loser's token is not burned by losing: it is refused because the
	// address is taken, and it must still be refused the same way now.
	if _, err := actions.ConfirmEmailChange(ctx, string(tokens[loser].Token), 1_200); !errors.Is(err, ErrInvalidAction) {
		t.Errorf("the loser's retry = %v, want ErrInvalidAction", err)
	}
}

func TestEmailProposalRetiresLinksForAWaitingConfirmation(t *testing.T) {
	for _, target := range []string{"owner@example.com", "free@example.com"} {
		t.Run(target, func(t *testing.T) {
			j := newTestJournal(t)
			seedUser(t, j, "u1", "owner@example.com", "Owner", "active", "user", 1)
			actions := j.AccountActions()
			earlier := mustIssue(t, actions, NewAction{
				UserID: "u1", Purpose: auth.ActionChangeEmail,
				Target: verifyTarget(t, "typo@example.com"), NowMs: 1_000,
			})
			seedSession(t, j, "u1", "session", 1_000, earlier.ExpiresAtMs+1_000)
			_, err := actions.RequestEmailChange(t.Context(), EmailProposal{
				UserID: "u1", BrowserSessionHash: "session",
				Target: *verifyTarget(t, target), NowMs: earlier.ExpiresAtMs,
			})
			if err != nil {
				t.Fatal(err)
			}
			// Confirmation read its clock before expiry but acquired the lock second.
			_, err = actions.ConfirmEmailChange(t.Context(), string(earlier.Token), earlier.ExpiresAtMs-1)
			if !errors.Is(err, ErrInvalidAction) {
				t.Fatalf("earlier confirmation = %v, want ErrInvalidAction", err)
			}
		})
	}
}

func TestEmailProposalIssuesOnlyToAnUnclaimedAddress(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "Owner@example.com", "Owner", "active", "user", 1)
	seedUser(t, j, "u2", "Taken@example.com", "Other", "pending", "user", 1)
	seedSession(t, j, "u1", "session", 1_000, 10_000)
	for _, tc := range []struct {
		address string
		issue   bool
	}{
		{"OWNER@example.com", false},
		{"taken@example.com", false},
		{"Free@example.com", true},
	} {
		action, err := j.AccountActions().RequestEmailChange(t.Context(), EmailProposal{
			UserID: "u1", BrowserSessionHash: "session",
			Target: *verifyTarget(t, tc.address), NowMs: 1_100,
		})
		if err != nil || (action != nil) != tc.issue {
			t.Fatalf("proposal for %s issued = %v, error %v", tc.address, action != nil, err)
		}
	}
}

func TestLookupCredentialByUserIDFindsTheCallersOwnHash(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "owner@example.com", "Owner", "active", "user", 1)
	if _, err := j.db.Exec(
		`INSERT INTO password_credentials (user_id, password_hash, changed_at_ms) VALUES ('u1', 'stored-hash', 1)`,
	); err != nil {
		t.Fatalf("seed credential: %v", err)
	}
	accounts := j.Accounts()

	cred, err := accounts.LookupCredentialByUserID("u1")
	if err != nil {
		t.Fatalf("LookupCredentialByUserID: %v", err)
	}
	if cred == nil || cred.Hash != "stored-hash" || cred.User.Email != "owner@example.com" {
		t.Fatalf("credential = %+v, want u1's stored hash and identity", cred)
	}

	// An Account with no credential row is a real, distinguishable state
	// here; a caller must treat it like a wrong password, which is why the
	// lookup itself does not fail.
	seedUser(t, j, "u2", "nocred@example.com", "Owner", "active", "user", 1)
	noCred, err := accounts.LookupCredentialByUserID("u2")
	if err != nil {
		t.Fatalf("LookupCredentialByUserID: %v", err)
	}
	if noCred == nil || noCred.Hash != "" {
		t.Fatalf("credential = %+v, want a found Account with no hash", noCred)
	}

	missing, err := accounts.LookupCredentialByUserID("nobody")
	if err != nil {
		t.Fatalf("LookupCredentialByUserID: %v", err)
	}
	if missing != nil {
		t.Fatalf("credential = %+v for an unknown Account, want nil", missing)
	}
}
