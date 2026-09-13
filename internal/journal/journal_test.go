package journal

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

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

func mkSuggestion(itemID int64, name string) Suggestion {
	return Suggestion{
		ItemID: itemID, Name: name, BuyPrice: 100, SellPrice: 110, Qty: 10,
		NetUnit: 8, EProfit: 80, PBuy: 0.9, PSell: 0.9, Q: 0.1, HorizonHours: 4,
	}
}

func mkRun(createdAtMs int64) RunRecord {
	return RunRecord{
		CreatedAtMs: createdAtMs, Source: SourceCLI, GitSHA: "sha",
		Semantics: 6, Config: map[string]any{},
	}
}

func mustRecordRun(t *testing.T, u *UserJournal, rec RunRecord, rows ...Suggestion) int64 {
	t.Helper()
	runID, err := u.RecordRun(rec, rows)
	if err != nil {
		t.Fatalf("RecordRun: %v", err)
	}
	return runID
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

// -- runs: opaque identity, explicit time -----------------------------------

// TestRecordRunAllocatesDistinctIdentitiesAtOneMillisecond is the case the
// proof-of-concept schema could not represent: two invocations whose clocks
// agree exactly. They must become two runs with two identities, not one row
// silently reused.
func TestRecordRunAllocatesDistinctIdentitiesAtOneMillisecond(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")

	const pinned int64 = 1_700_000_000_000
	first := mustRecordRun(t, u, mkRun(pinned), mkSuggestion(1, "A"))
	second := mustRecordRun(t, u, mkRun(pinned), mkSuggestion(1, "A"))

	if first == second {
		t.Fatalf("two runs at the same millisecond reused identity %d", first)
	}
	for _, id := range []int64{first, second} {
		if id <= 0 || id > MaxSafeInteger {
			t.Errorf("allocated run id %d is outside the JSON safe-integer range", id)
		}
		run, err := u.GetRun(id)
		if err != nil {
			t.Fatalf("GetRun(%d): %v", id, err)
		}
		if run == nil {
			t.Fatalf("GetRun(%d) = nil; both invocations must be separate records", id)
		}
		if run.CreatedAtMs != pinned {
			t.Errorf("run %d created_at_ms = %d, want the pinned %d", id, run.CreatedAtMs, pinned)
		}
		if run.Source != SourceCLI {
			t.Errorf("run %d source = %q, want %q", id, run.Source, SourceCLI)
		}
		if run.ScoreGeneratedAtMs != nil {
			t.Errorf("run %d score_generated_at_ms = %v, want NULL when unknown", id, *run.ScoreGeneratedAtMs)
		}
	}

	rows, err := u.LoadSuggestions(nil, nil)
	if err != nil {
		t.Fatalf("LoadSuggestions: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("expected one suggestion per run (2), got %d: %+v", len(rows), rows)
	}
}

// TestRunIdentityIsNotTime pins the separation the whole schema change
// exists for: allocation order and event time are independent, and every
// ordering/filtering read goes by time.
func TestRunIdentityIsNotTime(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")

	// Allocated first, but stamped LAST in event time.
	newest := mustRecordRun(t, u, mkRun(3_000), mkSuggestion(1, "A"))
	oldest := mustRecordRun(t, u, mkRun(1_000), mkSuggestion(2, "B"))
	middle := mustRecordRun(t, u, mkRun(2_000), mkSuggestion(3, "C"))

	runs, err := u.AllRuns()
	if err != nil {
		t.Fatalf("AllRuns: %v", err)
	}
	gotOrder := []int64{runs[0].RunID, runs[1].RunID, runs[2].RunID}
	wantOrder := []int64{oldest, middle, newest}
	if !slices.Equal(gotOrder, wantOrder) {
		t.Errorf("AllRuns order = %v, want chronological %v", gotOrder, wantOrder)
	}

	since := int64(1_500)
	until := int64(2_500)
	rows, err := u.LoadSuggestions(&since, &until)
	if err != nil {
		t.Fatalf("LoadSuggestions: %v", err)
	}
	if len(rows) != 1 || rows[0].RunID != middle {
		t.Fatalf("time-bounded LoadSuggestions = %+v, want only the run at 2000ms (id %d)", rows, middle)
	}
}

// TestAllRunsBreaksTiesByIdentity pins the documented total order: two runs
// CAN share a created_at_ms, so the id is the tie break rather than the
// result being nondeterministic.
func TestAllRunsBreaksTiesByIdentity(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")

	first := mustRecordRun(t, u, mkRun(5_000))
	second := mustRecordRun(t, u, mkRun(5_000))
	third := mustRecordRun(t, u, mkRun(4_000))

	runs, err := u.AllRuns()
	if err != nil {
		t.Fatalf("AllRuns: %v", err)
	}
	got := []int64{runs[0].RunID, runs[1].RunID, runs[2].RunID}
	if !slices.Equal(got, []int64{third, first, second}) {
		t.Errorf("AllRuns order = %v, want [%d %d %d]", got, third, first, second)
	}
}

func TestRecordRunRoundTripsEveryRunField(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")

	scoreAt := int64(1_699_999_999_000)
	prefs := int64(3)
	rec := RunRecord{
		CreatedAtMs:        1_700_000_000_000,
		ScoreGeneratedAtMs: &scoreAt,
		Source:             SourceRecommendation,
		GitSHA:             "abc123",
		Semantics:          12,
		Config:             map[string]any{"gold": 1000000.0},
		RequestKey:         sp("req-1"),
		RequestHash:        sp("hash-1"),
		ResponseJSON:       sp(`{"items":[]}`),
		PreferencesVersion: &prefs,
	}
	runID := mustRecordRun(t, u, rec)

	run, err := u.GetRun(runID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if run.UserID != auth.UserID("u1") {
		t.Errorf("run owner = %q, want u1", run.UserID)
	}
	if run.ScoreGeneratedAtMs == nil || *run.ScoreGeneratedAtMs != scoreAt {
		t.Errorf("score_generated_at_ms = %v, want %d", run.ScoreGeneratedAtMs, scoreAt)
	}
	if run.Source != SourceRecommendation || run.GitSHA != "abc123" || run.Semantics != 12 {
		t.Errorf("unexpected run provenance: %+v", run)
	}
	if run.Config["gold"] != 1000000.0 {
		t.Errorf("config = %+v, want gold=1000000", run.Config)
	}
	if run.RequestKey == nil || *run.RequestKey != "req-1" ||
		run.RequestHash == nil || *run.RequestHash != "hash-1" ||
		run.ResponseJSON == nil || *run.ResponseJSON != `{"items":[]}` ||
		run.PreferencesVersion == nil || *run.PreferencesVersion != 3 {
		t.Errorf("reserved request/preferences fields did not round-trip: %+v", run)
	}
}

func TestSuggestionNullableFieldsRoundTrip(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")

	sw := 36.0
	sug := Suggestion{
		ItemID: 1, Name: "X", BuyPrice: 100, SellPrice: 110, Qty: 10,
		NetUnit: 8, EProfit: 80, PBuy: 0.9, PSell: 0.9,
		PBuyLCB: fp(0.8), PSellLCB: fp(0.75), EssBuy: fp(10), EssSell: fp(9),
		Q: 0.1, HorizonHours: 4, SellWindowHours: &sw, ExpectedHoldH: fp(12),
		ExpectedBuyWaitH: fp(1.5),
	}
	mustRecordRun(t, u, mkRun(1_000), sug)

	got, err := u.LoadSuggestions(nil, nil)
	if err != nil {
		t.Fatalf("LoadSuggestions: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 suggestion, got %d", len(got))
	}
	g := got[0]
	if g.PBuyLCB == nil || *g.PBuyLCB != 0.8 || g.SellWindowHours == nil || *g.SellWindowHours != 36.0 ||
		g.ExpectedHoldH == nil || *g.ExpectedHoldH != 12.0 || g.ExpectedBuyWaitH == nil || *g.ExpectedBuyWaitH != 1.5 {
		t.Errorf("nullable fields did not round-trip: %+v", g)
	}
}

func TestGetRunMissing(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")
	run, err := u.GetRun(999)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if run != nil {
		t.Errorf("expected nil for a missing run, got %+v", run)
	}
}

func TestRecordRunRejectsInvalidRunFacts(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")

	cases := map[string]RunRecord{
		"unknown source": {CreatedAtMs: 1, Source: "scheduler", GitSHA: "sha", Config: map[string]any{}},
		"empty source":   {CreatedAtMs: 1, Source: "", GitSHA: "sha", Config: map[string]any{}},
		"negative time":  {CreatedAtMs: -1, Source: SourceCLI, GitSHA: "sha", Config: map[string]any{}},
	}
	for name, rec := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := u.RecordRun(rec, nil); err == nil {
				t.Fatal("expected RecordRun to refuse the record")
			}
			runs, err := u.AllRuns()
			if err != nil {
				t.Fatalf("AllRuns: %v", err)
			}
			if len(runs) != 0 {
				t.Errorf("a refused RecordRun wrote %d run rows", len(runs))
			}
		})
	}
}

// TestRecordRunRejectsAnUnknownOwner pins that a repository cannot invent an
// Account: the composite ownership foreign key refuses a run for a user_id
// that has no `users` row, however the id got here.
func TestRecordRunRejectsAnUnknownOwner(t *testing.T) {
	j := newTestJournal(t)
	u, err := j.ForUser(auth.UserID("never-registered"))
	if err != nil {
		t.Fatalf("ForUser: %v", err)
	}
	if _, err := u.RecordRun(mkRun(1_000), []Suggestion{mkSuggestion(1, "A")}); err == nil {
		t.Fatal("expected a run for an unknown account to be rejected")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "FOREIGN KEY") {
		t.Errorf("expected a foreign key error, got: %v", err)
	}
}

// TestRecordRunIsAtomic pins the "one record" guarantee from both ends: a
// failure while writing the suggestions must roll the run back too, so an
// invocation never leaves a run with a partial shortlist under it.
func TestRecordRunIsAtomic(t *testing.T) {
	t.Run("unmarshalable config writes nothing", func(t *testing.T) {
		j := newTestJournal(t)
		u := newTestAccount(t, j, "u1")
		bad := mkRun(2_000)
		bad.Config = map[string]any{"bad": make(chan int)}
		if _, err := u.RecordRun(bad, []Suggestion{mkSuggestion(1, "X")}); err == nil {
			t.Fatal("expected RecordRun to fail on an unmarshalable config")
		}
		assertNoRunsOrSuggestions(t, j, u)
	})

	t.Run("a rejected suggestion rolls the run back", func(t *testing.T) {
		j := newTestJournal(t)
		u := newTestAccount(t, j, "u1")
		good := mkSuggestion(1, "Good")
		bad := mkSuggestion(2, "Bad")
		bad.PBuy = 1.5 // outside the probability CHECK
		if _, err := u.RecordRun(mkRun(2_000), []Suggestion{good, bad}); err == nil {
			t.Fatal("expected RecordRun to fail on an out-of-range probability")
		}
		assertNoRunsOrSuggestions(t, j, u)
	})
}

