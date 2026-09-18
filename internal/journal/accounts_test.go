package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/internal/accounts"
	"github.com/zachjustice/osrs-trader/internal/auth"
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
	assertIdentitySchema(t, j.db)

	nullPrimaryKeys := map[string]string{
		"users.user_id": `INSERT INTO users
			(user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
			VALUES (NULL, 'null-user@example.com', 'null-user@example.com', 'Name', 'active', 'user', 1, 1)`,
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
			 VALUES (?, ?, ?, 'Name', 'active', 'user', 1, 1)`,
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
		 VALUES ('bad-role', 'c@d.com', 'c@d.com', 'Name', 'active', 'superuser', 1, 1)`,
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

// -- the bootstrap write -----------------------------------------------------
//
// These tests moved here with the transaction itself: the four-table write
// and its staged fault-injection seam now live in this package, so the suite
// that proves "all four rows or none" has to live beside them.

// sentinelPassword is a value that appears nowhere else in this repository,
// so a test can assert its absence from an error string or a stored row and
// know the absence is meaningful.
const sentinelPassword = "Zz-sentinel-pw-41d3c9f0-never-store-me"

func validBootstrapRequest() accounts.BootstrapRequest {
	return accounts.BootstrapRequest{
		Email:       "  Operator@Example.COM  ",
		DisplayName: "  Operator  ",
		Password:    []byte(sentinelPassword),
		NowMS:       1_700_000_000_000,
	}
}

type identityRow struct {
	userID            string
	email             string
	emailKey          string
	displayName       string
	status            string
	role              string
	emailVerifiedAtMS sql.NullInt64
	createdAtMS       int64
	updatedAtMS       int64
}

func readSoleUser(t *testing.T, db *sql.DB) identityRow {
	t.Helper()
	var r identityRow
	if err := db.QueryRow(`SELECT user_id, email, email_key, display_name, status, role,
		email_verified_at_ms, created_at_ms, updated_at_ms FROM users`).Scan(
		&r.userID, &r.email, &r.emailKey, &r.displayName, &r.status, &r.role,
		&r.emailVerifiedAtMS, &r.createdAtMS, &r.updatedAtMS); err != nil {
		t.Fatalf("read sole user: %v", err)
	}
	return r
}

func countRows(t *testing.T, db *sql.DB, table string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// identityCounts is the four-row set the bootstrap transaction writes: all
// four land together or none of them do.
func identityCounts(t *testing.T, db *sql.DB) [4]int {
	t.Helper()
	return [4]int{
		countRows(t, db, "users"),
		countRows(t, db, "password_credentials"),
		countRows(t, db, "security_events"),
		countRows(t, db, "bootstrap_state"),
	}
}

func TestBootstrapCreatesPendingAdmin(t *testing.T) {
	j := newTestJournal(t)

	got, err := j.Accounts().Bootstrap(context.Background(), validBootstrapRequest())
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	if got.UserID == "" {
		t.Fatal("Bootstrap returned an empty UserID")
	}
	if got.SetupStatus != accounts.SetupStatusCompleted {
		t.Errorf("SetupStatus = %q, want %q", got.SetupStatus, accounts.SetupStatusCompleted)
	}

	row := readSoleUser(t, j.db)
	if row.userID != string(got.UserID) {
		t.Errorf("stored user_id = %q, want %q", row.userID, got.UserID)
	}
	if row.role != string(auth.RoleAdmin) {
		t.Errorf("role = %q, want %q", row.role, auth.RoleAdmin)
	}
	if row.status != string(auth.StatusPending) {
		t.Errorf("status = %q, want %q", row.status, auth.StatusPending)
	}
	if row.emailVerifiedAtMS.Valid {
		t.Errorf("email_verified_at_ms = %d, want NULL", row.emailVerifiedAtMS.Int64)
	}
	// NormalizeEmail trims for display and additionally lowercases for the key.
	if row.email != "Operator@Example.COM" {
		t.Errorf("email = %q, want the trimmed display form", row.email)
	}
	if row.emailKey != "operator@example.com" {
		t.Errorf("email_key = %q, want the lowercased lookup form", row.emailKey)
	}
	if row.displayName != "Operator" {
		t.Errorf("display_name = %q, want the trimmed label", row.displayName)
	}
	if row.createdAtMS != 1_700_000_000_000 || row.updatedAtMS != 1_700_000_000_000 {
		t.Errorf("timestamps = (%d, %d), want both 1700000000000", row.createdAtMS, row.updatedAtMS)
	}

	if counts := identityCounts(t, j.db); counts != [4]int{1, 1, 1, 1} {
		t.Fatalf("row counts = %v, want one of each", counts)
	}
}

// TestBootstrapIsVisibleToTheAccountsReadPaths closes the loop this
// repository now owns end to end: the account the bootstrap transaction
// wrote is the one `flip accounts list` and `--user` resolution see.
func TestBootstrapIsVisibleToTheAccountsReadPaths(t *testing.T) {
	j := newTestJournal(t)

	res, err := j.Accounts().Bootstrap(context.Background(), validBootstrapRequest())
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}

	users, err := j.Accounts().AllUsers()
	if err != nil {
		t.Fatalf("AllUsers: %v", err)
	}
	if len(users) != 1 || users[0].UserID != res.UserID {
		t.Fatalf("AllUsers = %+v, want only the bootstrapped administrator %q", users, res.UserID)
	}
	if users[0].Role != auth.RoleAdmin || users[0].Status != auth.StatusPending {
		t.Errorf("listed account = (%s, %s), want (admin, pending)", users[0].Role, users[0].Status)
	}

	found, err := j.Accounts().LookupUser(res.UserID)
	if err != nil {
		t.Fatalf("LookupUser: %v", err)
	}
	if found == nil || found.DisplayName != "Operator" {
		t.Errorf("LookupUser = %+v, want the bootstrapped administrator", found)
	}
}

func TestBootstrapStoresAVerifiableCredentialAndNeverThePassword(t *testing.T) {
	j := newTestJournal(t)

	res, err := j.Accounts().Bootstrap(context.Background(), validBootstrapRequest())
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}

	var userID, hash string
	var changedAt int64
	if err := j.db.QueryRow(`SELECT user_id, password_hash, changed_at_ms FROM password_credentials`).
		Scan(&userID, &hash, &changedAt); err != nil {
		t.Fatalf("read credential: %v", err)
	}
	if userID != string(res.UserID) {
		t.Errorf("credential user_id = %q, want %q", userID, res.UserID)
	}
	if changedAt != 1_700_000_000_000 {
		t.Errorf("changed_at_ms = %d, want 1700000000000", changedAt)
	}
	if strings.Contains(hash, sentinelPassword) {
		t.Fatal("password_hash contains the plaintext password")
	}
	stored := auth.EncodedHash(hash)
	if _, err := auth.VerifyPassword([]byte(sentinelPassword), &stored); err != nil {
		t.Fatalf("stored credential does not verify the bootstrap password: %v", err)
	}
	if _, err := auth.VerifyPassword([]byte("wrong-password"), &stored); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("wrong password verify error = %v, want ErrInvalidCredentials", err)
	}
}

