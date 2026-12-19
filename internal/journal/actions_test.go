package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

var expectedActionColumns = map[string][]columnSpec{
	"account_actions": {
		{"action_id", "TEXT", 1, 1},
		{"user_id", "TEXT", 1, 0},
		{"token_hash", "TEXT", 1, 0},
		{"purpose", "TEXT", 1, 0},
		{"target_email", "TEXT", 0, 0},
		{"target_email_key", "TEXT", 0, 0},
		{"created_at_ms", "INTEGER", 1, 0},
		{"expires_at_ms", "INTEGER", 1, 0},
		{"consumed_at_ms", "INTEGER", 0, 0},
		{"superseded_by_action_id", "TEXT", 0, 0},
		{"delivery_state", "TEXT", 1, 0},
	},
}

var expectedActionForeignKeys = map[string][]foreignKeySpec{
	"account_actions": {
		{"users", "user_id", "user_id", "CASCADE"},
	},
}

const day = int64(24 * 60 * 60 * 1000)

const halfHour = int64(30 * 60 * 1000)

// verifyTarget is the address a verify_email or change_email action names.
func verifyTarget(t *testing.T, raw string) *auth.NormalizedEmail {
	t.Helper()
	email, err := auth.NormalizeEmail(raw)
	if err != nil {
		t.Fatalf("NormalizeEmail(%q): %v", raw, err)
	}
	return &email
}

// mustIssue issues one action and fails the test if it could not.
func mustIssue(t *testing.T, actions *AccountActions, req NewAction) IssuedAction {
	t.Helper()
	issued, err := actions.Issue(context.Background(), req)
	if err != nil {
		t.Fatalf("Issue(%s for %s): %v", req.Purpose, req.UserID, err)
	}
	return issued
}

func TestBrowserBoundActionIssueAfterSignOut(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "before@example.com", "Owner", "active", "user", 1)
	const sessionHash = "email-change-session"
	seedSession(t, j, "u1", sessionHash, 1_000, 10_000)
	ctx := context.Background()
	if err := j.Accounts().SignOutEverywhere(ctx, SignOut{
		UserID: "u1", BrowserSessionHash: sessionHash, NowMs: 2_000,
	}); err != nil {
		t.Fatalf("SignOutEverywhere: %v", err)
	}

	issued, err := j.AccountActions().IssueForBrowser(ctx, NewAction{
		UserID: "u1", Purpose: auth.ActionChangeEmail,
		Target: verifyTarget(t, "after@example.com"), NowMs: 2_001,
	}, sessionHash)
	if !errors.Is(err, ErrSessionRevoked) || issued.Token != "" {
		t.Fatalf("Issue after sign-out = (%v, %v), want ErrSessionRevoked and no token", issued, err)
	}
	if got := refreshRows(t, j, `SELECT count(*) FROM account_actions WHERE user_id = 'u1' AND purpose = 'change_email' AND consumed_at_ms IS NULL AND expires_at_ms > 2001`); got != 0 {
		t.Errorf("live email-change actions after sign-out and refused issue = %d, want 0", got)
	}
}

// -- schema -----------------------------------------------------------------

func TestFreshSchemaAccountActionConstraints(t *testing.T) {
	j := newTestJournal(t)
	for table, wantColumns := range expectedActionColumns {
		gotColumns := tableColumns(t, j.db.DB, table)
		if !slices.Equal(gotColumns, wantColumns) {
			t.Errorf("%s columns = %+v, want %+v", table, gotColumns, wantColumns)
		}
		gotForeignKeys := tableForeignKeys(t, j.db.DB, table)
		wantForeignKeys := append([]foreignKeySpec(nil), expectedActionForeignKeys[table]...)
		sortForeignKeys(gotForeignKeys)
		sortForeignKeys(wantForeignKeys)
		if !slices.Equal(gotForeignKeys, wantForeignKeys) {
			t.Errorf("%s foreign keys = %+v, want %+v", table, gotForeignKeys, wantForeignKeys)
		}
	}
	want := []string{"user_id", "purpose", "expires_at_ms"}
	if got := indexColumns(t, j.db.DB, "account_actions_user_purpose_expiry"); !slices.Equal(got, want) {
		t.Errorf("account_actions_user_purpose_expiry columns = %v, want %v", got, want)
	}
}

// TestActionPurposeConstraintMatchesTheDeclaredVocabulary proves the database
// accepts exactly internal/auth's four purposes and nothing else, which is
// what lets that package's ActionPurposes be trusted as the closed set
// rather than as a hopeful copy of a CHECK constraint.
func TestActionPurposeConstraintMatchesTheDeclaredVocabulary(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "purpose@example.com", "Owner", "pending", "user", 1)

	for i, purpose := range auth.ActionPurposes() {
		target := "NULL, NULL"
		if purpose.RequiresTarget() {
			target = "'T@example.com', 't@example.com'"
		}
		if _, err := j.db.Exec(fmt.Sprintf(
			`INSERT INTO account_actions
			 (action_id, user_id, token_hash, purpose, target_email, target_email_key,
			  created_at_ms, expires_at_ms)
			 VALUES ('a%d', 'u1', 'h%d', '%s', %s, 1, 2)`, i, i, purpose, target),
		); err != nil {
			t.Errorf("declared purpose %q was refused by the schema: %v", purpose, err)
		}
	}

	for _, purpose := range []string{"delete_account", "VERIFY_EMAIL", "", "verify_email "} {
		if _, err := j.db.Exec(
			`INSERT INTO account_actions
			 (action_id, user_id, token_hash, purpose, created_at_ms, expires_at_ms)
			 VALUES ('x', 'u1', 'hx', ?, 1, 2)`, purpose,
		); err == nil {
			t.Errorf("undeclared purpose %q was accepted by the schema", purpose)
		}
	}
}