func assertNoRunsOrSuggestions(t *testing.T, j *Journal, u *UserJournal) {
	t.Helper()
	runs, err := u.AllRuns()
	if err != nil {
		t.Fatalf("AllRuns: %v", err)
	}
	if len(runs) != 0 {
		t.Errorf("expected no run to survive a rolled-back RecordRun, got %+v", runs)
	}
	var suggestions int
	if err := j.db.QueryRow("SELECT count(*) FROM suggestions").Scan(&suggestions); err != nil {
		t.Fatalf("count suggestions: %v", err)
	}
	if suggestions != 0 {
		t.Errorf("expected no suggestion to survive a rolled-back RecordRun, got %d", suggestions)
	}
}

// TestConcurrentRecordRunThroughSeparateRepositories is the multi-process
// case: two repository instances over their own connection pools, recording
// at the same pinned millisecond. Neither may reuse an identity, and every
// run must end up with its complete set of suggestions.
func TestConcurrentRecordRunThroughSeparateRepositories(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	seedJournal, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	seedUser(t, seedJournal, "u1", "u1@example.com", "U1", "active", "user", 1)
	if err := seedJournal.Close(); err != nil {
		t.Fatalf("Close seed journal: %v", err)
	}

	const writers = 8
	const pinned int64 = 1_700_000_000_000
	ids := make([]int64, writers)
	errs := make([]error, writers)
	var start sync.WaitGroup
	start.Add(1)
	var done sync.WaitGroup
	for i := range writers {
		done.Add(1)
		go func() {
			defer done.Done()
			own, err := Open(path)
			if err != nil {
				errs[i] = err
				return
			}
			defer own.Close()
			u, err := own.ForUser(auth.UserID("u1"))
			if err != nil {
				errs[i] = err
				return
			}
			start.Wait()
			ids[i], errs[i] = u.RecordRun(mkRun(pinned), []Suggestion{
				mkSuggestion(1, "A"), mkSuggestion(2, "B"),
			})
		}()
	}
	start.Done()
	done.Wait()

	seen := map[int64]bool{}
	for i, err := range errs {
		if err != nil {
			t.Fatalf("writer %d: %v", i, err)
		}
		if seen[ids[i]] {
			t.Fatalf("writer %d reused run id %d", i, ids[i])
		}
		seen[ids[i]] = true
	}

	reader, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reader.Close()
	u, err := reader.ForUser(auth.UserID("u1"))
	if err != nil {
		t.Fatalf("ForUser: %v", err)
	}
	runs, err := u.AllRuns()
	if err != nil {
		t.Fatalf("AllRuns: %v", err)
	}
	if len(runs) != writers {
		t.Fatalf("recorded %d runs, want %d", len(runs), writers)
	}
	for _, run := range runs {
		var n int
		if err := reader.db.QueryRow(
			"SELECT count(*) FROM suggestions WHERE user_id = ? AND run_id = ?", "u1", run.RunID,
		).Scan(&n); err != nil {
			t.Fatalf("count suggestions for run %d: %v", run.RunID, err)
		}
		if n != 2 {
			t.Errorf("run %d has %d suggestions, want a complete record of 2", run.RunID, n)
		}
	}
}

// -- two Accounts ------------------------------------------------------------

// TestRunsAndSuggestionsAreAccountScoped seeds two Accounts with the same
// item ids and overlapping times, and proves each read sees only its own.
func TestRunsAndSuggestionsAreAccountScoped(t *testing.T) {
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	bob := newTestAccount(t, j, "bob")

	aliceRun := mustRecordRun(t, alice, mkRun(1_000), mkSuggestion(554, "Fire rune"))
	bobRun := mustRecordRun(t, bob, mkRun(1_000), mkSuggestion(554, "Fire rune"), mkSuggestion(561, "Nature rune"))

	aliceRuns, err := alice.AllRuns()
	if err != nil {
		t.Fatalf("alice AllRuns: %v", err)
	}
	if len(aliceRuns) != 1 || aliceRuns[0].RunID != aliceRun {
		t.Fatalf("alice sees %+v, want only her own run %d", aliceRuns, aliceRun)
	}

	if run, err := alice.GetRun(bobRun); err != nil {
		t.Fatalf("alice GetRun(bob's run): %v", err)
	} else if run != nil {
		t.Errorf("alice read bob's run: %+v", run)
	}

	aliceSugs, err := alice.LoadSuggestions(nil, nil)
	if err != nil {
		t.Fatalf("alice LoadSuggestions: %v", err)
	}
	if len(aliceSugs) != 1 {
		t.Errorf("alice sees %d suggestions, want 1", len(aliceSugs))
	}
	bobSugs, err := bob.LoadSuggestions(nil, nil)
	if err != nil {
		t.Fatalf("bob LoadSuggestions: %v", err)
	}
	if len(bobSugs) != 2 {
		t.Errorf("bob sees %d suggestions, want 2", len(bobSugs))
	}
}

// TestRequestKeysAreIndependentAcrossAccounts pins user story 12 for the run
// table's idempotency key: one Account's chosen key must never block
// another's legitimate record, while a repeat within one Account is refused.
func TestRequestKeysAreIndependentAcrossAccounts(t *testing.T) {
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	bob := newTestAccount(t, j, "bob")

	rec := mkRun(1_000)
	rec.RequestKey = sp("shared-key")
	mustRecordRun(t, alice, rec)
	mustRecordRun(t, bob, rec)

	if _, err := alice.RecordRun(rec, nil); err == nil {
		t.Fatal("expected a repeated request key within one account to be refused")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "UNIQUE") {
		t.Errorf("expected a UNIQUE constraint error, got: %v", err)
	}

	// NULL request keys are not values and must never collide.
	mustRecordRun(t, alice, mkRun(1_000))
	mustRecordRun(t, alice, mkRun(1_000))
}

// TestCrossOwnerForeignKeysRejectRawSQL is the invariant the composite keys
// exist for: even hand-written SQL cannot attach one Account's record to
// another Account's parent. It forces a second physical pooled connection
// first, because PRAGMA foreign_keys is per-connection and a pool that
// grows mid-test must not quietly stop enforcing ownership.
func TestCrossOwnerForeignKeysRejectRawSQL(t *testing.T) {
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	bob := newTestAccount(t, j, "bob")

	aliceRun := mustRecordRun(t, alice, mkRun(1_000), mkSuggestion(554, "Fire rune"))
	seedOffer(t, j, "alice", "offer-a")
	seedOffer(t, j, "bob", "offer-b")
	seedDevice(t, j, "alice", "device-a")

	// Hold one connection busy so the statements below run on another.
	tx, err := j.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := tx.Exec("SELECT 1"); err != nil {
		t.Fatalf("exec on tx: %v", err)
	}
	defer tx.Rollback()

	cases := map[string]struct {
		query string
		args  []any
	}{
		"suggestion under another account's run": {
			`INSERT INTO suggestions (user_id, run_id, item_id, name, buy_price, sell_price, qty,
			                          net_unit, e_profit, p_buy, p_sell, q, horizon_hours)
			 VALUES ('bob', ?, 554, 'Fire rune', 100, 110, 10, 8, 80, 0.9, 0.9, 0.1, 4)`,
			[]any{aliceRun},
		},
		"decision under another account's run": {
			`INSERT INTO decisions (user_id, decided_at_ms, run_id, item_id, action, buy, sell, qty, net_unit, decision_id)
			 VALUES ('bob', 1, ?, 554, 'accept', 100, 110, 10, 8, 'd-1')`,
			[]any{aliceRun},
		},
		"decision linked to another account's offer": {
			`INSERT INTO decisions (user_id, decided_at_ms, run_id, item_id, action, buy, sell, qty, net_unit, offer_uuid, decision_id)
			 VALUES ('alice', 1, ?, 554, 'accept', 100, 110, 10, 8, 'offer-b', 'd-2')`,
			[]any{aliceRun},
		},
		"observation under another account's offer": {
			`INSERT INTO ge_offer_observations (user_id, event_id, offer_uuid, offer_seq, observed_at_ms,
			                                    qty_filled, state, kind, imported_at_ms)
			 VALUES ('bob', 'ev-1', 'offer-a', 0, 1, 0, 'BUYING', 'posted', 1)`,
			nil,
		},
		"override on another account's offer": {
			`INSERT INTO flip_overrides (user_id, uuid, override, updated_at_ms)
			 VALUES ('bob', 'offer-a', 'not_flip', 1)`,
			nil,
		},
		"notified fill on another account's offer": {
			`INSERT INTO notified_fills (user_id, uuid, notified_at_ms) VALUES ('bob', 'offer-a', 1)`,
			nil,
		},
		"offer attributed to another account's device": {
			`INSERT INTO ge_offers (user_id, uuid, device_id, item_id, item_name, is_buy, price,
			                        qty_filled, qty_total, state, imported_at_ms)
			 VALUES ('bob', 'offer-c', 'device-a', 554, 'Fire rune', 1, 100, 0, 10, 'BUYING', 1)`,
			nil,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := j.db.Exec(tc.query, tc.args...); err == nil {
				t.Fatal("expected the cross-owner insert to be rejected")
			} else if !strings.Contains(strings.ToUpper(err.Error()), "FOREIGN KEY") {
				t.Errorf("expected a foreign key error, got: %v", err)
			}
		})
	}
	_ = bob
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

// TestSameClientIdentifiersMayBeReusedAcrossAccounts pins user story 12 for
// the client-chosen identifiers: two Accounts trading at the same time with
// the same plugin build legitimately produce the same offer UUIDs and event
// ids, and neither may block the other.
func TestSameClientIdentifiersMayBeReusedAcrossAccounts(t *testing.T) {
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	newTestAccount(t, j, "bob")

	seedOffer(t, j, "alice", "shared-uuid")
	seedOffer(t, j, "bob", "shared-uuid")

	for _, owner := range []string{"alice", "bob"} {
		if _, err := j.db.Exec(
			`INSERT INTO ge_offer_observations (user_id, event_id, offer_uuid, offer_seq, observed_at_ms,
			                                    qty_filled, state, kind, imported_at_ms)
			 VALUES (?, 'shared-event', 'shared-uuid', 0, 1, 0, 'BUYING', 'posted', 1)`,
			owner,
		); err != nil {
			t.Fatalf("insert observation for %s: %v", owner, err)
		}
		if _, err := j.db.Exec(
			`INSERT INTO flip_overrides (user_id, uuid, override, updated_at_ms) VALUES (?, 'shared-uuid', 'not_flip', 1)`,
			owner,
		); err != nil {
			t.Fatalf("insert override for %s: %v", owner, err)
		}
		if _, err := j.db.Exec(
			`INSERT INTO notified_fills (user_id, uuid, notified_at_ms) VALUES (?, 'shared-uuid', 1)`,
			owner,
		); err != nil {
			t.Fatalf("insert notified fill for %s: %v", owner, err)
		}
	}
}

