package journal

import (
	"database/sql"
	"slices"
	"strings"
	"testing"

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
	users, err := j.AllUsers()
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

	users, err := j.AllUsers()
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

	found, err := j.LookupUser(auth.UserID("u1"))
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
			got, err := j.LookupUser(id)
			if err != nil {
				t.Fatalf("LookupUser(%q): %v", id, err)
			}
			if got != nil {
				t.Errorf("LookupUser(%q) = %+v, want nil", id, got)
			}
		})
	}
}