func TestAccountActionSchemaEnforcesItsDocumentedInvariants(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "invariants@example.com", "Owner", "pending", "user", 1)
	if _, err := j.db.Exec(
		`INSERT INTO account_actions
		 (action_id, user_id, token_hash, purpose, target_email, target_email_key, created_at_ms, expires_at_ms)
		 VALUES ('kept', 'u1', 'kept-hash', 'verify_email', 'Owner@example.com', 'owner@example.com', 10, 20)`,
	); err != nil {
		t.Fatalf("seed a valid action: %v", err)
	}

	refused := map[string]string{
		"a display target without its lookup key": `INSERT INTO account_actions
			(action_id, user_id, token_hash, purpose, target_email, created_at_ms, expires_at_ms)
			VALUES ('r1', 'u1', 'h1', 'verify_email', 'a@example.com', 1, 2)`,
		"a lookup key without its display target": `INSERT INTO account_actions
			(action_id, user_id, token_hash, purpose, target_email_key, created_at_ms, expires_at_ms)
			VALUES ('r2', 'u1', 'h2', 'verify_email', 'a@example.com', 1, 2)`,
		"a verification with no target at all": `INSERT INTO account_actions
			(action_id, user_id, token_hash, purpose, created_at_ms, expires_at_ms)
			VALUES ('r3', 'u1', 'h3', 'verify_email', 1, 2)`,
		"an email change with no target at all": `INSERT INTO account_actions
			(action_id, user_id, token_hash, purpose, created_at_ms, expires_at_ms)
			VALUES ('r4', 'u1', 'h4', 'change_email', 1, 2)`,
		"a password reset carrying a target": `INSERT INTO account_actions
			(action_id, user_id, token_hash, purpose, target_email, target_email_key, created_at_ms, expires_at_ms)
			VALUES ('r5', 'u1', 'h5', 'reset_password', 'a@example.com', 'a@example.com', 1, 2)`,
		"a reactivation carrying a target": `INSERT INTO account_actions
			(action_id, user_id, token_hash, purpose, target_email, target_email_key, created_at_ms, expires_at_ms)
			VALUES ('r6', 'u1', 'h6', 'reactivate', 'a@example.com', 'a@example.com', 1, 2)`,
		"an action that expires before it was created": `INSERT INTO account_actions
			(action_id, user_id, token_hash, purpose, created_at_ms, expires_at_ms)
			VALUES ('r7', 'u1', 'h7', 'reset_password', 10, 9)`,
		"a negative creation time": `INSERT INTO account_actions
			(action_id, user_id, token_hash, purpose, created_at_ms, expires_at_ms)
			VALUES ('r8', 'u1', 'h8', 'reset_password', -1, 2)`,
	}
	for name, statement := range refused {
		t.Run(name, func(t *testing.T) {
			if _, err := j.db.Exec(statement); err == nil {
				t.Fatal("expected the row to be refused by a CHECK constraint")
			} else if !strings.Contains(strings.ToUpper(err.Error()), "CHECK") {
				t.Errorf("expected a CHECK constraint error, got: %v", err)
			}
		})
	}

	// Redemption is single-use inside [created_at_ms, expires_at_ms), and
	// the row itself refuses a consumption time outside that interval.
	for name, statement := range map[string]string{
		"a negative consumption time": `INSERT INTO account_actions
			(action_id, user_id, token_hash, purpose, created_at_ms, expires_at_ms, consumed_at_ms)
			VALUES ('r9', 'u1', 'h9', 'reset_password', 1, 2, -1)`,
		"a consumption before creation": `INSERT INTO account_actions
			(action_id, user_id, token_hash, purpose, created_at_ms, expires_at_ms, consumed_at_ms)
			VALUES ('t1', 'u1', 't1-hash', 'reset_password', 10, 20, 9)`,
		"a consumption exactly at expiry": `INSERT INTO account_actions
			(action_id, user_id, token_hash, purpose, created_at_ms, expires_at_ms, consumed_at_ms)
			VALUES ('t2', 'u1', 't2-hash', 'reset_password', 10, 20, 20)`,
		"a consumption after expiry": `INSERT INTO account_actions
			(action_id, user_id, token_hash, purpose, created_at_ms, expires_at_ms, consumed_at_ms)
			VALUES ('t3', 'u1', 't3-hash', 'reset_password', 10, 20, 21)`,
		"an instantly ended action consumed": `INSERT INTO account_actions
			(action_id, user_id, token_hash, purpose, created_at_ms, expires_at_ms, consumed_at_ms)
			VALUES ('t4', 'u1', 't4-hash', 'reset_password', 10, 10, 10)`,
		"consuming a kept action at its expiry":       `UPDATE account_actions SET consumed_at_ms = 20 WHERE action_id = 'kept'`,
		"consuming a kept action before its creation": `UPDATE account_actions SET consumed_at_ms = 9 WHERE action_id = 'kept'`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := j.db.Exec(statement); err == nil {
				t.Fatal("expected a consumption outside the validity interval to be refused")
			} else if !strings.Contains(err.Error(), "consumed_at_ms") {
				t.Errorf("expected the validity-interval invariant, got: %v", err)
			}
		})
	}
	t.Run("ending a consumed action at or before its consumption", func(t *testing.T) {
		if _, err := j.db.Exec(`INSERT INTO account_actions
			(action_id, user_id, token_hash, purpose, created_at_ms, expires_at_ms, consumed_at_ms)
			VALUES ('used', 'u1', 'used-hash', 'reset_password', 10, 20, 10)`); err != nil {
			t.Fatalf("consumption at creation is inside the interval: %v", err)
		}
		if _, err := j.db.Exec(`UPDATE account_actions SET expires_at_ms = 10 WHERE action_id = 'used'`); err == nil {
			t.Fatal("expected collapsing the expiry onto the consumption to be refused")
		}
		if _, err := j.db.Exec(`UPDATE account_actions SET expires_at_ms = 11 WHERE action_id = 'used'`); err != nil {
			t.Fatalf("an expiry just after consumption is valid: %v", err)
		}
		if _, err := j.db.Exec(`DELETE FROM account_actions WHERE action_id = 'used'`); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("a reused token hash", func(t *testing.T) {
		if _, err := j.db.Exec(
			`INSERT INTO account_actions
			 (action_id, user_id, token_hash, purpose, created_at_ms, expires_at_ms)
			 VALUES ('dup', 'u1', 'kept-hash', 'reset_password', 1, 2)`,
		); err == nil {
			t.Fatal("expected a duplicate token_hash to be refused")
		} else if !strings.Contains(strings.ToUpper(err.Error()), "UNIQUE") {
			t.Errorf("expected a UNIQUE constraint error, got: %v", err)
		}
	})

	t.Run("an action for an account that does not exist", func(t *testing.T) {
		if _, err := j.db.Exec(
			`INSERT INTO account_actions
			 (action_id, user_id, token_hash, purpose, created_at_ms, expires_at_ms)
			 VALUES ('orphan', 'nobody', 'orphan-hash', 'reset_password', 1, 2)`,
		); err == nil {
			t.Fatal("expected an unknown owner to be refused by the foreign key")
		}
	})

	t.Run("deleting the account takes its actions", func(t *testing.T) {
		if _, err := j.db.Exec(`DELETE FROM users WHERE user_id = 'u1'`); err != nil {
			t.Fatalf("delete owning user: %v", err)
		}
		var remaining int
		if err := j.db.QueryRow(`SELECT count(*) FROM account_actions`).Scan(&remaining); err != nil {
			t.Fatalf("count account_actions: %v", err)
		}
		if remaining != 0 {
			t.Errorf("%d actions survived their owner's deletion, want 0", remaining)
		}
	})
}

// TestOpenUpgradesAV9JournalWithTheActionTable pins that a journal written
// before this table existed gains it as an ordinary connect-time upgrade,
// preserving every row it already held.
func TestIssuePersistsOnlyADigest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	j, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer j.Close()
	seedUser(t, j, "u1", "digest@example.com", "Owner", "pending", "user", 1)

	issued := mustIssue(t, j.AccountActions(), NewAction{
		UserID:  "u1",
		Purpose: auth.ActionVerifyEmail,
		Target:  verifyTarget(t, "Digest@example.com"),
		NowMs:   1_000,
	})
	if _, err := auth.ParseActionToken(string(issued.Token)); err != nil {
		t.Fatalf("issued token is not a well-formed action token: %v", err)
	}

	var storedHash, storedPurpose, targetEmail, targetKey string
	var createdAtMs, expiresAtMs int64
	var consumedAtMs sql.NullInt64
	if err := j.db.QueryRow(
		`SELECT token_hash, purpose, target_email, target_email_key,
		        created_at_ms, expires_at_ms, consumed_at_ms
		 FROM account_actions WHERE action_id = ?`, issued.ID,
	).Scan(&storedHash, &storedPurpose, &targetEmail, &targetKey,
		&createdAtMs, &expiresAtMs, &consumedAtMs); err != nil {
		t.Fatalf("read the issued action: %v", err)
	}
	if storedHash != string(issued.Token.Hash()) {
		t.Error("the stored token_hash is not the digest of the issued token")
	}
	if storedPurpose != string(auth.ActionVerifyEmail) {
		t.Errorf("stored purpose = %q, want %q", storedPurpose, auth.ActionVerifyEmail)
	}
	if targetEmail != "Digest@example.com" || targetKey != "digest@example.com" {
		t.Errorf("stored target = (%q, %q), want the normalized display and key forms", targetEmail, targetKey)
	}
	if createdAtMs != 1_000 {
		t.Errorf("created_at_ms = %d, want 1000", createdAtMs)
	}
	if expiresAtMs != 1_000+day {
		t.Errorf("expires_at_ms = %d, want %d (24 hours after creation)", expiresAtMs, 1_000+day)
	}
	if consumedAtMs.Valid {
		t.Error("a freshly issued action is already marked consumed")
	}

	for _, suffix := range []string{"", "-wal", "-shm"} {
		bytes, err := os.ReadFile(path + suffix)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatalf("read %s: %v", path+suffix, err)
		}
		if strings.Contains(string(bytes), string(issued.Token)) {
			t.Errorf("the plaintext action token is present in %s", filepath.Base(path+suffix))
		}
	}
}

func TestIssueGivesEachPurposeItsOwnLifetime(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "lifetime@example.com", "Owner", "pending", "user", 1)
	actions := j.AccountActions()

	for _, tc := range []struct {
		purpose   auth.ActionPurpose
		target    *auth.NormalizedEmail
		wantAfter int64
	}{
		{auth.ActionVerifyEmail, verifyTarget(t, "lifetime@example.com"), day},
		{auth.ActionResetPassword, nil, halfHour},
		{auth.ActionChangeEmail, verifyTarget(t, "next@example.com"), halfHour},
	} {
		t.Run(string(tc.purpose), func(t *testing.T) {
			issued := mustIssue(t, actions, NewAction{
				UserID: "u1", Purpose: tc.purpose, Target: tc.target, NowMs: 5_000,
			})
			if issued.CreatedAtMs != 5_000 {
				t.Errorf("CreatedAtMs = %d, want 5000", issued.CreatedAtMs)
			}
			if got := issued.ExpiresAtMs - issued.CreatedAtMs; got != tc.wantAfter {
				t.Errorf("lifetime = %d ms, want %d ms", got, tc.wantAfter)
			}
		})
	}
}

func TestIssueRefusesWhatItMustNotMint(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "refuse@example.com", "Owner", "pending", "user", 1)
	actions := j.AccountActions()
	target := verifyTarget(t, "refuse@example.com")

	cases := map[string]struct {
		req  NewAction
		want error
	}{
		"the reserved reactivate purpose": {
			NewAction{UserID: "u1", Purpose: auth.ActionReactivate, NowMs: 1},
			ErrActionPurposeUnsupported,
		},
		"a purpose that does not exist": {
			NewAction{UserID: "u1", Purpose: auth.ActionPurpose("delete_account"), NowMs: 1},
			ErrActionPurposeUnsupported,
		},
		"a verification with no target": {
			NewAction{UserID: "u1", Purpose: auth.ActionVerifyEmail, NowMs: 1},
			ErrActionTargetRequired,
		},
		"an email change with no target": {
			NewAction{UserID: "u1", Purpose: auth.ActionChangeEmail, NowMs: 1},
			ErrActionTargetRequired,
		},
		"a password reset carrying a target": {
			NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, Target: target, NowMs: 1},
			ErrActionTargetForbidden,
		},
		"no owner at all": {
			NewAction{Purpose: auth.ActionResetPassword, NowMs: 1},
			ErrNoOwner,
		},
		"a negative request time": {
			NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: -1},
			ErrActionTimeOutOfRange,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := actions.Issue(context.Background(), tc.req); !errors.Is(err, tc.want) {
				t.Fatalf("Issue error = %v, want %v", err, tc.want)
			}
		})
	}

	var stored int
	if err := j.db.QueryRow(`SELECT count(*) FROM account_actions`).Scan(&stored); err != nil {
		t.Fatalf("count account_actions: %v", err)
	}
	if stored != 0 {
		t.Errorf("%d actions were written by refused requests, want 0", stored)
	}
}