// TestDeletingAnAccountRemovesItsRecordAndNobodyElses pins the cascade the
// ownership foreign keys install.
func TestDeletingAnAccountRemovesItsRecordAndNobodyElses(t *testing.T) {
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	bob := newTestAccount(t, j, "bob")
	mustRecordRun(t, alice, mkRun(1_000), mkSuggestion(554, "Fire rune"))
	bobRun := mustRecordRun(t, bob, mkRun(1_000), mkSuggestion(554, "Fire rune"))
	seedOffer(t, j, "alice", "offer-a")
	if _, err := j.db.Exec(
		`INSERT INTO flip_overrides (user_id, uuid, override, updated_at_ms) VALUES ('alice', 'offer-a', 'not_flip', 1)`,
	); err != nil {
		t.Fatalf("seed override: %v", err)
	}

	if _, err := j.db.Exec(`DELETE FROM users WHERE user_id = 'alice'`); err != nil {
		t.Fatalf("delete account: %v", err)
	}

	for _, table := range []string{"runs", "suggestions", "ge_offers", "flip_overrides"} {
		var n int
		if err := j.db.QueryRow(`SELECT count(*) FROM ` + table + ` WHERE user_id = 'alice'`).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if n != 0 {
			t.Errorf("%s kept %d rows after its owner was deleted", table, n)
		}
	}
	bobRuns, err := bob.AllRuns()
	if err != nil {
		t.Fatalf("bob AllRuns: %v", err)
	}
	if len(bobRuns) != 1 || bobRuns[0].RunID != bobRun {
		t.Errorf("bob's record did not survive another account's deletion: %+v", bobRuns)
	}
}

// TestDeletingAnOfferTakesOnlyItsOwnersDependentRows pins the other
// lifecycle the ownership keys install, one level down from the account.
//
// An offer's observations, override and notification row hang off it by a
// COMPOSITE key, so "delete this offer's dependents" and "leave that
// operator's identically-named offer alone" are the same statement: there
// is no ge_offers(uuid) key for a cascade to follow across the boundary.
// The two Accounts here hold the same uuid with a full set of dependents
// each, which is the only arrangement in which a cascade could get it wrong.
func TestDeletingAnOfferTakesOnlyItsOwnersDependentRows(t *testing.T) {
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	newTestAccount(t, j, "bob")

	for _, owner := range []string{"alice", "bob"} {
		seedOffer(t, j, owner, "shared-uuid")
		if _, err := j.db.Exec(
			`INSERT INTO ge_offer_observations (user_id, event_id, offer_uuid, offer_seq, observed_at_ms,
			                                    qty_filled, state, kind, imported_at_ms)
			 VALUES (?, 'shared-event', 'shared-uuid', 0, 1, 0, 'BUYING', 'posted', 1)`, owner,
		); err != nil {
			t.Fatalf("seed observation for %s: %v", owner, err)
		}
		if _, err := j.db.Exec(
			`INSERT INTO flip_overrides (user_id, uuid, override, updated_at_ms)
			 VALUES (?, 'shared-uuid', 'not_flip', 1)`, owner,
		); err != nil {
			t.Fatalf("seed override for %s: %v", owner, err)
		}
		if _, err := j.db.Exec(
			`INSERT INTO notified_fills (user_id, uuid, notified_at_ms) VALUES (?, 'shared-uuid', 1)`, owner,
		); err != nil {
			t.Fatalf("seed notified fill for %s: %v", owner, err)
		}
	}

	if _, err := j.db.Exec(`DELETE FROM ge_offers WHERE user_id = 'alice' AND uuid = 'shared-uuid'`); err != nil {
		t.Fatalf("delete offer: %v", err)
	}

	for _, table := range []string{"ge_offer_observations", "flip_overrides", "notified_fills"} {
		var alice, bob int
		if err := j.db.QueryRow(
			`SELECT count(*) FROM `+table+` WHERE user_id = ?`, "alice",
		).Scan(&alice); err != nil {
			t.Fatalf("count alice's %s: %v", table, err)
		}
		if err := j.db.QueryRow(
			`SELECT count(*) FROM `+table+` WHERE user_id = ?`, "bob",
		).Scan(&bob); err != nil {
			t.Fatalf("count bob's %s: %v", table, err)
		}
		if alice != 0 {
			t.Errorf("%s kept %d of alice's rows after her offer was deleted", table, alice)
		}
		if bob != 1 {
			t.Errorf("%s has %d of bob's rows, want the 1 he started with -- alice's delete reached his uuid", table, bob)
		}
	}
	var bobOffers int
	if err := j.db.QueryRow(`SELECT count(*) FROM ge_offers WHERE user_id = 'bob'`).Scan(&bobOffers); err != nil {
		t.Fatalf("count bob's offers: %v", err)
	}
	if bobOffers != 1 {
		t.Errorf("bob has %d offers, want his own 1", bobOffers)
	}
}

// -- schema shape and constraints -------------------------------------------

type columnSpec struct {
	name     string
	typeName string
	notNull  int
	primary  int
}

type foreignKeySpec struct {
	table    string
	from     string
	to       string
	onDelete string
}

var expectedOwnedColumns = map[string][]columnSpec{
	"runs": {
		{"run_id", "INTEGER", 0, 1},
		{"user_id", "TEXT", 1, 0},
		{"created_at_ms", "INTEGER", 1, 0},
		{"score_generated_at_ms", "INTEGER", 0, 0},
		{"source", "TEXT", 1, 0},
		{"git_sha", "TEXT", 1, 0},
		{"semantics", "INTEGER", 1, 0},
		{"config_json", "TEXT", 1, 0},
		{"request_key", "TEXT", 0, 0},
		{"request_hash", "TEXT", 0, 0},
		{"response_json", "TEXT", 0, 0},
		{"preferences_version", "INTEGER", 0, 0},
	},
	"suggestions": {
		{"user_id", "TEXT", 1, 1},
		{"run_id", "INTEGER", 1, 2},
		{"item_id", "INTEGER", 1, 3},
		{"name", "TEXT", 1, 0},
		{"buy_price", "INTEGER", 1, 0},
		{"sell_price", "INTEGER", 1, 0},
		{"qty", "INTEGER", 1, 0},
		{"net_unit", "REAL", 1, 0},
		{"e_profit", "REAL", 1, 0},
		{"p_buy", "REAL", 1, 0},
		{"p_sell", "REAL", 1, 0},
		{"p_buy_lcb", "REAL", 0, 0},
		{"p_sell_lcb", "REAL", 0, 0},
		{"ess_buy", "REAL", 0, 0},
		{"ess_sell", "REAL", 0, 0},
		{"q", "REAL", 1, 0},
		{"horizon_hours", "REAL", 1, 0},
		{"sell_window_hours", "REAL", 0, 0},
		{"expected_hold_h", "REAL", 0, 0},
		{"expected_buy_wait_h", "REAL", 0, 0},
	},
	"decisions": {
		{"row_id", "INTEGER", 0, 1},
		{"user_id", "TEXT", 1, 0},
		{"device_id", "TEXT", 0, 0},
		{"decided_at_ms", "INTEGER", 1, 0},
		{"run_id", "INTEGER", 1, 0},
		{"item_id", "INTEGER", 1, 0},
		{"action", "TEXT", 1, 0},
		{"buy", "INTEGER", 1, 0},
		{"sell", "INTEGER", 1, 0},
		{"qty", "INTEGER", 1, 0},
		{"net_unit", "REAL", 1, 0},
		{"offer_uuid", "TEXT", 0, 0},
		{"decision_id", "TEXT", 1, 0},
	},
	"ge_offers": {
		{"user_id", "TEXT", 1, 1},
		{"uuid", "TEXT", 1, 2},
		{"device_id", "TEXT", 0, 0},
		{"item_id", "INTEGER", 1, 0},
		{"item_name", "TEXT", 1, 0},
		{"is_buy", "INTEGER", 1, 0},
		{"price", "INTEGER", 1, 0},
		{"qty_filled", "INTEGER", 1, 0},
		{"qty_total", "INTEGER", 1, 0},
		{"slot", "INTEGER", 0, 0},
		{"state", "TEXT", 1, 0},
		{"completed_at_ms", "INTEGER", 0, 0},
		{"posted_at_ms", "INTEGER", 0, 0},
		{"imported_at_ms", "INTEGER", 1, 0},
		{"spent", "INTEGER", 0, 0},
	},
	"ge_offer_observations": {
		{"user_id", "TEXT", 1, 1},
		{"event_id", "TEXT", 1, 2},
		{"device_id", "TEXT", 0, 0},
		{"offer_uuid", "TEXT", 1, 0},
		{"offer_seq", "INTEGER", 1, 0},
		{"observed_at_ms", "INTEGER", 1, 0},
		{"qty_filled", "INTEGER", 1, 0},
		{"spent", "INTEGER", 0, 0},
		{"state", "TEXT", 1, 0},
		{"kind", "TEXT", 1, 0},
		{"imported_at_ms", "INTEGER", 1, 0},
	},
	"flip_overrides": {
		{"user_id", "TEXT", 1, 1},
		{"uuid", "TEXT", 1, 2},
		{"override", "TEXT", 1, 0},
		{"updated_at_ms", "INTEGER", 1, 0},
	},
	"notified_fills": {
		{"user_id", "TEXT", 1, 1},
		{"uuid", "TEXT", 1, 2},
		{"notified_at_ms", "INTEGER", 1, 0},
	},
	"plugin_devices": {
		{"device_id", "TEXT", 1, 1},
		{"user_id", "TEXT", 1, 0},
		{"name", "TEXT", 1, 0},
		{"created_at_ms", "INTEGER", 1, 0},
		{"last_seen_at_ms", "INTEGER", 0, 0},
		{"revoked_at_ms", "INTEGER", 0, 0},
	},
}

