package journal

import (
	"context"
	"database/sql"
	"errors"
	"hash/fnv"
	"reflect"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal/journaltest"
)

func fp(v float64) *float64 { return &v }

func sp(v string) *string { return &v }

func newTestJournal(t *testing.T) *Journal {
	t.Helper()
	j, err := Open(journaltest.Fresh(t, createFreshJournal))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { j.Close() })
	return j
}

// createFreshJournal is journaltest.Fresh's template recipe: what Open does
// with an empty path, closed so the file stands alone.
func createFreshJournal(path string) error {
	j, err := Open(path)
	if err != nil {
		return err
	}
	return j.Close()
}

// seedUser inserts one `users` row directly, so a test can furnish Accounts
// in any status and role without going through the registration write path.
// Seeding the raw table also keeps the read and ownership paths tested
// against the table shape rather than against another of this package's
// writers.
func seedUser(t *testing.T, j *Journal, userID, email, displayName, status, role string, createdAtMs int64) {
	t.Helper()
	if _, err := j.db.Exec(
		`INSERT INTO users (user_id, email, email_key, display_name, status, role, email_verified_at_ms, created_at_ms, updated_at_ms)
		 VALUES (?, ?, ?, ?, ?, ?, CASE WHEN ? = 'active' THEN ? END, ?, ?)`,
		userID, email, strings.ToLower(email), displayName, status, role, status, createdAtMs, createdAtMs, createdAtMs,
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

// mainCharacter is the Character these tests link for an Account unless
// they name another one; raw SQL spells it as user_id || '-main'.
func mainCharacter(userID string) string { return userID + "-main" }

// seedCharacter links characterID to userID directly, as detection would
// without its Primary or assignment, and is a no-op when it is linked
// already. The account hash is derived from the id, so every seeded Character
// of one Account has its own.
func seedCharacter(t testing.TB, j *Journal, userID, characterID string) {
	t.Helper()
	h := fnv.New64a()
	h.Write([]byte(characterID))
	if _, err := j.db.Exec(
		`INSERT OR IGNORE INTO characters (character_id, user_id, account_hash, membership, linked_at_ms)
		 VALUES (?, ?, ?, 'unknown', 1)`,
		characterID, userID, int64(h.Sum64()>>1),
	); err != nil {
		t.Fatalf("seed character %s/%s: %v", userID, characterID, err)
	}
}

// characterPortfolio links characterID to u's Account when it is not yet and
// returns its Portfolio.
func characterPortfolio(t testing.TB, u *UserJournal, characterID string) *Portfolio {
	t.Helper()
	seedCharacter(t, u.j, string(u.userID), characterID)
	pf, err := u.CharacterPortfolio(context.Background(), characterID)
	if err != nil {
		t.Fatalf("CharacterPortfolio(%s): %v", characterID, err)
	}
	return pf
}

// portfolioOf is the Portfolio of u's main Character.
func portfolioOf(t testing.TB, u *UserJournal) *Portfolio {
	t.Helper()
	return characterPortfolio(t, u, mainCharacter(string(u.userID)))
}

// seedOffer writes one Offer into userID's main Character.
func seedOffer(t *testing.T, j *Journal, userID, uuid string) {
	t.Helper()
	seedOfferFor(t, j, userID, mainCharacter(userID), uuid)
}

func seedOfferFor(t *testing.T, j *Journal, userID, characterID, uuid string) {
	t.Helper()
	seedCharacter(t, j, userID, characterID)
	if _, err := j.db.Exec(
		`INSERT INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price,
		                        qty_filled, qty_total, state, imported_at_ms)
		 VALUES (?, ?, ?, 554, 'Fire rune', 1, 100, 0, 10, 'BUYING', 1)`,
		userID, characterID, uuid,
	); err != nil {
		t.Fatalf("seed offer %s/%s/%s: %v", userID, characterID, uuid, err)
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
// system notices. Offer and override persistence lives in this package behind
// Account-bound repositories, so callers have no reason to reach the pool.
//
// A method on UserJournal returning *sql.DB, *sql.Tx, *sql.Conn or *sql.Stmt
// fails this test. A method that smuggles the pool inside some other struct
// would slip past, which is the limit of a reflection guard -- it catches the
// accident, not somebody determined to work around it.
func TestScopedRepositoryExposesNoRawPool(t *testing.T) {
	assertExposesNoRawPool(t, reflect.TypeOf((*UserJournal)(nil)))
}

// TestPortfolioIsReachedOnlyThroughAnOwnedAccount pins the Account/Portfolio
// split: Portfolio operations take no owner or Portfolio identifier, and the
// Account repository carries none of the Portfolio's queries.
func TestPortfolioIsReachedOnlyThroughAnOwnedAccount(t *testing.T) {
	assertExposesNoRawPool(t, reflect.TypeOf((*Portfolio)(nil)))

	owner := reflect.TypeOf(auth.UserID(""))
	p := reflect.TypeOf((*Portfolio)(nil))
	for i := 0; i < p.NumMethod(); i++ {
		m := p.Method(i)
		for in := 1; in < m.Type.NumIn(); in++ {
			if m.Type.In(in) == owner {
				t.Errorf("Portfolio.%s takes an owner argument; the Portfolio is bound by its Account", m.Name)
			}
		}
	}

	allowed := map[string]bool{
		"CharacterPortfolio": true, "SelectCharacter": true, "UserID": true,
		"PluginDevices": true, "UpdateDisplayName": true, "Characters": true, "Billing": true,
	}
	account := reflect.TypeOf((*UserJournal)(nil))
	got := map[string]bool{}
	for i := 0; i < account.NumMethod(); i++ {
		name := account.Method(i).Name
		got[name] = true
		if !allowed[name] {
			t.Errorf("UserJournal.%s is not an allowed Account operation: Portfolio operations belong on Portfolio, and Account operations must be added to the allowlist on purpose", name)
		}
	}
	for name := range allowed {
		if !got[name] {
			t.Errorf("UserJournal.%s is on the Account allowlist but missing", name)
		}
	}
}

// TestJournalExposesNoRawPool extends the same guard to the UNSCOPED handle,
// which is what makes "every query against journal.db lives in this package"
// mechanical rather than conventional.
//
// Journal used to hand out its connection pool for the callers that operate
// on the whole file rather than on one Account's records -- the identity
// tables having no Account to scope by. Those queries live here now, behind
// Accounts, so there is nothing left for a raw handle to be needed FOR, and
// no way for a second package to start composing SQL against tables this one
// owns the schema for.
func TestJournalExposesNoRawPool(t *testing.T) {
	assertExposesNoRawPool(t, reflect.TypeOf((*Journal)(nil)))
}

func assertExposesNoRawPool(t *testing.T, repo reflect.Type) {
	t.Helper()
	raw := map[reflect.Type]bool{
		reflect.TypeOf((*sql.DB)(nil)):   true,
		reflect.TypeOf((*sql.Tx)(nil)):   true,
		reflect.TypeOf((*sql.Conn)(nil)): true,
		reflect.TypeOf((*sql.Stmt)(nil)): true,
	}
	for i := 0; i < repo.NumMethod(); i++ {
		m := repo.Method(i)
		for out := 0; out < m.Type.NumOut(); out++ {
			if raw[m.Type.Out(out)] {
				t.Errorf("%s.%s returns %s: this package must not hand out raw database access",
					repo.Elem().Name(), m.Name, m.Type.Out(out))
			}
		}
	}
}
