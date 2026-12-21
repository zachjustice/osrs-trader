package journal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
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
	runID, err := portfolioOf(t, u).RecordRecommendation(rec, rows)
	if err != nil {
		t.Fatalf("RecordRecommendation: %v", err)
	}
	return runID
}

// TestServedSemanticsIsItsOwnStratum pins the numbering the semantics
// constants' doc comment promises: scheduled rows are not served semantics,
// and served rows sit above them, so the two never share a calibration
// stratum and the next scoring change has to move past both.
func TestServedSemanticsIsItsOwnStratum(t *testing.T) {
	if ServedSemantics(SemanticsScheduledRecommendation) {
		t.Fatalf("scheduled semantics %d is served semantics; scheduled and served rows would share a stratum",
			SemanticsScheduledRecommendation)
	}
	if SemanticsServedRecommendation <= SemanticsScheduledRecommendation {
		t.Fatalf("served semantics %d must be above scheduled semantics %d",
			SemanticsServedRecommendation, SemanticsScheduledRecommendation)
	}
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
		run, err := portfolioOf(t, u).GetRecommendation(id)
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

	rows, err := portfolioOf(t, u).LoadSuggestions(nil, nil)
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

	recommendations, err := portfolioOf(t, u).AllRecommendations()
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
	rows, err := portfolioOf(t, u).LoadSuggestions(&since, &until)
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

	recommendations, err := portfolioOf(t, u).AllRecommendations()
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
	rec := RecommendationRecord{
		CreatedAtMs:        1_700_000_000_000,
		ScoreGeneratedAtMs: &scoreAt,
		Source:             SourceRecommendation,
		GitSHA:             "abc123",
		Semantics:          12,
		Config:             map[string]any{"gold": 1000000.0},
	}
	runID := mustRecordRecommendation(t, u, rec)

	run, err := portfolioOf(t, u).GetRecommendation(runID)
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
	if run.RequestKey != nil || run.RequestHash != nil || run.ResponseJSON != nil {
		t.Errorf("an offline recommendation stored replay fields: %+v", run)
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

	run, err := portfolioOf(t, u).GetRecommendation(runID)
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

	got, err := portfolioOf(t, u).LoadSuggestions(nil, nil)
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
	run, err := portfolioOf(t, u).GetRecommendation(999)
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
			if _, err := portfolioOf(t, u).RecordRecommendation(rec, nil); err == nil {
				t.Fatal("expected RecordRecommendation to refuse the record")
			}
			recommendations, err := portfolioOf(t, u).AllRecommendations()
			if err != nil {
				t.Fatalf("AllRecommendations: %v", err)
			}
			if len(recommendations) != 0 {
				t.Errorf("a refused RecordRecommendation wrote %d run rows", len(recommendations))
			}
		})
	}
}

// An offline Recommendation never carries replay fields: a key without a
// committed response, or a response on a row no request created, would
// read as a served answer it is not.
func TestRecordRecommendationRefusesReplayFields(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")
	for name, set := range map[string]func(*RecommendationRecord){
		"key and hash": func(r *RecommendationRecord) { r.RequestKey, r.RequestHash = sp("k"), sp("h") },
		"response":     func(r *RecommendationRecord) { r.ResponseJSON = sp(`{}`) },
		"response on a cli row": func(r *RecommendationRecord) {
			r.RequestKey, r.RequestHash, r.ResponseJSON = sp("k"), sp("h"), sp(`{}`)
		},
		"complete served answer": func(r *RecommendationRecord) { *r = mkServed(1_000); r.ResponseJSON = sp(`{}`) },
	} {
		t.Run(name, func(t *testing.T) {
			rec := mkRun(1_000)
			set(&rec)
			if _, err := portfolioOf(t, u).RecordRecommendation(rec, []Suggestion{mkSuggestion(1, "A")}); !errors.Is(err, ErrReplayFieldsOffline) {
				t.Fatalf("RecordRecommendation = %v, want ErrReplayFieldsOffline", err)
			}
			assertNoRunsOrSuggestions(t, j, u)
		})
	}
	// Research artifacts, served stratum included, still record offline.
	rec := mkServed(1_000)
	rec.RequestKey, rec.RequestHash = nil, nil
	mustRecordRecommendation(t, u, rec, mkSuggestion(1, "A"))
	mustRecordRecommendation(t, u, mkRun(1_000), mkSuggestion(1, "A"))
}

