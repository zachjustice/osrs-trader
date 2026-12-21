package journal

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// decisionFor is a Decision matching mkSuggestion exactly (buy 100, sell
// 110, qty 10, net_unit 8) under the given identity.
func decisionFor(runID, itemID int64, id, action string) Decision {
	d := mkDecision(runID, itemID, action)
	d.DecisionID = &id
	return d
}

func TestRecordDecisionStoresSubmittedValuesAndProvenance(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")
	seedDevice(t, j, "u1", "dev-1")
	runID := mustRecordRecommendation(t, u, mkRun(1_000), mkSuggestion(554, "Fire rune"))

	d := decisionFor(runID, 554, "click-1", "accept")
	d.Qty = 4 // a smaller order than the Suggestion's 10 is compatible.
	dev := "dev-1"
	d.DeviceID = &dev
	if recorded, err := portfolioOf(t, u).RecordDecision(context.Background(), d); err != nil || !recorded {
		t.Fatalf("first RecordDecision = %v, %v; want recorded", recorded, err)
	}
	got, err := portfolioOf(t, u).AllDecisions()
	if err != nil || len(got) != 1 {
		t.Fatalf("AllDecisions = %+v, %v; want one row", got, err)
	}
	r := got[0]
	if r.Qty != 4 || r.Buy != 100 || r.Sell != 110 || r.NetUnit != 8 || r.Action != "accept" ||
		r.DecisionID == nil || *r.DecisionID != "click-1" || r.DeviceID == nil || *r.DeviceID != "dev-1" ||
		r.DecidedAtMs != d.DecidedAtMs || r.OfferUUID != nil {
		t.Errorf("stored decision = %+v, want the submitted values and provenance", r)
	}
}

func TestRecordDecisionIsIdempotentPerAccount(t *testing.T) {
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	bob := newTestAccount(t, j, "bob")
	seedDevice(t, j, "alice", "dev-1")
	aliceRun := mustRecordRecommendation(t, alice, mkRun(1_000), mkSuggestion(554, "Fire rune"))
	bobRun := mustRecordRecommendation(t, bob, mkRun(1_000), mkSuggestion(554, "Fire rune"))
	ctx := context.Background()

	d := decisionFor(aliceRun, 554, "same-id", "skip")
	dev := "dev-1"
	d.DeviceID = &dev
	if recorded, err := portfolioOf(t, alice).RecordDecision(ctx, d); err != nil || !recorded {
		t.Fatalf("first = %v, %v; want recorded", recorded, err)
	}
	original, err := portfolioOf(t, alice).AllDecisions()
	if err != nil {
		t.Fatalf("AllDecisions after first: %v", err)
	}
	if len(original) != 1 || original[0].DecidedAtMs != d.DecidedAtMs {
		t.Fatalf("after first, alice holds %+v; want one Decision at %d", original, d.DecidedAtMs)
	}
	// The whole stored row, so any column a retry or refusal rewrites shows up.
	assertOriginalKept := func(after string) {
		t.Helper()
		rows, err := portfolioOf(t, alice).AllDecisions()
		if err != nil {
			t.Fatalf("AllDecisions after %s: %v", after, err)
		}
		if !reflect.DeepEqual(rows, original) {
			t.Errorf("after %s alice holds %+v, want exactly the original %+v", after, rows, original)
		}
	}

	retry := d
	retry.DecidedAtMs += 5_000 // provenance never makes a retry a different payload.
	if recorded, err := portfolioOf(t, alice).RecordDecision(ctx, retry); err != nil || recorded {
		t.Fatalf("identical retry = %v, %v; want recorded=false", recorded, err)
	}
	assertOriginalKept("the identical retry")

	for name, change := range map[string]func(*Decision){
		"action": func(d *Decision) { d.Action = "accept" },
		"qty":    func(d *Decision) { d.Qty = 3 },
	} {
		changed := d
		change(&changed)
		if _, err := portfolioOf(t, alice).RecordDecision(ctx, changed); !errors.Is(err, ErrDecisionIDConflict) {
			t.Errorf("reuse with changed %s = %v, want ErrDecisionIDConflict", name, err)
		}
	}
	other := mustRecordRecommendation(t, alice, mkRun(2_000), mkSuggestion(554, "Fire rune"))
	changedRun := decisionFor(other, 554, "same-id", "skip")
	if _, err := portfolioOf(t, alice).RecordDecision(ctx, changedRun); !errors.Is(err, ErrDecisionIDConflict) {
		t.Errorf("reuse for another Recommendation = %v, want ErrDecisionIDConflict", err)
	}
	assertOriginalKept("conflicting reuse")

	// The same id is Bob's own.
	if recorded, err := portfolioOf(t, bob).RecordDecision(ctx, decisionFor(bobRun, 554, "same-id", "accept")); err != nil || !recorded {
		t.Fatalf("bob with alice's id = %v, %v; want his own first record", recorded, err)
	}
}