func TestIssueRefusesAnAccountThatDoesNotExist(t *testing.T) {
	j := newTestJournal(t)
	_, err := j.AccountActions().Issue(context.Background(), NewAction{
		UserID: "nobody", Purpose: auth.ActionResetPassword, NowMs: 1,
	})
	if !errors.Is(err, ErrNoSuchAccount) {
		t.Fatalf("Issue error = %v, want ErrNoSuchAccount from the owner foreign key", err)
	}
}

// The schema refuses expires_at_ms < created_at_ms, so a
// supersession or revocation timestamped before the action it ends would
// abort its whole transaction -- a resend failing outright because two
// clock readings disagreed. It must end the old action instead.
func TestEndingAnActionSurvivesAClockThatMovedBackwards(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "skew@example.com", "Owner", "pending", "user", 1)
	actions := j.AccountActions()
	ctx := context.Background()

	fromTheFuture := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 10_000})

	replacement, err := actions.Issue(ctx, NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 9_000})
	if err != nil {
		t.Fatalf("Issue with a clock behind an existing action: %v", err)
	}
	if err := actions.RevokeAll(ctx, "u1", 8_000); err != nil {
		t.Fatalf("RevokeAll with a clock behind an existing action: %v", err)
	}

	for name, id := range map[string]string{
		"the superseded action": fromTheFuture.ID,
		"the replacement":       replacement.ID,
	} {
		var createdAtMs, expiresAtMs int64
		if err := j.db.QueryRow(
			`SELECT created_at_ms, expires_at_ms FROM account_actions WHERE action_id = ?`, id,
		).Scan(&createdAtMs, &expiresAtMs); err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if expiresAtMs != createdAtMs {
			t.Errorf("%s expires_at_ms = %d, want it clamped to its own creation time %d",
				name, expiresAtMs, createdAtMs)
		}
	}

	for name, ended := range map[string]struct {
		action   IssuedAction
		redeemAt int64
	}{
		"the superseded action": {fromTheFuture, 9_001},
		"the revoked action":    {replacement, 8_001},
	} {
		if _, err := actions.Redeem(ctx, ended.action.Purpose, string(ended.action.Token), ended.redeemAt, ConsumeOnly{}); !errors.Is(err, ErrInvalidAction) {
			t.Errorf("%s survived a clock-regressed end: error = %v, want ErrInvalidAction", name, err)
		}
	}
}

// TestIssueSupersedesOlderActionsOfTheSamePurpose covers the whole
// supersession rule in one place, because every clause of it is about what
// is NOT superseded: another purpose, another Account, and an action a
// bearer already redeemed.
func TestIssueSupersedesOlderActionsOfTheSamePurpose(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "super@example.com", "Owner", "pending", "user", 1)
	seedUser(t, j, "u2", "other@example.com", "Other", "pending", "user", 1)
	actions := j.AccountActions()
	ctx := context.Background()

	first := mustIssue(t, actions, NewAction{
		UserID: "u1", Purpose: auth.ActionChangeEmail,
		Target: verifyTarget(t, "first@example.com"), NowMs: 1_000,
	})
	otherPurpose := mustIssue(t, actions, NewAction{
		UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 1_000,
	})
	otherAccount := mustIssue(t, actions, NewAction{
		UserID: "u2", Purpose: auth.ActionChangeEmail,
		Target: verifyTarget(t, "first@example.com"), NowMs: 1_000,
	})

	// A different target on purpose: email-change supersession is by
	// Account and purpose, never by the address being proposed.
	second := mustIssue(t, actions, NewAction{
		UserID: "u1", Purpose: auth.ActionChangeEmail,
		Target: verifyTarget(t, "second@example.com"), NowMs: 2_000,
	})

	if _, err := actions.Redeem(ctx, auth.ActionChangeEmail, string(first.Token), 2_000, ConsumeOnly{}); !errors.Is(err, ErrInvalidAction) {
		t.Errorf("redeeming the superseded action: error = %v, want ErrInvalidAction", err)
	}
	for name, live := range map[string]IssuedAction{
		"the replacement":                    second,
		"the same Account's other purpose":   otherPurpose,
		"another Account's same-purpose one": otherAccount,
	} {
		purpose := live.Purpose
		if _, err := actions.Redeem(ctx, purpose, string(live.Token), 2_000, ConsumeOnly{}); err != nil {
			t.Errorf("%s should still be redeemable: %v", name, err)
		}
	}

	// A consumed action is not "superseded" into a second life, and issuing
	// a replacement must not disturb its consumption record.
	var consumedAtMs sql.NullInt64
	if err := j.db.QueryRow(
		`SELECT consumed_at_ms FROM account_actions WHERE action_id = ?`, second.ID,
	).Scan(&consumedAtMs); err != nil {
		t.Fatalf("read the redeemed replacement: %v", err)
	}
	if !consumedAtMs.Valid || consumedAtMs.Int64 != 2_000 {
		t.Errorf("consumed_at_ms = %v, want 2000", consumedAtMs)
	}
	third := mustIssue(t, actions, NewAction{
		UserID: "u1", Purpose: auth.ActionChangeEmail,
		Target: verifyTarget(t, "third@example.com"), NowMs: 3_000,
	})
	if err := j.db.QueryRow(
		`SELECT consumed_at_ms FROM account_actions WHERE action_id = ?`, second.ID,
	).Scan(&consumedAtMs); err != nil {
		t.Fatalf("re-read the redeemed replacement: %v", err)
	}
	if !consumedAtMs.Valid || consumedAtMs.Int64 != 2_000 {
		t.Errorf("issuing a replacement rewrote an already-consumed action's record: %v", consumedAtMs)
	}
	if _, err := actions.Redeem(ctx, auth.ActionChangeEmail, string(third.Token), 3_000, ConsumeOnly{}); err != nil {
		t.Errorf("the newest action should be redeemable: %v", err)
	}
}

// TestIssueSupersessionNeverExtendsAnActionsLife guards the one way a
// "collapse the expiry" supersession could go wrong: an action superseded
// long after it had already expired must not be handed a later expiry.
func TestIssueSupersessionNeverExtendsAnActionsLife(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "extend@example.com", "Owner", "pending", "user", 1)
	actions := j.AccountActions()

	old := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 1_000})
	mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 1_000 + 10*halfHour})

	var expiresAtMs int64
	if err := j.db.QueryRow(
		`SELECT expires_at_ms FROM account_actions WHERE action_id = ?`, old.ID,
	).Scan(&expiresAtMs); err != nil {
		t.Fatalf("read the superseded action: %v", err)
	}
	if expiresAtMs != old.ExpiresAtMs {
		t.Errorf("expires_at_ms = %d, want the original %d: supersession must never push an expiry later",
			expiresAtMs, old.ExpiresAtMs)
	}
}

// TestWithdrawUndeliveredRevivesWhatItSuperseded is the definite-failure
// transition: the replacement nobody received ends, and the link it
// superseded is redeemable again, exactly once, with its original expiry.
func TestWithdrawUndeliveredRevivesWhatItSuperseded(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "withdraw@example.com", "Owner", "active", "user", 1)
	actions := j.AccountActions()
	ctx := context.Background()

	delivered := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 1_000})
	otherPurpose := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionVerifyEmail,
		Target: verifyTarget(t, "withdraw@example.com"), NowMs: 1_000})
	refused := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 2_000})

	if err := actions.WithdrawUndelivered(ctx, refused.Action, 2_100); err != nil {
		t.Fatalf("WithdrawUndelivered: %v", err)
	}
	if _, err := actions.Redeem(ctx, auth.ActionResetPassword, string(refused.Token), 2_200, ConsumeOnly{}); !errors.Is(err, ErrInvalidAction) {
		t.Errorf("the withdrawn replacement: error = %v, want ErrInvalidAction", err)
	}
	redeemed, err := actions.Redeem(ctx, auth.ActionResetPassword, string(delivered.Token), 2_200, ConsumeOnly{})
	if err != nil {
		t.Fatalf("the earlier delivered link after withdrawal: %v", err)
	}
	if redeemed.ExpiresAtMs != delivered.ExpiresAtMs {
		t.Errorf("revived expiry = %d, want the original %d", redeemed.ExpiresAtMs, delivered.ExpiresAtMs)
	}
	if _, err := actions.Redeem(ctx, auth.ActionResetPassword, string(delivered.Token), 2_300, ConsumeOnly{}); !errors.Is(err, ErrInvalidAction) {
		t.Errorf("a second redemption of the revived link: error = %v, want ErrInvalidAction", err)
	}
	if _, err := actions.Redeem(ctx, auth.ActionVerifyEmail, string(otherPurpose.Token), 2_300, ConsumeOnly{}); err != nil {
		t.Errorf("another purpose's link was disturbed: %v", err)
	}

	if err := actions.WithdrawUndelivered(ctx, Action{ID: refused.ID}, 2_100); !errors.Is(err, ErrNoOwner) {
		t.Errorf("WithdrawUndelivered with no owner: error = %v, want ErrNoOwner", err)
	}
}