// A keyed row that is not a complete served answer is an integrity error
// to the replay reader, never a replay or a miss, and a request under its
// key writes nothing.
func TestServedReplayRefusesAMixedRow(t *testing.T) {
	for name, column := range map[string]string{
		"cli source":          `source = 'cli'`,
		"scheduled semantics": `semantics = 14`,
		"no response":         `response_json = NULL`,
	} {
		t.Run(name, func(t *testing.T) {
			j := newTestJournal(t)
			u := newTestAccount(t, j, "u1")
			pf := portfolioOf(t, u)
			ctx := context.Background()
			first, err := pf.RecordServedRecommendation(ctx, mkServedKeyed(1_000, "k1", "h1"), nil, renderID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := j.db.Exec(`UPDATE recommendations SET `+column+` WHERE recommendation_id = ?`, first.RecommendationID); err != nil {
				t.Fatal(err)
			}
			if got, err := pf.ServedRecommendationForKey(ctx, "k1"); err == nil {
				t.Fatalf("ServedRecommendationForKey = %+v, want an integrity error", got)
			}
			if got, err := pf.RecordServedRecommendation(ctx, mkServedKeyed(2_000, "k1", "h1"), nil, renderID); err == nil {
				t.Fatalf("replay of a mixed row = %+v, want an integrity error", got)
			}
			if all, err := pf.AllRecommendations(); err != nil || len(all) != 1 {
				t.Fatalf("Recommendations = %d, %v; want only the first", len(all), err)
			}
		})
	}
}

// TestAnUnknownAccountHasNoPortfolio pins that a repository cannot invent an
// Account: an Account with no `users` row owns no Character, so no Portfolio
// can be resolved for it to write into, however the id got here.
func TestAnUnknownAccountHasNoPortfolio(t *testing.T) {
	j := newTestJournal(t)
	u, err := j.ForUser(auth.UserID("never-registered"))
	if err != nil {
		t.Fatalf("ForUser: %v", err)
	}
	if _, err := u.CharacterPortfolio(context.Background(), mainCharacter("never-registered")); !errors.Is(err, ErrCharacterNotFound) {
		t.Fatalf("CharacterPortfolio for an unknown account = %v, want ErrCharacterNotFound", err)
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
		if _, err := portfolioOf(t, u).RecordRecommendation(bad, []Suggestion{mkSuggestion(1, "X")}); err == nil {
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
		if _, err := portfolioOf(t, u).RecordRecommendation(mkRun(2_000), []Suggestion{good, bad}); err == nil {
			t.Fatal("expected RecordRecommendation to fail on an out-of-range probability")
		}
		assertNoRunsOrSuggestions(t, j, u)
	})
}

func assertNoRunsOrSuggestions(t *testing.T, j *Journal, u *UserJournal) {
	t.Helper()
	recommendations, err := portfolioOf(t, u).AllRecommendations()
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
			ids[i], errs[i] = portfolioOf(t, u).RecordRecommendation(mkRun(pinned), []Suggestion{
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
	recommendations, err := portfolioOf(t, u).AllRecommendations()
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

// mkServed is a served record under a fresh request key.
func mkServed(createdAtMs int64) RecommendationRecord {
	return mkServedKeyed(createdAtMs, uuid.NewString(), "hash")
}

func mkServedKeyed(createdAtMs int64, key, hash string) RecommendationRecord {
	scoreMs := createdAtMs - 1
	return RecommendationRecord{
		CreatedAtMs: createdAtMs, ScoreGeneratedAtMs: &scoreMs, Source: SourceRecommendation,
		GitSHA: "sha", Semantics: SemanticsServedRecommendation, Config: map[string]any{"horizon_hours": 4.0},
		RequestKey: &key, RequestHash: &hash,
	}
}

func renderID(recommendationID int64) ([]byte, error) {
	return []byte(`{"recommendation_id":` + strconv.FormatInt(recommendationID, 10) + `}`), nil
}

func TestRecordServedRecommendationCommitsTheResponseNamingItsOwnIdentity(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")

	served, err := portfolioOf(t, u).RecordServedRecommendation(context.Background(), mkServed(5_000),
		[]Suggestion{mkSuggestion(1, "A"), mkSuggestion(2, "B")}, renderID)
	if err != nil {
		t.Fatalf("RecordServedRecommendation: %v", err)
	}
	id, body := served.RecommendationID, served.Response
	if served.Replayed {
		t.Error("a first write reported a replay")
	}
	if want := `{"recommendation_id":` + strconv.FormatInt(id, 10) + `}`; string(body) != want {
		t.Errorf("returned response = %s, want %s", body, want)
	}
	got, err := portfolioOf(t, u).GetRecommendation(id)
	if err != nil || got == nil {
		t.Fatalf("GetRecommendation(%d) = %v, %v", id, got, err)
	}
	if got.ResponseJSON == nil || *got.ResponseJSON != string(body) {
		t.Errorf("stored response_json = %v, want exactly the returned bytes %s", got.ResponseJSON, body)
	}
	if got.Source != SourceRecommendation || got.CreatedAtMs != 5_000 || got.ScoreGeneratedAtMs == nil ||
		*got.ScoreGeneratedAtMs != 4_999 {
		t.Errorf("stored recommendation = %+v", got)
	}
	rows, err := portfolioOf(t, u).LoadSuggestions(nil, nil)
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
	first, err := portfolioOf(t, u).RecordServedRecommendation(context.Background(), mkServed(7_000), nil, renderID)
	if err != nil {
		t.Fatalf("empty recommendation: %v", err)
	}
	second, err := portfolioOf(t, u).RecordServedRecommendation(context.Background(), mkServed(7_000), []Suggestion{}, renderID)
	if err != nil {
		t.Fatalf("second empty recommendation: %v", err)
	}
	if first.RecommendationID == second.RecommendationID {
		t.Fatalf("two recommendations in one millisecond share identity %d", first.RecommendationID)
	}
	all, err := portfolioOf(t, u).AllRecommendations()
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
		{name: "no request key", rec: func(r *RecommendationRecord) { r.RequestKey = nil }},
		{name: "no request hash", rec: func(r *RecommendationRecord) { r.RequestHash = nil }},
		{name: "a cli source", rec: func(r *RecommendationRecord) { r.Source = SourceCLI }},
		{name: "an import source", rec: func(r *RecommendationRecord) { r.Source = SourceImport }},
		{name: "scheduled semantics", rec: func(r *RecommendationRecord) { r.Semantics = SemanticsScheduledRecommendation }},
		// The in-transaction draft is read back as a replay would read it:
		// a row that no longer replays what was rendered never commits.
		{name: "a draft that stops replaying", trigger: `CREATE TRIGGER fail AFTER UPDATE OF response_json ON recommendations
			BEGIN UPDATE recommendations SET semantics = 14 WHERE recommendation_id = NEW.recommendation_id; END`},
		{name: "a draft whose response changes", trigger: `CREATE TRIGGER fail AFTER UPDATE OF response_json ON recommendations
			BEGIN UPDATE recommendations SET response_json = '{}' WHERE recommendation_id = NEW.recommendation_id; END`},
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
			if served, err := portfolioOf(t, u).RecordServedRecommendation(context.Background(), rec, rows, render); err == nil {
				t.Fatalf("write succeeded with %s, want the injected failure", served.Response)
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
			// No claimed key survives without its response and rows: the
			// same key is still unused, and a retry commits it whole.
			if rec.RequestKey == nil || tc.trigger == "" && tc.render == nil {
				return
			}
			if prior, err := portfolioOf(t, ru).ServedRecommendationForKey(context.Background(), *rec.RequestKey); err != nil || prior != nil {
				t.Fatalf("key after the failure = %+v, %v; want unused", prior, err)
			}
			if _, err := reopened.db.Exec(`DROP TRIGGER IF EXISTS fail`); err != nil {
				t.Fatal(err)
			}
			retry, err := portfolioOf(t, ru).RecordServedRecommendation(context.Background(), rec, rows, renderID)
			if err != nil || retry.Replayed {
				t.Fatalf("retry after the failure = %+v, %v; want a first commit", retry, err)
			}
			assertServedWhole(t, reopened, ru, *rec.RequestKey, retry, len(rows))
		})
	}
}

// assertServedWhole checks that key names exactly served's Recommendation,
// with its hash, its response and wantRows Suggestions.
func assertServedWhole(t *testing.T, j *Journal, u *UserJournal, key string, served ServedRecommendation, wantRows int) {
	t.Helper()
	got, err := portfolioOf(t, u).ServedRecommendationForKey(context.Background(), key)
	if err != nil || got == nil {
		t.Fatalf("ServedRecommendationForKey(%s) = %v, %v", key, got, err)
	}
	if got.RecommendationID != served.RecommendationID || got.RequestHash != served.RequestHash ||
		string(got.Response) != string(served.Response) {
		t.Errorf("stored = %+v, want %+v", got, served)
	}
	var n int
	if err := j.db.QueryRow(`SELECT count(*) FROM suggestions WHERE user_id = ? AND recommendation_id = ?`,
		string(u.UserID()), served.RecommendationID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != wantRows {
		t.Errorf("Recommendation %d has %d Suggestions, want %d", served.RecommendationID, n, wantRows)
	}
}

// -- served recommendations: idempotency -------------------------------------

func TestRecordServedRecommendationReplaysASameHashKeyWithoutWriting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	j, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	u := newTestAccount(t, j, "u1")
	ctx := context.Background()
	rows := []Suggestion{mkSuggestion(1, "A"), mkSuggestion(2, "B")}
	first, err := portfolioOf(t, u).RecordServedRecommendation(ctx, mkServedKeyed(5_000, "k1", "h1"), rows, renderID)
	if err != nil {
		t.Fatal(err)
	}

	// A later retry carries a new request time and different rows; neither
	// is written and render is never called.
	rendered := false
	again, err := portfolioOf(t, u).RecordServedRecommendation(ctx, mkServedKeyed(9_000, "k1", "h1"), rows[:1],
		func(int64) ([]byte, error) { rendered = true; return []byte(`{}`), nil })
	if err != nil {
		t.Fatal(err)
	}
	if !again.Replayed || rendered || again.RecommendationID != first.RecommendationID ||
		string(again.Response) != string(first.Response) {
		t.Errorf("retry = %+v (rendered %v), want the stored %+v replayed", again, rendered, first)
	}

	// The same key with another hash is a conflict and writes nothing.
	if _, err := portfolioOf(t, u).RecordServedRecommendation(ctx, mkServedKeyed(9_000, "k1", "h2"), rows, renderID); !errors.Is(err, ErrRequestKeyConflict) {
		t.Errorf("changed hash = %v, want ErrRequestKeyConflict", err)
	}
	if all, err := portfolioOf(t, u).AllRecommendations(); err != nil || len(all) != 1 {
		t.Fatalf("Recommendations = %d, %v; want only the first", len(all), err)
	}

	// The answer survives a restart.
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	ru, err := reopened.ForUser("u1")
	if err != nil {
		t.Fatal(err)
	}
	after, err := portfolioOf(t, ru).RecordServedRecommendation(ctx, mkServedKeyed(20_000, "k1", "h1"), nil, renderID)
	if err != nil || !after.Replayed || string(after.Response) != string(first.Response) {
		t.Errorf("replay after reopening = %+v, %v; want %s", after, err, first.Response)
	}
	assertServedWhole(t, reopened, ru, "k1", first, 2)
}

func TestServedRequestKeysAreScopedByAccount(t *testing.T) {
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	bob := newTestAccount(t, j, "bob")
	ctx := context.Background()
	a, err := portfolioOf(t, alice).RecordServedRecommendation(ctx, mkServedKeyed(1_000, "shared", "ha"), nil, renderID)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := portfolioOf(t, bob).ServedRecommendationForKey(ctx, "shared"); err != nil || got != nil {
		t.Fatalf("Bob reads Alice's key as %+v, %v; want unused", got, err)
	}
	b, err := portfolioOf(t, bob).RecordServedRecommendation(ctx, mkServedKeyed(1_000, "shared", "hb"), nil, renderID)
	if err != nil || b.Replayed || b.RecommendationID == a.RecommendationID {
		t.Fatalf("Bob's first use of Alice's key = %+v, %v; want his own commit", b, err)
	}
}

// -- served recommendations: one key raced by twelve first attempts ----------

// Writers 0..10 send one payload under the race's key; loneWriter sends a
// competing payload with its own hash and Suggestions, so a partial losing
// write is distinguishable from the winner's.
const (
	raceWriters = 12
	loneWriter  = raceWriters - 1
)

func raceHash(writer int) string {
	if writer == loneWriter {
		return "different"
	}
	return "same"
}

func raceItems(writer int) []int64 {
	if writer == loneWriter {
		return []int64{3, 4}
	}
	return []int64{1, 2}
}

// raceBody is the response writer renders for recommendationID; it names
// the writer so a stored response identifies who committed it.
func raceBody(recommendationID int64, writer int) string {
	return fmt.Sprintf(`{"recommendation_id":%d,"writer":%d}`, recommendationID, writer)
}

type servedRace struct {
	stored  ServedRecommendation
	results []ServedRecommendation
	errs    []error
	reader  *Journal
	user    *UserJournal
}

// runServedRace races raceWriters first attempts with one key through
// separate repositories over one journal file, each with its own connection
// pool, and reads the committed answer back through a fresh one.
//
// winner < 0 leaves scheduling to the race. Otherwise winner commits first:
// it holds the write lock while rendering until every other writer has read
// the key as unused and built its draft, so each of them meets winner's
// commit inside its own write transaction rather than before it.
func runServedRace(t *testing.T, winner int) servedRace {
	t.Helper()
	path := filepath.Join(t.TempDir(), "journal.db")
	seedJournal, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	seedUser(t, seedJournal, "u1", "u1@example.com", "U1", "active", "user", 1)
	if err := seedJournal.Close(); err != nil {
		t.Fatal(err)
	}

	// Each Portfolio is opened up front: opening it writes, and a scheduled
	// winner holds the write lock while the others start.
	portfolios := make([]*Portfolio, raceWriters)
	for i := range raceWriters {
		own, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { own.Close() })
		u, err := own.ForUser("u1")
		if err != nil {
			t.Fatal(err)
		}
		portfolios[i] = portfolioOf(t, u)
	}

	race := servedRace{results: make([]ServedRecommendation, raceWriters), errs: make([]error, raceWriters)}
	var start, othersBuilt, done sync.WaitGroup
	start.Add(1)
	winnerRendering, winnerDone := make(chan struct{}), make(chan struct{})
	write := func(i int) {
		defer done.Done()
		// A writer that fails before building still releases the winner.
		var built sync.Once
		markBuilt := func() {
			if winner >= 0 && i != winner {
				built.Do(othersBuilt.Done)
			}
		}
		defer markBuilt()
		portfolio := portfolios[i]
		rec := mkServedKeyed(int64(1_000+i), "k", raceHash(i))
		rows := []Suggestion{mkSuggestion(raceItems(i)[0], "A"), mkSuggestion(raceItems(i)[1], "B")}
		render := func(id int64) ([]byte, error) { return []byte(raceBody(id, i)), nil }
		if winner < 0 {
			start.Wait()
			race.results[i], race.errs[i] = portfolio.RecordServedRecommendation(context.Background(), rec, rows, render)
			return
		}
		race.results[i], race.errs[i] = portfolio.ServeRecommendation(context.Background(), "k", raceHash(i),
			func() int64 { return rec.CreatedAtMs },
			func(AdviceGate) (ServedRecommendationDraft, error) {
				markBuilt()
				return ServedRecommendationDraft{Record: rec, Suggestions: rows, Render: func(id int64, _ *FreeUsage) ([]byte, error) {
					if i == winner {
						close(winnerRendering)
						othersBuilt.Wait()
					}
					return render(id)
				}}, nil
			})
	}

	if winner < 0 {
		for i := range raceWriters {
			done.Add(1)
			go write(i)
		}
		start.Done()
	} else {
		othersBuilt.Add(raceWriters - 1)
		done.Add(1)
		go func() { defer close(winnerDone); write(winner) }()
		select {
		case <-winnerRendering:
		case <-winnerDone:
			t.Fatalf("writer %d finished before rendering: %+v, %v", winner, race.results[winner], race.errs[winner])
		}
		for i := range raceWriters {
			if i != winner {
				done.Add(1)
				go write(i)
			}
		}
	}
	done.Wait()

	race.reader, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { race.reader.Close() })
	if race.user, err = race.reader.ForUser("u1"); err != nil {
		t.Fatal(err)
	}
	stored, err := portfolioOf(t, race.user).ServedRecommendationForKey(context.Background(), "k")
	if err != nil || stored == nil {
		t.Fatalf("ServedRecommendationForKey(k) = %v, %v; want the committed answer", stored, err)
	}
	race.stored = *stored
	return race
}

