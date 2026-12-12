package harness

import (
	"path/filepath"
	"testing"
)

func TestOpenJournalDBIdentityTextPrimaryKeysAreNotNull(t *testing.T) {
	db := OpenJournalDB(t, filepath.Join(t.TempDir(), "journal.db"))
	t.Cleanup(func() { db.Close() })

	cases := map[string]struct {
		table, column string
		statement     string
	}{
		"users.user_id": {table: "users", column: "user_id", statement: `INSERT INTO users
			(user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
			VALUES (NULL, 'null-user@example.com', 'null-user@example.com', 'Name', 'pending', 'user', 1, 1)`},
		"password_credentials.user_id": {table: "password_credentials", column: "user_id", statement: `INSERT INTO password_credentials
			(user_id, password_hash, changed_at_ms) VALUES (NULL, 'hash', 1)`},
		"security_events.event_id": {table: "security_events", column: "event_id", statement: `INSERT INTO security_events
			(event_id, occurred_at_ms, event_type, outcome, metadata_json)
			VALUES (NULL, 1, 'login', 'failure', '{}')`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var notNull int
			if err := db.QueryRow(`SELECT "notnull" FROM pragma_table_info(?) WHERE name = ?`,
				tc.table, tc.column,
			).Scan(&notNull); err != nil {
				t.Fatalf("inspect %s: %v", name, err)
			}
			if notNull != 1 {
				t.Errorf("%s notnull = %d, want 1", name, notNull)
			}
			if _, err := db.Exec(tc.statement); err == nil {
				t.Fatalf("expected NULL %s to be rejected", name)
			}
		})
	}
}