// expectedOwnedForeignKeys is deliberately spelled out per table rather than
// derived from the DDL: the whole point of the owned schema is that every
// personal relationship carries user_id at BOTH ends, and a test that read
// that fact back out of the same literal it is checking would prove nothing.
var expectedOwnedForeignKeys = map[string][]foreignKeySpec{
	"runs": {
		{"users", "user_id", "user_id", "CASCADE"},
	},
	"suggestions": {
		{"runs", "user_id", "user_id", "CASCADE"},
		{"runs", "run_id", "run_id", "CASCADE"},
		{"users", "user_id", "user_id", "CASCADE"},
	},
	"decisions": {
		{"plugin_devices", "user_id", "user_id", "NO ACTION"},
		{"plugin_devices", "device_id", "device_id", "NO ACTION"},
		{"ge_offers", "user_id", "user_id", "NO ACTION"},
		{"ge_offers", "offer_uuid", "uuid", "NO ACTION"},
		{"runs", "user_id", "user_id", "CASCADE"},
		{"runs", "run_id", "run_id", "CASCADE"},
		{"users", "user_id", "user_id", "CASCADE"},
	},
	"ge_offers": {
		{"plugin_devices", "user_id", "user_id", "NO ACTION"},
		{"plugin_devices", "device_id", "device_id", "NO ACTION"},
		{"users", "user_id", "user_id", "CASCADE"},
	},
	"ge_offer_observations": {
		{"plugin_devices", "user_id", "user_id", "NO ACTION"},
		{"plugin_devices", "device_id", "device_id", "NO ACTION"},
		{"ge_offers", "user_id", "user_id", "CASCADE"},
		{"ge_offers", "offer_uuid", "uuid", "CASCADE"},
		{"users", "user_id", "user_id", "CASCADE"},
	},
	"flip_overrides": {
		{"ge_offers", "user_id", "user_id", "CASCADE"},
		{"ge_offers", "uuid", "uuid", "CASCADE"},
		{"users", "user_id", "user_id", "CASCADE"},
	},
	"notified_fills": {
		{"ge_offers", "user_id", "user_id", "CASCADE"},
		{"ge_offers", "uuid", "uuid", "CASCADE"},
		{"users", "user_id", "user_id", "CASCADE"},
	},
	"plugin_devices": {
		{"users", "user_id", "user_id", "CASCADE"},
	},
}

var expectedOwnedIndexes = map[string][]string{
	"runs_user_time":               {"user_id", "created_at_ms", "run_id"},
	"runs_user_request":            {"user_id", "request_key"},
	"decisions_user_decision":      {"user_id", "decision_id"},
	"decisions_user_run":           {"user_id", "run_id"},
	"offers_user_item":             {"user_id", "item_id", "completed_at_ms"},
	"observations_user_offer_time": {"user_id", "offer_uuid", "observed_at_ms", "offer_seq"},
}

func TestFreshJournalCreatesTheOwnedSchema(t *testing.T) {
	j := newTestJournal(t)

	var stored int
	if err := j.db.QueryRow("PRAGMA user_version").Scan(&stored); err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	if stored != SchemaVersion {
		t.Errorf("user_version = %d, want %d", stored, SchemaVersion)
	}

	for table, wantColumns := range expectedOwnedColumns {
		gotColumns := tableColumns(t, j.db, table)
		if !slices.Equal(gotColumns, wantColumns) {
			t.Errorf("%s columns = %+v, want %+v", table, gotColumns, wantColumns)
		}
		gotFKs := tableForeignKeys(t, j.db, table)
		wantFKs := append([]foreignKeySpec(nil), expectedOwnedForeignKeys[table]...)
		sortForeignKeys(gotFKs)
		sortForeignKeys(wantFKs)
		if !slices.Equal(gotFKs, wantFKs) {
			t.Errorf("%s foreign keys = %+v, want %+v", table, gotFKs, wantFKs)
		}
	}

	for index, wantColumns := range expectedOwnedIndexes {
		gotColumns := indexColumns(t, j.db, index)
		if !slices.Equal(gotColumns, wantColumns) {
			t.Errorf("index %s columns = %v, want %v", index, gotColumns, wantColumns)
		}
	}

	// No run-id-only index: every lookup knows whose run it wants.
	rows, err := j.db.Query(`SELECT name FROM sqlite_master WHERE type='index' AND tbl_name='runs' AND sql IS NOT NULL`)
	if err != nil {
		t.Fatalf("inspect runs indexes: %v", err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan index name: %v", err)
		}
		names = append(names, name)
	}
	sort.Strings(names)
	if !slices.Equal(names, []string{"runs_user_request", "runs_user_time"}) {
		t.Errorf("explicit runs indexes = %v, want only the justified user/time and user/request ones", names)
	}
}

func tableColumns(t *testing.T, db *sql.DB, table string) []columnSpec {
	t.Helper()
	rows, err := db.Query(`SELECT name, type, "notnull", pk FROM pragma_table_info(?) ORDER BY cid`, table)
	if err != nil {
		t.Fatalf("inspect %s columns: %v", table, err)
	}
	defer rows.Close()
	var got []columnSpec
	for rows.Next() {
		var c columnSpec
		if err := rows.Scan(&c.name, &c.typeName, &c.notNull, &c.primary); err != nil {
			t.Fatalf("scan %s columns: %v", table, err)
		}
		got = append(got, c)
	}
	return got
}

func tableForeignKeys(t *testing.T, db *sql.DB, table string) []foreignKeySpec {
	t.Helper()
	rows, err := db.Query(`SELECT "table", "from", "to", on_delete FROM pragma_foreign_key_list(?)`, table)
	if err != nil {
		t.Fatalf("inspect %s foreign keys: %v", table, err)
	}
	defer rows.Close()
	var got []foreignKeySpec
	for rows.Next() {
		var fk foreignKeySpec
		if err := rows.Scan(&fk.table, &fk.from, &fk.to, &fk.onDelete); err != nil {
			t.Fatalf("scan %s foreign keys: %v", table, err)
		}
		got = append(got, fk)
	}
	return got
}

func sortForeignKeys(fks []foreignKeySpec) {
	sort.Slice(fks, func(i, j int) bool {
		if fks[i].table != fks[j].table {
			return fks[i].table < fks[j].table
		}
		return fks[i].from < fks[j].from
	})
}

