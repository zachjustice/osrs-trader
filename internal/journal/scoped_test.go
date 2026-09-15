package journal

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

func fp(v float64) *float64 { return &v }

func sp(v string) *string { return &v }

func newTestJournal(t *testing.T) *Journal {
	t.Helper()
	j, err := Open(filepath.Join(t.TempDir(), "journal.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { j.Close() })
	return j
}

// seedUser inserts one `users` row directly, bypassing the bootstrap write
// path in accounts.go -- which is exactly-once, so it can mint at most one
// account and cannot furnish the two Portfolios most of these tests need.
// Seeding the raw table also keeps the read and ownership paths tested
// against the table shape rather than against another of this package's
// writers.
func seedUser(t *testing.T, j *Journal, userID, email, displayName, status, role string, createdAtMs int64) {
	t.Helper()
	if _, err := j.db.Exec(
		`INSERT INTO users (user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		userID, email, strings.ToLower(email), displayName, status, role, createdAtMs, createdAtMs,
	); err != nil {
		t.Fatalf("seed user %s: %v", userID, err)
	}
}

// newTestAccount seeds one account and returns its scoped repository -- the
// only way this package exposes a personal row.
func newTestAccount(t *testing.T, j *Journal, userID string) *UserJournal {
	t.Helper()
	seedUser(t, j, userID, userID+"@example.com", userID, "active", "user", 1)
	u, err := j.ForUser(auth.UserID(userID))
	if err != nil {
		t.Fatalf("ForUser(%s): %v", userID, err)
	}
	return u
}

func seedOffer(t *testing.T, j *Journal, userID, uuid string) {
	t.Helper()
	if _, err := j.db.Exec(
		`INSERT INTO ge_offers (user_id, uuid, item_id, item_name, is_buy, price,
		                        qty_filled, qty_total, state, imported_at_ms)
		 VALUES (?, ?, 554, 'Fire rune', 1, 100, 0, 10, 'BUYING', 1)`,
		userID, uuid,
	); err != nil {
		t.Fatalf("seed offer %s/%s: %v", userID, uuid, err)
	}
}

func seedDevice(t *testing.T, j *Journal, userID, deviceID string) {
	t.Helper()
	if _, err := j.db.Exec(
		`INSERT INTO plugin_devices (device_id, user_id, name, created_at_ms) VALUES (?, ?, 'RuneLite', 1)`,
		deviceID, userID,
	); err != nil {
		t.Fatalf("seed device %s/%s: %v", userID, deviceID, err)
	}
}

// -- ownership plumbing ------------------------------------------------------

// TestForUserRejectsAbsentIdentity pins the rule that makes the rest of this
// package safe to use: there is no repository without an owner, so no call
// site can accidentally write an unscoped query.
func TestForUserRejectsAbsentIdentity(t *testing.T) {
	j := newTestJournal(t)
	for name, id := range map[string]auth.UserID{
		"empty":             "",
		"spaces":            "   ",
		"unicode blanks":    "  ",
		"tab and newline":   "\t\n",
		"zero-value UserID": auth.UserID(""),
	} {
		t.Run(name, func(t *testing.T) {
			u, err := j.ForUser(id)
			if !errors.Is(err, ErrNoOwner) {
				t.Fatalf("ForUser(%q) error = %v, want ErrNoOwner", id, err)
			}
			if u != nil {
				t.Errorf("ForUser(%q) returned a usable repository: %+v", id, u)
			}
		})
	}
}

func TestForUserCarriesItsOwner(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")
	if u.UserID() != auth.UserID("u1") {
		t.Errorf("UserID() = %q, want u1", u.UserID())
	}
}