// TestWithdrawUndeliveredRevivesOnlyItsOwnSupersession walks the later
// decisions a withdrawal must not overrule: a link an earlier delivered
// replacement superseded, a replacement a newer issue already superseded, a
// revocation, and a link that ran out of time meanwhile.
func TestWithdrawUndeliveredRevivesOnlyItsOwnSupersession(t *testing.T) {
	ctx := context.Background()
	reset := func(userID auth.UserID, nowMs int64, actions *AccountActions, t *testing.T) IssuedAction {
		return mustIssue(t, actions, NewAction{UserID: userID, Purpose: auth.ActionResetPassword, NowMs: nowMs})
	}
	redeemable := func(t *testing.T, actions *AccountActions, issued IssuedAction, nowMs int64) bool {
		t.Helper()
		_, err := actions.Redeem(ctx, auth.ActionResetPassword, string(issued.Token), nowMs, ConsumeOnly{})
		if err != nil && !errors.Is(err, ErrInvalidAction) {
			t.Fatalf("Redeem: %v", err)
		}
		return err == nil
	}

	t.Run("an earlier replacement's supersession stays", func(t *testing.T) {
		j := newTestJournal(t)
		seedUser(t, j, "u1", "chain@example.com", "Owner", "active", "user", 1)
		actions := j.AccountActions()
		oldest := reset("u1", 1_000, actions, t)
		accepted := reset("u1", 2_000, actions, t)
		refused := reset("u1", 3_000, actions, t)
		if err := actions.WithdrawUndelivered(ctx, refused.Action, 3_100); err != nil {
			t.Fatal(err)
		}
		if redeemable(t, actions, oldest, 3_200) {
			t.Error("withdrawing the newest replacement revived a link the delivered one superseded")
		}
		if !redeemable(t, actions, accepted, 3_200) {
			t.Error("the delivered replacement was not revived")
		}
	})

	t.Run("a newer issue owns the supersession", func(t *testing.T) {
		j := newTestJournal(t)
		seedUser(t, j, "u1", "newer@example.com", "Owner", "active", "user", 1)
		actions := j.AccountActions()
		oldest := reset("u1", 1_000, actions, t)
		refused := reset("u1", 2_000, actions, t)
		newest := reset("u1", 3_000, actions, t)
		if err := actions.WithdrawUndelivered(ctx, refused.Action, 3_100); err != nil {
			t.Fatal(err)
		}
		if redeemable(t, actions, oldest, 3_200) || redeemable(t, actions, refused, 3_200) {
			t.Error("a stale withdrawal revived a link a newer issue superseded")
		}
		if !redeemable(t, actions, newest, 3_200) {
			t.Error("a stale withdrawal ended the newest link")
		}
	})

	t.Run("a revocation stays", func(t *testing.T) {
		j := newTestJournal(t)
		seedUser(t, j, "u1", "revoked@example.com", "Owner", "active", "user", 1)
		actions := j.AccountActions()
		oldest := reset("u1", 1_000, actions, t)
		refused := reset("u1", 2_000, actions, t)
		if err := actions.RevokeAll(ctx, "u1", 2_500); err != nil {
			t.Fatal(err)
		}
		if err := actions.WithdrawUndelivered(ctx, refused.Action, 3_000); err != nil {
			t.Fatal(err)
		}
		if redeemable(t, actions, oldest, 3_100) {
			t.Error("a withdrawal revived a revoked link")
		}
	})

	t.Run("a link that expired meanwhile stays expired", func(t *testing.T) {
		j := newTestJournal(t)
		seedUser(t, j, "u1", "lapsed@example.com", "Owner", "active", "user", 1)
		actions := j.AccountActions()
		oldest := reset("u1", 1_000, actions, t)
		refused := reset("u1", oldest.ExpiresAtMs-1, actions, t)
		if err := actions.WithdrawUndelivered(ctx, refused.Action, oldest.ExpiresAtMs); err != nil {
			t.Fatal(err)
		}
		if redeemable(t, actions, oldest, oldest.ExpiresAtMs) {
			t.Error("a withdrawal extended a link past its original expiry")
		}
	})
}

// -- redeeming --------------------------------------------------------------

// TestRedeemTreatsEveryUnusableTokenAlike is the anti-enumeration contract:
// a submitter must not be able to tell a typo from an unknown token, a wrong
// endpoint, a stale link, a used one, or a superseded one.
func TestRedeemTreatsEveryUnusableTokenAlike(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "alike@example.com", "Owner", "pending", "user", 1)
	actions := j.AccountActions()
	ctx := context.Background()

	unknown, err := auth.NewActionToken()
	if err != nil {
		t.Fatalf("NewActionToken: %v", err)
	}
	wrongPurpose := mustIssue(t, actions, NewAction{
		UserID: "u1", Purpose: auth.ActionVerifyEmail,
		Target: verifyTarget(t, "alike@example.com"), NowMs: 1_000,
	})
	expired := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 1_000})
	consumed := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionChangeEmail,
		Target: verifyTarget(t, "next@example.com"), NowMs: 1_000})
	if _, err := actions.Redeem(ctx, auth.ActionChangeEmail, string(consumed.Token), 1_100, ConsumeOnly{}); err != nil {
		t.Fatalf("prepare a consumed action: %v", err)
	}
	superseded := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionChangeEmail,
		Target: verifyTarget(t, "later@example.com"), NowMs: 1_100})
	mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionChangeEmail,
		Target: verifyTarget(t, "latest@example.com"), NowMs: 1_200})
	revoked := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionVerifyEmail,
		Target: verifyTarget(t, "alike@example.com"), NowMs: 1_300})
	if err := actions.RevokeAll(ctx, "u1", 1_400); err != nil {
		t.Fatalf("prepare a revoked action: %v", err)
	}

	for name, tc := range map[string]struct {
		purpose   auth.ActionPurpose
		presented string
		nowMs     int64
	}{
		"an empty token":                 {auth.ActionResetPassword, "", 1_100},
		"a malformed token":              {auth.ActionResetPassword, "not-a-token", 1_100},
		"a well-formed unknown token":    {auth.ActionResetPassword, string(unknown), 1_100},
		"a token for another purpose":    {auth.ActionResetPassword, string(wrongPurpose.Token), 1_100},
		"a token past its exact expiry":  {auth.ActionResetPassword, string(expired.Token), expired.ExpiresAtMs},
		"a token somebody already used":  {auth.ActionChangeEmail, string(consumed.Token), 1_200},
		"a token a resend superseded":    {auth.ActionChangeEmail, string(superseded.Token), 1_200},
		"a token a revocation swept out": {auth.ActionVerifyEmail, string(revoked.Token), 1_400},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := actions.Redeem(ctx, tc.purpose, tc.presented, tc.nowMs, ConsumeOnly{})
			if !errors.Is(err, ErrInvalidAction) {
				t.Fatalf("Redeem error = %v, want ErrInvalidAction", err)
			}
			if got != (Action{}) {
				t.Errorf("Redeem returned %+v on failure, want the zero Action", got)
			}
			if tc.presented != "" && strings.Contains(err.Error(), tc.presented) {
				t.Errorf("the error text echoed the presented token: %q", err)
			}
		})
	}
}

func TestRedeemAcceptsATokenUpToTheInstantBeforeItExpires(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "boundary@example.com", "Owner", "pending", "user", 1)
	actions := j.AccountActions()
	ctx := context.Background()

	issued := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 1_000})
	if issued.ExpiresAtMs != 1_000+halfHour {
		t.Fatalf("ExpiresAtMs = %d, want %d", issued.ExpiresAtMs, 1_000+halfHour)
	}
	redeemed, err := actions.Redeem(ctx, auth.ActionResetPassword, string(issued.Token), issued.ExpiresAtMs-1, ConsumeOnly{})
	if err != nil {
		t.Fatalf("Redeem one millisecond before expiry: %v", err)
	}
	if redeemed.ID != issued.ID || redeemed.UserID != "u1" || redeemed.Purpose != auth.ActionResetPassword {
		t.Errorf("Redeem returned %+v, want the issued action's identity", redeemed)
	}
	if redeemed.Target != nil {
		t.Errorf("Redeem returned target %+v for a password reset, want none", redeemed.Target)
	}
}