func indexColumns(t *testing.T, db *sql.DB, index string) []string {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM pragma_index_info(?) ORDER BY seqno`, index)
	if err != nil {
		t.Fatalf("inspect %s columns: %v", index, err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan %s columns: %v", index, err)
		}
		got = append(got, name)
	}
	return got
}

// TestOwnedSchemaEnforcesDocumentedValueInvariants pins the CHECK half of
// the contract: the repository validates its inputs, and the database
// refuses the same values independently, so a row that arrived some other
// way is still refused.
func TestOwnedSchemaEnforcesDocumentedValueInvariants(t *testing.T) {
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	runID := mustRecordRun(t, alice, mkRun(1_000))
	seedOffer(t, j, "alice", "offer-a")

	cases := map[string]string{
		"run source outside the enum": `INSERT INTO runs (user_id, created_at_ms, source, git_sha, semantics, config_json)
			VALUES ('alice', 1, 'scheduler', 'sha', 1, '{}')`,
		"run config that is not JSON": `INSERT INTO runs (user_id, created_at_ms, source, git_sha, semantics, config_json)
			VALUES ('alice', 1, 'cli', 'sha', 1, 'not json')`,
		"run response that is not JSON": `INSERT INTO runs (user_id, created_at_ms, source, git_sha, semantics, config_json, response_json)
			VALUES ('alice', 1, 'cli', 'sha', 1, '{}', 'not json')`,
		"negative run time": `INSERT INTO runs (user_id, created_at_ms, source, git_sha, semantics, config_json)
			VALUES ('alice', -1, 'cli', 'sha', 1, '{}')`,
		"run id past the JSON safe range": `INSERT INTO runs (run_id, user_id, created_at_ms, source, git_sha, semantics, config_json)
			VALUES (9007199254740992, 'alice', 1, 'cli', 'sha', 1, '{}')`,
		"probability above one": `INSERT INTO suggestions (user_id, run_id, item_id, name, buy_price, sell_price, qty,
			net_unit, e_profit, p_buy, p_sell, q, horizon_hours)
			VALUES ('alice', ` + fmt.Sprint(runID) + `, 1, 'X', 100, 110, 10, 8, 80, 1.5, 0.9, 0.1, 4)`,
		"negative price": `INSERT INTO suggestions (user_id, run_id, item_id, name, buy_price, sell_price, qty,
			net_unit, e_profit, p_buy, p_sell, q, horizon_hours)
			VALUES ('alice', ` + fmt.Sprint(runID) + `, 2, 'X', -1, 110, 10, 8, 80, 0.9, 0.9, 0.1, 4)`,
		"decision action outside the enum": `INSERT INTO decisions (user_id, decided_at_ms, run_id, item_id, action, buy, sell, qty, net_unit, decision_id)
			VALUES ('alice', 1, ` + fmt.Sprint(runID) + `, 1, 'maybe', 100, 110, 10, 8, 'd-1')`,
		"is_buy outside the boolean domain": `INSERT INTO ge_offers (user_id, uuid, item_id, item_name, is_buy, price,
			qty_filled, qty_total, state, imported_at_ms)
			VALUES ('alice', 'offer-bad', 554, 'Fire rune', 2, 100, 0, 10, 'BUYING', 1)`,
		"observation kind outside the enum": `INSERT INTO ge_offer_observations (user_id, event_id, offer_uuid, offer_seq,
			observed_at_ms, qty_filled, state, kind, imported_at_ms)
			VALUES ('alice', 'ev-bad', 'offer-a', 0, 1, 0, 'BUYING', 'guessed', 1)`,
		"negative observation sequence": `INSERT INTO ge_offer_observations (user_id, event_id, offer_uuid, offer_seq,
			observed_at_ms, qty_filled, state, kind, imported_at_ms)
			VALUES ('alice', 'ev-bad2', 'offer-a', -1, 1, 0, 'BUYING', 'posted', 1)`,
		"override outside the enum": `INSERT INTO flip_overrides (user_id, uuid, override, updated_at_ms)
			VALUES ('alice', 'offer-a', 'maybe_flip', 1)`,
		"empty decision id": `INSERT INTO decisions (user_id, decided_at_ms, run_id, item_id, action, buy, sell, qty, net_unit, decision_id)
			VALUES ('alice', 1, ` + fmt.Sprint(runID) + `, 1, 'accept', 100, 110, 10, 8, '')`,
	}
	for name, statement := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := j.db.Exec(statement); err == nil {
				t.Fatal("expected the value to be refused by a CHECK constraint")
			} else if !strings.Contains(strings.ToUpper(err.Error()), "CHECK") {
				t.Errorf("expected a CHECK constraint error, got: %v", err)
			}
		})
	}
}

// TestEveryPersonalTableRequiresAnOwner pins that no personal row can exist
// without a user_id, whatever route it came in by.
func TestEveryPersonalTableRequiresAnOwner(t *testing.T) {
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	runID := mustRecordRun(t, alice, mkRun(1_000))
	seedOffer(t, j, "alice", "offer-a")

	cases := map[string]string{
		"runs": `INSERT INTO runs (user_id, created_at_ms, source, git_sha, semantics, config_json)
			VALUES (NULL, 1, 'cli', 'sha', 1, '{}')`,
		"suggestions": `INSERT INTO suggestions (user_id, run_id, item_id, name, buy_price, sell_price, qty,
			net_unit, e_profit, p_buy, p_sell, q, horizon_hours)
			VALUES (NULL, ` + fmt.Sprint(runID) + `, 1, 'X', 100, 110, 10, 8, 80, 0.9, 0.9, 0.1, 4)`,
		"decisions": `INSERT INTO decisions (user_id, decided_at_ms, run_id, item_id, action, buy, sell, qty, net_unit, decision_id)
			VALUES (NULL, 1, ` + fmt.Sprint(runID) + `, 1, 'accept', 100, 110, 10, 8, 'd-1')`,
		"ge_offers": `INSERT INTO ge_offers (user_id, uuid, item_id, item_name, is_buy, price,
			qty_filled, qty_total, state, imported_at_ms)
			VALUES (NULL, 'offer-x', 554, 'Fire rune', 1, 100, 0, 10, 'BUYING', 1)`,
		"ge_offer_observations": `INSERT INTO ge_offer_observations (user_id, event_id, offer_uuid, offer_seq,
			observed_at_ms, qty_filled, state, kind, imported_at_ms)
			VALUES (NULL, 'ev-x', 'offer-a', 0, 1, 0, 'BUYING', 'posted', 1)`,
		"flip_overrides": `INSERT INTO flip_overrides (user_id, uuid, override, updated_at_ms)
			VALUES (NULL, 'offer-a', 'not_flip', 1)`,
		"notified_fills": `INSERT INTO notified_fills (user_id, uuid, notified_at_ms) VALUES (NULL, 'offer-a', 1)`,
		"plugin_devices": `INSERT INTO plugin_devices (device_id, user_id, name, created_at_ms) VALUES ('d-x', NULL, 'RuneLite', 1)`,
	}
	for table, statement := range cases {
		t.Run(table, func(t *testing.T) {
			if _, err := j.db.Exec(statement); err == nil {
				t.Fatal("expected an ownerless row to be refused")
			} else if !strings.Contains(strings.ToUpper(err.Error()), "NOT NULL") {
				t.Errorf("expected a NOT NULL constraint error, got: %v", err)
			}
		})
	}
}

// TestForeignKeysEnforcedAcrossPooledConnections pins that PRAGMA
// foreign_keys is on for EVERY physical connection the pool opens, not just
// the first: it is per-connection in SQLite, and under the owned schema it
// is what separates two Accounts.
func TestForeignKeysEnforcedAcrossPooledConnections(t *testing.T) {
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")

	tx, err := j.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := tx.Exec("SELECT 1"); err != nil {
		t.Fatalf("exec on tx: %v", err)
	}
	defer tx.Rollback()

	if _, err := j.db.Exec(
		`INSERT INTO suggestions (user_id, run_id, item_id, name, buy_price, sell_price, qty,
		                          net_unit, e_profit, p_buy, p_sell, q, horizon_hours)
		 VALUES ('alice', 999999, 1, 'Orphan', 100, 110, 10, 8, 80, 0.9, 0.9, 0.1, 4)`,
	); err == nil {
		t.Fatal("expected an orphan suggestion insert on a second pooled connection to be rejected")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "FOREIGN KEY") {
		t.Errorf("expected a foreign key error, got: %v", err)
	}
}

func TestOwnerMigrationTargetBlockersUseTypedCategory(t *testing.T) {
	p := &OwnerMigrationPreflight{Blockers: []OwnerMigrationBlocker{{
		Table: "runs", Key: "1", Reason: "human-facing text mentions target but is informational",
	}}}
	if hasTargetConstraintBlocker(p) {
		t.Fatal("human-facing blocker text classified a target-schema failure")
	}
	addTargetBlocker(p, "runs", "1", "wording without the category name")
	if !hasTargetConstraintBlocker(p) {
		t.Fatal("typed target-schema blocker was not classified")
	}
}

func TestOwnerMigrationDDLNormalizationPreservesLiteralSemantics(t *testing.T) {
	want := `CREATE TABLE IF NOT EXISTS "decisions" (
		action TEXT CHECK (action IN ('accept', 'skip'))
	)`
	equivalentFormatting := "create table decisions(action text check(action in('accept','skip')))"
	if normalizeMigrationDDL(want) != normalizeMigrationDDL(equivalentFormatting) {
		t.Fatal("formatting and identifier quotes changed the normalized schema")
	}
	for _, different := range []string{
		"create table decisions(action text check(action in('ACCEPT','SKIP')))",
		"create table decisions(action text check(action in('accept ','skip')))",
		"create table decisions(action text check(action in('[accept]','skip')))",
		`create table decisions(action text "if" "not" "exists" check(action in('accept','skip')))`,
	} {
		if normalizeMigrationDDL(want) == normalizeMigrationDDL(different) {
			t.Errorf("different literal semantics normalized as equal: %s", different)
		}
	}
}

func TestOwnerMigrationDDLNormalizationMatchesSQLiteASCIIIdentifierFolding(t *testing.T) {
	if normalizeMigrationDDL(`CREATE TABLE sample (kind TEXT)`) !=
		normalizeMigrationDDL(`CREATE TABLE SAMPLE (KIND TEXT)`) {
		t.Fatal("ASCII identifier case changed the normalized schema")
	}
	if normalizeMigrationDDL(`CREATE TABLE sample (kind TEXT)`) ==
		normalizeMigrationDDL(`CREATE TABLE sample (Kind TEXT)`) {
		t.Fatal("Unicode-distinct SQLite identifiers normalized as equal")
	}
}

func TestOwnerMigrationSchemaDefinitionsIncludeParsedColumnMetadata(t *testing.T) {
	open := func(t *testing.T, ddl string) *sql.DB {
		t.Helper()
		db, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		db.SetMaxOpenConns(1)
		if _, err := db.Exec(ddl); err != nil {
			t.Fatalf("create metadata fixture: %v", err)
		}
		return db
	}
	wantDB := open(t, `CREATE TABLE sample (x TEXT NOT NULL)`)
	differentDB := open(t, `CREATE TABLE sample (x TEXT "not" NULL)`)
	if normalizeMigrationDDL(`CREATE TABLE sample (x TEXT NOT NULL)`) !=
		normalizeMigrationDDL(`CREATE TABLE sample (x TEXT "not" NULL)`) {
		t.Fatal("fixture no longer exercises the quoted-token DDL ambiguity")
	}
	want, err := migrationSchemaDefinitions(t.Context(), wantDB)
	if err != nil {
		t.Fatal(err)
	}
	different, err := migrationSchemaDefinitions(t.Context(), differentDB)
	if err != nil {
		t.Fatal(err)
	}
	if want["table:sample"] == different["table:sample"] {
		t.Fatal("parsed column metadata accepted different type/nullability")
	}
}

func TestOwnerMigrationSchemaDefinitionsPreserveUnicodeDistinctColumnNames(t *testing.T) {
	open := func(t *testing.T, ddl string) *sql.DB {
		t.Helper()
		db, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		db.SetMaxOpenConns(1)
		if _, err := db.Exec(ddl); err != nil {
			t.Fatalf("create metadata fixture: %v", err)
		}
		return db
	}
	want, err := migrationSchemaDefinitions(t.Context(), open(t, `CREATE TABLE sample (kind TEXT)`))
	if err != nil {
		t.Fatal(err)
	}
	different, err := migrationSchemaDefinitions(t.Context(), open(t, `CREATE TABLE sample (Kind TEXT)`))
	if err != nil {
		t.Fatal(err)
	}
	if want["table:sample"] == different["table:sample"] {
		t.Fatal("table_xinfo normalized Unicode-distinct SQLite column names as equal")
	}
}

func TestOwnerMigrationSchemaDefinitionsMatchSQLiteASCIIObjectFolding(t *testing.T) {
	open := func(t *testing.T, ddl string) *sql.DB {
		t.Helper()
		db, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		db.SetMaxOpenConns(1)
		if _, err := db.Exec(ddl); err != nil {
			t.Fatalf("create metadata fixture: %v", err)
		}
		return db
	}
	want, err := migrationSchemaDefinitions(t.Context(), open(t, `CREATE TABLE sample (kind TEXT)`))
	if err != nil {
		t.Fatal(err)
	}
	got, err := migrationSchemaDefinitions(t.Context(), open(t, `CREATE TABLE SAMPLE (KIND TEXT)`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("ASCII-cased SQLite schema definitions differ:\nwant=%#v\ngot=%#v", want, got)
	}
}

func TestOwnerMigrationDiagnosticReferencesDoNotRenderUnrestrictedText(t *testing.T) {
	const hostile = "PRIVATE\n\x1b[31moperator@example.com"
	for name, got := range map[string]string{
		"record key":  safeDiagnosticText(hostile),
		"Decision ID": safeDecisionIDReference(hostile),
	} {
		if strings.Contains(got, "PRIVATE") || strings.ContainsAny(got, "\n\x1b") {
			t.Errorf("%s rendered unrestricted text: %q", name, got)
		}
		if !strings.HasPrefix(got, "sha256:") {
			t.Errorf("%s = %q, want a stable digest reference", name, got)
		}
	}
	if got := safeDiagnosticText("offer-123_ok"); got != "offer-123_ok" {
		t.Errorf("safe record key = %q", got)
	}
	const id = "AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA"
	if got := safeDecisionIDReference(id); got != id {
		t.Errorf("valid Decision UUID reference = %q", got)
	}
}

func TestOwnerMigrationStoragePlanAccountsForTargetAndEveryMapping(t *testing.T) {
	p := &OwnerMigrationPreflight{
		SourceBytes:      100,
		TargetBytes:      400,
		RunMappings:      make([]OwnerMigrationRunMapping, 2),
		DecisionMappings: make([]OwnerMigrationDecisionMapping, 3),
	}
	planOwnerMigrationStorageRequirements(p)
	wantReport := ownerMigrationSpaceMarginBytes + 5*ownerMigrationReportMappingUpperBound
	if p.ReportRequiredBytes != wantReport {
		t.Errorf("report allowance = %d, want %d", p.ReportRequiredBytes, wantReport)
	}
	if want := p.SourceBytes + wantReport; p.BackupRequiredBytes != want {
		t.Errorf("backup requirement = %d, want %d", p.BackupRequiredBytes, want)
	}
	if want := ownerMigrationSpaceMarginBytes + p.SourceBytes + 2*p.TargetBytes; p.SourceWorkBytes != want {
		t.Errorf("source work = %d, want %d", p.SourceWorkBytes, want)
	}
	if p.RequiredFreeBytes != p.BackupRequiredBytes+p.SourceWorkBytes {
		t.Errorf("combined requirement = %d, components total %d", p.RequiredFreeBytes, p.BackupRequiredBytes+p.SourceWorkBytes)
	}
}

// -- opening: fresh, proof-of-concept, too new -------------------------------

// v6Schema is the proof-of-concept personal schema exactly as version 6 left
// it: every column its ALTER TABLE migrations ever added, in the shape a
// real operator's journal is in today. It is a fixture for the REFUSAL path
// only -- this code no longer reads it, and the converter that does lives
// with the migration tooling.
const v6Schema = `
CREATE TABLE runs (
    run_id      INTEGER PRIMARY KEY,
    git_sha     TEXT NOT NULL,
    semantics   INTEGER NOT NULL,
    config_json TEXT NOT NULL
);
CREATE TABLE suggestions (
    run_id        INTEGER NOT NULL REFERENCES runs(run_id),
    item_id       INTEGER NOT NULL,
    name          TEXT NOT NULL,
    buy_price     INTEGER NOT NULL,
    sell_price    INTEGER NOT NULL,
    qty           INTEGER NOT NULL,
    net_unit      REAL NOT NULL,
    e_profit      REAL NOT NULL,
    p_buy         REAL NOT NULL,
    p_sell        REAL NOT NULL,
    p_buy_lcb     REAL,
    p_sell_lcb    REAL,
    ess_buy       REAL,
    ess_sell      REAL,
    q             REAL NOT NULL,
    horizon_hours REAL NOT NULL,
    sell_window_hours REAL,
    expected_hold_h   REAL,
    expected_buy_wait_h REAL,
    PRIMARY KEY (run_id, item_id)
) WITHOUT ROWID;
CREATE TABLE decisions (
    decided_at  INTEGER NOT NULL,
    run_id      INTEGER NOT NULL REFERENCES runs(run_id),
    item_id     INTEGER NOT NULL,
    action      TEXT NOT NULL CHECK (action IN ('accept', 'skip')),
    buy         INTEGER NOT NULL,
    sell        INTEGER NOT NULL,
    qty         INTEGER NOT NULL,
    net_unit    REAL NOT NULL,
    offer_uuid  TEXT,
    decision_id TEXT
);
CREATE TABLE ge_offers (
    uuid              TEXT PRIMARY KEY,
    item_id           INTEGER NOT NULL,
    item_name         TEXT NOT NULL,
    is_buy            INTEGER NOT NULL,
    price             INTEGER NOT NULL,
    qty_filled        INTEGER NOT NULL,
    qty_total         INTEGER NOT NULL,
    slot              INTEGER,
    state             TEXT NOT NULL,
    completed_at_ms   INTEGER,
    posted_at_ms      INTEGER,
    imported_at       INTEGER NOT NULL,
    spent             INTEGER
) WITHOUT ROWID;
CREATE TABLE flip_overrides (
    uuid        TEXT PRIMARY KEY,
    override    TEXT NOT NULL CHECK (override IN ('not_flip', 'force_flip')),
    updated_at  INTEGER NOT NULL
) WITHOUT ROWID;
CREATE TABLE notified_fills (
    uuid          TEXT PRIMARY KEY,
    notified_at   INTEGER NOT NULL
) WITHOUT ROWID;
CREATE TABLE ge_offer_observations (
    event_id       TEXT PRIMARY KEY,
    offer_uuid     TEXT NOT NULL REFERENCES ge_offers(uuid),
    offer_seq      INTEGER NOT NULL CHECK (offer_seq >= 0),
    observed_at_ms INTEGER NOT NULL CHECK (observed_at_ms >= 0),
    qty_filled     INTEGER NOT NULL CHECK (qty_filled >= 0),
    spent          INTEGER,
    state          TEXT NOT NULL,
    kind           TEXT NOT NULL CHECK (kind IN ('posted', 'fill_change', 'snapshot', 'terminal')),
    imported_at    INTEGER NOT NULL,
    UNIQUE (offer_uuid, offer_seq)
) WITHOUT ROWID;
CREATE INDEX ge_offer_observations_offer_time
    ON ge_offer_observations (offer_uuid, observed_at_ms, offer_seq);`

// seedProofOfConceptJournal builds a journal in the given proof-of-concept
// version's shape, with real rows in every personal table, and returns its
// path.
func seedProofOfConceptJournal(t *testing.T, version int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "journal.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open for seeding: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec("PRAGMA foreign_keys = ON"); err != nil {
		t.Fatalf("enable foreign keys: %v", err)
	}
	if _, err := db.Exec(v6Schema); err != nil {
		t.Fatalf("apply v6 schema: %v", err)
	}
	if version >= 7 {
		if _, err := db.Exec(identitySchema); err != nil {
			t.Fatalf("apply identity schema: %v", err)
		}
		if _, err := db.Exec(
			`INSERT INTO users (user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
			 VALUES ('legacy-owner', 'op@example.com', 'op@example.com', 'Operator', 'pending', 'admin', 1, 1)`,
		); err != nil {
			t.Fatalf("seed legacy user: %v", err)
		}
	}
	statements := []string{
		`INSERT INTO runs (run_id, git_sha, semantics, config_json) VALUES (1700000000, 'old-sha', 6, '{"gold":1000}')`,
		`INSERT INTO suggestions (run_id, item_id, name, buy_price, sell_price, qty, net_unit, e_profit,
			p_buy, p_sell, q, horizon_hours) VALUES (1700000000, 554, 'Fire rune', 4, 5, 1000, 0.5, 500, 0.9, 0.8, 0.2, 4)`,
		`INSERT INTO decisions (decided_at, run_id, item_id, action, buy, sell, qty, net_unit)
			VALUES (1700000000000, 1700000000, 554, 'accept', 4, 5, 1000, 0.5)`,
		`INSERT INTO ge_offers (uuid, item_id, item_name, is_buy, price, qty_filled, qty_total, state, imported_at)
			VALUES ('legacy-offer', 554, 'Fire rune', 1, 4, 500, 1000, 'BUYING', 1700000000)`,
		`INSERT INTO ge_offer_observations (event_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, state, kind, imported_at)
			VALUES ('legacy-event', 'legacy-offer', 0, 1700000000000, 500, 'BUYING', 'snapshot', 1700000000)`,
		`INSERT INTO flip_overrides (uuid, override, updated_at) VALUES ('legacy-offer', 'not_flip', 1700000000)`,
		`INSERT INTO notified_fills (uuid, notified_at) VALUES ('legacy-offer', 1700000000)`,
		fmt.Sprintf("PRAGMA user_version = %d", version),
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed proof-of-concept journal (%s): %v", statement, err)
		}
	}
	return path
}

// snapshotJournalFile records everything a refusal must leave untouched: the
// stored version, every schema object, and every row, in SQLite's own
// quote() representation so NULL/integer/real/text identity survives the
// comparison.
func snapshotJournalFile(t *testing.T, path string) string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open for snapshot: %v", err)
	}
	defer db.Close()

	snapshot := map[string]any{}
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	snapshot["user_version"] = version
	var mode string
	if err := db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil {
		t.Fatalf("read journal_mode: %v", err)
	}
	snapshot["journal_mode"] = mode

	objectRows, err := db.Query(`SELECT type, name, COALESCE(sql, '') FROM sqlite_master ORDER BY type, name`)
	if err != nil {
		t.Fatalf("read sqlite_master: %v", err)
	}
	var objects []string
	var tables []string
	for objectRows.Next() {
		var objectType, name, ddl string
		if err := objectRows.Scan(&objectType, &name, &ddl); err != nil {
			objectRows.Close()
			t.Fatalf("scan sqlite_master: %v", err)
		}
		objects = append(objects, objectType+" "+name+" "+ddl)
		if objectType == "table" && !strings.HasPrefix(name, "sqlite_") {
			tables = append(tables, name)
		}
	}
	objectRows.Close()
	snapshot["objects"] = objects

	rowsByTable := map[string][]string{}
	for _, table := range tables {
		columns := tableColumns(t, db, table)
		quoted := make([]string, len(columns))
		for i, c := range columns {
			quoted[i] = `quote("` + strings.ReplaceAll(c.name, `"`, `""`) + `")`
		}
		rows, err := db.Query(`SELECT ` + strings.Join(quoted, ", ") + ` FROM "` + table + `"`)
		if err != nil {
			t.Fatalf("snapshot %s: %v", table, err)
		}
		for rows.Next() {
			values := make([]string, len(columns))
			dest := make([]any, len(columns))
			for i := range values {
				dest[i] = &values[i]
			}
			if err := rows.Scan(dest...); err != nil {
				rows.Close()
				t.Fatalf("scan %s snapshot: %v", table, err)
			}
			rowsByTable[table] = append(rowsByTable[table], strings.Join(values, "|"))
		}
		rows.Close()
		sort.Strings(rowsByTable[table])
	}
	snapshot["rows"] = rowsByTable

	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("encode snapshot: %v", err)
	}
	return string(encoded)
}