func TestBootstrapRecordsAnAllowlistedSecurityEvent(t *testing.T) {
	j := newTestJournal(t)

	res, err := j.Accounts().Bootstrap(context.Background(), validBootstrapRequest())
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}

	var eventID, eventType, outcome, metadata string
	var occurredAt int64
	var actor, subject, requestID sql.NullString
	if err := j.db.QueryRow(`SELECT event_id, occurred_at_ms, actor_user_id, subject_user_id,
		event_type, outcome, request_id, metadata_json FROM security_events`).Scan(
		&eventID, &occurredAt, &actor, &subject, &eventType, &outcome, &requestID, &metadata); err != nil {
		t.Fatalf("read security event: %v", err)
	}
	if eventID == "" {
		t.Error("event_id is empty")
	}
	if occurredAt != 1_700_000_000_000 {
		t.Errorf("occurred_at_ms = %d, want 1700000000000", occurredAt)
	}
	if actor.Valid {
		t.Errorf("actor_user_id = %q, want NULL (no authenticated principal bootstraps)", actor.String)
	}
	if !subject.Valid || subject.String != string(res.UserID) {
		t.Errorf("subject_user_id = %v, want %q", subject, res.UserID)
	}
	if eventType != EventTypeBootstrapAdminCreated {
		t.Errorf("event_type = %q, want %q", eventType, EventTypeBootstrapAdminCreated)
	}
	if outcome != OutcomeSuccess {
		t.Errorf("outcome = %q, want %q", outcome, OutcomeSuccess)
	}
	if requestID.Valid {
		t.Errorf("request_id = %q, want NULL (there is no request)", requestID.String)
	}

	// The allowlist is the whole point: metadata_json must carry exactly
	// these keys, and never email, credential material, IPs or cookies.
	var fields map[string]any
	if err := json.Unmarshal([]byte(metadata), &fields); err != nil {
		t.Fatalf("metadata_json is not an object: %v", err)
	}
	want := map[string]any{"source": "cli", "role": "admin", "status": "pending"}
	if len(fields) != len(want) {
		t.Fatalf("metadata_json keys = %v, want exactly %v", fields, want)
	}
	for k, v := range want {
		if fields[k] != v {
			t.Errorf("metadata_json[%q] = %v, want %v", k, fields[k], v)
		}
	}
	for _, forbidden := range []string{sentinelPassword, "operator@example.com", "Operator@Example.COM"} {
		if strings.Contains(strings.ToLower(metadata), strings.ToLower(forbidden)) {
			t.Errorf("metadata_json leaks %q", forbidden)
		}
	}
}