func TestRedeemHonorsTheValidityIntervalAtItsEdges(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "edges@example.com", "Owner", "pending", "user", 1)
	actions := j.AccountActions()
	ctx := context.Background()

	consumedAt := func(id string) string {
		return dumpRows(t, j, `SELECT consumed_at_ms FROM account_actions WHERE action_id = ?`, id)
	}
	for name, tc := range map[string]struct {
		redeemAt func(IssuedAction) int64
		valid    bool
	}{
		"at creation":        {func(a IssuedAction) int64 { return a.CreatedAtMs }, true},
		"before creation":    {func(a IssuedAction) int64 { return a.CreatedAtMs - 1 }, false},
		"exactly at expiry":  {func(a IssuedAction) int64 { return a.ExpiresAtMs }, false},
		"after expiry":       {func(a IssuedAction) int64 { return a.ExpiresAtMs + 1 }, false},
		"just before expiry": {func(a IssuedAction) int64 { return a.ExpiresAtMs - 1 }, true},
	} {
		t.Run(name, func(t *testing.T) {
			issued := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 1_000})
			at := tc.redeemAt(issued)
			_, err := actions.Redeem(ctx, auth.ActionResetPassword, string(issued.Token), at, ConsumeOnly{})
			if tc.valid {
				if err != nil {
					t.Fatalf("Redeem at %d: %v", at, err)
				}
				if got := consumedAt(issued.ID); got != fmt.Sprint(at) {
					t.Errorf("consumed_at_ms = %s, want %d", got, at)
				}
				return
			}
			if !errors.Is(err, ErrInvalidAction) {
				t.Fatalf("Redeem at %d error = %v, want ErrInvalidAction", at, err)
			}
			if got := consumedAt(issued.ID); got != "<nil>" {
				t.Errorf("a refused redemption stored consumed_at_ms = %s", got)
			}
		})
	}
}

// TestWithdrawUndeliveredKeepsAConsumedActionsHistory covers a pending link
// redeemed before its transport reported refusal: collapsing its expiry onto
// the consumption would leave a row redeemed outside its own interval.
func TestWithdrawUndeliveredKeepsAConsumedActionsHistory(t *testing.T) {
	for name, withdrawAt := range map[string]int64{
		"at the consumption":     1_100,
		"behind the consumption": 1_050,
		"after the consumption":  1_200,
	} {
		t.Run(name, func(t *testing.T) {
			j := newTestJournal(t)
			seedUser(t, j, "u1", "withdrawn@example.com", "Owner", "active", "user", 1)
			actions := j.AccountActions()
			ctx := context.Background()

			issued := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 1_000})
			if _, err := actions.Redeem(ctx, auth.ActionResetPassword, string(issued.Token), 1_100, ConsumeOnly{}); err != nil {
				t.Fatalf("Redeem: %v", err)
			}
			if err := actions.WithdrawUndelivered(ctx, issued.Action, withdrawAt); err != nil {
				t.Fatalf("WithdrawUndelivered: %v", err)
			}
			want := fmt.Sprintf("refused %d 1100", issued.ExpiresAtMs)
			if got := dumpRows(t, j, `SELECT delivery_state, expires_at_ms, consumed_at_ms
				FROM account_actions WHERE action_id = ?`, issued.ID); got != want {
				t.Errorf("row = %s, want %s", got, want)
			}
		})
	}
}

func TestRedeemConsumesAnActionExactlyOnce(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "once@example.com", "Owner", "pending", "user", 1)
	actions := j.AccountActions()
	ctx := context.Background()

	issued := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 1_000})
	if _, err := actions.Redeem(ctx, auth.ActionResetPassword, string(issued.Token), 1_100, ConsumeOnly{}); err != nil {
		t.Fatalf("first redemption: %v", err)
	}
	if _, err := actions.Redeem(ctx, auth.ActionResetPassword, string(issued.Token), 1_200, ConsumeOnly{}); !errors.Is(err, ErrInvalidAction) {
		t.Fatalf("second redemption error = %v, want ErrInvalidAction", err)
	}
	var consumedAtMs int64
	if err := j.db.QueryRow(
		`SELECT consumed_at_ms FROM account_actions WHERE action_id = ?`, issued.ID,
	).Scan(&consumedAtMs); err != nil {
		t.Fatalf("read consumption time: %v", err)
	}
	if consumedAtMs != 1_100 {
		t.Errorf("consumed_at_ms = %d, want the first redemption's 1100", consumedAtMs)
	}
}

// TestRedeemAdmitsExactlyOneOfManySimultaneousBearers is the replay contract
// under real concurrency: several processes presenting the same token at the
// same moment, each on its own physical connection, and exactly one
// mutation surviving a close and reopen.
func TestRedeemAdmitsExactlyOneOfManySimultaneousBearers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	j, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	seedUser(t, j, "u1", "race@example.com", "Owner", "pending", "user", 1)
	actions := j.AccountActions()
	issued := mustIssue(t, actions, NewAction{
		UserID: "u1", Purpose: auth.ActionVerifyEmail,
		Target: verifyTarget(t, "race@example.com"), NowMs: 1_000,
	})

	const bearers = 8
	var start sync.WaitGroup
	var done sync.WaitGroup
	start.Add(1)
	results := make([]error, bearers)
	for i := 0; i < bearers; i++ {
		done.Add(1)
		go func(i int) {
			defer done.Done()
			start.Wait()
			_, results[i] = actions.Redeem(context.Background(), auth.ActionVerifyEmail,
				string(issued.Token), 1_100, ActivateVerifiedAccount{Hash: auth.EncodedHash(fmt.Sprint("winner-", i))})
		}(i)
	}
	start.Done()
	done.Wait()

	winners := 0
	winner := -1
	for i, err := range results {
		switch {
		case err == nil:
			winners++
			winner = i
		case errors.Is(err, ErrInvalidAction):
		default:
			t.Errorf("bearer %d got %v, want nil or ErrInvalidAction", i, err)
		}
	}
	if winners != 1 {
		t.Fatalf("%d of %d simultaneous bearers redeemed the token, want exactly 1", winners, bearers)
	}
	j.Close()

	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	if passwordHash(t, reopened, "u1") != fmt.Sprint("winner-", winner) {
		t.Error("password was set by a losing redemption")
	}
	var consumedAtMs int64
	var status string
	var verifiedAtMs sql.NullInt64
	if err := reopened.db.QueryRow(
		`SELECT a.consumed_at_ms, u.status, u.email_verified_at_ms
		 FROM account_actions a JOIN users u ON u.user_id = a.user_id
		 WHERE a.action_id = ?`, issued.ID,
	).Scan(&consumedAtMs, &status, &verifiedAtMs); err != nil {
		t.Fatalf("read the durable result: %v", err)
	}
	if consumedAtMs != 1_100 {
		t.Errorf("consumed_at_ms = %d after reopen, want 1100", consumedAtMs)
	}
	if status != "active" || !verifiedAtMs.Valid || verifiedAtMs.Int64 != 1_100 {
		t.Errorf("account = (%s, %v) after reopen, want an active account verified at 1100", status, verifiedAtMs)
	}
}

// -- redemption and the mutation it authorizes -------------------------------

func TestActivationPermanentlyRetiresPendingAccess(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "pending@example.com", "Owner", "pending", "user", 1)
	seedUser(t, j, "u2", "other@example.com", "Other", "pending", "user", 1)
	pending := seedSession(t, j, "u1", "pending", 1, 10_000)
	foreign := seedSession(t, j, "u2", "foreign", 1, 10_000)
	actions := j.AccountActions()
	reset := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 100})
	replacement := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 200})
	change := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionChangeEmail,
		Target: verifyTarget(t, "another@example.com"), NowMs: 300})
	other := mustIssue(t, actions, NewAction{UserID: "u2", Purpose: auth.ActionResetPassword, NowMs: 400})
	verify := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionVerifyEmail,
		Target: verifyTarget(t, "pending@example.com"), NowMs: 500})

	ctx := t.Context()
	if _, err := actions.Redeem(ctx, verify.Purpose, string(verify.Token), 1_000,
		ActivateVerifiedAccount{Hash: "verified"}); err != nil {
		t.Fatal(err)
	}
	if !sessionRevokedAtMs(t, j, pending).Valid || sessionRevokedAtMs(t, j, foreign).Valid {
		t.Fatal("only the activated Account's Browser session should be retired")
	}
	// A reset started just before activation can be waiting for the write lock.
	// A later transport failure must not expose its predecessor either.
	if _, err := actions.Redeem(ctx, replacement.Purpose, string(replacement.Token), 999,
		ReplacePasswordHash{Hash: "stale"}); !errors.Is(err, ErrInvalidAction) {
		t.Fatalf("in-flight reset after activation = %v", err)
	}
	if err := actions.WithdrawUndelivered(ctx, replacement.Action, 1_001); err != nil {
		t.Fatal(err)
	}
	for _, old := range []IssuedAction{reset, change} {
		if _, err := actions.Redeem(ctx, old.Purpose, string(old.Token), 999, ConsumeOnly{}); !errors.Is(err, ErrInvalidAction) {
			t.Errorf("pending %s after activation = %v", old.Purpose, err)
		}
	}
	if _, err := actions.Redeem(ctx, other.Purpose, string(other.Token), 1_002, ConsumeOnly{}); err != nil {
		t.Errorf("another Account's reset was revoked: %v", err)
	}
}