// TestOpenRefusesTheProofOfConceptSchemaWithoutMutating is the heart of the
// ownership cutover: a journal whose personal rows have no owner is not
// silently upgraded, not partially owned, and not touched at all. The
// operator is told exactly which command converts it.
func TestOpenRefusesTheProofOfConceptSchemaWithoutMutating(t *testing.T) {
	for _, version := range []int{6, 7} {
		t.Run(fmt.Sprintf("version %d", version), func(t *testing.T) {
			path := seedProofOfConceptJournal(t, version)
			before := snapshotJournalFile(t, path)

			j, err := Open(path)
			if err == nil {
				j.Close()
				t.Fatal("expected Open to refuse a proof-of-concept journal")
			}
			var ownerErr *OwnerMigrationRequiredError
			if !errors.As(err, &ownerErr) {
				t.Fatalf("expected an *OwnerMigrationRequiredError, got %T: %v", err, err)
			}
			if ownerErr.StoredVersion != version {
				t.Errorf("StoredVersion = %d, want %d", ownerErr.StoredVersion, version)
			}
			if !strings.Contains(err.Error(), "accounts migrate-owner") {
				t.Errorf("expected the refusal to name the conversion command, got: %v", err)
			}
			if !strings.Contains(err.Error(), "--backup") {
				t.Errorf("expected the refusal to mention the required backup, got: %v", err)
			}

			if after := snapshotJournalFile(t, path); after != before {
				t.Errorf("a refused Open changed the journal.\nbefore: %s\nafter:  %s", before, after)
			}
		})
	}
}

// TestOpenAcceptsAnEmptyFileFromAnUnstampedJournal covers the ordinary
// fresh-install case that must NOT be mistaken for a legacy journal: an
// empty file (created by Open itself, or by a wrapper that touched the path
// first) has no personal tables to own.
func TestOpenAcceptsAnEmptyFileFromAnUnstampedJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("touch journal: %v", err)
	}
	j, err := Open(path)
	if err != nil {
		t.Fatalf("Open on an empty file: %v", err)
	}
	defer j.Close()
	var stored int
	if err := j.db.QueryRow("PRAGMA user_version").Scan(&stored); err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	if stored != SchemaVersion {
		t.Errorf("user_version = %d, want %d", stored, SchemaVersion)
	}
}

// TestSchemaVersionTooNewFails pins the downgrade guard: an old binary
// opening a journal.db stamped with a HIGHER user_version than it
// understands must fail loudly with *SchemaVersionError, never silently
// read a partial/mismatched view.
func TestSchemaVersionTooNewFails(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "journal.db")

	j, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := j.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open for stamping: %v", err)
	}
	if _, err := db.Exec("PRAGMA user_version = 999"); err != nil {
		t.Fatalf("stamp user_version=999: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close stamping connection: %v", err)
	}

	_, err = Open(dbPath)
	if err == nil {
		t.Fatalf("expected Open to fail when user_version(999) > SchemaVersion(%d)", SchemaVersion)
	}
	var schemaErr *SchemaVersionError
	if !errors.As(err, &schemaErr) {
		t.Fatalf("expected a *SchemaVersionError, got %T: %v", err, err)
	}
	if schemaErr.StoredVersion != 999 {
		t.Errorf("expected StoredVersion=999, got %d", schemaErr.StoredVersion)
	}
	if !strings.Contains(err.Error(), "999") {
		t.Errorf("expected the error message to mention 999, got: %v", err)
	}
}

