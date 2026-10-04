package journal

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

func mkSuggestion(itemID int64, name string) Suggestion {
	return Suggestion{
		ItemID: itemID, Name: name, BuyPrice: 100, SellPrice: 110, Qty: 10,
		NetUnit: 8, EProfit: 80, PBuy: 0.9, PSell: 0.9, Q: 0.1, HorizonHours: 4,
	}
}

func mkRun(createdAtMs int64) RecommendationRecord {
	return RecommendationRecord{
		CreatedAtMs: createdAtMs, Source: SourceCLI, GitSHA: "sha",
		Semantics: 6, Config: map[string]any{},
	}
}

func mustRecordRecommendation(t *testing.T, u *UserJournal, rec RecommendationRecord, rows ...Suggestion) int64 {
	t.Helper()
	runID, err := u.RecordRecommendation(rec, rows)
	if err != nil {
		t.Fatalf("RecordRecommendation: %v", err)
	}
	return runID
}

// -- recommendations: opaque identity, explicit time -----------------------------------

// TestRecordRecommendationAllocatesDistinctIdentitiesAtOneMillisecond is the case the
// proof-of-concept schema could not represent: two invocations whose clocks
// agree exactly. They must become two recommendations with two identities, not one row
// silently reused.
func TestRecordRecommendationAllocatesDistinctIdentitiesAtOneMillisecond(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")

	const pinned int64 = 1_700_000_000_000
	first := mustRecordRecommendation(t, u, mkRun(pinned), mkSuggestion(1, "A"))
	second := mustRecordRecommendation(t, u, mkRun(pinned), mkSuggestion(1, "A"))

	if first == second {
		t.Fatalf("two recommendations at the same millisecond reused identity %d", first)
	}
	for _, id := range []int64{first, second} {
		if id <= 0 || id > MaxSafeInteger {
			t.Errorf("allocated run id %d is outside the JSON safe-integer range", id)
		}
		run, err := u.GetRecommendation(id)
		if err != nil {
			t.Fatalf("GetRecommendation(%d): %v", id, err)
		}
		if run == nil {
			t.Fatalf("GetRecommendation(%d) = nil; both invocations must be separate records", id)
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
	newest := mustRecordRecommendation(t, u, mkRun(3_000), mkSuggestion(1, "A"))
	oldest := mustRecordRecommendation(t, u, mkRun(1_000), mkSuggestion(2, "B"))
	middle := mustRecordRecommendation(t, u, mkRun(2_000), mkSuggestion(3, "C"))

	recommendations, err := u.AllRecommendations()
	if err != nil {
		t.Fatalf("AllRecommendations: %v", err)
	}
	gotOrder := []int64{recommendations[0].RecommendationID, recommendations[1].RecommendationID, recommendations[2].RecommendationID}
	wantOrder := []int64{oldest, middle, newest}
	if !slices.Equal(gotOrder, wantOrder) {
		t.Errorf("AllRecommendations order = %v, want chronological %v", gotOrder, wantOrder)
	}

	since := int64(1_500)
	until := int64(2_500)
	rows, err := u.LoadSuggestions(&since, &until)
	if err != nil {
		t.Fatalf("LoadSuggestions: %v", err)
	}
	if len(rows) != 1 || rows[0].RecommendationID != middle {
		t.Fatalf("time-bounded LoadSuggestions = %+v, want only the run at 2000ms (id %d)", rows, middle)
	}
}

// TestAllRecommendationsBreaksTiesByIdentity pins the documented total order: two recommendations
// CAN share a created_at_ms, so the id is the tie break rather than the
// result being nondeterministic.
func TestAllRecommendationsBreaksTiesByIdentity(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")

	first := mustRecordRecommendation(t, u, mkRun(5_000))
	second := mustRecordRecommendation(t, u, mkRun(5_000))
	third := mustRecordRecommendation(t, u, mkRun(4_000))

	recommendations, err := u.AllRecommendations()
	if err != nil {
		t.Fatalf("AllRecommendations: %v", err)
	}
	got := []int64{recommendations[0].RecommendationID, recommendations[1].RecommendationID, recommendations[2].RecommendationID}
	if !slices.Equal(got, []int64{third, first, second}) {
		t.Errorf("AllRecommendations order = %v, want [%d %d %d]", got, third, first, second)
	}
}

func TestRecordRecommendationRoundTripsEveryRunField(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")

	scoreAt := int64(1_699_999_999_000)
	prefs := int64(3)
	rec := RecommendationRecord{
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
	runID := mustRecordRecommendation(t, u, rec)

	run, err := u.GetRecommendation(runID)
	if err != nil {
		t.Fatalf("GetRecommendation: %v", err)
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

// TestRecommendationRunKeepsRequestTimeAndScoreTimeApart pins the timing
// contract a per-Account recommendation workflow will be built on, ahead of
// the endpoint that needs it.
//
// A recommendation answers a request from scores computed earlier: the
// scheduler takes one market snapshot and many requests are served from it,
// so the moment the caller asked and the moment the numbers were computed
// are two different facts, and "how stale was this advice?" is only
// answerable if the row keeps both. The proof-of-concept schema had one
// column for the pair and derived it from the run id, which is how a
// tier-offset id came to be read as an observation time it never was.
//
// Recording them a full minute apart and reading them back unchanged is the
// whole assertion -- no endpoint, no scheduler, just the storage contract.
func TestRecommendationRunKeepsRequestTimeAndScoreTimeApart(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")

	requestedAt := int64(1_700_000_060_000)
	scoredAt := int64(1_700_000_000_000)
	runID := mustRecordRecommendation(t, u, RecommendationRecord{
		CreatedAtMs:        requestedAt,
		ScoreGeneratedAtMs: &scoredAt,
		Source:             SourceRecommendation,
		GitSHA:             "sha",
		Semantics:          6,
		Config:             map[string]any{},
	}, mkSuggestion(561, "Nature rune"))

	run, err := u.GetRecommendation(runID)
	if err != nil {
		t.Fatalf("GetRecommendation: %v", err)
	}
	if run.CreatedAtMs != requestedAt {
		t.Errorf("created_at_ms = %d, want the request time %d", run.CreatedAtMs, requestedAt)
	}
	if run.ScoreGeneratedAtMs == nil || *run.ScoreGeneratedAtMs != scoredAt {
		t.Errorf("score_generated_at_ms = %v, want the snapshot time %d", run.ScoreGeneratedAtMs, scoredAt)
	}
	if run.Source != SourceRecommendation {
		t.Errorf("source = %q, want %q", run.Source, SourceRecommendation)
	}
	// Neither timestamp may be recoverable from the identity, in either
	// direction -- that equality is precisely the confusion this schema
	// exists to end.
	if run.RecommendationID == run.CreatedAtMs || run.RecommendationID == scoredAt {
		t.Errorf("recommendation_id %d equals a timestamp; identity carries no time", run.RecommendationID)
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
	mustRecordRecommendation(t, u, mkRun(1_000), sug)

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
	run, err := u.GetRecommendation(999)
	if err != nil {
		t.Fatalf("GetRecommendation: %v", err)
	}
	if run != nil {
		t.Errorf("expected nil for a missing run, got %+v", run)
	}
}

func TestRecordRecommendationRejectsInvalidRunFacts(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")

	cases := map[string]RecommendationRecord{
		"unknown source": {CreatedAtMs: 1, Source: "scheduler", GitSHA: "sha", Config: map[string]any{}},
		"empty source":   {CreatedAtMs: 1, Source: "", GitSHA: "sha", Config: map[string]any{}},
		"negative time":  {CreatedAtMs: -1, Source: SourceCLI, GitSHA: "sha", Config: map[string]any{}},
	}
	for name, rec := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := u.RecordRecommendation(rec, nil); err == nil {
				t.Fatal("expected RecordRecommendation to refuse the record")
			}
			recommendations, err := u.AllRecommendations()
			if err != nil {
				t.Fatalf("AllRecommendations: %v", err)
			}
			if len(recommendations) != 0 {
				t.Errorf("a refused RecordRecommendation wrote %d run rows", len(recommendations))
			}
		})
	}
}

// TestRecordRecommendationRejectsAnUnknownOwner pins that a repository cannot invent an
// Account: the composite ownership foreign key refuses a run for a user_id
// that has no `users` row, however the id got here.
func TestRecordRecommendationRejectsAnUnknownOwner(t *testing.T) {
	j := newTestJournal(t)
	u, err := j.ForUser(auth.UserID("never-registered"))
	if err != nil {
		t.Fatalf("ForUser: %v", err)
	}
	if _, err := u.RecordRecommendation(mkRun(1_000), []Suggestion{mkSuggestion(1, "A")}); err == nil {
		t.Fatal("expected a run for an unknown account to be rejected")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "FOREIGN KEY") {
		t.Errorf("expected a foreign key error, got: %v", err)
	}
}

// TestRecordRecommendationIsAtomic pins the "one record" guarantee from both ends: a
// failure while writing the suggestions must roll the run back too, so an
// invocation never leaves a run with a partial shortlist under it.
func TestRecordRecommendationIsAtomic(t *testing.T) {
	t.Run("unmarshalable config writes nothing", func(t *testing.T) {
		j := newTestJournal(t)
		u := newTestAccount(t, j, "u1")
		bad := mkRun(2_000)
		bad.Config = map[string]any{"bad": make(chan int)}
		if _, err := u.RecordRecommendation(bad, []Suggestion{mkSuggestion(1, "X")}); err == nil {
			t.Fatal("expected RecordRecommendation to fail on an unmarshalable config")
		}
		assertNoRunsOrSuggestions(t, j, u)
	})

	t.Run("a rejected suggestion rolls the run back", func(t *testing.T) {
		j := newTestJournal(t)
		u := newTestAccount(t, j, "u1")
		good := mkSuggestion(1, "Good")
		bad := mkSuggestion(2, "Bad")
		bad.PBuy = 1.5 // outside the probability CHECK
		if _, err := u.RecordRecommendation(mkRun(2_000), []Suggestion{good, bad}); err == nil {
			t.Fatal("expected RecordRecommendation to fail on an out-of-range probability")
		}
		assertNoRunsOrSuggestions(t, j, u)
	})
}

func assertNoRunsOrSuggestions(t *testing.T, j *Journal, u *UserJournal) {
	t.Helper()
	recommendations, err := u.AllRecommendations()
	if err != nil {
		t.Fatalf("AllRecommendations: %v", err)
	}
	if len(recommendations) != 0 {
		t.Errorf("expected no run to survive a rolled-back RecordRecommendation, got %+v", recommendations)
	}
	var suggestions int
	if err := j.db.QueryRow("SELECT count(*) FROM suggestions").Scan(&suggestions); err != nil {
		t.Fatalf("count suggestions: %v", err)
	}
	if suggestions != 0 {
		t.Errorf("expected no suggestion to survive a rolled-back RecordRecommendation, got %d", suggestions)
	}
}

// TestConcurrentRecordRecommendationThroughSeparateRepositories is the multi-process
// case: two repository instances over their own connection pools, recording
// at the same pinned millisecond. Neither may reuse an identity, and every
// run must end up with its complete set of suggestions.
func TestConcurrentRecordRecommendationThroughSeparateRepositories(t *testing.T) {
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
			ids[i], errs[i] = u.RecordRecommendation(mkRun(pinned), []Suggestion{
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
	recommendations, err := u.AllRecommendations()
	if err != nil {
		t.Fatalf("AllRecommendations: %v", err)
	}
	if len(recommendations) != writers {
		t.Fatalf("recorded %d recommendations, want %d", len(recommendations), writers)
	}
	for _, run := range recommendations {
		var n int
		if err := reader.db.QueryRow(
			"SELECT count(*) FROM suggestions WHERE user_id = ? AND recommendation_id = ?", "u1", run.RecommendationID,
		).Scan(&n); err != nil {
			t.Fatalf("count suggestions for run %d: %v", run.RecommendationID, err)
		}
		if n != 2 {
			t.Errorf("run %d has %d suggestions, want a complete record of 2", run.RecommendationID, n)
		}
	}
}

// -- served recommendations: the response commits with its rows -------------

func mkServed(createdAtMs int64) RecommendationRecord {
	scoreMs := createdAtMs - 1
	version := int64(3)
	return RecommendationRecord{
		CreatedAtMs: createdAtMs, ScoreGeneratedAtMs: &scoreMs, Source: SourceRecommendation,
		GitSHA: "sha", Semantics: 14, Config: map[string]any{"horizon_hours": 4.0},
		PreferencesVersion: &version,
	}
}

func renderID(recommendationID int64) ([]byte, error) {
	return []byte(`{"recommendation_id":` + strconv.FormatInt(recommendationID, 10) + `}`), nil
}

func TestRecordServedRecommendationCommitsTheResponseNamingItsOwnIdentity(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")

	id, body, err := u.RecordServedRecommendation(context.Background(), mkServed(5_000),
		[]Suggestion{mkSuggestion(1, "A"), mkSuggestion(2, "B")}, renderID)
	if err != nil {
		t.Fatalf("RecordServedRecommendation: %v", err)
	}
	if want := `{"recommendation_id":` + strconv.FormatInt(id, 10) + `}`; string(body) != want {
		t.Errorf("returned response = %s, want %s", body, want)
	}
	got, err := u.GetRecommendation(id)
	if err != nil || got == nil {
		t.Fatalf("GetRecommendation(%d) = %v, %v", id, got, err)
	}
	if got.ResponseJSON == nil || *got.ResponseJSON != string(body) {
		t.Errorf("stored response_json = %v, want exactly the returned bytes %s", got.ResponseJSON, body)
	}
	if got.Source != SourceRecommendation || got.CreatedAtMs != 5_000 || got.ScoreGeneratedAtMs == nil ||
		*got.ScoreGeneratedAtMs != 4_999 || got.PreferencesVersion == nil || *got.PreferencesVersion != 3 {
		t.Errorf("stored recommendation = %+v", got)
	}
	rows, err := u.LoadSuggestions(nil, nil)
	if err != nil {
		t.Fatalf("LoadSuggestions: %v", err)
	}
	if len(rows) != 2 || rows[0].RecommendationID != id || rows[1].RecommendationID != id {
		t.Errorf("suggestions = %+v, want exactly the two recorded under %d", rows, id)
	}
}

func TestRecordServedRecommendationSavesAnEmptyResultAndSplitsAMillisecond(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")
	first, _, err := u.RecordServedRecommendation(context.Background(), mkServed(7_000), nil, renderID)
	if err != nil {
		t.Fatalf("empty recommendation: %v", err)
	}
	second, _, err := u.RecordServedRecommendation(context.Background(), mkServed(7_000), []Suggestion{}, renderID)
	if err != nil {
		t.Fatalf("second empty recommendation: %v", err)
	}
	if first == second {
		t.Fatalf("two recommendations in one millisecond share identity %d", first)
	}
	all, err := u.AllRecommendations()
	if err != nil || len(all) != 2 {
		t.Fatalf("AllRecommendations = %d rows, %v; want both empty recommendations saved", len(all), err)
	}
}

// TestRecordServedRecommendationRollsBackEveryStage injects a failure at
// each stage of the write and reopens the journal: nothing of the attempt
// survives, neither the recommendation, a Suggestion, nor a response.
func TestRecordServedRecommendationRollsBackEveryStage(t *testing.T) {
	boom := errors.New("render failed")
	for _, tc := range []struct {
		name    string
		trigger string
		rows    []Suggestion
		render  func(int64) ([]byte, error)
		rec     func(*RecommendationRecord)
	}{
		{name: "recommendation insert", trigger: `CREATE TRIGGER fail BEFORE INSERT ON recommendations BEGIN SELECT RAISE(ABORT, 'forced'); END`},
		{name: "first suggestion", trigger: `CREATE TRIGGER fail BEFORE INSERT ON suggestions BEGIN SELECT RAISE(ABORT, 'forced'); END`},
		{name: "second suggestion", trigger: `CREATE TRIGGER fail BEFORE INSERT ON suggestions WHEN NEW.item_id = 2 BEGIN SELECT RAISE(ABORT, 'forced'); END`},
		{name: "rendering", render: func(int64) ([]byte, error) { return nil, boom }},
		{name: "invalid response", render: func(int64) ([]byte, error) { return []byte(`{"truncated":`), nil }},
		{name: "response update", trigger: `CREATE TRIGGER fail BEFORE UPDATE ON recommendations BEGIN SELECT RAISE(ABORT, 'forced'); END`},
		{name: "a supplied response", rec: func(r *RecommendationRecord) { s := `{}`; r.ResponseJSON = &s }},
		{name: "an invalid source", rec: func(r *RecommendationRecord) { r.Source = "scheduler" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "journal.db")
			j, err := Open(path)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			u := newTestAccount(t, j, "u1")
			if tc.trigger != "" {
				if _, err := j.db.Exec(tc.trigger); err != nil {
					t.Fatalf("install trigger: %v", err)
				}
			}
			render := tc.render
			if render == nil {
				render = renderID
			}
			rec := mkServed(9_000)
			if tc.rec != nil {
				tc.rec(&rec)
			}
			rows := []Suggestion{mkSuggestion(1, "A"), mkSuggestion(2, "B")}
			if _, body, err := u.RecordServedRecommendation(context.Background(), rec, rows, render); err == nil {
				t.Fatalf("write succeeded with %s, want the injected failure", body)
			}
			if err := j.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}

			reopened, err := Open(path)
			if err != nil {
				t.Fatalf("reopen: %v", err)
			}
			defer reopened.Close()
			ru, err := reopened.ForUser(auth.UserID("u1"))
			if err != nil {
				t.Fatalf("ForUser: %v", err)
			}
			assertNoRunsOrSuggestions(t, reopened, ru)
		})
	}
}