func TestRedeemActivatesAPendingAccountWithItsVerification(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "Verify@example.com", "Owner", "pending", "user", 1)
	actions := j.AccountActions()

	issued := mustIssue(t, actions, NewAction{
		UserID: "u1", Purpose: auth.ActionVerifyEmail,
		Target: verifyTarget(t, "Verify@example.com"), NowMs: 1_000,
	})
	if _, err := actions.Redeem(t.Context(), auth.ActionVerifyEmail,
		string(issued.Token), 1_500, ActivateVerifiedAccount{}); !errors.Is(err, ErrActionMutationIncomplete) {
		t.Fatalf("activation without a password = %v, want ErrActionMutationIncomplete", err)
	}
	if _, err := actions.Redeem(t.Context(), auth.ActionVerifyEmail,
		string(issued.Token), 1_500, ActivateVerifiedAccount{Hash: "verified"}); err != nil {
		t.Fatalf("Redeem: %v", err)
	}
	if passwordHash(t, j, "u1") != "verified" {
		t.Error("activation omitted the mailbox owner's credential")
	}

	account, err := j.Accounts().LookupUser("u1")
	if err != nil {
		t.Fatalf("LookupUser: %v", err)
	}
	if account.Status != auth.StatusActive {
		t.Errorf("status = %q, want active", account.Status)
	}
	if !account.EmailVerified {
		t.Error("the account is still unverified after redeeming its verification")
	}
	var verifiedAtMs, updatedAtMs int64
	if err := j.db.QueryRow(
		`SELECT email_verified_at_ms, updated_at_ms FROM users WHERE user_id = 'u1'`,
	).Scan(&verifiedAtMs, &updatedAtMs); err != nil {
		t.Fatalf("read verification timestamps: %v", err)
	}
	if verifiedAtMs != 1_500 || updatedAtMs != 1_500 {
		t.Errorf("(email_verified_at_ms, updated_at_ms) = (%d, %d), want both 1500", verifiedAtMs, updatedAtMs)
	}

	// ...and the same transaction recorded that it happened. Verification
	// marks the action consumed, sets email_verified_at_ms, activates,
	// touches the Account timestamp and records the success event; a
	// transition that changed an Account's status while writing nothing to
	// the audit trail would satisfy four fifths of that and look exactly like
	// success.
	var eventType, actor, subject, outcome, metadata string
	var occurredAtMs int64
	if err := j.db.QueryRow(
		`SELECT event_type, COALESCE(actor_user_id, ''), COALESCE(subject_user_id, ''),
			outcome, occurred_at_ms, metadata_json FROM security_events`,
	).Scan(&eventType, &actor, &subject, &outcome, &occurredAtMs, &metadata); err != nil {
		t.Fatalf("read the verification security event: %v", err)
	}
	if eventType != EventTypeAccountVerified {
		t.Errorf("event_type = %q, want %q", eventType, EventTypeAccountVerified)
	}
	if actor != "u1" || subject != "u1" {
		t.Errorf("(actor_user_id, subject_user_id) = (%q, %q), want the verifying Account", actor, subject)
	}
	if outcome != OutcomeSuccess {
		t.Errorf("outcome = %q, want %q", outcome, OutcomeSuccess)
	}
	if occurredAtMs != 1_500 {
		t.Errorf("occurred_at_ms = %d, want the redemption instant 1500", occurredAtMs)
	}
	if !strings.Contains(metadata, `"status":"active"`) {
		t.Errorf("metadata %q does not record the status the redemption established", metadata)
	}
	// The same allowlist every other event writer keeps: no address, no token.
	for _, leaked := range []string{"Verify@example.com", "verify@example.com", string(issued.Token)} {
		if strings.Contains(metadata, leaked) {
			t.Errorf("event metadata %q carries %q", metadata, leaked)
		}
	}
	if n := countEventsOfType(t, j, EventTypeAccountVerified); n != 1 {
		t.Errorf("wrote %d %s events, want exactly 1", n, EventTypeAccountVerified)
	}
}

// TestRedeemRollsBackConsumptionWhenTheAccountIsNoLongerEligible is the
// "rollback never leaves only one side committed" contract seen from the
// mutation's side: a precondition that fails inside the transaction must
// leave the token unconsumed, so the same generic refusal does not silently
// burn a link the Account may still need.
func TestRedeemRollsBackConsumptionWhenTheAccountIsNoLongerEligible(t *testing.T) {
	j := newTestJournal(t)
	actions := j.AccountActions()
	ctx := context.Background()

	cases := map[string]struct {
		status   string
		purpose  auth.ActionPurpose
		target   string
		mutation ActionMutation
	}{
		"verifying an account that is already active": {
			"active", auth.ActionVerifyEmail, "e@example.com", ActivateVerifiedAccount{Hash: "verified"},
		},
		"verifying an account an administrator disabled": {
			"disabled", auth.ActionVerifyEmail, "e@example.com", ActivateVerifiedAccount{Hash: "verified"},
		},
		"resetting the password of a deactivated account": {
			"deactivated", auth.ActionResetPassword, "", ReplacePasswordHash{Hash: "argon2id$v=19$stub"},
		},
		"resetting the password of a disabled account": {
			"disabled", auth.ActionResetPassword, "", ReplacePasswordHash{Hash: "argon2id$v=19$stub"},
		},
		"changing the email of a deactivated account": {
			"deactivated", auth.ActionChangeEmail, "next@example.com", ReplaceEmailWithTarget{},
		},
	}
	i := 0
	for name, tc := range cases {
		i++
		t.Run(name, func(t *testing.T) {
			owner := fmt.Sprintf("owner-%d", i)
			seedUser(t, j, owner, fmt.Sprintf("e%d@example.com", i), "Owner", tc.status, "user", 1)
			var target *auth.NormalizedEmail
			if tc.target != "" {
				target = verifyTarget(t, fmt.Sprintf("t%d@example.com", i))
			}
			issued := mustIssue(t, actions, NewAction{
				UserID: auth.UserID(owner), Purpose: tc.purpose, Target: target, NowMs: 1_000,
			})
			if _, err := actions.Redeem(ctx, tc.purpose, string(issued.Token), 1_100, tc.mutation); !errors.Is(err, ErrInvalidAction) {
				t.Fatalf("Redeem error = %v, want ErrInvalidAction", err)
			}
			var consumedAtMs sql.NullInt64
			if err := j.db.QueryRow(
				`SELECT consumed_at_ms FROM account_actions WHERE action_id = ?`, issued.ID,
			).Scan(&consumedAtMs); err != nil {
				t.Fatalf("read consumption: %v", err)
			}
			if consumedAtMs.Valid {
				t.Error("the action was consumed even though its authorized mutation was refused")
			}
			var status string
			if err := j.db.QueryRow(`SELECT status FROM users WHERE user_id = ?`, owner).Scan(&status); err != nil {
				t.Fatalf("read status: %v", err)
			}
			if status != tc.status {
				t.Errorf("status = %q, want the untouched %q", status, tc.status)
			}
		})
	}
}

// TestActivationRequiresTheAddressTheLinkWasSentTo proves a verification
// link cannot verify an address the Account adopted after the link was
// issued: the action's target, not the Account's current email, is what the
// activation is authorized for.
func TestActivationRequiresTheAddressTheLinkWasSentTo(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "old@example.com", "Owner", "pending", "user", 1)
	actions := j.AccountActions()

	issued := mustIssue(t, actions, NewAction{
		UserID: "u1", Purpose: auth.ActionVerifyEmail,
		Target: verifyTarget(t, "old@example.com"), NowMs: 1_000,
	})
	if _, err := j.db.Exec(
		`UPDATE users SET email = 'new@example.com', email_key = 'new@example.com' WHERE user_id = 'u1'`,
	); err != nil {
		t.Fatalf("move the account to another address: %v", err)
	}
	if _, err := actions.Redeem(context.Background(), auth.ActionVerifyEmail,
		string(issued.Token), 1_100, ActivateVerifiedAccount{Hash: "verified"}); !errors.Is(err, ErrInvalidAction) {
		t.Fatalf("Redeem error = %v, want ErrInvalidAction", err)
	}
	var status string
	if err := j.db.QueryRow(`SELECT status FROM users WHERE user_id = 'u1'`).Scan(&status); err != nil {
		t.Fatalf("read status: %v", err)
	}
	if status != "pending" {
		t.Errorf("status = %q, want the untouched pending", status)
	}
}

func TestRedeemReplacesThePasswordCredentialInTheSameTransaction(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "reset@example.com", "Owner", "active", "user", 1)
	if _, err := j.db.Exec(
		`INSERT INTO password_credentials (user_id, password_hash, changed_at_ms) VALUES ('u1', 'old-hash', 1)`,
	); err != nil {
		t.Fatalf("seed a credential: %v", err)
	}
	actions := j.AccountActions()

	issued := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 1_000})
	if _, err := actions.Redeem(context.Background(), auth.ActionResetPassword,
		string(issued.Token), 1_500, ReplacePasswordHash{Hash: "new-hash"}); err != nil {
		t.Fatalf("Redeem: %v", err)
	}

	var hash string
	var changedAtMs int64
	if err := j.db.QueryRow(
		`SELECT password_hash, changed_at_ms FROM password_credentials WHERE user_id = 'u1'`,
	).Scan(&hash, &changedAtMs); err != nil {
		t.Fatalf("read the credential: %v", err)
	}
	if hash != "new-hash" || changedAtMs != 1_500 {
		t.Errorf("credential = (%q, %d), want (\"new-hash\", 1500)", hash, changedAtMs)
	}
	account, err := j.Accounts().LookupUser("u1")
	if err != nil {
		t.Fatalf("LookupUser: %v", err)
	}
	if account.Status != auth.StatusActive || account.Email != "reset@example.com" {
		t.Errorf("account = %+v, want its status and identity unchanged by a password reset", account)
	}
}