// servedRaceFailures checks every caller's outcome against the committed
// answer, expecting winner's render to be the one stored: each caller whose
// payload matches the winner's gets the stored nonzero id, hash and bytes,
// only winner reports a fresh commit, and every other payload is refused
// with ErrRequestKeyConflict.
func servedRaceFailures(stored ServedRecommendation, winner int, results []ServedRecommendation, errs []error) []string {
	var failures []string
	if stored.RecommendationID == 0 || stored.RequestHash != raceHash(winner) ||
		string(stored.Response) != raceBody(stored.RecommendationID, winner) {
		failures = append(failures, fmt.Sprintf("stored %+v (%s), want writer %d's nonzero commit", stored, stored.Response, winner))
	}
	for i := range raceWriters {
		if raceHash(i) != raceHash(winner) {
			if !errors.Is(errs[i], ErrRequestKeyConflict) {
				failures = append(failures, fmt.Sprintf("writer %d = %v after writer %d committed, want ErrRequestKeyConflict", i, errs[i], winner))
			}
			continue
		}
		got := results[i]
		if errs[i] != nil || got.RecommendationID != stored.RecommendationID || got.RequestHash != stored.RequestHash ||
			string(got.Response) != string(stored.Response) || got.Replayed != (i != winner) {
			failures = append(failures, fmt.Sprintf("writer %d = %+v (%s), %v; want the stored %d %q %s with replayed %v",
				i, got, got.Response, errs[i], stored.RecommendationID, stored.RequestHash, stored.Response, i != winner))
		}
	}
	return failures
}

