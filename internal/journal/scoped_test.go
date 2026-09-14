package journal

import (
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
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

// seedUser inserts one `users` row directly (bypassing internal/accounts'
// bootstrap write path, which this package has no dependency on) so the
// read and ownership paths here are tested against the raw table shape.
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

// TestScopedRepositoryExposesNoRawPool guards the property that makes "there
// is no unscoped query to write" true rather than merely intended.
//
// UserJournal is what handlers and commands hold to reach PERSONAL rows. If
// it ever hands one of them the connection pool, every guarantee in this
// package's doc comment becomes a convention: the caller can write whatever
// SQL it likes, against whatever owner it likes, and nothing in the type
// system notices. The one package that genuinely needs the pool
// (internal/tradelog/offers, which composes its own SQL over the offer
// tables) takes it through journal.Borrow -- a named seam, greppable in
// full, rather than a method every caller of every personal API can reach.
//
// What this does NOT claim: Journal.DB() still exists and still returns the
// unscoped pool, because the identity tables (users, credentials, bootstrap
// state) have no Account to scope by and internal/accounts is built on it.
// The property guarded here is narrower and is the one that matters for
// ownership: the handle you get by NAMING an Account gives you typed records
// and nothing else.
//
// A method on UserJournal returning *sql.DB, *sql.Tx, *sql.Conn or *sql.Stmt
// fails this test. That is the intended outcome: put it on Borrowed instead.
// A method that smuggles the pool inside some other struct would slip past,
// which is the limit of a reflection guard -- it catches the accident, not
// somebody determined to work around it.
func TestScopedRepositoryExposesNoRawPool(t *testing.T) {
	raw := map[reflect.Type]bool{
		reflect.TypeOf((*sql.DB)(nil)):   true,
		reflect.TypeOf((*sql.Tx)(nil)):   true,
		reflect.TypeOf((*sql.Conn)(nil)): true,
		reflect.TypeOf((*sql.Stmt)(nil)): true,
	}
	repo := reflect.TypeOf((*UserJournal)(nil))
	for i := 0; i < repo.NumMethod(); i++ {
		m := repo.Method(i)
		for out := 0; out < m.Type.NumOut(); out++ {
			if raw[m.Type.Out(out)] {
				t.Errorf("UserJournal.%s returns %s: the scoped repository must not hand out raw database access (see journal.Borrow)",
					m.Name, m.Type.Out(out))
			}
		}
	}
}