func TestReplacePasswordHashRefusesAnEmptyHash(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "empty@example.com", "Owner", "active", "user", 1)
	actions := j.AccountActions()
	issued := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 1_000})

	if _, err := actions.Redeem(context.Background(), auth.ActionResetPassword,
		string(issued.Token), 1_500, ReplacePasswordHash{}); !errors.Is(err, ErrActionMutationIncomplete) {
		t.Fatalf("Redeem error = %v, want ErrActionMutationIncomplete", err)
	}
	var consumed sql.NullInt64
	if err := j.db.QueryRow(
		`SELECT consumed_at_ms FROM account_actions WHERE action_id = ?`, issued.ID,
	).Scan(&consumed); err != nil {
		t.Fatalf("read consumption: %v", err)
	}
	if consumed.Valid {
		t.Error("a refused mutation still consumed the action")
	}
}

func TestRedeemAdoptsTheProvenTargetAddress(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "before@example.com", "Owner", "active", "user", 1)
	actions := j.AccountActions()

	issued := mustIssue(t, actions, NewAction{
		UserID: "u1", Purpose: auth.ActionChangeEmail,
		Target: verifyTarget(t, "After@example.com"), NowMs: 1_000,
	})
	redeemed, err := actions.Redeem(context.Background(), auth.ActionChangeEmail,
		string(issued.Token), 1_500, ReplaceEmailWithTarget{})
	if err != nil {
		t.Fatalf("Redeem: %v", err)
	}
	if redeemed.Target == nil || redeemed.Target.Display != "After@example.com" || redeemed.Target.Key != "after@example.com" {
		t.Fatalf("Redeem returned target %+v, want the normalized proposed address", redeemed.Target)
	}

	var email, emailKey string
	var updatedAtMs int64
	if err := j.db.QueryRow(
		`SELECT email, email_key, updated_at_ms FROM users WHERE user_id = 'u1'`,
	).Scan(&email, &emailKey, &updatedAtMs); err != nil {
		t.Fatalf("read the account identity: %v", err)
	}
	if email != "After@example.com" || emailKey != "after@example.com" || updatedAtMs != 1_500 {
		t.Errorf("identity = (%q, %q, %d), want the proven target at 1500", email, emailKey, updatedAtMs)
	}
}

// TestOnlyOneAccountCanClaimOneAddress proves the database's uniqueness
// constraint, not application bookkeeping, settles a contested address: the
// loser keeps its old identity and its action stays unconsumed.
func TestOnlyOneAccountCanClaimOneAddress(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "winner", "winner@example.com", "Winner", "active", "user", 1)
	seedUser(t, j, "loser", "loser@example.com", "Loser", "active", "user", 1)
	actions := j.AccountActions()
	ctx := context.Background()

	target := verifyTarget(t, "contested@example.com")
	winner := mustIssue(t, actions, NewAction{UserID: "winner", Purpose: auth.ActionChangeEmail, Target: target, NowMs: 1_000})
	loser := mustIssue(t, actions, NewAction{UserID: "loser", Purpose: auth.ActionChangeEmail, Target: target, NowMs: 1_000})

	if _, err := actions.Redeem(ctx, auth.ActionChangeEmail, string(winner.Token), 1_100, ReplaceEmailWithTarget{}); err != nil {
		t.Fatalf("the first claim should succeed: %v", err)
	}
	if _, err := actions.Redeem(ctx, auth.ActionChangeEmail, string(loser.Token), 1_200, ReplaceEmailWithTarget{}); !errors.Is(err, ErrInvalidAction) {
		t.Fatalf("the second claim error = %v, want ErrInvalidAction", err)
	}

	var loserEmail string
	if err := j.db.QueryRow(`SELECT email FROM users WHERE user_id = 'loser'`).Scan(&loserEmail); err != nil {
		t.Fatalf("read the loser's identity: %v", err)
	}
	if loserEmail != "loser@example.com" {
		t.Errorf("the loser's email = %q, want its original address", loserEmail)
	}
	var consumed sql.NullInt64
	if err := j.db.QueryRow(
		`SELECT consumed_at_ms FROM account_actions WHERE action_id = ?`, loser.ID,
	).Scan(&consumed); err != nil {
		t.Fatalf("read the loser's action: %v", err)
	}
	if consumed.Valid {
		t.Error("the losing claim consumed its action")
	}
}

func TestRedeemRefusesAMutationTheActionDoesNotAuthorize(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "mismatch@example.com", "Owner", "pending", "user", 1)
	actions := j.AccountActions()
	ctx := context.Background()

	verification := mustIssue(t, actions, NewAction{
		UserID: "u1", Purpose: auth.ActionVerifyEmail,
		Target: verifyTarget(t, "mismatch@example.com"), NowMs: 1_000,
	})
	if _, err := actions.Redeem(ctx, auth.ActionVerifyEmail, string(verification.Token), 1_100,
		ReplacePasswordHash{Hash: "new-hash"}); !errors.Is(err, ErrActionMutationUnauthorized) {
		t.Fatalf("Redeem error = %v, want ErrActionMutationUnauthorized", err)
	}
	var consumed sql.NullInt64
	if err := j.db.QueryRow(
		`SELECT consumed_at_ms FROM account_actions WHERE action_id = ?`, verification.ID,
	).Scan(&consumed); err != nil {
		t.Fatalf("read consumption: %v", err)
	}
	if consumed.Valid {
		t.Error("a mismatched mutation still consumed the action")
	}
	if _, err := actions.Redeem(ctx, auth.ActionReactivate, string(verification.Token), 1_100,
		ConsumeOnly{}); !errors.Is(err, ErrActionPurposeUnsupported) {
		t.Errorf("redeeming as the reserved reactivate purpose: error = %v, want ErrActionPurposeUnsupported", err)
	}
}

// -- revocation --------------------------------------------------------------

func TestRevokeAllSweepsOneAccountsOutstandingActions(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "revoke@example.com", "Owner", "pending", "user", 1)
	seedUser(t, j, "u2", "keep@example.com", "Other", "pending", "user", 1)
	actions := j.AccountActions()
	ctx := context.Background()

	verification := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionVerifyEmail,
		Target: verifyTarget(t, "revoke@example.com"), NowMs: 1_000})
	reset := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 1_000})
	othersReset := mustIssue(t, actions, NewAction{UserID: "u2", Purpose: auth.ActionResetPassword, NowMs: 1_000})

	if err := actions.RevokeAll(ctx, "u1", 1_100); err != nil {
		t.Fatalf("RevokeAll: %v", err)
	}
	for name, revoked := range map[string]IssuedAction{
		"the verification": verification,
		"the reset":        reset,
	} {
		if _, err := actions.Redeem(ctx, revoked.Purpose, string(revoked.Token), 1_200, ConsumeOnly{}); !errors.Is(err, ErrInvalidAction) {
			t.Errorf("%s survived revocation: error = %v, want ErrInvalidAction", name, err)
		}
	}
	if _, err := actions.Redeem(ctx, auth.ActionResetPassword, string(othersReset.Token), 1_200, ConsumeOnly{}); err != nil {
		t.Errorf("another Account's action was revoked too: %v", err)
	}

	var consumed sql.NullInt64
	if err := j.db.QueryRow(
		`SELECT consumed_at_ms FROM account_actions WHERE action_id = ?`, reset.ID,
	).Scan(&consumed); err != nil {
		t.Fatalf("read the revoked action: %v", err)
	}
	if consumed.Valid {
		t.Error("revocation marked an action consumed; nobody redeemed it")
	}

	if err := actions.RevokeAll(ctx, "", 1_100); !errors.Is(err, ErrNoOwner) {
		t.Errorf("RevokeAll with no owner: error = %v, want ErrNoOwner", err)
	}
}