func TestBootstrapMarksBootstrapStateCompleted(t *testing.T) {
	j := newTestJournal(t)

	res, err := j.Accounts().Bootstrap(context.Background(), validBootstrapRequest())
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}

	var singleton int
	var completedAt int64
	var owner sql.NullString
	if err := j.db.QueryRow(`SELECT singleton, completed_at_ms, initial_owner_id FROM bootstrap_state`).
		Scan(&singleton, &completedAt, &owner); err != nil {
		t.Fatalf("read bootstrap_state: %v", err)
	}
	if singleton != 1 {
		t.Errorf("singleton = %d, want 1", singleton)
	}
	if completedAt != 1_700_000_000_000 {
		t.Errorf("completed_at_ms = %d, want 1700000000000", completedAt)
	}
	if !owner.Valid || owner.String != string(res.UserID) {
		t.Errorf("initial_owner_id = %v, want %q", owner, res.UserID)
	}
}

func TestBootstrapTwiceFailsClosedAndChangesNothing(t *testing.T) {
	j := newTestJournal(t)

	first, err := j.Accounts().Bootstrap(context.Background(), validBootstrapRequest())
	if err != nil {
		t.Fatalf("first Bootstrap: %v", err)
	}
	before := snapshotIdentity(t, j.db)

	second := validBootstrapRequest()
	second.Email = "intruder@example.com"
	second.DisplayName = "Intruder"
	second.Password = []byte("a-different-password")
	second.NowMS = 1_700_000_999_000
	res, err := j.Accounts().Bootstrap(context.Background(), second)
	if !errors.Is(err, accounts.ErrAlreadyBootstrapped) {
		t.Fatalf("second Bootstrap error = %v, want ErrAlreadyBootstrapped", err)
	}
	if res != (accounts.BootstrapResult{}) {
		t.Errorf("second Bootstrap result = %+v, want the zero value", res)
	}
	if got := snapshotIdentity(t, j.db); got != before {
		t.Errorf("identity state changed:\n got %q\nwant %q", got, before)
	}
	if readSoleUser(t, j.db).userID != string(first.UserID) {
		t.Error("the winning administrator was replaced")
	}
}

func TestAlreadyBootstrappedErrorIsRedacted(t *testing.T) {
	j := newTestJournal(t)

	if _, err := j.Accounts().Bootstrap(context.Background(), validBootstrapRequest()); err != nil {
		t.Fatalf("first Bootstrap: %v", err)
	}
	_, err := j.Accounts().Bootstrap(context.Background(), validBootstrapRequest())
	if err == nil {
		t.Fatal("expected an error")
	}
	assertRedacted(t, err.Error())
}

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

