package journal

import (
	"database/sql"
	"slices"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// -- identity tables ---------------------------------------------------------

var expectedIdentityColumns = map[string][]columnSpec{
	"users": {
		{"user_id", "TEXT", 1, 1},
		{"email", "TEXT", 1, 0},
		{"email_key", "TEXT", 1, 0},
		{"display_name", "TEXT", 1, 0},
		{"status", "TEXT", 1, 0},
		{"role", "TEXT", 1, 0},
		{"email_verified_at_ms", "INTEGER", 0, 0},
		{"created_at_ms", "INTEGER", 1, 0},
		{"updated_at_ms", "INTEGER", 1, 0},
		{"live_mode", "INTEGER", 1, 0},
		{"activation_needs_password", "INTEGER", 1, 0},
	},
	"password_credentials": {
		{"user_id", "TEXT", 1, 1},
		{"password_hash", "TEXT", 1, 0},
		{"changed_at_ms", "INTEGER", 1, 0},
	},
	"security_events": {
		{"event_id", "TEXT", 1, 1},
		{"occurred_at_ms", "INTEGER", 1, 0},
		{"actor_user_id", "TEXT", 0, 0},
		{"subject_user_id", "TEXT", 0, 0},
		{"event_type", "TEXT", 1, 0},
		{"outcome", "TEXT", 1, 0},
		{"request_id", "TEXT", 0, 0},
		{"metadata_json", "TEXT", 1, 0},
	},
	"bootstrap_state": {
		{"singleton", "INTEGER", 0, 1},
		{"completed_at_ms", "INTEGER", 1, 0},
		{"initial_owner_id", "TEXT", 0, 0},
	},
}

var expectedIdentityForeignKeys = map[string][]foreignKeySpec{
	"users": nil,
	"password_credentials": {
		{"users", "user_id", "user_id", "CASCADE"},
	},
	"security_events": {
		{"users", "actor_user_id", "user_id", "SET NULL"},
		{"users", "subject_user_id", "user_id", "SET NULL"},
	},
	"bootstrap_state": {
		{"users", "initial_owner_id", "user_id", "SET NULL"},
	},
}

// assertIdentitySchema compares the database to an expected representation
// independent from identitySchema's SQL literal.
func assertIdentitySchema(t *testing.T, db *sql.DB) {
	t.Helper()
	for table, wantColumns := range expectedIdentityColumns {
		gotColumns := tableColumns(t, db, table)
		if !slices.Equal(gotColumns, wantColumns) {
			t.Errorf("%s columns = %+v, want %+v", table, gotColumns, wantColumns)
		}
		gotForeignKeys := tableForeignKeys(t, db, table)
		wantForeignKeys := append([]foreignKeySpec(nil), expectedIdentityForeignKeys[table]...)
		sortForeignKeys(gotForeignKeys)
		sortForeignKeys(wantForeignKeys)
		if !slices.Equal(gotForeignKeys, wantForeignKeys) {
			t.Errorf("%s foreign keys = %+v, want %+v", table, gotForeignKeys, wantForeignKeys)
		}
	}
	if got := indexColumns(t, db, "security_events_time"); !slices.Equal(got, []string{"occurred_at_ms", "event_id"}) {
		t.Errorf("security_events_time columns = %v, want [occurred_at_ms event_id]", got)
	}
}

func TestFreshSchemaIdentityConstraints(t *testing.T) {
	j := newTestJournal(t)
	assertIdentitySchema(t, j.db.DB)

	nullPrimaryKeys := map[string]string{
		"users.user_id": `INSERT INTO users
			(user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
			VALUES (NULL, 'null-user@example.com', 'null-user@example.com', 'Name', 'pending', 'user', 1, 1)`,
		"password_credentials.user_id": `INSERT INTO password_credentials
			(user_id, password_hash, changed_at_ms) VALUES (NULL, 'hash', 1)`,
		"security_events.event_id": `INSERT INTO security_events
			(event_id, occurred_at_ms, event_type, outcome, metadata_json)
			VALUES (NULL, 1, 'login', 'failure', '{}')`,
	}
	for name, statement := range nullPrimaryKeys {
		t.Run(name+" rejects NULL", func(t *testing.T) {
			if _, err := j.db.Exec(statement); err == nil {
				t.Fatalf("expected NULL %s to violate NOT NULL", name)
			} else if !strings.Contains(strings.ToUpper(err.Error()), "NOT NULL") {
				t.Fatalf("expected a NOT NULL constraint error, got %v", err)
			}
		})
	}

	insertUser := func(userID, emailKey string) error {
		_, err := j.db.Exec(
			`INSERT INTO users (user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
			 VALUES (?, ?, ?, 'Name', 'pending', 'user', 1, 1)`,
			userID, emailKey, emailKey,
		)
		return err
	}
	if err := insertUser("u1", "dupe@example.com"); err != nil {
		t.Fatalf("insert first user: %v", err)
	}
	if err := insertUser("u2", "dupe@example.com"); err == nil {
		t.Fatal("expected a second user with the same email_key to violate UNIQUE")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "UNIQUE") {
		t.Fatalf("expected a UNIQUE constraint error, got %v", err)
	}

	if _, err := j.db.Exec(
		`INSERT INTO users (user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
		 VALUES ('bad-status', 'a@b.com', 'a@b.com', 'Name', 'not_a_status', 'user', 1, 1)`,
	); err == nil {
		t.Fatal("expected an invalid status to violate its CHECK constraint")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "CHECK") {
		t.Fatalf("expected a CHECK constraint error, got %v", err)
	}
	if _, err := j.db.Exec(
		`INSERT INTO users (user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
		 VALUES ('bad-role', 'c@d.com', 'c@d.com', 'Name', 'pending', 'superuser', 1, 1)`,
	); err == nil {
		t.Fatal("expected an invalid role to violate its CHECK constraint")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "CHECK") {
		t.Fatalf("expected a CHECK constraint error, got %v", err)
	}

	if _, err := j.db.Exec(
		`INSERT INTO password_credentials (user_id, password_hash, changed_at_ms) VALUES ('u1', 'hash', 1)`,
	); err != nil {
		t.Fatalf("insert password_credentials: %v", err)
	}
	if _, err := j.db.Exec(
		`INSERT INTO security_events (event_id, occurred_at_ms, actor_user_id, subject_user_id, event_type, outcome, metadata_json)
		 VALUES ('ev1', 1, 'u1', 'u1', 'login', 'success', '{}')`,
	); err != nil {
		t.Fatalf("insert security_events: %v", err)
	}
	if _, err := j.db.Exec(
		`INSERT INTO security_events (event_id, occurred_at_ms, event_type, outcome, metadata_json)
		 VALUES ('ev-bad-json', 1, 'login', 'failure', 'not json')`,
	); err == nil {
		t.Fatal("expected non-JSON metadata_json to violate its json_valid CHECK")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "CHECK") {
		t.Fatalf("expected a CHECK constraint error, got %v", err)
	}

	if _, err := j.db.Exec(`DELETE FROM users WHERE user_id = 'u1'`); err != nil {
		t.Fatalf("delete owning user: %v", err)
	}
	var credCount int
	if err := j.db.QueryRow(`SELECT count(*) FROM password_credentials WHERE user_id = 'u1'`).Scan(&credCount); err != nil {
		t.Fatalf("count password_credentials after owner deletion: %v", err)
	}
	if credCount != 0 {
		t.Errorf("expected password_credentials to cascade-delete with its user, found %d rows", credCount)
	}
	var actor, subject sql.NullString
	if err := j.db.QueryRow(`SELECT actor_user_id, subject_user_id FROM security_events WHERE event_id = 'ev1'`).Scan(&actor, &subject); err != nil {
		t.Fatalf("read security_events after owner deletion: %v", err)
	}
	if actor.Valid || subject.Valid {
		t.Errorf("expected security_events actor/subject to be nulled on user deletion, got actor=%v subject=%v", actor, subject)
	}

	if _, err := j.db.Exec(
		`INSERT INTO bootstrap_state (singleton, completed_at_ms, initial_owner_id) VALUES (1, 1, NULL)`,
	); err != nil {
		t.Fatalf("insert bootstrap_state singleton row: %v", err)
	}
	if _, err := j.db.Exec(
		`INSERT INTO bootstrap_state (singleton, completed_at_ms, initial_owner_id) VALUES (2, 1, NULL)`,
	); err == nil {
		t.Fatal("expected a non-1 singleton to violate its CHECK constraint")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "CHECK") {
		t.Fatalf("expected a CHECK constraint error, got %v", err)
	}
	if _, err := j.db.Exec(
		`INSERT INTO bootstrap_state (singleton, completed_at_ms, initial_owner_id) VALUES (1, 2, NULL)`,
	); err == nil {
		t.Fatal("expected a second bootstrap_state row to violate the singleton primary key")
	}
}

// TestForeignKeysEnforcedAcrossPooledConnectionsForIdentityTables mirrors
// TestForeignKeysEnforcedAcrossPooledConnections for the identity tables: an
// orphan password_credentials insert naming a nonexistent user_id must be
// rejected even once the connection pool has opened a second physical
// connection, not just on whichever connection happened to run first.
// An active Account is a verified one: the journal refuses any write that
// would leave status active without a verification time, so status alone is
// the verified gate.
func TestActiveAccountRequiresEmailVerification(t *testing.T) {
	insert := `INSERT INTO users (user_id, email, email_key, display_name, status, role, email_verified_at_ms, created_at_ms, updated_at_ms)
		VALUES (?, ?, ?, 'U', ?, 'user', ?, 1, 1)`
	refused := map[string]func(*Journal) error{
		"inserting an active Account without verification": func(j *Journal) error {
			_, err := j.db.Exec(insert, "u1", "u1@example.com", "u1@example.com", "active", nil)
			return err
		},
		"activating a pending Account without verification": func(j *Journal) error {
			seedUser(t, j, "u1", "u1@example.com", "U", "pending", "user", 1)
			_, err := j.db.Exec(`UPDATE users SET status = 'active' WHERE user_id = 'u1'`)
			return err
		},
		"clearing an active Account's verification": func(j *Journal) error {
			seedUser(t, j, "u1", "u1@example.com", "U", "active", "user", 1)
			_, err := j.db.Exec(`UPDATE users SET email_verified_at_ms = NULL WHERE user_id = 'u1'`)
			return err
		},
	}
	for name, write := range refused {
		t.Run(name, func(t *testing.T) {
			j := newTestJournal(t)
			if err := write(j); err == nil || !strings.Contains(err.Error(), "active Account needs email_verified_at_ms") {
				t.Fatalf("write error = %v, want the trigger's refusal", err)
			}
		})
	}

	allowed := map[string]func(*Journal) error{
		"inserting a verified active Account": func(j *Journal) error {
			_, err := j.db.Exec(insert, "u1", "u1@example.com", "u1@example.com", "active", 5)
			return err
		},
		"inserting an unverified pending Account": func(j *Journal) error {
			_, err := j.db.Exec(insert, "u1", "u1@example.com", "u1@example.com", "pending", nil)
			return err
		},
		"disabling a verified Account and clearing its verification": func(j *Journal) error {
			seedUser(t, j, "u1", "u1@example.com", "U", "active", "user", 1)
			_, err := j.db.Exec(`UPDATE users SET status = 'disabled', email_verified_at_ms = NULL WHERE user_id = 'u1'`)
			return err
		},
		"activating a pending Account with verification": func(j *Journal) error {
			seedUser(t, j, "u1", "u1@example.com", "U", "pending", "user", 1)
			_, err := j.db.Exec(`UPDATE users SET status = 'active', email_verified_at_ms = 2 WHERE user_id = 'u1'`)
			return err
		},
	}
	for name, write := range allowed {
		t.Run(name, func(t *testing.T) {
			if err := write(newTestJournal(t)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A pending Account is an unverified one: the journal refuses any write that
// would leave status pending with a verification time. Disabled and legacy
// deactivated Accounts may hold either payload, since either state can be
// reached from pending or active.
func TestPendingAccountCarriesNoEmailVerification(t *testing.T) {
	insert := `INSERT INTO users (user_id, email, email_key, display_name, status, role, email_verified_at_ms, created_at_ms, updated_at_ms)
		VALUES ('u1', 'u1@example.com', 'u1@example.com', 'U', ?, 'user', ?, 1, 1)`
	refused := map[string]func(*Journal) error{
		"inserting a pending Account with verification": func(j *Journal) error {
			_, err := j.db.Exec(insert, "pending", 5)
			return err
		},
		"verifying a pending Account without activating it": func(j *Journal) error {
			seedUser(t, j, "u1", "u1@example.com", "U", "pending", "user", 1)
			_, err := j.db.Exec(`UPDATE users SET email_verified_at_ms = 2 WHERE user_id = 'u1'`)
			return err
		},
		"returning an active Account to pending with its verification": func(j *Journal) error {
			seedUser(t, j, "u1", "u1@example.com", "U", "active", "user", 1)
			_, err := j.db.Exec(`UPDATE users SET status = 'pending' WHERE user_id = 'u1'`)
			return err
		},
		"returning a verified disabled Account to pending": func(j *Journal) error {
			_, err := j.db.Exec(insert, "disabled", 5)
			if err == nil {
				_, err = j.db.Exec(`UPDATE users SET status = 'pending' WHERE user_id = 'u1'`)
			}
			return err
		},
	}
	for name, write := range refused {
		t.Run(name, func(t *testing.T) {
			j := newTestJournal(t)
			if err := write(j); err == nil || !strings.Contains(err.Error(), "pending Account cannot have email_verified_at_ms") {
				t.Fatalf("write error = %v, want the trigger's refusal", err)
			}
		})
	}

	allowed := map[string]func(*Journal) error{
		"inserting a verified disabled Account": func(j *Journal) error {
			_, err := j.db.Exec(insert, "disabled", 5)
			return err
		},
		"inserting an unverified disabled Account": func(j *Journal) error {
			_, err := j.db.Exec(insert, "disabled", nil)
			return err
		},
		"inserting a verified legacy deactivated Account": func(j *Journal) error {
			_, err := j.db.Exec(insert, "deactivated", 5)
			return err
		},
		"inserting an unverified legacy deactivated Account": func(j *Journal) error {
			_, err := j.db.Exec(insert, "deactivated", nil)
			return err
		},
		"returning an active Account to pending without its verification": func(j *Journal) error {
			seedUser(t, j, "u1", "u1@example.com", "U", "active", "user", 1)
			_, err := j.db.Exec(`UPDATE users SET status = 'pending', email_verified_at_ms = NULL WHERE user_id = 'u1'`)
			return err
		},
		"changing a pending Account's address": func(j *Journal) error {
			seedUser(t, j, "u1", "u1@example.com", "U", "pending", "user", 1)
			_, err := j.db.Exec(`UPDATE users SET email = 'v@example.com', email_key = 'v@example.com' WHERE user_id = 'u1'`)
			return err
		},
	}
	for name, write := range allowed {
		t.Run(name, func(t *testing.T) {
			if err := write(newTestJournal(t)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestAccountVerificationPayloadAcrossItsLifecycle drives one Account through
// the journal's own transitions -- registration, activation, email change,
// the deletion boundary's disable and erasure -- and reads the verification
// payload each one leaves.
func TestAccountVerificationPayloadAcrossItsLifecycle(t *testing.T) {
	j := newTestJournal(t)
	write := registrationWrite(t, "Life@example.com", "Life", 1_000)
	userID := string(write.UserID)
	payload := func() (string, sql.NullInt64) {
		t.Helper()
		state := readAccountState(t, j, userID)
		return state.status, state.verifiedAtMs
	}

	if _, err := j.Accounts().Register(t.Context(), write); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if status, verified := payload(); status != "pending" || verified.Valid {
		t.Fatalf("after registration = (%s, %v), want pending without verification", status, verified)
	}

	actions := j.AccountActions()
	verify := mustIssue(t, actions, NewAction{UserID: write.UserID, Purpose: auth.ActionVerifyEmail,
		Target: verifyTarget(t, "Life@example.com"), NowMs: 2_000})
	if _, err := actions.Redeem(t.Context(), auth.ActionVerifyEmail, string(verify.Token), 2_500, ActivateVerifiedAccount{}); err != nil {
		t.Fatalf("activate: %v", err)
	}
	if status, verified := payload(); status != "active" || verified.Int64 != 2_500 {
		t.Fatalf("after activation = (%s, %v), want active verified at 2500", status, verified)
	}

	change := mustIssue(t, actions, NewAction{UserID: write.UserID, Purpose: auth.ActionChangeEmail,
		Target: verifyTarget(t, "Moved@example.com"), NowMs: 3_000})
	if _, err := actions.ConfirmEmailChange(t.Context(), string(change.Token), 3_500); err != nil {
		t.Fatalf("ConfirmEmailChange: %v", err)
	}
	if status, verified := payload(); status != "active" || !verified.Valid {
		t.Fatalf("after email change = (%s, %v), want still active and verified", status, verified)
	}

	account, err := j.ForUser(write.UserID)
	if err != nil {
		t.Fatal(err)
	}
	if err := account.Billing().EndAccessForDeletion(t.Context(), 4_000); err != nil {
		t.Fatalf("EndAccessForDeletion: %v", err)
	}
	if status, verified := payload(); status != "disabled" || !verified.Valid {
		t.Fatalf("after disable = (%s, %v), want disabled keeping its verification", status, verified)
	}

	if erased, err := j.EraseAccount(t.Context(), write.UserID, 5_000); err != nil || !erased.Erased {
		t.Fatalf("EraseAccount = %+v, %v", erased, err)
	}
	if n := countWhere(t, j, `SELECT count(*) FROM users WHERE user_id = ?`, userID); n != 0 {
		t.Fatalf("erased Account left %d users rows", n)
	}
}

func TestForeignKeysEnforcedAcrossPooledConnectionsForIdentityTables(t *testing.T) {
	j := newTestJournal(t)

	tx, err := j.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := tx.Exec("SELECT 1"); err != nil {
		t.Fatalf("exec on tx: %v", err)
	}
	defer tx.Rollback()

	if _, err := j.db.Exec(
		`INSERT INTO password_credentials (user_id, password_hash, changed_at_ms) VALUES ('missing-user', 'hash', 1)`,
	); err == nil {
		t.Fatal("expected an orphan password_credentials insert on a second pooled connection to be rejected")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "FOREIGN KEY") {
		t.Errorf("expected a foreign key error, got: %v", err)
	}
}

func TestAllUsersEmpty(t *testing.T) {
	j := newTestJournal(t)
	users, err := j.Accounts().AllUsers()
	if err != nil {
		t.Fatalf("AllUsers: %v", err)
	}
	if len(users) != 0 {
		t.Errorf("AllUsers on an empty journal = %+v, want none", users)
	}
}

func TestAllUsersMultipleIncludesEveryStatusAndRole(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u2", "Second@Example.com", "Second", "disabled", "user", 200)
	seedUser(t, j, "u1", "first@example.com", "First", "pending", "admin", 100)
	seedUser(t, j, "u3", "third@example.com", "Third", "deactivated", "user", 300)

	users, err := j.Accounts().AllUsers()
	if err != nil {
		t.Fatalf("AllUsers: %v", err)
	}
	if len(users) != 3 {
		t.Fatalf("AllUsers = %d rows, want 3", len(users))
	}
	wantOrder := []auth.UserID{"u1", "u2", "u3"}
	for i, want := range wantOrder {
		if users[i].UserID != want {
			t.Errorf("users[%d] = %s, want %s (created_at_ms order)", i, users[i].UserID, want)
		}
	}
	if users[0].Status != auth.StatusPending || users[0].Role != auth.RoleAdmin {
		t.Errorf("users[0] = %+v, want the pending admin unfiltered", users[0])
	}
	if users[1].Email != "Second@Example.com" {
		t.Errorf("users[1].Email = %q, want the display copy as typed", users[1].Email)
	}
}

func TestLookupUser(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "first@example.com", "First", "active", "admin", 100)

	found, err := j.Accounts().LookupUser(auth.UserID("u1"))
	if err != nil {
		t.Fatalf("LookupUser: %v", err)
	}
	if found == nil {
		t.Fatal("LookupUser returned nil for an existing account")
	}
	if found.DisplayName != "First" || found.Role != auth.RoleAdmin {
		t.Errorf("LookupUser = %+v, want the seeded account", found)
	}

	for name, id := range map[string]auth.UserID{
		"unknown id": "nobody",
		"empty id":   "",
	} {
		t.Run(name, func(t *testing.T) {
			got, err := j.Accounts().LookupUser(id)
			if err != nil {
				t.Fatalf("LookupUser(%q): %v", id, err)
			}
			if got != nil {
				t.Errorf("LookupUser(%q) = %+v, want nil", id, got)
			}
		})
	}
}

func TestLookupUserEmailVerified(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "unverified@example.com", "Unverified", "pending", "user", 100)
	seedUser(t, j, "u2", "verified@example.com", "Verified", "active", "user", 200)
	if _, err := j.db.Exec(`UPDATE users SET email_verified_at_ms = 250 WHERE user_id = 'u2'`); err != nil {
		t.Fatalf("mark u2 verified: %v", err)
	}

	unverified, err := j.Accounts().LookupUser(auth.UserID("u1"))
	if err != nil {
		t.Fatalf("LookupUser(u1): %v", err)
	}
	if unverified.EmailVerified {
		t.Error("LookupUser(u1).EmailVerified = true, want false")
	}

	verified, err := j.Accounts().LookupUser(auth.UserID("u2"))
	if err != nil {
		t.Fatalf("LookupUser(u2): %v", err)
	}
	if !verified.EmailVerified {
		t.Error("LookupUser(u2).EmailVerified = false, want true")
	}

	all, err := j.Accounts().AllUsers()
	if err != nil {
		t.Fatalf("AllUsers: %v", err)
	}
	for _, u := range all {
		want := u.UserID == "u2"
		if u.EmailVerified != want {
			t.Errorf("AllUsers: %s EmailVerified = %v, want %v", u.UserID, u.EmailVerified, want)
		}
	}
}

func TestLookupCredentialByEmail(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "Login@Example.com", "Login", "active", "user", 100)
	if _, err := j.db.Exec(
		`INSERT INTO password_credentials (user_id, password_hash, changed_at_ms) VALUES ('u1', 'argon2id-hash', 100)`,
	); err != nil {
		t.Fatalf("seed password_credentials: %v", err)
	}
	seedUser(t, j, "u2", "no-password@example.com", "NoPassword", "pending", "user", 200)

	t.Run("known email with a credential", func(t *testing.T) {
		cred, err := j.Accounts().LookupCredentialByEmail("login@example.com")
		if err != nil {
			t.Fatalf("LookupCredentialByEmail: %v", err)
		}
		if cred == nil {
			t.Fatal("LookupCredentialByEmail returned nil for a known email_key")
		}
		if cred.User.UserID != "u1" || cred.User.Email != "Login@Example.com" {
			t.Errorf("cred.User = %+v, want the seeded account (display email preserved)", cred.User)
		}
		if cred.Hash != "argon2id-hash" {
			t.Errorf("cred.Hash = %q, want the stored hash", cred.Hash)
		}
	})

	t.Run("known email with no credential row yet", func(t *testing.T) {
		cred, err := j.Accounts().LookupCredentialByEmail("no-password@example.com")
		if err != nil {
			t.Fatalf("LookupCredentialByEmail: %v", err)
		}
		if cred == nil {
			t.Fatal("LookupCredentialByEmail returned nil for a known email_key")
		}
		if cred.Hash != "" {
			t.Errorf("cred.Hash = %q, want empty for an account with no password_credentials row", cred.Hash)
		}
	})

	for name, key := range map[string]string{"unknown email": "nobody@example.com", "empty email": ""} {
		t.Run(name, func(t *testing.T) {
			cred, err := j.Accounts().LookupCredentialByEmail(key)
			if err != nil {
				t.Fatalf("LookupCredentialByEmail(%q): %v", key, err)
			}
			if cred != nil {
				t.Errorf("LookupCredentialByEmail(%q) = %+v, want nil", key, cred)
			}
		})
	}
}

// -- redaction ---------------------------------------------------------------

// sentinelPassword is a value that appears nowhere else in this repository,
// so a test can assert its absence from an error string and know the absence
// is meaningful.
const sentinelPassword = "Zz-sentinel-pw-41d3c9f0-never-store-me"

// assertRedacted holds the identity write paths to internal/accounts' error
// contract: what an operator sees names the failing operation and nothing
// else -- no SQL, no driver text, no email, no credential material.
func assertRedacted(t *testing.T, text string) {
	t.Helper()
	lower := strings.ToLower(text)
	for _, forbidden := range []string{
		sentinelPassword, "operator@example.com", "argon2id",
		"insert", "select", "sqlite", "constraint", "bootstrap_state", "users(",
	} {
		if strings.Contains(lower, strings.ToLower(forbidden)) {
			t.Errorf("error text %q leaks %q", text, forbidden)
		}
	}
}