// TestConcurrentOpenOnAFreshJournalAllSucceed covers what
// migrateWaitingOutContention exists for: the DSN's _busy_timeout does not
// cover its own `PRAGMA journal_mode=WAL`, so several openers racing to
// CREATE this file used to get a raw SQLITE_BUSY from the very first physical
// connection. Every opener must instead end up with a usable, fully migrated
// journal.
func TestConcurrentOpenOnAFreshJournalAllSucceed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")

	const openers = 8
	var start sync.WaitGroup
	start.Add(1)
	var done sync.WaitGroup
	errs := make([]error, openers)
	versions := make([]int, openers)
	for i := range openers {
		done.Add(1)
		go func() {
			defer done.Done()
			start.Wait()
			j, err := Open(path)
			if err != nil {
				errs[i] = err
				return
			}
			defer j.Close()
			errs[i] = j.db.QueryRow("PRAGMA user_version").Scan(&versions[i])
		}()
	}
	start.Done()
	done.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("opener %d: %v", i, err)
			continue
		}
		if versions[i] != SchemaVersion {
			t.Errorf("opener %d saw user_version %d, want %d", i, versions[i], SchemaVersion)
		}
	}
}

// TestBusyErrorClassifiesOnlyLockCodes pins the numeric classification
// migrateWaitingOutContention retries on. Reading the driver's result code
// rather than its message text is the point: a schema-version refusal, an
// owner-migration refusal, or a constraint failure must never be mistaken
// for contention and retried.
func TestBusyErrorClassifiesOnlyLockCodes(t *testing.T) {
	cases := map[string]struct {
		err  error
		want bool
	}{
		"SQLITE_BUSY":                  {codedError{code: 5}, true},
		"SQLITE_LOCKED":                {codedError{code: 6}, true},
		"SQLITE_BUSY_SNAPSHOT":         {codedError{code: 5 | 2<<8}, true},
		"SQLITE_CONSTRAINT":            {codedError{code: 19}, false},
		"SQLITE_ERROR":                 {codedError{code: 1}, false},
		"wrapped SQLITE_BUSY":          {fmt.Errorf("journal: apply schema: %w", codedError{code: 5}), true},
		"uncoded error":                {errors.New("database is locked"), false},
		"schema version refusal":       {&SchemaVersionError{StoredVersion: SchemaVersion + 1}, false},
		"owner migration refusal":      {&OwnerMigrationRequiredError{StoredVersion: SchemaVersion - 1}, false},
		"doubly wrapped SQLITE_LOCKED": {fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", codedError{code: 6})), true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := busyError(tc.err); got != tc.want {
				t.Errorf("busyError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// codedError mimics the driver's error shape (an Error() plus a numeric
// Code()) without importing modernc.org/sqlite, matching how busyError
// itself refuses to depend on the concrete driver type.
type codedError struct{ code int }

func (e codedError) Error() string { return fmt.Sprintf("sqlite error %d", e.code) }
func (e codedError) Code() int     { return e.code }

// TestOpenCreatesAPrivateJournalAndLeavesAnExistingModeAlone covers both
// halves of journalFileMode's rule. journal.db holds
// password_credentials.password_hash and, since the owned schema, several
// Accounts' trading records, so a file this package brings into existence
// must not be world-readable -- but an operator's existing journal.db is
// theirs, and silently re-permissioning it is not Open's call.
func TestOpenCreatesAPrivateJournalAndLeavesAnExistingModeAlone(t *testing.T) {
	t.Run("a created journal is private", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "journal.db")
		j, err := Open(path)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer j.Close()

		// The -wal and -shm files carry the credential's bytes too: SQLite
		// derives their mode from the main database file, and this asserts
		// that it actually did.
		for _, suffix := range []string{"", "-wal", "-shm"} {
			info, err := os.Stat(path + suffix)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				t.Fatalf("stat %s: %v", path+suffix, err)
			}
			if got := info.Mode().Perm(); got != journalFileMode {
				t.Errorf("%s mode = %04o, want %04o", path+suffix, got, journalFileMode)
			}
		}
	})

	t.Run("an existing journal keeps its own mode", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "journal.db")
		first, err := Open(path)
		if err != nil {
			t.Fatalf("first Open: %v", err)
		}
		first.Close()
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatalf("chmod: %v", err)
		}

		second, err := Open(path)
		if err != nil {
			t.Fatalf("second Open: %v", err)
		}
		defer second.Close()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat: %v", err)
		}
		if got := info.Mode().Perm(); got != 0o644 {
			t.Errorf("mode = %04o, want the operator's own 0644 untouched", got)
		}
	})
}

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

// -- decisions ---------------------------------------------------------------

func mkDecision(runID, itemID int64, action string) Decision {
	return Decision{
		DecidedAtMs: 1_700_000_000_000,
		RunID:       runID,
		ItemID:      itemID,
		Action:      action,
		Buy:         100,
		Sell:        110,
		Qty:         10,
		NetUnit:     8,
	}
}

func TestInsertDecisionAndAllDecisions(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")
	runID := mustRecordRun(t, u, mkRun(1_000))

	skip := mkDecision(runID, 554, "skip")
	accept := mkDecision(runID, 561, "accept")
	accept.DecidedAtMs = 1_700_000_000_500
	accept.Buy, accept.Sell, accept.Qty, accept.NetUnit = 200, 210, 5, 9.5

	if err := u.InsertDecision(skip); err != nil {
		t.Fatalf("InsertDecision skip: %v", err)
	}
	if err := u.InsertDecision(accept); err != nil {
		t.Fatalf("InsertDecision accept: %v", err)
	}

	got, err := u.AllDecisions()
	if err != nil {
		t.Fatalf("AllDecisions: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 decisions, got %d: %+v", len(got), got)
	}
	if got[0].Action != "skip" || got[0].ItemID != 554 {
		t.Errorf("decisions[0] = %+v, want the skip row (earlier decided_at_ms)", got[0])
	}
	if got[1].Action != "accept" || got[1].ItemID != 561 || got[1].Buy != 200 || got[1].NetUnit != 9.5 {
		t.Errorf("decisions[1] = %+v, want the accept row with its on-screen numbers", got[1])
	}
	if got[0].OfferUUID != nil || got[1].OfferUUID != nil {
		t.Errorf("expected offer_uuid to be NULL for both rows before any backfill, got %+v / %+v", got[0].OfferUUID, got[1].OfferUUID)
	}
	if got[0].DeviceID != nil || got[1].DeviceID != nil {
		t.Errorf("expected NULL device provenance for locally recorded decisions, got %+v / %+v", got[0].DeviceID, got[1].DeviceID)
	}
}

// TestDecisionsWithoutAClientIdentityGetOneMinted pins the NOT NULL
// decision_id against clients that have no identity of their own to send:
// the row still gets a stable per-Account id, rather than the write being
// refused or the column being left nullable forever.
func TestDecisionsWithoutAClientIdentityGetOneMinted(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")
	runID := mustRecordRun(t, u, mkRun(1_000))

	first := mkDecision(runID, 554, "skip")
	second := mkDecision(runID, 561, "skip")
	for _, d := range []Decision{first, second} {
		if err := u.InsertDecision(d); err != nil {
			t.Fatalf("InsertDecision: %v", err)
		}
	}
	got, err := u.AllDecisions()
	if err != nil {
		t.Fatalf("AllDecisions: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 decisions, got %d", len(got))
	}
	if got[0].DecisionID == nil || got[1].DecisionID == nil {
		t.Fatalf("expected a minted decision id on both rows, got %+v / %+v", got[0].DecisionID, got[1].DecisionID)
	}
	if *got[0].DecisionID == *got[1].DecisionID {
		t.Errorf("minted decision ids collided: %q", *got[0].DecisionID)
	}
}

// TestDecisionIDsAreIndependentAcrossAccounts pins user story 12 for
// decisions: two Accounts may send the same client-chosen decision id, and
// neither blocks the other; a repeat within one Account is deduplicated.
func TestDecisionIDsAreIndependentAcrossAccounts(t *testing.T) {
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	bob := newTestAccount(t, j, "bob")
	aliceRun := mustRecordRun(t, alice, mkRun(1_000))
	bobRun := mustRecordRun(t, bob, mkRun(1_000))

	shared := "shared-decision"
	aliceDecision := mkDecision(aliceRun, 554, "accept")
	aliceDecision.DecisionID = &shared
	bobDecision := mkDecision(bobRun, 554, "accept")
	bobDecision.DecisionID = &shared

	if recorded, err := alice.InsertDecisionRecorded(aliceDecision); err != nil || !recorded {
		t.Fatalf("alice InsertDecisionRecorded = %v, %v; want recorded", recorded, err)
	}
	if recorded, err := bob.InsertDecisionRecorded(bobDecision); err != nil || !recorded {
		t.Fatalf("bob InsertDecisionRecorded = %v, %v; want recorded", recorded, err)
	}
	if recorded, err := alice.InsertDecisionRecorded(aliceDecision); err != nil || recorded {
		t.Fatalf("alice repeat InsertDecisionRecorded = %v, %v; want deduplicated", recorded, err)
	}

	aliceRows, err := alice.AllDecisions()
	if err != nil {
		t.Fatalf("alice AllDecisions: %v", err)
	}
	if len(aliceRows) != 1 {
		t.Errorf("alice sees %d decisions, want only her own", len(aliceRows))
	}
	bobRows, err := bob.AllDecisions()
	if err != nil {
		t.Fatalf("bob AllDecisions: %v", err)
	}
	if len(bobRows) != 1 {
		t.Errorf("bob sees %d decisions, want only his own", len(bobRows))
	}
}

func TestInsertDecisionRecordedSerializesDuplicateDecisionIDs(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")
	runID := mustRecordRun(t, u, mkRun(1_000))

	id := "same-decision"
	const workers = 16
	results := make(chan struct {
		recorded bool
		err      error
	}, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d := mkDecision(runID, 554, "accept")
			d.DecisionID = &id
			recorded, err := u.InsertDecisionRecorded(d)
			results <- struct {
				recorded bool
				err      error
			}{recorded, err}
		}()
	}
	wg.Wait()
	close(results)

	recorded := 0
	for result := range results {
		if result.err != nil {
			t.Fatalf("concurrent InsertDecisionRecorded: %v", result.err)
		}
		if result.recorded {
			recorded++
		}
	}
	if recorded != 1 {
		t.Fatalf("recorded=%d, want exactly one successful insertion", recorded)
	}
	decisions, err := u.AllDecisions()
	if err != nil {
		t.Fatalf("AllDecisions: %v", err)
	}
	if len(decisions) != 1 {
		t.Fatalf("decisions=%d, want one row: %+v", len(decisions), decisions)
	}
}

