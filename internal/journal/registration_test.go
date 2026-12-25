package journal

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/accounts"
	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

const registrationTestPassword = "correct horse battery staple"

// registrationWrite prepares one registration the way the HTTP handler does:
// validate the submitted strings, then hash and mint outside any transaction.
func registrationWrite(t *testing.T, email, displayName string, nowMS int64) accounts.RegistrationWrite {
	t.Helper()
	valid, err := accounts.ValidateRegistration(accounts.RegistrationRequest{
		Email: email, Password: registrationTestPassword, DisplayName: displayName,
	})
	if err != nil {
		t.Fatalf("ValidateRegistration(%q): %v", email, err)
	}
	write, err := valid.Prepare(nowMS)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	return write
}

// accountState reads back the whole of what a registration must never
// overwrite on an existing Account.
type accountState struct {
	email        string
	displayName  string
	status       string
	role         string
	verifiedAtMs sql.NullInt64
	hash         string
	updatedAtMs  int64
}

func readAccountState(t *testing.T, j *Journal, userID string) accountState {
	t.Helper()
	var got accountState
	if err := j.db.QueryRow(
		`SELECT u.email, u.display_name, u.status, u.role, u.email_verified_at_ms,
		        COALESCE(c.password_hash, ''), u.updated_at_ms
		 FROM users u LEFT JOIN password_credentials c ON c.user_id = u.user_id
		 WHERE u.user_id = ?`, userID,
	).Scan(&got.email, &got.displayName, &got.status, &got.role, &got.verifiedAtMs,
		&got.hash, &got.updatedAtMs); err != nil {
		t.Fatalf("read account %s: %v", userID, err)
	}
	return got
}