// TestSupersedeEndsOnePurposeWithoutMintingAReplacement covers the form
// the claimed-address answer needs: a request that declines to mint
// still has to end the earlier change_email action, or its survival reports
// what the generic 202 withheld. Narrower than RevokeAll, which a decision
// about one email address has no business reaching.
func TestSupersedeEndsOnePurposeWithoutMintingAReplacement(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "super@example.com", "Owner", "active", "user", 1)
	seedUser(t, j, "u2", "other@example.com", "Other", "active", "user", 1)
	actions := j.AccountActions()
	ctx := context.Background()

	change := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionChangeEmail,
		Target: verifyTarget(t, "target@example.com"), NowMs: 1_000})
	reset := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 1_000})
	othersChange := mustIssue(t, actions, NewAction{UserID: "u2", Purpose: auth.ActionChangeEmail,
		Target: verifyTarget(t, "elsewhere@example.com"), NowMs: 1_000})

	if err := actions.Supersede(ctx, "u1", auth.ActionChangeEmail, 1_100); err != nil {
		t.Fatalf("Supersede: %v", err)
	}
	if _, err := actions.Redeem(ctx, auth.ActionChangeEmail, string(change.Token), 1_200, ConsumeOnly{}); !errors.Is(err, ErrInvalidAction) {
		t.Errorf("the superseded change survived: error = %v, want ErrInvalidAction", err)
	}
	if _, err := actions.Redeem(ctx, auth.ActionResetPassword, string(reset.Token), 1_200, ConsumeOnly{}); err != nil {
		t.Errorf("another purpose was ended too: %v", err)
	}
	if _, err := actions.Redeem(ctx, auth.ActionChangeEmail, string(othersChange.Token), 1_200, ConsumeOnly{}); err != nil {
		t.Errorf("another Account's action was ended too: %v", err)
	}

	// Ending is not consuming: nobody redeemed this one.
	var consumed sql.NullInt64
	if err := j.db.QueryRow(
		`SELECT consumed_at_ms FROM account_actions WHERE action_id = ?`, change.ID,
	).Scan(&consumed); err != nil {
		t.Fatalf("read the superseded action: %v", err)
	}
	if consumed.Valid {
		t.Error("supersession marked an action consumed; nobody redeemed it")
	}

	// Superseding nothing is not an error: the claimed-address path cannot
	// branch on whether the caller happened to have a link outstanding.
	if err := actions.Supersede(ctx, "u1", auth.ActionChangeEmail, 1_300); err != nil {
		t.Errorf("Supersede with nothing outstanding: %v", err)
	}
	if err := actions.Supersede(ctx, "", auth.ActionChangeEmail, 1_300); !errors.Is(err, ErrNoOwner) {
		t.Errorf("Supersede with no owner: error = %v, want ErrNoOwner", err)
	}
	if err := actions.Supersede(ctx, "u1", auth.ActionPurpose("nonsense"), 1_300); !errors.Is(err, ErrActionPurposeUnsupported) {
		t.Errorf("Supersede with an unmintable purpose: error = %v, want ErrActionPurposeUnsupported", err)
	}
	if err := actions.Supersede(ctx, "u1", auth.ActionChangeEmail, -1); !errors.Is(err, ErrActionTimeOutOfRange) {
		t.Errorf("Supersede with a negative time: error = %v, want ErrActionTimeOutOfRange", err)
	}
}

// -- atomicity ---------------------------------------------------------------

// failActionStage installs the package's stage hook so that reaching stage
// aborts the surrounding transaction, and restores it afterwards.
func failActionStage(t *testing.T, stage actionStage, injected error) {
	t.Helper()
	actionStageHook = func(reached actionStage) error {
		if reached == stage {
			return injected
		}
		return nil
	}
	t.Cleanup(func() { actionStageHook = nil })
}

// TestIssueRollsBackFromEveryStage forces a failure at each boundary inside
// the issuing transaction and proves neither half survives it: no new action
// written, and no earlier action left superseded by a replacement that never
// became real.
func TestIssueRollsBackFromEveryStage(t *testing.T) {
	for _, stage := range issueActionStages {
		t.Run(string(stage), func(t *testing.T) {
			j := newTestJournal(t)
			seedUser(t, j, "u1", "issue-stages@example.com", "Owner", "pending", "user", 1)
			actions := j.AccountActions()
			existing := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionVerifyEmail,
				Target: verifyTarget(t, "issue-stages@example.com"), NowMs: 1_000})

			injected := errors.New("injected failure")
			failActionStage(t, stage, injected)
			if _, err := actions.Issue(context.Background(), NewAction{UserID: "u1",
				Purpose: auth.ActionVerifyEmail,
				Target:  verifyTarget(t, "issue-stages@example.com"), NowMs: 2_000,
			}); !errors.Is(err, injected) {
				t.Fatalf("Issue error = %v, want the injected failure (was stage %q reached?)", err, stage)
			}

			var written int
			if err := j.db.QueryRow(
				`SELECT count(*) FROM account_actions WHERE created_at_ms = 2000`).Scan(&written); err != nil {
				t.Fatalf("count new actions: %v", err)
			}
			if written != 0 {
				t.Errorf("%d actions survived a failed Issue, want 0", written)
			}
			var expiresAtMs int64
			if err := j.db.QueryRow(
				`SELECT expires_at_ms FROM account_actions WHERE action_id = ?`, existing.ID).Scan(&expiresAtMs); err != nil {
				t.Fatalf("read the pre-existing action: %v", err)
			}
			if expiresAtMs != existing.ExpiresAtMs {
				t.Errorf("expires_at_ms = %d, want the untouched %d: a failed Issue superseded the live action anyway",
					expiresAtMs, existing.ExpiresAtMs)
			}
			if _, err := actions.Redeem(context.Background(), auth.ActionVerifyEmail,
				string(existing.Token), 2_000, ConsumeOnly{}); err != nil {
				t.Errorf("the pre-existing action should still be redeemable: %v", err)
			}
		})
	}
}

// TestRedeemRollsBackFromEveryStage is the other direction of "rollback
// never leaves only one side committed": a failure anywhere between
// consuming the token and committing must leave the token unconsumed AND
// the Account unchanged.
func TestRedeemRollsBackFromEveryStage(t *testing.T) {
	for _, stage := range redeemActionStages {
		t.Run(string(stage), func(t *testing.T) {
			j := newTestJournal(t)
			seedUser(t, j, "u1", "redeem-stages@example.com", "Owner", "pending", "user", 1)
			if _, err := j.db.Exec(`INSERT INTO password_credentials (user_id,password_hash,changed_at_ms) VALUES ('u1','original',1)`); err != nil {
				t.Fatal(err)
			}
			seedSession(t, j, "u1", "pending", 1, 10_000)
			actions := j.AccountActions()
			mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 1_000})
			issued := mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionVerifyEmail,
				Target: verifyTarget(t, "redeem-stages@example.com"), NowMs: 1_000})

			before := journalRows(t, j)
			injected := errors.New("injected failure")
			failActionStage(t, stage, injected)
			if _, err := actions.Redeem(context.Background(), auth.ActionVerifyEmail,
				string(issued.Token), 2_000, ActivateVerifiedAccount{Hash: "verified"}); !errors.Is(err, injected) {
				t.Fatalf("Redeem error = %v, want the injected failure (was stage %q reached?)", err, stage)
			}
			if journalRows(t, j) != before {
				t.Fatal("failed activation changed the Account, credential, sessions, actions or audit history")
			}

			var consumed sql.NullInt64
			var status string
			var verifiedAtMs sql.NullInt64
			if err := j.db.QueryRow(
				`SELECT a.consumed_at_ms, u.status, u.email_verified_at_ms FROM account_actions a
				 JOIN users u ON u.user_id = a.user_id WHERE a.action_id = ?`, issued.ID,
			).Scan(&consumed, &status, &verifiedAtMs); err != nil {
				t.Fatalf("read the redemption target: %v", err)
			}
			if consumed.Valid {
				t.Error("a failed Redeem left the action consumed")
			}
			if status != "pending" || verifiedAtMs.Valid {
				t.Errorf("account = (%s, %v), want the untouched pending and unverified state", status, verifiedAtMs)
			}
			// "No success event stands alone": the activation's
			// event is written on this same transaction, so a rollback must
			// take it with the activation rather than leaving an audit trail
			// claiming an Account was verified when it was not.
			if n := countEventsOfType(t, j, EventTypeAccountVerified); n != 0 {
				t.Errorf("a failed Redeem left %d %s events behind", n, EventTypeAccountVerified)
			}

			actionStageHook = nil
			if _, err := actions.Redeem(context.Background(), auth.ActionVerifyEmail,
				string(issued.Token), 2_000, ActivateVerifiedAccount{Hash: "verified"}); err != nil {
				t.Errorf("the rolled-back action should still be redeemable: %v", err)
			}
		})
	}
}

// A and its delivered link survive two overlapping, definitely refused sends
// regardless of which transport returns first.
func TestWithdrawUndeliveredOverlappingRefusals(t *testing.T) {
	for _, order := range []string{"middle-first", "newest-first"} {
		t.Run(order, func(t *testing.T) {
			j := newTestJournal(t)
			seedUser(t, j, "u1", "overlap@example.com", "Owner", "active", "user", 1)
			actions := j.AccountActions()
			ctx := context.Background()
			issue := func(at int64) IssuedAction {
				return mustIssue(t, actions, NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: at})
			}
			a, b, c := issue(1_000), issue(2_000), issue(3_000)
			if err := actions.MarkDelivered(ctx, a.Action); err != nil {
				t.Fatal(err)
			}
			refusals := []IssuedAction{b, c}
			if order == "newest-first" {
				refusals[0], refusals[1] = refusals[1], refusals[0]
			}
			for _, refused := range refusals {
				if err := actions.WithdrawUndelivered(ctx, refused.Action, 3_100); err != nil {
					t.Fatal(err)
				}
			}
			for _, refused := range []IssuedAction{b, c} {
				if _, err := actions.Redeem(ctx, auth.ActionResetPassword, string(refused.Token), 3_200, ConsumeOnly{}); !errors.Is(err, ErrInvalidAction) {
					t.Errorf("refused action %s: got %v, want invalid", refused.ID, err)
				}
			}
			if _, err := actions.Redeem(ctx, auth.ActionResetPassword, string(a.Token), 3_200, ConsumeOnly{}); err != nil {
				t.Fatalf("delivered predecessor: %v", err)
			}
			if _, err := actions.Redeem(ctx, auth.ActionResetPassword, string(a.Token), 3_300, ConsumeOnly{}); !errors.Is(err, ErrInvalidAction) {
				t.Errorf("second redemption: got %v, want invalid", err)
			}
		})
	}
}