// snapshotIdentity renders every identity row with SQLite's own quote()
// representation, so NULL/integer/text identity survives the comparison
// without being converted through Go types.
func snapshotIdentity(t *testing.T, db *sql.DB) string {
	t.Helper()
	var b strings.Builder
	queries := []string{
		`SELECT quote(user_id)||quote(email)||quote(email_key)||quote(display_name)||
			quote(status)||quote(role)||quote(email_verified_at_ms)||quote(created_at_ms)||
			quote(updated_at_ms) FROM users ORDER BY user_id`,
		`SELECT quote(user_id)||quote(password_hash)||quote(changed_at_ms)
			FROM password_credentials ORDER BY user_id`,
		`SELECT quote(event_id)||quote(occurred_at_ms)||quote(actor_user_id)||
			quote(subject_user_id)||quote(event_type)||quote(outcome)||quote(request_id)||
			quote(metadata_json) FROM security_events ORDER BY event_id`,
		`SELECT quote(singleton)||quote(completed_at_ms)||quote(initial_owner_id)
			FROM bootstrap_state ORDER BY singleton`,
	}
	for _, q := range queries {
		rows, err := db.Query(q)
		if err != nil {
			t.Fatalf("snapshot query: %v", err)
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				rows.Close()
				t.Fatalf("scan snapshot: %v", err)
			}
			b.WriteString(line)
			b.WriteString("\n")
		}
		rows.Close()
		b.WriteString("--\n")
	}
	return b.String()
}

func TestBootstrapConcurrentlyLeavesExactlyOneAdministrator(t *testing.T) {
	j := newTestJournal(t)

	// Every contender is held at the transaction boundary until all of them
	// have reached it, then released together -- so this is a race over the
	// bootstrap_state transition itself, not over goroutine start order.
	const contenders = 6
	var arrived sync.WaitGroup
	arrived.Add(contenders)
	release := make(chan struct{})
	t.Cleanup(func() { bootstrapStageHook = nil })
	bootstrapStageHook = func(s bootstrapStage) error {
		if s == bootstrapStageBeforeBegin {
			arrived.Done()
			<-release
		}
		return nil
	}

	var done sync.WaitGroup
	results := make([]error, contenders)
	ids := make([]auth.UserID, contenders)
	for i := range contenders {
		done.Add(1)
		go func() {
			defer done.Done()
			req := validBootstrapRequest()
			req.Email = "operator@example.com"
			res, err := bootstrapRetryingBusy(t, j, req)
			results[i], ids[i] = err, res.UserID
		}()
	}
	arrived.Wait()
	close(release)
	done.Wait()

	winners := 0
	for i, err := range results {
		switch {
		case err == nil:
			winners++
			if ids[i] == "" {
				t.Error("a winning Bootstrap returned an empty UserID")
			}
		case errors.Is(err, accounts.ErrAlreadyBootstrapped):
			if ids[i] != "" {
				t.Error("a losing Bootstrap returned a UserID")
			}
		default:
			t.Errorf("contender %d: unexpected error %v", i, err)
		}
	}
	if winners != 1 {
		t.Fatalf("winners = %d, want exactly 1", winners)
	}
	if counts := identityCounts(t, j.db); counts != [4]int{1, 1, 1, 1} {
		t.Fatalf("row counts = %v, want one of each", counts)
	}
	// The durable end state is the assertion; which contender won is not.
	winner := readSoleUser(t, j.db)
	if winner.role != string(auth.RoleAdmin) || winner.status != string(auth.StatusPending) {
		t.Errorf("surviving account = (%s, %s), want (admin, pending)", winner.role, winner.status)
	}
}