func TestRecordDecisionRefusesWhatWasNotSuggestedToThisAccount(t *testing.T) {
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	bob := newTestAccount(t, j, "bob")
	aliceRun := mustRecordRecommendation(t, alice, mkRun(1_000), mkSuggestion(554, "Fire rune"))
	ctx := context.Background()

	for name, tc := range map[string]struct {
		u    *UserJournal
		d    Decision
		want error
	}{
		"another Account's Recommendation": {bob, decisionFor(aliceRun, 554, "a", "accept"), ErrSuggestionNotFound},
		"unknown Recommendation":           {alice, decisionFor(999_999, 554, "b", "accept"), ErrSuggestionNotFound},
		"item never suggested":             {alice, decisionFor(aliceRun, 561, "c", "accept"), ErrSuggestionNotFound},
	} {
		if _, err := portfolioOf(t, tc.u).RecordDecision(ctx, tc.d); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", name, err, tc.want)
		}
	}
	for _, u := range []*UserJournal{alice, bob} {
		if rows, _ := portfolioOf(t, u).AllDecisions(); len(rows) != 0 {
			t.Errorf("%s holds %+v after refused decisions", u.UserID(), rows)
		}
	}
}

func TestRecordDecisionCompatibilityRule(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")
	runID := mustRecordRecommendation(t, u, mkRun(1_000), mkSuggestion(554, "Fire rune"))

	for _, tc := range []struct {
		name   string
		change func(*Decision)
		field  string // "" means compatible
	}{
		{"exact values", func(*Decision) {}, ""},
		{"zero qty", func(d *Decision) { d.Qty = 0 }, ""},
		{"smaller qty", func(d *Decision) { d.Qty = 9 }, ""},
		{"larger qty", func(d *Decision) { d.Qty = 11 }, "qty"},
		{"other buy", func(d *Decision) { d.Buy = 99 }, "buy"},
		{"other sell", func(d *Decision) { d.Sell = 111 }, "sell"},
		{"other net_unit", func(d *Decision) { d.NetUnit = 8.0001 }, "net_unit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := decisionFor(runID, 554, "id-"+tc.name, "accept")
			tc.change(&d)
			_, err := portfolioOf(t, u).RecordDecision(context.Background(), d)
			var vErr *DecisionValueError
			switch {
			case tc.field == "" && err != nil:
				t.Fatalf("err = %v, want compatible", err)
			case tc.field != "" && (!errors.As(err, &vErr) || vErr.Field != tc.field):
				t.Fatalf("err = %v, want a DecisionValueError for %s", err, tc.field)
			}
		})
	}
}

func TestRecordDecisionRejectsMalformedDecisions(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")
	runID := mustRecordRecommendation(t, u, mkRun(1_000), mkSuggestion(554, "Fire rune"))
	good := decisionFor(runID, 554, "x", "accept")

	noID := good
	noID.DecisionID = nil
	badAction := good
	badAction.Action = "maybe"
	nan := good
	nan.NetUnit = math.NaN()
	neg := good
	neg.Qty = -1
	for name, d := range map[string]Decision{"no id": noID, "bad action": badAction, "NaN": nan, "negative": neg} {
		if _, err := portfolioOf(t, u).RecordDecision(context.Background(), d); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	if rows, _ := portfolioOf(t, u).AllDecisions(); len(rows) != 0 {
		t.Errorf("stored %+v from malformed decisions", rows)
	}
}

// TestRecordDecisionFailedWriteLeavesTheIDUnclaimed injects a failure at the
// insertion and at the commit, reopens the journal, and shows nothing was
// written and the same id then records normally.
func TestRecordDecisionFailedWriteLeavesTheIDUnclaimed(t *testing.T) {
	for _, tc := range []struct{ name, wantErr, setup string }{
		{"insertion", "insert decision", `CREATE TRIGGER fail BEFORE INSERT ON decisions BEGIN SELECT RAISE(ABORT, 'forced'); END`},
		// A deferred foreign key left violated by the insert is only checked at COMMIT.
		{"commit", "commit transaction", `CREATE TABLE guard_parent (id INTEGER PRIMARY KEY);
		            CREATE TABLE commit_guard (id INTEGER PRIMARY KEY REFERENCES guard_parent(id) DEFERRABLE INITIALLY DEFERRED);
		            CREATE TRIGGER fail AFTER INSERT ON decisions BEGIN INSERT INTO commit_guard (id) VALUES (1); END`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "journal.db")
			j, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			u := newTestAccount(t, j, "u1")
			runID := mustRecordRecommendation(t, u, mkRun(1_000), mkSuggestion(554, "Fire rune"))
			if _, err := j.db.Exec(tc.setup); err != nil {
				t.Fatalf("inject failure: %v", err)
			}
			d := decisionFor(runID, 554, "claimed?", "accept")
			if recorded, err := portfolioOf(t, u).RecordDecision(context.Background(), d); err == nil || recorded || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("RecordDecision = %v, %v; want the injected failure at %q", recorded, err, tc.wantErr)
			}
			if err := j.Close(); err != nil {
				t.Fatal(err)
			}

			reopened, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			ru, err := reopened.ForUser(auth.UserID("u1"))
			if err != nil {
				t.Fatal(err)
			}
			if rows, _ := portfolioOf(t, ru).AllDecisions(); len(rows) != 0 {
				t.Fatalf("a failed write left %+v", rows)
			}
			for _, stmt := range []string{`DROP TRIGGER fail`, `DROP TABLE IF EXISTS commit_guard`, `DROP TABLE IF EXISTS guard_parent`} {
				if _, err := reopened.db.Exec(stmt); err != nil {
					t.Fatal(err)
				}
			}
			if recorded, err := portfolioOf(t, ru).RecordDecision(context.Background(), d); err != nil || !recorded {
				t.Fatalf("retry after the failure = %v, %v; want the id unclaimed and recorded", recorded, err)
			}
		})
	}
}