func countRegistrationRows(t *testing.T, j *Journal, query string, args ...any) int {
	t.Helper()
	var n int
	if err := j.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

// eventTypeFor reports the single security event recorded for userID, failing
// if there is not exactly one.
func eventTypeFor(t *testing.T, j *Journal, userID string) (eventType, metadata, actor string) {
	t.Helper()
	rows, err := j.db.Query(
		`SELECT event_type, metadata_json, COALESCE(actor_user_id, '')
		 FROM security_events WHERE subject_user_id = ?`, userID)
	if err != nil {
		t.Fatalf("read security events: %v", err)
	}
	defer rows.Close()
	found := 0
	for rows.Next() {
		if err := rows.Scan(&eventType, &metadata, &actor); err != nil {
			t.Fatalf("scan security event: %v", err)
		}
		found++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate security events: %v", err)
	}
	if found != 1 {
		t.Fatalf("recorded %d security events for %s, want exactly 1", found, userID)
	}
	return eventType, metadata, actor
}

// -- a first registration ---------------------------------------------------

// TestRegisterCreatesAPendingAccountWithItsFirstVerification is criterion 1:
// one transaction produces the Account, its credential, its 24-hour
// verification action, and one safe security event.
func TestRegisterCreatesAPendingAccountWithItsFirstVerification(t *testing.T) {
	j := newTestJournal(t)
	const now = int64(1_700_000_000_000)
	write := registrationWrite(t, "New.Operator@Example.com", "New Operator", now)

	got, err := j.Accounts().Register(context.Background(), write)
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if got.Outcome != RegistrationCreated {
		t.Fatalf("Outcome = %v, want created", got.Outcome)
	}
	if got.Verification == nil {
		t.Fatal("a created registration issued no verification action")
	}
	if got.Address != "New.Operator@Example.com" {
		t.Errorf("Address = %q, want the submitted display form", got.Address)
	}

	state := readAccountState(t, j, string(write.UserID))
	if state.status != string(auth.StatusPending) {
		t.Errorf("status = %q, want pending", state.status)
	}
	if state.role != string(auth.RoleUser) {
		t.Errorf("role = %q, want user", state.role)
	}
	if state.verifiedAtMs.Valid {
		t.Errorf("email_verified_at_ms = %v, want NULL: registration proves nothing", state.verifiedAtMs.Int64)
	}
	if state.email != "New.Operator@Example.com" || state.displayName != "New Operator" {
		t.Errorf("stored identity = %q/%q, want the normalized submission", state.email, state.displayName)
	}
	if state.hash != string(write.Hash) {
		t.Error("password_credentials does not carry the prepared hash")
	}

	// The action: verify_email, 24 hours, targeting the registered address.
	action := got.Verification.Action
	if action.Purpose != auth.ActionVerifyEmail {
		t.Errorf("purpose = %q, want verify_email", action.Purpose)
	}
	if action.ExpiresAtMs != now+day {
		t.Errorf("expires_at_ms = %d, want %d (24h after %d)", action.ExpiresAtMs, now+day, now)
	}
	if action.Target == nil || action.Target.Key != "new.operator@example.com" {
		t.Errorf("target = %+v, want the registered address", action.Target)
	}
	if n := countRegistrationRows(t, j, `SELECT count(*) FROM account_actions WHERE user_id = ?`,
		string(write.UserID)); n != 1 {
		t.Errorf("wrote %d actions, want exactly 1", n)
	}
	// Only the digest is stored: a copy of journal.db authorizes nothing.
	if n := countRegistrationRows(t, j, `SELECT count(*) FROM account_actions WHERE token_hash = ?`,
		string(got.Verification.Token.Hash())); n != 1 {
		t.Error("the stored token_hash is not the digest of the issued token")
	}
	if n := countRegistrationRows(t, j, `SELECT count(*) FROM account_actions WHERE token_hash = ?`,
		string(got.Verification.Token)); n != 0 {
		t.Error("the plaintext token reached storage")
	}

	eventType, metadata, actor := eventTypeFor(t, j, string(write.UserID))
	if eventType != EventTypeAccountRegistered {
		t.Errorf("event_type = %q, want %q", eventType, EventTypeAccountRegistered)
	}
	if actor != string(write.UserID) {
		t.Errorf("actor_user_id = %q, want the registering Account", actor)
	}
	for _, leaked := range []string{"new.operator@example.com", "New.Operator@Example.com",
		string(write.Hash), string(got.Verification.Token)} {
		if strings.Contains(metadata, leaked) {
			t.Errorf("event metadata %q carries %q", metadata, leaked)
		}
	}
}

// TestRegisterIsAtomic proves the four writes are one transaction: a failure
// at the action boundary leaves no Account, no credential, and no event
// behind.
func TestRegisterIsAtomic(t *testing.T) {
	for _, stage := range issueActionStages {
		t.Run(string(stage), func(t *testing.T) {
			j := newTestJournal(t)
			write := registrationWrite(t, "rollback@example.com", "Rollback", 1)

			failure := errors.New("injected registration failure")
			actionStageHook = func(reached actionStage) error {
				if reached == stage {
					return failure
				}
				return nil
			}
			t.Cleanup(func() { actionStageHook = nil })

			if _, err := j.Accounts().Register(context.Background(), write); !errors.Is(err, failure) {
				t.Fatalf("Register = %v, want the injected failure", err)
			}
			for _, q := range []string{
				`SELECT count(*) FROM users`,
				`SELECT count(*) FROM password_credentials`,
				`SELECT count(*) FROM account_actions`,
				`SELECT count(*) FROM security_events`,
			} {
				if n := countRegistrationRows(t, j, q); n != 0 {
					t.Errorf("%s = %d after a rolled-back registration, want 0", q, n)
				}
			}
		})
	}
}

// TestRegisterStorageFailureIsTypedAndRedacted provokes a real driver error
// -- not an injected one -- by removing a table the transaction writes to,
// and proves what reaches the caller names the failing step and nothing else.
func TestRegisterStorageFailureIsTypedAndRedacted(t *testing.T) {
	j := newTestJournal(t)
	if _, err := j.db.Exec(`DROP TABLE password_credentials`); err != nil {
		t.Fatalf("drop password_credentials: %v", err)
	}

	_, err := j.Accounts().Register(context.Background(), registrationWrite(t, "operator@example.com", "Operator", 1))
	var storage *StorageError
	if !errors.As(err, &storage) {
		t.Fatalf("error = %#v, want a *StorageError", err)
	}
	if storage.Op != StorageOpStoreCredential {
		t.Errorf("Op = %q, want %q", storage.Op, StorageOpStoreCredential)
	}
	assertRedacted(t, err.Error())
	// The failing write must take the account row with it.
	if n := countRegistrationRows(t, j, `SELECT count(*) FROM users`); n != 0 {
		t.Errorf("users rows = %d, want 0 after a rolled-back registration", n)
	}
}

func TestRegisterRefusesAnIncompletePreparedWrite(t *testing.T) {
	j := newTestJournal(t)
	complete := registrationWrite(t, "incomplete@example.com", "Incomplete", 1)
	for name, mut := range map[string]func(*accounts.RegistrationWrite){
		"no account id":   func(w *accounts.RegistrationWrite) { w.UserID = "" },
		"no display name": func(w *accounts.RegistrationWrite) { w.DisplayName = "" },
		"no hash":         func(w *accounts.RegistrationWrite) { w.Hash = "" },
		"no address":      func(w *accounts.RegistrationWrite) { w.Email = auth.NormalizedEmail{} },
	} {
		t.Run(name, func(t *testing.T) {
			write := complete
			mut(&write)
			if _, err := j.Accounts().Register(context.Background(), write); !errors.Is(err, ErrRegistrationIncomplete) {
				t.Fatalf("Register = %v, want ErrRegistrationIncomplete", err)
			}
		})
	}
	t.Run("negative clock", func(t *testing.T) {
		write := complete
		write.NowMS = -1
		if _, err := j.Accounts().Register(context.Background(), write); !errors.Is(err, ErrActionTimeOutOfRange) {
			t.Fatalf("Register = %v, want ErrActionTimeOutOfRange", err)
		}
	})
}

// -- a retry against an address somebody already holds ----------------------

// TestRegisterResendsForAPendingAccountWithoutChangingIt is criterion 3's
// registration half together with criterion 2's "never overwrites": a retry
// for a pending Account supersedes its older verification, issues a fresh
// one, and leaves every stored fact about that Account alone.
func TestRegisterResendsForAPendingAccountWithoutChangingIt(t *testing.T) {
	j := newTestJournal(t)
	const now = int64(1_700_000_000_000)
	first := registrationWrite(t, "Retry@Example.com", "First Label", now)
	created, err := j.Accounts().Register(context.Background(), first)
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	before := readAccountState(t, j, string(first.UserID))

	// A second submission of the same address with a different password and a
	// different label, an hour later.
	retry, err := accounts.ValidateRegistration(accounts.RegistrationRequest{
		Email: "retry@example.COM", Password: "a completely different secret", DisplayName: "Impostor",
	})
	if err != nil {
		t.Fatalf("ValidateRegistration: %v", err)
	}
	second, err := retry.Prepare(now + 3_600_000)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	got, err := j.Accounts().Register(context.Background(), second)
	if err != nil {
		t.Fatalf("Register (retry): %v", err)
	}
	if got.Outcome != RegistrationResent {
		t.Fatalf("Outcome = %v, want resent", got.Outcome)
	}
	if got.Verification == nil {
		t.Fatal("a resent registration issued no verification action")
	}
	if got.Verification.UserID != first.UserID {
		t.Errorf("the fresh action belongs to %q, want the existing Account %q",
			got.Verification.UserID, first.UserID)
	}
	if got.Address != before.email {
		t.Errorf("Address = %q, want the stored authoritative address %q", got.Address, before.email)
	}
	if got.Verification.Target == nil || got.Verification.Target.Display != before.email {
		t.Errorf("target = %+v, want the stored address %q", got.Verification.Target, before.email)
	}
	if got.Verification.ExpiresAtMs != second.NowMS+day {
		t.Errorf("expires_at_ms = %d, want a fresh 24 hours from %d",
			got.Verification.ExpiresAtMs, second.NowMS)
	}

	// Nothing about the Account moved, including its updated_at_ms.
	if after := readAccountState(t, j, string(first.UserID)); after != before {
		t.Errorf("the retry changed the existing Account:\n got %+v\nwant %+v", after, before)
	}
	if n := countRegistrationRows(t, j, `SELECT count(*) FROM users`); n != 1 {
		t.Errorf("%d users rows, want 1: the retry created a second Account", n)
	}
	if string(second.UserID) == string(first.UserID) {
		t.Fatal("the test prepared the same Account id twice")
	}

	// The first link is dead and the second is live: supersession happened.
	actions := j.AccountActions()
	if _, err := actions.Redeem(context.Background(), auth.ActionVerifyEmail,
		string(created.Verification.Token), second.NowMS+1, ConsumeOnly{}); !errors.Is(err, ErrInvalidAction) {
		t.Errorf("the superseded first token redeemed: %v", err)
	}
	if _, err := actions.Redeem(context.Background(), auth.ActionVerifyEmail,
		string(got.Verification.Token), second.NowMS+1, ConsumeOnly{}); err != nil {
		t.Errorf("the fresh token did not redeem: %v", err)
	}

	eventTypes := map[string]int{}
	rows, err := j.db.Query(`SELECT event_type FROM security_events WHERE subject_user_id = ?`,
		string(first.UserID))
	if err != nil {
		t.Fatalf("read security events: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var eventType string
		if err := rows.Scan(&eventType); err != nil {
			t.Fatalf("scan security event: %v", err)
		}
		eventTypes[eventType]++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate security events: %v", err)
	}
	want := map[string]int{EventTypeAccountRegistered: 1, EventTypeAccountVerificationRequested: 1}
	if len(eventTypes) != len(want) {
		t.Errorf("security events = %v, want %v", eventTypes, want)
	}
	for eventType, n := range want {
		if eventTypes[eventType] != n {
			t.Errorf("security events = %v, want %v", eventTypes, want)
		}
	}
}

func TestSignupBrowserResendWindow(t *testing.T) {
	j := newTestJournal(t)
	ctx := t.Context()
	write := registrationWrite(t, "pending@example.com", "Pending", 1234)
	write.ResendKey = "browser"
	if _, err := j.Accounts().Register(ctx, write); err != nil {
		t.Fatal(err)
	}
	requester := VerificationRequester{ResendKey: write.ResendKey}
	cutoff := write.NowMS + 7*day
	before, err := j.Accounts().RequestVerification(ctx, write.Email.Key, requester, cutoff-1)
	if err != nil || before.Outcome != RegistrationResent {
		t.Fatalf("one millisecond before cutoff: %v, %v", before.Outcome, err)
	}
	at, err := j.Accounts().RequestVerification(ctx, write.Email.Key, requester, cutoff)
	if err != nil || at.Outcome != RegistrationIgnored {
		t.Fatalf("at cutoff after a successful resend: %v, %v", at.Outcome, err)
	}
}

func TestCleanupKeepsASignupsResendKeyForItsWindow(t *testing.T) {
	j := newTestJournal(t)
	ctx := t.Context()
	write := registrationWrite(t, "pending@example.com", "Pending", 1234)
	write.ResendKey = "browser"
	if _, err := j.Accounts().Register(ctx, write); err != nil {
		t.Fatal(err)
	}
	cutoff := write.NowMS + 7*day
	for _, tc := range []struct{ nowMS, removed int64 }{{cutoff - 1, 0}, {cutoff, 1}} {
		counts, err := cleanupAuthenticationForTest(t, j, tc.nowMS)
		if err != nil || counts["account_actions"] != tc.removed {
			t.Errorf("cleanup at %d removed %d signup links, want %d: %v", tc.nowMS, counts["account_actions"], tc.removed, err)
		}
	}
}

func cleanupAuthenticationForTest(t *testing.T, j *Journal, nowMS int64) (counts map[string]int64, err error) {
	t.Helper()
	err = withImmediateTx(t.Context(), j.db, func(ctx context.Context, conn *sql.Conn) error {
		counts, err = cleanupAuthentication(ctx, conn, nowMS, true)
		return err
	})
	return counts, err
}

func TestSignupBrowserRetryActivatesItsLatestPassword(t *testing.T) {
	j := newTestJournal(t)
	ctx := t.Context()
	first := registrationWrite(t, "owner@example.com", "Owner", 1000)
	first.ResendKey = "browser"
	if _, err := j.Accounts().Register(ctx, first); err != nil {
		t.Fatal(err)
	}
	retry := first
	retry.Hash, retry.NowMS = "second", 2000
	refused, err := j.Accounts().Register(ctx, retry)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.AccountActions().WithdrawUndelivered(ctx, refused.Verification.Action, 3000); err != nil {
		t.Fatal(err)
	}
	resent, err := j.Accounts().RequestVerification(ctx, first.Email.Key, VerificationRequester{ResendKey: "browser"}, day+5000)
	if err != nil || resent.Verification == nil {
		t.Fatalf("resend after a refused retry: %v", err)
	}
	if _, err := j.AccountActions().Redeem(ctx, auth.ActionVerifyEmail, string(resent.Verification.Token), day+6000, ActivateVerifiedAccount{}); err != nil {
		t.Fatal(err)
	}
	if got := passwordHash(t, j, first.UserID); got != "second" {
		t.Fatalf("activated password = %q, want the browser's latest signup", got)
	}
}

// Whoever opens the mail owns the address, but once two browsers have signed
// up for it no link shows which of their passwords the owner knows.
func TestCompetingSignupsNeedAPasswordFromTheMailbox(t *testing.T) {
	for name, lastLink := range map[string]func(t *testing.T, j *Journal, first, second Registration, id auth.UserID, key string) IssuedAction{
		"the later signup's link": func(_ *testing.T, _ *Journal, _, second Registration, _ auth.UserID, _ string) IssuedAction {
			return *second.Verification
		},
		"the first link, restored when the later mail is refused": func(t *testing.T, j *Journal, first, second Registration, _ auth.UserID, _ string) IssuedAction {
			if err := j.AccountActions().WithdrawUndelivered(t.Context(), second.Verification.Action, 3000); err != nil {
				t.Fatal(err)
			}
			return *first.Verification
		},
		"a resend from the first browser": func(t *testing.T, j *Journal, _, _ Registration, _ auth.UserID, key string) IssuedAction {
			return mustResend(t, j, key, VerificationRequester{ResendKey: "first"}, 3000)
		},
		"a resend from the first registrant's session": func(t *testing.T, j *Journal, _, _ Registration, id auth.UserID, key string) IssuedAction {
			return mustResend(t, j, key, VerificationRequester{UserID: id}, 3000)
		},
		"the first browser signing up again after expired links were cleaned up": func(t *testing.T, j *Journal, _, _ Registration, id auth.UserID, key string) IssuedAction {
			if _, err := j.db.Exec(`DELETE FROM account_actions WHERE user_id = ?`, string(id)); err != nil {
				t.Fatal(err)
			}
			again := registrationWrite(t, key, "Again", 3000)
			again.ResendKey = "first"
			if _, err := j.Accounts().Register(t.Context(), again); err != nil {
				t.Fatal(err)
			}
			again.NowMS = 3100
			got, err := j.Accounts().Register(t.Context(), again)
			if err != nil {
				t.Fatal(err)
			}
			return *got.Verification
		},
	} {
		t.Run(name, func(t *testing.T) {
			j := newTestJournal(t)
			ctx := t.Context()
			write := registrationWrite(t, "owner@example.com", "First", 1000)
			write.ResendKey = "first"
			first, err := j.Accounts().Register(ctx, write)
			if err != nil {
				t.Fatal(err)
			}
			other := registrationWrite(t, "owner@example.com", "Second", 2000)
			other.ResendKey, other.Hash = "second", "second"
			second, err := j.Accounts().Register(ctx, other)
			if err != nil {
				t.Fatal(err)
			}
			link := lastLink(t, j, first, second, write.UserID, write.Email.Key)

			redeem := func(m ActivateVerifiedAccount) error {
				_, err := j.AccountActions().Redeem(ctx, auth.ActionVerifyEmail, string(link.Token), 4000, m)
				return err
			}
			if err := redeem(ActivateVerifiedAccount{}); !errors.Is(err, ErrActivationPasswordRequired) {
				t.Fatalf("activation without a password = %v, want ErrActivationPasswordRequired", err)
			}
			if err := redeem(ActivateVerifiedAccount{Hash: "chosen"}); err != nil {
				t.Fatalf("the refusal spent the link: %v", err)
			}
			if got := passwordHash(t, j, write.UserID); got != "chosen" {
				t.Errorf("activated password = %q, want the one chosen from the mailbox", got)
			}
		})
	}
}

func mustResend(t *testing.T, j *Journal, emailKey string, requester VerificationRequester, nowMS int64) IssuedAction {
	t.Helper()
	got, err := j.Accounts().RequestVerification(t.Context(), emailKey, requester, nowMS)
	if err != nil || got.Verification == nil {
		t.Fatalf("resend = %v, %v", got.Outcome, err)
	}
	return *got.Verification
}

// TestRegisterIgnoresAnAddressAnIneligibleAccountHolds is criterion 3's other
// half: active, deactivated, and disabled Accounts are indistinguishable from
// each other and unchanged, and no action is minted for any of them.
func TestRegisterIgnoresAnAddressAnIneligibleAccountHolds(t *testing.T) {
	for _, status := range []string{"active", "deactivated", "disabled"} {
		t.Run(status, func(t *testing.T) {
			j := newTestJournal(t)
			const existing = "held@example.com"
			seedUser(t, j, "held-1", existing, "Holder", status, "user", 1)
			before := readAccountState(t, j, "held-1")

			write := registrationWrite(t, existing, "Impostor", 2_000)
			got, err := j.Accounts().Register(context.Background(), write)
			if err != nil {
				t.Fatalf("Register: %v", err)
			}
			if got.Outcome != RegistrationIgnored {
				t.Fatalf("Outcome = %v, want ignored", got.Outcome)
			}
			if got.Verification != nil || got.Address != "" {
				t.Errorf("an ignored registration disclosed %+v", got)
			}
			if after := readAccountState(t, j, "held-1"); after != before {
				t.Errorf("the registration changed the existing Account:\n got %+v\nwant %+v", after, before)
			}
			for _, q := range []string{
				`SELECT count(*) FROM account_actions`,
				`SELECT count(*) FROM security_events`,
			} {
				if n := countRegistrationRows(t, j, q); n != 0 {
					t.Errorf("%s = %d, want 0: an ignored registration wrote nothing", q, n)
				}
			}
			if n := countRegistrationRows(t, j, `SELECT count(*) FROM users`); n != 1 {
				t.Errorf("%d users rows, want 1", n)
			}
		})
	}
}

// TestRegisterIgnoresAnAddressTheAdministratorHolds proves criterion 8's
// registration half: a pending administrator is reached by exactly the
// same branches as anybody else. Its Account is pending until it verifies, so
// a registration naming its address resends -- it does not overwrite the
// administrator's credential, and it does not create a second Account.
func TestRegisterTreatsThePendingAdministratorLikeAnyPendingAccount(t *testing.T) {
	j := newTestJournal(t)
	const adminEmail = "operator@example.com"
	seedUser(t, j, "admin-1", adminEmail, "Operator", "pending", "admin", 1)
	before := readAccountState(t, j, "admin-1")

	write := registrationWrite(t, adminEmail, "Impostor", 5_000)
	got, err := j.Accounts().Register(context.Background(), write)
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if got.Outcome != RegistrationResent {
		t.Fatalf("Outcome = %v, want resent", got.Outcome)
	}
	if got.Verification.UserID != "admin-1" {
		t.Errorf("the action belongs to %q, want the administrator", got.Verification.UserID)
	}
	after := readAccountState(t, j, "admin-1")
	if after != before {
		t.Errorf("the registration changed the administrator:\n got %+v\nwant %+v", after, before)
	}
	if after.role != string(auth.RoleAdmin) {
		t.Errorf("role = %q, want admin: a registration must not demote", after.role)
	}
}

// -- the standalone resend --------------------------------------------------

// TestRequestVerificationResendsForAPendingAccountWithoutChangingIt is
// criterion 3's verification-request half: a fresh 24-hour action that
// supersedes the older one, and an Account nothing else touched.
func TestRequestVerificationResendsForAPendingAccountWithoutChangingIt(t *testing.T) {
	j := newTestJournal(t)
	const now = int64(1_700_000_000_000)
	write := registrationWrite(t, "Resend@Example.com", "Resend Person", now)
	created, err := j.Accounts().Register(context.Background(), write)
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	before := readAccountState(t, j, string(write.UserID))

	const later = now + 3_600_000
	got, err := j.Accounts().RequestVerification(context.Background(), write.Email.Key, VerificationRequester{UserID: write.UserID}, later)
	if err != nil {
		t.Fatalf("RequestVerification: %v", err)
	}
	if got.Outcome != RegistrationResent {
		t.Fatalf("Outcome = %v, want resent", got.Outcome)
	}
	if got.Verification == nil {
		t.Fatal("a resend issued no verification action")
	}
	if got.Verification.UserID != write.UserID {
		t.Errorf("the fresh action belongs to %q, want the pending Account %q",
			got.Verification.UserID, write.UserID)
	}
	if got.Verification.Purpose != auth.ActionVerifyEmail {
		t.Errorf("purpose = %q, want %q", got.Verification.Purpose, auth.ActionVerifyEmail)
	}
	if got.Verification.ExpiresAtMs != later+day {
		t.Errorf("expires_at_ms = %d, want a fresh 24 hours from %d", got.Verification.ExpiresAtMs, later)
	}
	// The address the message goes to is the stored one, read back out of the
	// transaction rather than echoed from the key that was submitted.
	if got.Address != before.email {
		t.Errorf("Address = %q, want the stored authoritative address %q", got.Address, before.email)
	}
	if got.Verification.Target == nil || got.Verification.Target.Display != before.email {
		t.Errorf("target = %+v, want the stored address %q", got.Verification.Target, before.email)
	}

	if after := readAccountState(t, j, string(write.UserID)); after != before {
		t.Errorf("the resend changed the Account:\n got %+v\nwant %+v", after, before)
	}

	// The first link is dead and the second is live.
	actions := j.AccountActions()
	if _, err := actions.Redeem(context.Background(), auth.ActionVerifyEmail,
		string(created.Verification.Token), later+1, ConsumeOnly{}); !errors.Is(err, ErrInvalidAction) {
		t.Errorf("the superseded first token redeemed: %v", err)
	}
	if _, err := actions.Redeem(context.Background(), auth.ActionVerifyEmail,
		string(got.Verification.Token), later+1, ConsumeOnly{}); err != nil {
		t.Errorf("the fresh token did not redeem: %v", err)
	}

	// The resend is recorded as its own source, so an audit trail can tell
	// which endpoint asked.
	if n := countRegistrationRows(t, j, `SELECT count(*) FROM security_events
		WHERE subject_user_id = ? AND event_type = ? AND metadata_json LIKE '%"verification_request"%'`,
		string(write.UserID), EventTypeAccountVerificationRequested); n != 1 {
		t.Errorf("verification_request events = %d, want 1", n)
	}
	if n := countRegistrationRows(t, j, `SELECT count(*) FROM security_events
		WHERE subject_user_id = ? AND event_type = ?`,
		string(write.UserID), EventTypeAccountRegistered); n != 1 {
		t.Errorf("the resend disturbed the original registration event")
	}
}

// TestRequestVerificationWritesNothingForAnyOtherAddress is criterion 3's
// other half for this route: an address nobody holds and an address an
// active, deactivated, or disabled Account holds are one outcome, and none of
// them writes anything at all.
func TestRequestVerificationWritesNothingForAnyOtherAddress(t *testing.T) {
	for _, status := range []string{"active", "deactivated", "disabled"} {
		t.Run(status, func(t *testing.T) {
			j := newTestJournal(t)
			const held = "held@example.com"
			seedUser(t, j, "held-1", held, "Holder", status, "user", 1)
			before := readAccountState(t, j, "held-1")

			got, err := j.Accounts().RequestVerification(context.Background(), held, VerificationRequester{UserID: "held-1"}, 2_000)
			if err != nil {
				t.Fatalf("RequestVerification: %v", err)
			}
			if got.Outcome != RegistrationIgnored {
				t.Fatalf("Outcome = %v, want ignored", got.Outcome)
			}
			if got.Verification != nil || got.Address != "" {
				t.Errorf("an ignored verification request disclosed %+v", got)
			}
			if after := readAccountState(t, j, "held-1"); after != before {
				t.Errorf("the request changed the Account:\n got %+v\nwant %+v", after, before)
			}
			for _, q := range []string{
				`SELECT count(*) FROM account_actions`,
				`SELECT count(*) FROM security_events`,
			} {
				if n := countRegistrationRows(t, j, q); n != 0 {
					t.Errorf("%s = %d, want 0: an ignored request wrote nothing", q, n)
				}
			}
		})
	}

	t.Run("absent", func(t *testing.T) {
		j := newTestJournal(t)
		got, err := j.Accounts().RequestVerification(context.Background(), "nobody@example.com", VerificationRequester{}, 2_000)
		if err != nil {
			t.Fatalf("RequestVerification: %v", err)
		}
		if got.Outcome != RegistrationIgnored {
			t.Fatalf("Outcome = %v, want ignored", got.Outcome)
		}
		if got.Verification != nil || got.Address != "" {
			t.Errorf("an address nobody holds disclosed %+v", got)
		}
		// In particular no Account: a verification proves control of an
		// address an Account already claimed, and there is none to claim it.
		for _, q := range []string{
			`SELECT count(*) FROM users`,
			`SELECT count(*) FROM account_actions`,
			`SELECT count(*) FROM security_events`,
		} {
			if n := countRegistrationRows(t, j, q); n != 0 {
				t.Errorf("%s = %d, want 0: a verification request creates nothing", q, n)
			}
		}
	})
}

// TestRequestVerificationTreatsThePendingAdministratorLikeAnyPendingAccount
// is criterion 8's resend half: a pending administrator reaches the same
// branch as anybody else, with no privileged token and no bypass.
func TestRequestVerificationTreatsThePendingAdministratorLikeAnyPendingAccount(t *testing.T) {
	j := newTestJournal(t)
	const adminEmail = "operator@example.com"
	seedUser(t, j, "admin-1", adminEmail, "Operator", "pending", "admin", 1)
	before := readAccountState(t, j, "admin-1")

	got, err := j.Accounts().RequestVerification(context.Background(), adminEmail, VerificationRequester{UserID: "admin-1"}, 5_000)
	if err != nil {
		t.Fatalf("RequestVerification: %v", err)
	}
	if got.Outcome != RegistrationResent {
		t.Fatalf("Outcome = %v, want resent", got.Outcome)
	}
	if got.Verification.UserID != "admin-1" {
		t.Errorf("the action belongs to %q, want the administrator", got.Verification.UserID)
	}
	if got.Verification.ExpiresAtMs != 5_000+day {
		t.Errorf("expires_at_ms = %d, want the same 24 hours everybody else gets", got.Verification.ExpiresAtMs)
	}
	after := readAccountState(t, j, "admin-1")
	if after != before {
		t.Errorf("the request changed the administrator:\n got %+v\nwant %+v", after, before)
	}
	if after.role != string(auth.RoleAdmin) {
		t.Errorf("role = %q, want admin", after.role)
	}
}

// TestRequestVerificationRefusesACallerBug pins the two refusals that name a
// mistake at the call site rather than a submitter's attempt: an empty
// lookup key carries no identity, and a negative clock reading is not a
// clock reading.
func TestRequestVerificationRefusesACallerBug(t *testing.T) {
	j := newTestJournal(t)
	if _, err := j.Accounts().RequestVerification(context.Background(), "   ", VerificationRequester{}, 1_000); !errors.Is(err, ErrRegistrationIncomplete) {
		t.Errorf("an empty address key = %v, want ErrRegistrationIncomplete", err)
	}
	if _, err := j.Accounts().RequestVerification(context.Background(), "a@example.com", VerificationRequester{}, -1); !errors.Is(err, ErrActionTimeOutOfRange) {
		t.Errorf("a negative clock reading = %v, want ErrActionTimeOutOfRange", err)
	}
}

func TestSignedInResendKeepsPendingPassword(t *testing.T) {
	j := newTestJournal(t)
	ctx := t.Context()
	first := registrationWrite(t, "owner@example.com", "Owner", 1000)
	first.ResendKey = "browser"
	if _, err := j.Accounts().Register(ctx, first); err != nil {
		t.Fatal(err)
	}
	retry := first
	retry.Hash, retry.NowMS = "second", 2000
	if _, err := j.Accounts().Register(ctx, retry); err != nil {
		t.Fatal(err)
	}
	requester := VerificationRequester{UserID: first.UserID, ResendKey: first.ResendKey}
	resent, err := j.Accounts().RequestVerification(ctx, first.Email.Key, requester, 3000)
	if err != nil || resent.Verification == nil {
		t.Fatalf("expected signed-in resend, err = %v", err)
	}
	if _, err := j.AccountActions().Redeem(ctx, auth.ActionVerifyEmail, string(resent.Verification.Token), 4000, ActivateVerifiedAccount{}); err != nil {
		t.Fatal(err)
	}
	credential, err := j.Accounts().LookupCredentialByUserID(first.UserID)
	if err != nil || credential == nil || credential.Hash != first.Hash {
		t.Fatalf("signed-in resend failed to preserve the pending password, err = %v", err)
	}
}