// assertServedRaceJournal checks the journal holds only winner's
// Recommendation, with winner's two Suggestions and none of a loser's.
func assertServedRaceJournal(t *testing.T, race servedRace, winner int) {
	t.Helper()
	all, err := portfolioOf(t, race.user).AllRecommendations()
	if err != nil || len(all) != 1 || all[0].RecommendationID != race.stored.RecommendationID {
		t.Fatalf("Recommendations = %+v, %v; want only %d", all, err, race.stored.RecommendationID)
	}
	rows, err := portfolioOf(t, race.user).LoadSuggestions(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var items []int64
	for _, row := range rows {
		if row.RecommendationID != race.stored.RecommendationID {
			t.Errorf("Suggestion %+v outside the committed Recommendation %d", row, race.stored.RecommendationID)
		}
		items = append(items, row.ItemID)
	}
	slices.Sort(items)
	if !slices.Equal(items, raceItems(winner)) {
		t.Errorf("Suggestion items = %v, want writer %d's %v", items, winner, raceItems(winner))
	}
}

// TestConcurrentServedRecommendationsWithOneKeyConverge leaves the race to
// the scheduler: whichever payload commits, every caller agrees with it and
// no uniqueness or foreign-key error escapes.
func TestConcurrentServedRecommendationsWithOneKeyConverge(t *testing.T) {
	race := runServedRace(t, -1)
	var tag struct{ Writer *int }
	if err := json.Unmarshal(race.stored.Response, &tag); err != nil || tag.Writer == nil {
		t.Fatalf("stored response %s names no writer: %v", race.stored.Response, err)
	}
	for _, failure := range servedRaceFailures(race.stored, *tag.Writer, race.results, race.errs) {
		t.Error(failure)
	}
	assertServedRaceJournal(t, race, *tag.Writer)
}

// TestScheduledServedRecommendationsWithOneKeyConverge fixes which payload
// commits first, so the lone competing request's success is checked as
// strictly as a matching one's.
func TestScheduledServedRecommendationsWithOneKeyConverge(t *testing.T) {
	for _, tc := range []struct {
		name   string
		winner int
	}{
		{name: "a matching request commits first", winner: 4},
		{name: "the lone competing request commits first", winner: loneWriter},
	} {
		t.Run(tc.name, func(t *testing.T) {
			race := runServedRace(t, tc.winner)
			for _, failure := range servedRaceFailures(race.stored, tc.winner, race.results, race.errs) {
				t.Error(failure)
			}
			assertServedRaceJournal(t, race, tc.winner)

			// The stored data stays correct below, so only the check of
			// each caller's outcome can catch these.
			damages := []struct {
				name   string
				writer int
				damage func(*ServedRecommendation)
			}{
				{"a zero id", tc.winner, func(s *ServedRecommendation) { s.RecommendationID = 0 }},
				{"an empty response", tc.winner, func(s *ServedRecommendation) { s.Response = nil }},
				{"another hash", tc.winner, func(s *ServedRecommendation) { s.RequestHash += "-damaged" }},
				{"a fresh commit marked replayed", tc.winner, func(s *ServedRecommendation) { s.Replayed = true }},
			}
			if tc.winner != loneWriter {
				damages = append(damages, struct {
					name   string
					writer int
					damage func(*ServedRecommendation)
				}{"a matching retry marked fresh", 0, func(s *ServedRecommendation) { s.Replayed = false }})
			}
			for _, d := range damages {
				results := slices.Clone(race.results)
				d.damage(&results[d.writer])
				if failures := servedRaceFailures(race.stored, tc.winner, results, race.errs); len(failures) == 0 {
					t.Errorf("%s for writer %d passed the check", d.name, d.writer)
				}
			}
		})
	}
}

// -- served recommendations: building outside the write lock -----------------

// servedDraft is a metered draft whose response names the gate it was built
// under and the usage it committed with.
func servedDraft(createdAtMs int64, gate AdviceGate, ideas ...int64) ServedRecommendationDraft {
	rec := mkServed(createdAtMs)
	rec.RequestKey, rec.RequestHash = nil, nil
	builtUses := -1
	if gate.FreeUsage != nil {
		builtUses = gate.FreeUsage.Uses
	}
	return ServedRecommendationDraft{
		Record: rec, Suggestions: []Suggestion{mkSuggestion(1, "A")},
		Meter: &AdviceMeter{ServedAtMs: gate.ServedAtMs, Ideas: ideas},
		Render: func(id int64, usage *FreeUsage) ([]byte, error) {
			after := -1
			if usage != nil {
				after = usage.Uses
			}
			return fmt.Appendf(nil, `{"recommendation_id":%d,"built_uses":%d,"uses_after":%d}`, id, builtUses, after), nil
		},
	}
}

// Scoring runs outside the write lock: another journal writer commits while
// a build is still running.
func TestServeRecommendationBuildsWithoutTheWriteLock(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")
	pf := portfolioOf(t, u)
	served, err := pf.ServeRecommendation(context.Background(), "k1", "h1", func() int64 { return 5_000 },
		func(gate AdviceGate) (ServedRecommendationDraft, error) {
			done := make(chan error, 1)
			go func() {
				_, err := pf.RecordRecommendation(mkRun(4_000), []Suggestion{mkSuggestion(2, "B")})
				done <- err
			}()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("writer during the build: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Error("another writer could not commit while the build ran")
			}
			return servedDraft(5_000, gate), nil
		})
	if err != nil || served.Replayed {
		t.Fatalf("ServeRecommendation = %+v, %v", served, err)
	}
	if all, err := pf.AllRecommendations(); err != nil || len(all) != 2 {
		t.Errorf("Recommendations = %d, %v; want the writer's and the served one", len(all), err)
	}
}

// A committed key is answered from its stored bytes: build is never called.
func TestServeRecommendationReplaysWithoutBuilding(t *testing.T) {
	j := newTestJournal(t)
	pf := portfolioOf(t, newTestAccount(t, j, "u1"))
	ctx := context.Background()
	now := func() int64 { return 5_000 }
	first, err := pf.ServeRecommendation(ctx, "k1", "h1", now, func(gate AdviceGate) (ServedRecommendationDraft, error) {
		return servedDraft(5_000, gate), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	built := 0
	again, err := pf.ServeRecommendation(ctx, "k1", "h1", now, func(gate AdviceGate) (ServedRecommendationDraft, error) {
		built++
		return servedDraft(5_000, gate), nil
	})
	if err != nil || !again.Replayed || built != 0 || string(again.Response) != string(first.Response) {
		t.Errorf("replay = %+v, %v after %d builds; want %s without building", again, err, built, first.Response)
	}
	if _, err := pf.ServeRecommendation(ctx, "k1", "h2", now, func(AdviceGate) (ServedRecommendationDraft, error) {
		built++
		return ServedRecommendationDraft{}, errors.New("built")
	}); !errors.Is(err, ErrRequestKeyConflict) || built != 0 {
		t.Errorf("changed hash = %v after %d builds, want ErrRequestKeyConflict without building", err, built)
	}
}

// Two requests with one key that both build -- neither holding the write
// lock -- commit one Recommendation, and both answer with its bytes.
func TestServeRecommendationConcurrentBuildsWithOneKeyCommitOnce(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "u1")
	pf := portfolioOf(t, u)
	var bothBuilding sync.WaitGroup
	bothBuilding.Add(2)
	results := make([]ServedRecommendation, 2)
	errs := make([]error, 2)
	var done sync.WaitGroup
	for i := range 2 {
		done.Add(1)
		go func() {
			defer done.Done()
			results[i], errs[i] = pf.ServeRecommendation(context.Background(), "k", "h", func() int64 { return 5_000 },
				func(gate AdviceGate) (ServedRecommendationDraft, error) {
					bothBuilding.Done()
					bothBuilding.Wait()
					return servedDraft(5_000, gate), nil
				})
		}()
	}
	done.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	if results[0].RecommendationID != results[1].RecommendationID || string(results[0].Response) != string(results[1].Response) ||
		results[0].Replayed == results[1].Replayed {
		t.Errorf("results = %+v, want one commit and one replay of it", results)
	}
	assertServedWhole(t, j, u, "k", results[0], 1)
}

// When the AdviceGate moves between the build and the commit, the draft is
// not committed: the Recommendation is built again under the gate the commit
// reads, and is metered at the commit's own reading.
func TestServeRecommendationRebuildsWhenTheGateMoves(t *testing.T) {
	f := newUsageFixture(t)
	meter(t, f.main, 1_000, 561)
	now := int64(5_000)
	var gates []AdviceGate
	served, err := f.main.ServeRecommendation(context.Background(), "k", "h", func() int64 { return now },
		func(gate AdviceGate) (ServedRecommendationDraft, error) {
			gates = append(gates, gate)
			if len(gates) == 1 {
				// Another session acts on an idea while this one builds.
				f.upload(t, f.main, 2_000, buy("o1", 561, 0))
				now = 6_000
			}
			return servedDraft(now, gate, 562), nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if len(gates) != 2 || gates[0].FreeUsage.Uses != 0 || gates[1].FreeUsage.Uses != 1 {
		t.Fatalf("builds saw gates %+v, want a rebuild after the use", gates)
	}
	if want := fmt.Sprintf(`{"recommendation_id":%d,"built_uses":1,"uses_after":1}`, served.RecommendationID); string(served.Response) != want {
		t.Errorf("committed %s, want the rebuild under one use: %s", served.Response, want)
	}
	var lastServed int64
	if err := f.j.db.QueryRow(`SELECT last_served_at_ms FROM usage_ideas WHERE item_id = 562`).Scan(&lastServed); err != nil || lastServed != 6_000 {
		t.Errorf("idea served at %d, %v; want the commit's reading 6000", lastServed, err)
	}
	if n := countRowsIn(t, f.j, "recommendations"); n != 1 {
		t.Errorf("Recommendations = %d, want only the rebuild", n)
	}
}

// Repeated gate changes still leave every build outside the write lock.
// A separate writer must commit during each build, including the one after
// the former unlocked-build limit.
func TestServeRecommendationRepeatedBuildsLeaveTheWriteLockFree(t *testing.T) {
	f := newUsageFixture(t)
	ideas := []int64{561, 562, 563, 564}
	for _, item := range ideas {
		meter(t, f.main, 1_000, item)
	}
	builds := 0
	served, err := f.main.ServeRecommendation(context.Background(), "k", "h", func() int64 { return 5_000 },
		func(gate AdviceGate) (ServedRecommendationDraft, error) {
			builds++
			buildNumber := builds
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			written := make(chan error, 1)
			go func() {
				if buildNumber <= len(ideas) {
					_, err := f.main.Offers().MergeParents(ctx, f.writer,
						[]ParentRecord{buy(fmt.Sprintf("o%d", buildNumber), ideas[buildNumber-1], int64(buildNumber-1))}, 2_000)
					written <- err
					return
				}
				_, err := f.main.MeterAdvice(ctx, AdviceMeter{ServedAtMs: 5_000, Ideas: []int64{600}})
				written <- err
			}()
			select {
			case err := <-written:
				if err != nil {
					return ServedRecommendationDraft{}, fmt.Errorf("writer during build %d: %w", buildNumber, err)
				}
			case <-ctx.Done():
				return ServedRecommendationDraft{}, fmt.Errorf("writer could not commit during build %d: %w", buildNumber, ctx.Err())
			}
			return servedDraft(5_000, gate), nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if builds != len(ideas)+1 {
		t.Errorf("builds = %d, want %d outside the lock", builds, len(ideas)+1)
	}
	if want := fmt.Sprintf(`{"recommendation_id":%d,"built_uses":%d,"uses_after":%d}`,
		served.RecommendationID, len(ideas), len(ideas)); string(served.Response) != want {
		t.Errorf("committed %s, want %s", served.Response, want)
	}
}

// A request key and its hash are one idempotency fact: the schema refuses a
// row holding either alone, while an unkeyed row (CLI, import) holds neither.
func TestRecommendationRequestKeyNeedsItsHash(t *testing.T) {
	j := newTestJournal(t)
	newTestAccount(t, j, "u1")
	seedCharacter(t, j, "u1", mainCharacter("u1"))
	insert := func(key, hash string) error {
		_, err := j.db.Exec(`INSERT INTO recommendations (user_id, character_id, created_at_ms, source, git_sha, semantics, config_json, request_key, request_hash)
			VALUES ('u1', 'u1-main', 1, 'recommendation', 'sha', 1, '{}', ` + key + `, ` + hash + `)`)
		return err
	}
	if err := insert("NULL", "NULL"); err != nil {
		t.Fatalf("an unkeyed row must insert: %v", err)
	}
	if err := insert("'key-1'", "'hash-1'"); err != nil {
		t.Fatalf("a keyed row with its hash must insert: %v", err)
	}
	for name, err := range map[string]error{
		"a key without its hash": insert("'key-2'", "NULL"),
		"a hash without its key": insert("NULL", "'hash-2'"),
	} {
		t.Run(name, func(t *testing.T) {
			if err == nil {
				t.Fatal("the schema accepted a request key without its hash")
			}
		})
	}
	for name, stmt := range map[string]string{
		"clearing a key's hash":  `UPDATE recommendations SET request_hash = NULL WHERE request_key = 'key-1'`,
		"clearing a hash's key":  `UPDATE recommendations SET request_key = NULL WHERE request_key = 'key-1'`,
		"keying an unkeyed row":  `UPDATE recommendations SET request_key = 'key-3' WHERE request_key IS NULL`,
		"hashing an unkeyed row": `UPDATE recommendations SET request_hash = 'hash-3' WHERE request_key IS NULL`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := j.db.Exec(stmt); err == nil {
				t.Fatal("the schema accepted a request key without its hash")
			}
		})
	}
}

// An assignment that ends or changes while a Recommendation is built settles
// the request: nothing built under the old assignment is committed or
// metered, and no rebuild runs under the new one.
func TestServeRecommendationSettlesAnAssignmentChangedDuringTheBuild(t *testing.T) {
	for _, c := range []struct {
		name   string
		holder func(f *usageFixture) *Portfolio
		before AdviceAssignment
		change string
	}{
		{"paid to inactive", func(f *usageFixture) *Portfolio { return portfolioOf(t, f.bob) },
			AdviceAssignment{State: AdvicePaid, ID: "bob-main-slot"},
			`UPDATE character_assignments SET ended_at_ms = 4000 WHERE character_id = 'bob-main'`},
		{"free to paid", func(f *usageFixture) *Portfolio { return f.main },
			AdviceAssignment{State: AdviceFree, ID: "alice-main-slot"},
			`UPDATE character_assignments SET ended_at_ms = 4000 WHERE character_id = 'alice-main';
			 INSERT INTO character_slots (slot_id, user_id, kind, created_at_ms) VALUES ('alice-paid', 'alice', 'purchased', 4000);
			 INSERT INTO character_assignments (assignment_id, user_id, slot_id, character_id, assigned_at_ms)
			 VALUES ('alice-paid', 'alice', 'alice-paid', 'alice-main', 4000)`},
		{"paid to another paid slot", func(f *usageFixture) *Portfolio { return portfolioOf(t, f.bob) },
			AdviceAssignment{State: AdvicePaid, ID: "bob-main-slot"},
			`UPDATE character_assignments SET ended_at_ms = 4000 WHERE character_id = 'bob-main';
			 INSERT INTO character_slots (slot_id, user_id, kind, created_at_ms) VALUES ('bob-second', 'bob', 'purchased', 4000);
			 INSERT INTO character_assignments (assignment_id, user_id, slot_id, character_id, assigned_at_ms)
			 VALUES ('bob-second', 'bob', 'bob-second', 'bob-main', 4000)`},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newUsageFixture(t)
			pf := c.holder(f)
			var gates []AdviceGate
			_, err := pf.ServeRecommendation(context.Background(), "k", "h", func() int64 { return 5_000 },
				func(gate AdviceGate) (ServedRecommendationDraft, error) {
					gates = append(gates, gate)
					if _, err := f.j.db.Exec(c.change); err != nil {
						t.Fatal(err)
					}
					return servedDraft(5_000, gate, 561), nil
				})
			if !errors.Is(err, ErrAdviceAssignmentChanged) {
				t.Fatalf("ServeRecommendation = %v, want ErrAdviceAssignmentChanged", err)
			}
			if len(gates) != 1 || gates[0].Assignment != c.before {
				t.Errorf("builds saw gates %+v, want one build under %+v", gates, c.before)
			}
			for _, table := range []string{"recommendations", "suggestions", "usage_windows", "usage_ideas"} {
				if n := countRowsIn(t, f.j, table); n != 0 {
					t.Errorf("%s = %d rows, want none from the invalidated build", table, n)
				}
			}
			if prior, err := pf.ServedRecommendationForKey(context.Background(), "k"); err != nil || prior != nil {
				t.Errorf("key after settling = %+v, %v; want it unused", prior, err)
			}
		})
	}
}

// A key committed under an assignment replays its bytes while that
// assignment holds, without building or metering again.
func TestServeRecommendationReplaysUnderTheSameAssignment(t *testing.T) {
	f := newUsageFixture(t)
	ctx := context.Background()
	now := func() int64 { return 5_000 }
	var built []AdviceGate
	build := func(gate AdviceGate) (ServedRecommendationDraft, error) {
		built = append(built, gate)
		return servedDraft(5_000, gate, 561), nil
	}
	first, err := f.main.ServeRecommendation(ctx, "k", "h", now, build)
	if err != nil {
		t.Fatal(err)
	}
	again, err := f.main.ServeRecommendation(ctx, "k", "h", now, build)
	if err != nil || !again.Replayed || string(again.Response) != string(first.Response) {
		t.Fatalf("replay = %+v, %v; want %s", again, err, first.Response)
	}
	if want := (AdviceAssignment{State: AdviceFree, ID: "alice-main-slot"}); len(built) != 1 || built[0].Assignment != want {
		t.Errorf("builds = %+v, want one under %+v", built, want)
	}
	if n := countRowsIn(t, f.j, "usage_ideas"); n != 1 {
		t.Errorf("usage ideas = %d, want the first commit's only", n)
	}
}

func TestConcurrentRecommendationReplayRejectsChangedAssignment(t *testing.T) {
	for _, changedBeforeWinner := range []bool{false, true} {
		t.Run(fmt.Sprintf("changed before winner=%v", changedBeforeWinner), func(t *testing.T) {
			f := newUsageFixture(t)
			pf := portfolioOf(t, f.bob)
			ctx := context.Background()
			now := func() int64 { return 5_000 }
			reassign := func() {
				t.Helper()
				if _, err := f.j.db.Exec(`UPDATE character_assignments SET ended_at_ms = 4000 WHERE character_id = 'bob-main';
					INSERT INTO character_slots (slot_id, user_id, kind, created_at_ms) VALUES ('bob-second', 'bob', 'purchased', 4000);
					INSERT INTO character_assignments (assignment_id, user_id, slot_id, character_id, assigned_at_ms)
					VALUES ('bob-second', 'bob', 'bob-second', 'bob-main', 4000)`); err != nil {
					t.Fatal(err)
				}
			}
			_, err := pf.ServeRecommendation(ctx, "k", "h", now, func(gate AdviceGate) (ServedRecommendationDraft, error) {
				if changedBeforeWinner {
					reassign()
				}
				// A concurrent first attempt commits while the outer build is
				// outside the write lock.
				_, err := pf.ServeRecommendation(ctx, "k", "h", now, func(winnerGate AdviceGate) (ServedRecommendationDraft, error) {
					return servedDraft(5_000, winnerGate), nil
				})
				if err != nil {
					t.Fatal(err)
				}
				if !changedBeforeWinner {
					reassign()
				}
				return servedDraft(5_000, gate), nil
			})
			if !errors.Is(err, ErrAdviceAssignmentChanged) {
				t.Fatalf("outer request = %v, want ErrAdviceAssignmentChanged", err)
			}
			if n := countRowsIn(t, f.j, "recommendations"); n != 1 {
				t.Fatalf("Recommendations = %d, want only the concurrent commit", n)
			}
		})
	}
}