func TestInsertDecisionRejectsInvalidDecisionIDs(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")
	runID := mustRecordRun(t, u, mkRun(1_000))

	cases := []struct {
		name string
		id   string
	}{
		{name: "empty", id: ""},
		{name: "unicode whitespace", id: "  \n"},
		{name: "invalid utf8", id: string([]byte{0xff, 0xfe})},
		{name: "over 128 bytes", id: strings.Repeat("x", 129)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := tc.id
			d := mkDecision(runID, 554, "skip")
			d.DecisionID = &id
			if _, err := u.InsertDecisionRecorded(d); err == nil {
				t.Fatal("accepted invalid decision ID")
			}
		})
	}
}

// TestInsertDecisionWaitsOutTheNarrowRunPublishRace pins the hazard the
// recommendation scheduler creates: it publishes the shortlist (and the run
// id the plugin will echo back) around the same moment it journals that
// tick's `runs` row. A decision naming that run can therefore arrive at
// InsertDecision just before the row lands -- this must not be treated as a
// permanent, unrecoverable orphan.
func TestInsertDecisionWaitsOutTheNarrowRunPublishRace(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")

	// Allocate the id the racing decision will name, then delete the run so
	// it can be re-created late: this reproduces "the decision arrives
	// before its run row exists" without guessing at an id.
	runID := mustRecordRun(t, u, mkRun(1_000))
	if _, err := j.db.Exec("DELETE FROM runs WHERE user_id = 'u1' AND run_id = ?", runID); err != nil {
		t.Fatalf("clear the run row: %v", err)
	}
	go func() {
		time.Sleep(30 * time.Millisecond)
		if _, err := j.db.Exec(
			`INSERT INTO runs (run_id, user_id, created_at_ms, source, git_sha, semantics, config_json)
			 VALUES (?, 'u1', 1000, 'recommendation', 'sha', 6, '{}')`, runID,
		); err != nil {
			t.Errorf("background run insert: %v", err)
		}
	}()

	start := time.Now()
	if err := u.InsertDecision(mkDecision(runID, 554, "accept")); err != nil {
		t.Fatalf("InsertDecision should have waited for the racing run row to land, got: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 20*time.Millisecond {
		t.Errorf("InsertDecision returned in %v without ever waiting; the run row was seeded 30ms late on purpose", elapsed)
	}
}

// TestInsertDecisionGivesUpWhenRunNeverAppears pins the other side of the
// same hazard: if the run never gains a row at all, InsertDecision must give
// up with ErrRunNotFound rather than waiting forever or inserting an orphan.
func TestInsertDecisionGivesUpWhenRunNeverAppears(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")

	err := u.InsertDecision(mkDecision(999999, 554, "skip"))
	if !errors.Is(err, ErrRunNotFound) {
		t.Fatalf("expected ErrRunNotFound for a run that never appears, got: %v", err)
	}

	decisions, allErr := u.AllDecisions()
	if allErr != nil {
		t.Fatalf("AllDecisions: %v", allErr)
	}
	if len(decisions) != 0 {
		t.Errorf("expected no decisions row to have been written, got %+v", decisions)
	}
}

// TestInsertDecisionRefusesAnotherAccountsRun pins that the bounded wait is
// scoped too: a run id that exists for SOMEBODY ELSE is not this Account's
// run, and waiting for it would be waiting forever.
func TestInsertDecisionRefusesAnotherAccountsRun(t *testing.T) {
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	bob := newTestAccount(t, j, "bob")
	aliceRun := mustRecordRun(t, alice, mkRun(1_000))

	if err := bob.InsertDecision(mkDecision(aliceRun, 554, "accept")); !errors.Is(err, ErrRunNotFound) {
		t.Fatalf("expected ErrRunNotFound for another account's run, got: %v", err)
	}
}

// TestBackfillDecisionOfferUUID exercises the precision the match rule calls
// for: the newest unmatched accept row for the given item gains the uuid; a
// different item's accept row, an already-filled accept row, and a skip row
// must all be left untouched.
func TestBackfillDecisionOfferUUID(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")
	runID := mustRecordRun(t, u, mkRun(1_000))
	seedOffer(t, j, "u1", "already-filled-uuid")
	seedOffer(t, j, "u1", "fresh-uuid")
	seedOffer(t, j, "u1", "second-uuid")
	seedOffer(t, j, "u1", "third-uuid")

	otherItemAccept := mkDecision(runID, 999, "accept")
	otherItemAccept.DecidedAtMs = 1_700_000_000_100
	alreadyFilled := mkDecision(runID, 554, "accept")
	alreadyFilled.DecidedAtMs = 1_700_000_000_200
	existingUUID := "already-filled-uuid"
	alreadyFilled.OfferUUID = &existingUUID
	skipRow := mkDecision(runID, 554, "skip")
	skipRow.DecidedAtMs = 1_700_000_000_300
	olderAccept := mkDecision(runID, 554, "accept")
	olderAccept.DecidedAtMs = 1_700_000_000_400
	newestAccept := mkDecision(runID, 554, "accept")
	newestAccept.DecidedAtMs = 1_700_000_000_500

	for _, d := range []Decision{otherItemAccept, alreadyFilled, skipRow, olderAccept, newestAccept} {
		if err := u.InsertDecision(d); err != nil {
			t.Fatalf("InsertDecision %+v: %v", d, err)
		}
	}
	if updated, err := u.BackfillDecisionOfferUUID(554, existingUUID); err != nil {
		t.Fatalf("BackfillDecisionOfferUUID duplicate UUID: %v", err)
	} else if updated {
		t.Fatal("reused offer UUID should not attach to another decision")
	}

	updated, err := u.BackfillDecisionOfferUUID(554, "fresh-uuid")
	if err != nil {
		t.Fatalf("BackfillDecisionOfferUUID: %v", err)
	}
	if !updated {
		t.Fatal("expected BackfillDecisionOfferUUID to report a row updated")
	}

	got, err := u.AllDecisions()
	if err != nil {
		t.Fatalf("AllDecisions: %v", err)
	}
	if len(got) != 5 {
		t.Fatalf("expected 5 decisions, got %d", len(got))
	}

	var filledCount int
	for _, d := range got {
		switch {
		case d.ItemID == 999:
			if d.OfferUUID != nil {
				t.Errorf("a different item's accept row must never be touched, got offer_uuid=%v", *d.OfferUUID)
			}
		case d.Action == "skip":
			if d.OfferUUID != nil {
				t.Errorf("a skip row must never gain an offer_uuid, got %v", *d.OfferUUID)
			}
		case d.DecidedAtMs == alreadyFilled.DecidedAtMs:
			if d.OfferUUID == nil || *d.OfferUUID != existingUUID {
				t.Errorf("an already-filled accept row must not be overwritten, got %v", d.OfferUUID)
			}
		case d.DecidedAtMs == olderAccept.DecidedAtMs:
			if d.OfferUUID != nil {
				t.Errorf("the OLDER unmatched accept row must not be filled while a newer one is available, got %v", *d.OfferUUID)
			}
		case d.DecidedAtMs == newestAccept.DecidedAtMs:
			if d.OfferUUID == nil || *d.OfferUUID != "fresh-uuid" {
				t.Errorf("expected the newest unmatched accept row to gain offer_uuid=fresh-uuid, got %v", d.OfferUUID)
			}
			filledCount++
		}
	}
	if filledCount != 1 {
		t.Errorf("expected exactly 1 row freshly filled by this backfill call, got %d", filledCount)
	}

	// A second backfill call for the same item must match the next-newest
	// remaining unmatched row (olderAccept), not report "nothing to do" and
	// not re-touch newestAccept.
	updated2, err := u.BackfillDecisionOfferUUID(554, "second-uuid")
	if err != nil {
		t.Fatalf("second BackfillDecisionOfferUUID: %v", err)
	}
	if !updated2 {
		t.Fatal("expected the second backfill call to match olderAccept")
	}
	got2, err := u.AllDecisions()
	if err != nil {
		t.Fatalf("AllDecisions: %v", err)
	}
	for _, d := range got2 {
		if d.DecidedAtMs == olderAccept.DecidedAtMs {
			if d.OfferUUID == nil || *d.OfferUUID != "second-uuid" {
				t.Errorf("expected olderAccept to gain offer_uuid=second-uuid on the second call, got %v", d.OfferUUID)
			}
		}
		if d.DecidedAtMs == newestAccept.DecidedAtMs && (d.OfferUUID == nil || *d.OfferUUID != "fresh-uuid") {
			t.Errorf("the second backfill call must not re-touch the already-filled newestAccept row, got %v", d.OfferUUID)
		}
	}

	// No unmatched accept rows remain for item 554 now -- a third call must
	// report no update.
	updated3, err := u.BackfillDecisionOfferUUID(554, "third-uuid")
	if err != nil {
		t.Fatalf("third BackfillDecisionOfferUUID: %v", err)
	}
	if updated3 {
		t.Error("expected the third backfill call to find nothing left to match for item 554")
	}
}

// TestBackfillDecisionOfferUUIDStaysWithinOneAccount pins that the search,
// the already-linked check, and the update all carry the owner: two
// Accounts holding the same offer uuid for the same item must not fill each
// other's decision rows.
func TestBackfillDecisionOfferUUIDStaysWithinOneAccount(t *testing.T) {
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	bob := newTestAccount(t, j, "bob")
	aliceRun := mustRecordRun(t, alice, mkRun(1_000))
	bobRun := mustRecordRun(t, bob, mkRun(1_000))
	seedOffer(t, j, "alice", "shared-uuid")
	seedOffer(t, j, "bob", "shared-uuid")

	if err := alice.InsertDecision(mkDecision(aliceRun, 554, "accept")); err != nil {
		t.Fatalf("alice InsertDecision: %v", err)
	}
	if err := bob.InsertDecision(mkDecision(bobRun, 554, "accept")); err != nil {
		t.Fatalf("bob InsertDecision: %v", err)
	}

	if updated, err := alice.BackfillDecisionOfferUUID(554, "shared-uuid"); err != nil || !updated {
		t.Fatalf("alice backfill = %v, %v; want a row updated", updated, err)
	}

	bobRows, err := bob.AllDecisions()
	if err != nil {
		t.Fatalf("bob AllDecisions: %v", err)
	}
	if len(bobRows) != 1 || bobRows[0].OfferUUID != nil {
		t.Errorf("bob's decision was touched by alice's backfill: %+v", bobRows)
	}

	// Bob's own backfill still has a row to match, even though alice already
	// used that uuid within her own Portfolio.
	if updated, err := bob.BackfillDecisionOfferUUID(554, "shared-uuid"); err != nil || !updated {
		t.Fatalf("bob backfill = %v, %v; want a row updated", updated, err)
	}
}