// bootstrapRetryingBusy retries past auth.ErrPasswordHashBusy, which this
// test would otherwise hit whenever the number of contenders exceeds
// internal/auth's hashing-concurrency bound. A contender that never got a
// hashing slot never reached the transaction, so counting it as a "loser"
// would quietly weaken the race this test exists to run.
func bootstrapRetryingBusy(t *testing.T, j *Journal, req accounts.BootstrapRequest) (accounts.BootstrapResult, error) {
	t.Helper()
	for attempt := 0; ; attempt++ {
		res, err := j.Accounts().Bootstrap(context.Background(), req)
		if !errors.Is(err, auth.ErrPasswordHashBusy) {
			return res, err
		}
		if attempt >= 100 {
			return res, err
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestBootstrapRollsBackEveryStage(t *testing.T) {
	for _, failAt := range allBootstrapStages {
		t.Run(string(failAt), func(t *testing.T) {
			j := newTestJournal(t)

			injected := errors.New("injected failure")
			t.Cleanup(func() { bootstrapStageHook = nil })
			bootstrapStageHook = func(s bootstrapStage) error {
				if s == failAt {
					return injected
				}
				return nil
			}

			_, err := j.Accounts().Bootstrap(context.Background(), validBootstrapRequest())
			if !errors.Is(err, injected) {
				t.Fatalf("Bootstrap error = %v, want the injected failure", err)
			}
			if counts := identityCounts(t, j.db); counts != [4]int{0, 0, 0, 0} {
				t.Fatalf("row counts after a failure at %s = %v, want none", failAt, counts)
			}
		})
	}
}

// TestBootstrapRejectsInvalidInputBeforeWriting proves the policy layer's
// refusals still reach a caller through this method, and that a refused
// request leaves the identity tables untouched. internal/accounts covers the
// refusals themselves, without a database.
func TestBootstrapRejectsInvalidInputBeforeWriting(t *testing.T) {
	cases := map[string]func(*accounts.BootstrapRequest){
		"empty email":        func(r *accounts.BootstrapRequest) { r.Email = "   " },
		"malformed email":    func(r *accounts.BootstrapRequest) { r.Email = "not-an-email" },
		"empty display name": func(r *accounts.BootstrapRequest) { r.DisplayName = "  " },
		"long display name": func(r *accounts.BootstrapRequest) {
			r.DisplayName = strings.Repeat("n", accounts.MaxDisplayNameBytes+1)
		},
		"empty password":     func(r *accounts.BootstrapRequest) { r.Password = nil },
		"oversized password": func(r *accounts.BootstrapRequest) { r.Password = make([]byte, auth.MaxPasswordBytes+1) },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			j := newTestJournal(t)
			req := validBootstrapRequest()
			mutate(&req)
			if _, err := j.Accounts().Bootstrap(context.Background(), req); err == nil {
				t.Fatal("expected an error")
			} else {
				assertRedacted(t, err.Error())
			}
			if counts := identityCounts(t, j.db); counts != [4]int{0, 0, 0, 0} {
				t.Fatalf("row counts = %v, want none", counts)
			}
		})
	}
}

// TestBootstrapStorageFailureIsTypedAndRedacted provokes a real driver error
// -- not an injected one -- by removing a table the transaction writes to,
// and proves what reaches the caller names the failing step and nothing else.
// Without this, StorageError's whole reason for existing (see internal/accounts'
// package doc comment) is asserted nowhere.
func TestBootstrapStorageFailureIsTypedAndRedacted(t *testing.T) {
	j := newTestJournal(t)
	if _, err := j.db.Exec(`DROP TABLE password_credentials`); err != nil {
		t.Fatalf("drop password_credentials: %v", err)
	}

	_, err := j.Accounts().Bootstrap(context.Background(), validBootstrapRequest())
	var storage *StorageError
	if !errors.As(err, &storage) {
		t.Fatalf("error = %#v, want a *StorageError", err)
	}
	if storage.Op != StorageOpStoreCredential {
		t.Errorf("Op = %q, want %q", storage.Op, StorageOpStoreCredential)
	}
	assertRedacted(t, err.Error())
	// The failing write must take the account row with it.
	if n := countRows(t, j.db, "users"); n != 0 {
		t.Errorf("users rows = %d, want 0 after a rolled-back bootstrap", n)
	}
}
