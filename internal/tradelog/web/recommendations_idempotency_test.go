package web

// recommendations_idempotency_test.go covers idempotency on
// POST /api/recommendations: the required Idempotency-Key, the request hash
// a retry is matched by, replay of the stored bytes, the 409 for a reused
// key, convergence of concurrent first attempts, and the per-Account
// allowance -- including that a retry answered from the journal is never
// limited.

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/time/rate"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/ratelimit"
	"github.com/zachjustice/osrs-trader/internal/snapshot"
)

func TestRecommendationsRequireExactlyOneIdempotencyKeyUUID(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	const body = `{"active_offers":[],"gold":1000000,"slots":4}`
	key := uuid.NewString()
	token := issuePluginBearer(t, f.s, f.a, "recommendations:read")
	for name, headers := range map[string][]string{
		"missing":      nil,
		"empty":        {""},
		"not a UUID":   {"retry-1"},
		"unhyphenated": {strings.ReplaceAll(key, "-", "")},
		"URN":          {"urn:uuid:" + key},
		"braced":       {"{" + key + "}"},
		"padded":       {" " + key},
		"repeated":     {key, key},
		"two in one":   {key + ", " + uuid.NewString()},
	} {
		c := f.a
		hdr := map[string]string{"X-CSRF-Token": csrfFor(t, c), "Content-Type": "application/json"}
		rr := func() *httptest.ResponseRecorder {
			if len(headers) <= 1 {
				if len(headers) == 1 {
					hdr[idempotencyKeyHeader] = headers[0]
				}
				return c.do(http.MethodPost, c.char("/recommendations"), []byte(body), hdr)
			}
			// Repeated headers need a raw request; a Plugin bearer has no CSRF.
			req := pluginRequest(http.MethodPost, bearerChar(token, "/recommendations"), []byte(body), token)
			req.Header.Set("Content-Type", "application/json")
			for _, v := range headers {
				req.Header.Add(idempotencyKeyHeader, v)
			}
			rr := httptest.NewRecorder()
			f.s.SecureHandler().ServeHTTP(rr, req)
			return rr
		}()
		if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "Idempotency-Key") {
			t.Errorf("%s key = %d, want 422 naming Idempotency-Key: %s", name, rr.Code, rr.Body.String())
		}
	}
	if got := countRows(t, f.s.journalPath, "recommendations"); got != 0 {
		t.Fatalf("invalid keys saved %d Recommendations", got)
	}

	// Case is not identity: the upper-case spelling is the same key.
	first := postRecsKeyed(f.a, strings.ToUpper(key), body)
	again := postRecsKeyed(f.a, key, body)
	if first.Code != http.StatusOK || again.Body.String() != first.Body.String() {
		t.Errorf("lower-case retry of an upper-case key = %d %s, want the stored %s", again.Code, again.Body.String(), first.Body.String())
	}
	if got := countRows(t, f.s.journalPath, "recommendations"); got != 1 {
		t.Errorf("Recommendations = %d, want 1", got)
	}
}

func TestOverAllowanceRecommendationBypassesBusyWork(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	const body = `{"active_offers":[],"gold":1000000,"slots":4}`
	firstKey := uuid.NewString()
	first := postRecsKeyed(f.a, firstKey, body)
	if first.Code != http.StatusOK {
		t.Fatalf("first request = %d: %s", first.Code, first.Body.String())
	}
	for i := 1; i < 24; i++ {
		if rr := postRecsKeyed(f.a, uuid.NewString(), body); rr.Code != http.StatusOK {
			t.Fatalf("request %d = %d: %s", i+1, rr.Code, rr.Body.String())
		}
	}
	token := issuePluginBearer(t, f.s, f.a, "recommendations:read")
	f.s.inFlight = newInFlightBound(1, 0, time.Second)
	f.s.inFlight.slots <- struct{}{}
	defer f.s.inFlight.release()
	limited := postRecsAsPluginKeyed(f.s, token, uuid.NewString(), body)
	if limited.Code != http.StatusTooManyRequests || limited.Header().Get("Retry-After") == "" {
		t.Fatalf("over allowance while work is full = %d, Retry-After %q: %s", limited.Code, limited.Header().Get("Retry-After"), limited.Body.String())
	}
	replay := postRecsAsPluginKeyed(f.s, token, firstKey, body)
	if replay.Code != http.StatusOK || replay.Body.String() != first.Body.String() {
		t.Fatalf("replay while work is full = %d: %s", replay.Code, replay.Body.String())
	}
}

func TestBusyRecommendationDoesNotSpendAllowance(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	token := issuePluginBearer(t, f.s, f.a, "recommendations:read")
	f.s.inFlight = newInFlightBound(1, 0, time.Second)
	f.s.inFlight.slots <- struct{}{}
	const body = `{"active_offers":[],"gold":1000000,"slots":4}`
	requireBusy(t, postRecsAsPluginKeyed(f.s, token, uuid.NewString(), body))
	f.s.inFlight.release()
	for i := 0; i < recommendationLimiterConfig.Burst; i++ {
		if rr := postRecsAsPluginKeyed(f.s, token, uuid.NewString(), body); rr.Code != http.StatusOK {
			t.Fatalf("request %d after busy response = %d: %s", i+1, rr.Code, rr.Body.String())
		}
	}
}

func TestRecommendationQuotaRaceAfterWorkAdmission(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	cfg := recommendationLimiterConfig
	cfg.Rate = rate.Every(time.Hour)
	f.s.limits.recommend = ratelimit.NewRegistry(cfg)
	for i := 0; i < recommendationLimiterConfig.Burst-1; i++ {
		if !f.s.limits.recommend.Take(string(recOwnerA), time.Now()).Allowed {
			t.Fatal("could not leave one allowance token")
		}
	}
	f.s.inFlight = newInFlightBound(1, 2, time.Second)
	token := issuePluginBearer(t, f.s, f.a, "recommendations:read")
	f.s.inFlight.slots <- struct{}{}
	arrived := make(chan struct{}, 2)
	release := make(chan struct{})
	f.s.recommendationAbsent = func() {
		select {
		case arrived <- struct{}{}:
		default:
		}
		<-release
	}
	const body = `{"active_offers":[],"gold":1000000,"slots":4}`
	results := make(chan *httptest.ResponseRecorder, 2)
	for i := 0; i < 2; i++ {
		go func() { results <- postRecsAsPluginKeyed(f.s, token, uuid.NewString(), body) }()
	}
	for i := 0; i < 2; i++ {
		select {
		case <-arrived:
		case <-time.After(5 * time.Second):
			t.Fatal("both requests did not reach allowance preflight")
		}
	}
	close(release)
	waitQueued(t, f.s.inFlight, 2)
	f.s.inFlight.release()
	statuses := map[int]int{}
	for i := 0; i < 2; i++ {
		rr := <-results
		statuses[rr.Code]++
	}
	if statuses[http.StatusOK] != 1 || statuses[http.StatusTooManyRequests] != 1 {
		t.Fatalf("concurrent requests with one token = %v, want one 200 and one 429", statuses)
	}
}

func TestRecommendationPreflightRefusesConcurrentOverload(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	f.s.recommendationPreflight = newInFlightBound(1, 0, time.Second)
	entered := make(chan struct{})
	release := make(chan struct{})
	f.s.recommendationAbsent = func() { close(entered); <-release }
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	token := issuePluginBearer(t, f.s, f.a, "recommendations:read")
	const body = `{"active_offers":[],"gold":1000000,"slots":4}`
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- postRecsAsPluginKeyed(f.s, token, uuid.NewString(), body) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first request did not enter preflight")
	}
	requireBusy(t, postRecsAsPluginKeyed(f.s, token, uuid.NewString(), body))
	close(release)
	if rr := <-first; rr.Code != http.StatusOK {
		t.Fatalf("admitted request = %d: %s", rr.Code, rr.Body.String())
	}
}

// TestRecommendationPreflightAbsorbsAnAccountBurst sends 30 of one Account's
// Recommendations at one instant. While preflight is slow, the burst waits
// rather than being refused busy, and the allowance alone answers it.
func TestRecommendationPreflightAbsorbsAnAccountBurst(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	const burst = 30
	release := make(chan struct{})
	f.s.recommendationAbsent = func() { <-release }
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	token := issuePluginBearer(t, f.s, f.a, "recommendations:read")
	const body = `{"active_offers":[],"gold":1000000,"slots":4}`
	results := make(chan *httptest.ResponseRecorder, burst)
	for i := 0; i < burst; i++ {
		go func() { results <- postRecsAsPluginKeyed(f.s, token, uuid.NewString(), body) }()
	}
	waitQueued(t, f.s.recommendationPreflight, burst-recommendationPreflightRequests)
	close(release)
	statuses := map[int]int{}
	for i := 0; i < burst; i++ {
		statuses[(<-results).Code]++
	}
	want := recommendationLimiterConfig.Burst
	if statuses[http.StatusOK] != want || statuses[http.StatusTooManyRequests] != burst-want {
		t.Fatalf("burst statuses = %v, want %d 200 and %d 429", statuses, want, burst-want)
	}
}

// TestRecommendationWaitingForWorkLeavesPreflight: a request that passed its
// allowance check waits for a work slot outside the preflight lane, so another
// Account's spent allowance is still refused 429 rather than busy.
func TestRecommendationWaitingForWorkLeavesPreflight(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	a := issuePluginBearer(t, f.s, f.a, "recommendations:read")
	b := issuePluginBearer(t, f.s, f.b, "recommendations:read")
	f.s.recommendationPreflight = newInFlightBound(1, 0, time.Second)
	f.s.inFlight = newInFlightBound(1, 1, 5*time.Second)
	f.s.inFlight.slots <- struct{}{}
	for i := 0; i < recommendationLimiterConfig.Burst; i++ {
		if !f.s.limits.recommend.Take(string(recOwnerB), time.Now()).Allowed {
			t.Fatal("could not spend B's allowance")
		}
	}
	const body = `{"active_offers":[],"gold":1000000,"slots":4}`
	waiting := make(chan *httptest.ResponseRecorder, 1)
	go func() { waiting <- postRecsAsPluginKeyed(f.s, a, uuid.NewString(), body) }()
	waitQueued(t, f.s.inFlight, 1)
	if rr := postRecsAsPluginKeyed(f.s, b, uuid.NewString(), body); rr.Code != http.StatusTooManyRequests || rr.Header().Get("Retry-After") == "" {
		t.Fatalf("spent Account while another waits for work = %d, Retry-After %q: %s", rr.Code, rr.Header().Get("Retry-After"), rr.Body.String())
	}
	f.s.inFlight.release()
	if rr := <-waiting; rr.Code != http.StatusOK {
		t.Fatalf("waiting request = %d: %s", rr.Code, rr.Body.String())
	}
}

// TestRecommendationRetriesReplayTheStoredBytes repeats one request after a
// scheduler tick, a Portfolio change, a partial tick and the snapshot going
// stale, and while the Account's allowance is spent: every retry is the
// first answer byte for byte, and nothing new is saved.
func TestRecommendationRetriesReplayTheStoredBytes(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	const body = `{"active_offers":[],"gold":1000000000,"slots":8,"skip":[104]}`
	key := uuid.NewString()
	first := postRecsKeyed(f.a, key, body)
	if first.Code != http.StatusOK {
		t.Fatalf("first attempt = %d: %s", first.Code, first.Body.String())
	}
	stored := first.Body.String()
	read := issuePluginBearer(t, f.s, f.a, "recommendations:read")
	replays := func(when string) {
		t.Helper()
		for name, rr := range map[string]*httptest.ResponseRecorder{
			"Browser": postRecsKeyed(f.a, key, body),
			"Plugin":  postRecsAsPluginKeyed(f.s, read, key, body),
		} {
			if rr.Code != http.StatusOK || rr.Body.String() != stored {
				t.Errorf("%s retry %s = %d %s, want the stored bytes %s", name, when, rr.Code, rr.Body.String(), stored)
			}
			if rr.Header().Get("Cache-Control") != "no-store" || rr.Header().Get("Content-Type") != "application/json" {
				t.Errorf("%s retry %s headers = %v", name, when, rr.Header())
			}
		}
		if got := countRows(t, f.s.journalPath, "recommendations"); got != 1 {
			t.Fatalf("retry %s: Recommendations = %d, want only the first", when, got)
		}
	}
	replays("immediately")

	f.tick(t)
	replays("after another tick")

	seedOffersFor(t, f.s, recOwnerA, offerRecord("held-1", true, 1000, 10, "BOUGHT", nil, recFree, "Free"))
	replays("after a Portfolio change")

	f.market.skip.Store(120)
	f.tick(t)
	if rr := postRecs(f.a, body); rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("new request after a partial tick = %d, want 503", rr.Code)
	}
	replays("after a partial tick")

	f.market.skip.Store(0)
	f.tick(t)
	f.nowMs.Store(recScoreMs + int64(snapshot.MaxAgeIntervals*MarketSnapshotIntervalSeconds*1000) + 1)
	if rr := postRecs(f.a, body); rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("new request on a stale snapshot = %d, want 503", rr.Code)
	}
	replays("on a stale snapshot")

	f.nowMs.Store(recScoreMs)
	for i := 0; ; i++ {
		rr := postRecs(f.a, `{"active_offers":[],"gold":1,"slots":1}`)
		if rr.Code == http.StatusTooManyRequests {
			break
		}
		if rr.Code != http.StatusOK || i > recommendationLimiterConfig.Burst {
			t.Fatalf("new request %d = %d, want 200 until the allowance is spent", i, rr.Code)
		}
	}
	before := countRows(t, f.s.journalPath, "recommendations")
	for _, rr := range []*httptest.ResponseRecorder{postRecsKeyed(f.a, key, body), postRecsAsPluginKeyed(f.s, read, key, body)} {
		if rr.Code != http.StatusOK || rr.Body.String() != stored {
			t.Errorf("retry while limited = %d %s, want the stored bytes", rr.Code, rr.Body.String())
		}
	}
	if got := countRows(t, f.s.journalPath, "recommendations"); got != before {
		t.Errorf("retries while limited saved %d Recommendations", got-before)
	}
	if f.market.calls.Load() != 4 {
		t.Errorf("market passes = %d, want only the four ticks", f.market.calls.Load())
	}
}

// TestRecommendationRequestHashIsTheNormalizedRequest pins which spellings
// are one request and which inputs make another.
func TestRecommendationRequestHashIsTheNormalizedRequest(t *testing.T) {
	s := newTestServer(t, nil, nil)
	tiers := s.horizonTiers()
	hash := func(body string, defaultTier int, version int64) string {
		t.Helper()
		req, detail, ok := s.decodeRecommendationRequest([]byte(adviceTestBody(recOwnerA, body)))
		if !ok {
			t.Fatalf("%s refused: %s", body, detail)
		}
		tier := defaultTier
		if req.horizon != nil {
			tier = *req.horizon
		}
		return recommendationRequestHash("", req, tier, version)
	}
	def := tiers[0]
	base := hash(`{"active_offers":[],"gold":500,"slots":3,"skip":[7,3],"holding":[9]}`, def, 4)
	for _, same := range []string{
		`{"active_offers":[],"slots":3,"gold":500,"holding":[9],"skip":[7,3]}`,
		` { "active_offers":[], "gold" : 500 ,
		    "slots":3, "skip":[3, 7], "holding":[9] } `,
		fmt.Sprintf(`{"active_offers":[],"gold":500,"slots":3,"skip":[3,7],"holding":[9],"horizon_minutes":%d}`, def),
	} {
		if got := hash(same, def, 4); got != base {
			t.Errorf("%s hashes differently from the base request", same)
		}
	}
	if hash(`{"active_offers":[],"gold":500,"slots":3}`, def, 4) != hash(`{"active_offers":[],"gold":500,"slots":3,"skip":[],"holding":[]}`, def, 4) {
		t.Error("omitted and empty exclusion arrays hash differently")
	}
	for name, got := range map[string]string{
		"gold":                hash(`{"active_offers":[],"gold":501,"slots":3,"skip":[7,3],"holding":[9]}`, def, 4),
		"slots":               hash(`{"active_offers":[],"gold":500,"slots":2,"skip":[7,3],"holding":[9]}`, def, 4),
		"skip":                hash(`{"active_offers":[],"gold":500,"slots":3,"skip":[7],"holding":[9]}`, def, 4),
		"holding":             hash(`{"active_offers":[],"gold":500,"slots":3,"skip":[7,3],"holding":[9,10]}`, def, 4),
		"skip versus holding": hash(`{"active_offers":[],"gold":500,"slots":3,"skip":[9],"holding":[7,3]}`, def, 4),
		"horizon":             hash(fmt.Sprintf(`{"active_offers":[],"gold":500,"slots":3,"skip":[7,3],"holding":[9],"horizon_minutes":%d}`, tiers[1]), def, 4),
		"saved default":       hash(`{"active_offers":[],"gold":500,"slots":3,"skip":[7,3],"holding":[9]}`, tiers[1], 4),
		"preferences version": hash(`{"active_offers":[],"gold":500,"slots":3,"skip":[7,3],"holding":[9]}`, def, 5),
	} {
		if got == base {
			t.Errorf("a changed %s hashes like the base request", name)
		}
	}
}

// TestRecommendationKeyReuseIs409AndScopedByAccount drives the hash through
// the route: equivalent spellings replay, any changed input is a 409 that
// saves nothing, and another Account's use of the same key is its own.
func TestRecommendationKeyReuseIs409AndScopedByAccount(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	key := uuid.NewString()
	stored := postRecsKeyed(f.a, key, `{"active_offers":[],"gold":1000000,"slots":4,"skip":[104,105],"holding":[1]}`)
	if stored.Code != http.StatusOK {
		t.Fatalf("first = %d: %s", stored.Code, stored.Body.String())
	}
	// A's saved default is 30 minutes.
	for _, same := range []string{
		`{"active_offers":[],"holding":[1],"skip":[105,104],"slots":4,"gold":1000000}`,
		`{"active_offers":[],"gold":1000000,"slots":4,"skip":[104,105],"holding":[1],"horizon_minutes":30}`,
	} {
		if rr := postRecsKeyed(f.a, key, same); rr.Code != http.StatusOK || rr.Body.String() != stored.Body.String() {
			t.Errorf("equivalent %s = %d %s, want the stored bytes", same, rr.Code, rr.Body.String())
		}
	}
	conflicts := func(when string, bodies ...string) {
		t.Helper()
		for _, changed := range bodies {
			rr := postRecsKeyed(f.a, key, changed)
			if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), `"code":"idempotency_key_reused"`) {
				t.Errorf("%s %s = %d %s, want 409 idempotency_key_reused", when, changed, rr.Code, rr.Body.String())
			}
			if rr.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("409 headers = %v, want no-store", rr.Header())
			}
		}
		if got := countRows(t, f.s.journalPath, "recommendations"); got != 1 {
			t.Fatalf("%s: Recommendations = %d, want only the first", when, got)
		}
	}
	conflicts("changed",
		`{"active_offers":[],"gold":999999,"slots":4,"skip":[104,105],"holding":[1]}`,
		`{"active_offers":[],"gold":1000000,"slots":3,"skip":[104,105],"holding":[1]}`,
		`{"active_offers":[],"gold":1000000,"slots":4,"skip":[104],"holding":[1]}`,
		`{"active_offers":[],"gold":1000000,"slots":4,"skip":[104,105]}`,
		`{"active_offers":[],"gold":1000000,"slots":4,"skip":[104,105],"holding":[1],"horizon_minutes":120}`,
	)
	if rr := putPrefs(f.a, "/api/preferences", putRecPrefsBody(2)); rr.Code != http.StatusOK {
		t.Fatalf("PUT /api/preferences = %d: %s", rr.Code, rr.Body.String())
	}
	// Version 3 also moves A's default to 120 minutes; spelling the old
	// tier out still differs by version alone.
	conflicts("after a preferences change",
		`{"active_offers":[],"gold":1000000,"slots":4,"skip":[104,105],"holding":[1],"horizon_minutes":30}`)

	b := postRecsKeyed(f.b, key, `{"active_offers":[],"gold":1000000,"slots":3,"skip":[104,105],"holding":[1]}`)
	if b.Code != http.StatusOK {
		t.Fatalf("B's use of A's key = %d: %s", b.Code, b.Body.String())
	}
	got := decodeRecs(t, b)
	if got.UserID != recOwnerB || b.Body.String() == stored.Body.String() {
		t.Errorf("B's answer = %s, want its own", b.Body.String())
	}
	if again := postRecsKeyed(f.b, key, `{"active_offers":[],"gold":1000000,"slots":3,"holding":[1],"skip":[105,104]}`); again.Body.String() != b.Body.String() {
		t.Errorf("B's retry = %s, want B's stored %s", again.Body.String(), b.Body.String())
	}
}

// TestConcurrentFirstAttemptsWithOneKeyConverge releases synchronized first
// attempts under one Account and key from Browser and Plugin sessions
// together with one conflicting payload: exactly one Recommendation and its
// exact Suggestions commit, every caller with the committed request gets
// its bytes, the other request gets 409, and only one allowance token is
// spent.
func TestConcurrentFirstAttemptsWithOneKeyConverge(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	read := issuePluginBearer(t, f.s, f.a, "recommendations:read")
	const body = `{"active_offers":[],"gold":1000000000,"slots":8}`
	const conflicting = `{"active_offers":[],"gold":5,"slots":8}`
	key := uuid.NewString()

	const callers = 9
	responses := make([]*httptest.ResponseRecorder, callers+1)
	var start, done sync.WaitGroup
	start.Add(1)
	for i := range responses {
		done.Add(1)
		go func() {
			defer done.Done()
			b := body
			if i == callers {
				b = conflicting
			}
			start.Wait()
			if i%2 == 0 {
				responses[i] = postRecsAsPluginKeyed(f.s, read, key, b)
			} else {
				responses[i] = postRecsKeyed(f.a, key, b)
			}
		}()
	}
	start.Done()
	done.Wait()

	db := openJournalFile(t, f.s.journalPath)
	var id int64
	var response, hash string
	if err := db.QueryRow(`SELECT recommendation_id, response_json, request_hash FROM recommendations
		WHERE user_id = ? AND request_key = ?`, string(recOwnerA), key).Scan(&id, &response, &hash); err != nil {
		t.Fatalf("read committed Recommendation: %v", err)
	}
	if got := countRows(t, f.s.journalPath, "recommendations"); got != 1 {
		t.Fatalf("Recommendations = %d, want exactly one commit", got)
	}
	committed := decodeRecs(t, &httptest.ResponseRecorder{Code: http.StatusOK, Body: bytes.NewBufferString(response)})
	var suggestions int
	if err := db.QueryRow(`SELECT count(*) FROM suggestions WHERE user_id = ? AND recommendation_id = ?`,
		string(recOwnerA), id).Scan(&suggestions); err != nil {
		t.Fatal(err)
	}
	if suggestions != len(committed.Items) {
		t.Errorf("Suggestions = %d, want exactly the %d returned", suggestions, len(committed.Items))
	}
	conflictWon := committed.RemainingGold == 5
	for i, rr := range responses {
		lostConflict := (i == callers) != conflictWon
		switch {
		case lostConflict && rr.Code != http.StatusConflict:
			t.Errorf("caller %d = %d %s, want 409", i, rr.Code, rr.Body.String())
		case !lostConflict && (rr.Code != http.StatusOK || rr.Body.String() != response):
			t.Errorf("caller %d = %d %s, want the committed %s", i, rr.Code, rr.Body.String(), response)
		}
	}
	if n := f.s.recommendationKeys.len(); n != 0 {
		t.Errorf("%d key locks remain after every request finished", n)
	}

	// The whole burst cost one token: nine more new requests are admitted.
	for i := 0; i < recommendationLimiterConfig.Burst-1; i++ {
		if rr := postRecs(f.a, `{"active_offers":[],"gold":1,"slots":1}`); rr.Code != http.StatusOK {
			t.Fatalf("new request %d after the concurrent burst = %d, want 200: %s", i, rr.Code, rr.Body.String())
		}
	}
}

// A second process can read an absent key while the first process is still
// building it, outside the journal write lock. A second process that can
// build commits first, and the first then replays its commit: one row, the
// same bytes. One whose own snapshot or allowance rejects a new request
// answers that at once rather than waiting, and its retry after the commit
// replays the first's bytes.
func TestRecommendationDuplicateAcrossServersCommitsOnce(t *testing.T) {
	for _, secondState := range []string{"usable", "exhausted allowance", "unavailable snapshot"} {
		t.Run(secondState, func(t *testing.T) {
			f := newRecFixture(t)
			f.tick(t)
			// A second flip web over the same journal and the same
			// generations.
			secondServer := mustNewServer(t, Config{
				JournalPath: f.s.journalPath, Cfg: f.s.cfg,
				Market: f.market, GenerationDir: f.s.generations.dir,
			})
			secondServer.security = f.s.security
			secondServer.snapshots = snapshot.NewStore(f.s.cfg.TradeHorizonMinutes,
				MarketSnapshotIntervalSeconds*time.Second, f.nowMs.Load)
			if secondState != "unavailable snapshot" {
				if err := secondServer.LoadGeneration(); err != nil {
					t.Fatal(err)
				}
			}
			if secondState == "exhausted allowance" {
				for i := 0; i < recommendationLimiterConfig.Burst; i++ {
					if result := secondServer.limits.recommend.Take(string(recOwnerA), time.Now()); !result.Allowed {
						t.Fatalf("allowance token %d unavailable", i+1)
					}
				}
			}
			second := loginAs(t, secondServer, recEmailA)
			secondCSRF := csrfFor(t, second)
			entered := make(chan struct{})
			release := make(chan struct{})
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			t.Cleanup(unblock)
			var enteredOnce sync.Once
			f.s.recommendationAbsent = func() {
				enteredOnce.Do(func() { close(entered) })
				<-release
			}
			const body = `{"active_offers":[],"gold":1000000,"slots":4}`
			key := uuid.NewString()
			postSecond := func() *httptest.ResponseRecorder {
				return second.do(http.MethodPost, second.char("/recommendations"), []byte(adviceTestBody(recOwnerA, body)),
					map[string]string{"X-CSRF-Token": secondCSRF, "Content-Type": "application/json", idempotencyKeyHeader: key})
			}
			firstDone := make(chan *httptest.ResponseRecorder, 1)
			go func() { firstDone <- postRecsKeyed(f.a, key, body) }()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("first server never reached the absent-key build")
			}
			// The first server is mid-build; the second answers without it.
			early := postSecond()
			wantEarly := map[string]int{
				"usable": http.StatusOK, "exhausted allowance": http.StatusTooManyRequests,
				"unavailable snapshot": http.StatusServiceUnavailable,
			}[secondState]
			if early.Code != wantEarly {
				t.Fatalf("second server while the first builds = %d %s, want %d", early.Code, early.Body.String(), wantEarly)
			}
			unblock()
			var first *httptest.ResponseRecorder
			select {
			case first = <-firstDone:
			case <-time.After(5 * time.Second):
				t.Fatal("first server did not finish")
			}
			again := early
			if secondState != "usable" {
				again = postSecond()
			}
			if first.Code != http.StatusOK || again.Code != http.StatusOK || again.Body.String() != first.Body.String() {
				t.Errorf("first = %d %s; second = %d %s, want identical 200 bytes",
					first.Code, first.Body.String(), again.Code, again.Body.String())
			}
			if got := countRows(t, f.s.journalPath, "recommendations"); got != 1 {
				t.Errorf("Recommendations = %d, want one commit", got)
			}
		})
	}
}

// TestRecommendationAllowanceIsPerAccountAcrossSessions spends A's burst of
// ten across two Browser sessions and a Plugin, then shows the 429, that it
// saves nothing, that B is unaffected, and that unusable-snapshot and
// invalid requests are not charged.
func TestRecommendationAllowanceIsPerAccountAcrossSessions(t *testing.T) {
	f := newRecFixture(t)
	for i := 0; i < 2*recommendationLimiterConfig.Burst; i++ {
		if rr := postRecs(f.a, `{"active_offers":[],"gold":1,"slots":1}`); rr.Code != http.StatusServiceUnavailable {
			t.Fatalf("before the first tick = %d, want 503", rr.Code)
		}
		if rr := postRecs(f.a, `{"active_offers":[],"gold":-1,"slots":1}`); rr.Code != http.StatusUnprocessableEntity {
			t.Fatalf("invalid body = %d, want 422", rr.Code)
		}
	}
	f.tick(t)
	second := loginAs(t, f.s, recEmailA)
	read := issuePluginBearer(t, f.s, f.a, "recommendations:read")
	for i := 0; i < recommendationLimiterConfig.Burst; i++ {
		var rr *httptest.ResponseRecorder
		switch i % 3 {
		case 0:
			rr = postRecs(f.a, `{"active_offers":[],"gold":1,"slots":1}`)
		case 1:
			rr = postRecs(second, `{"active_offers":[],"gold":1,"slots":1}`)
		default:
			rr = postRecsAsPlugin(f.s, read, `{"active_offers":[],"gold":1,"slots":1}`)
		}
		if rr.Code != http.StatusOK {
			t.Fatalf("new request %d = %d, want 200 within the burst: %s", i+1, rr.Code, rr.Body.String())
		}
	}
	before := countRows(t, f.s.journalPath, "recommendations")
	for name, rr := range map[string]*httptest.ResponseRecorder{
		"Browser": postRecs(second, `{"active_offers":[],"gold":1,"slots":1}`),
		"Plugin":  postRecsAsPlugin(f.s, read, `{"active_offers":[],"gold":1,"slots":1}`),
	} {
		if rr.Code != http.StatusTooManyRequests || !strings.Contains(rr.Body.String(), `"code":"rate_limited"`) {
			t.Errorf("%s past the burst = %d %s, want 429 rate_limited", name, rr.Code, rr.Body.String())
		}
		if rr.Header().Get("Retry-After") != "1" || rr.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s 429 headers = %v, want Retry-After 1 (one token per second) and no-store", name, rr.Header())
		}
	}
	if got := countRows(t, f.s.journalPath, "recommendations"); got != before {
		t.Errorf("limited requests saved %d Recommendations", got-before)
	}
	if rr := postRecs(f.b, `{"active_offers":[],"gold":1,"slots":1}`); rr.Code != http.StatusOK {
		t.Errorf("B while A is limited = %d, want 200: %s", rr.Code, rr.Body.String())
	}
}

func TestRecommendationAllowanceRefillsAndForgetsIdleAccounts(t *testing.T) {
	s := newTestServer(t, nil, nil)
	now := time.Unix(1_700_000_000, 0)
	take := func(user string, at time.Time) bool {
		return s.takeRecommendationBudget(httptest.NewRecorder(), auth.UserID(user), at)
	}
	for i := 0; i < recommendationLimiterConfig.Burst; i++ {
		if !take("u1", now) {
			t.Fatalf("request %d refused within the burst", i+1)
		}
	}
	if take("u1", now) {
		t.Fatal("request past the burst admitted")
	}
	if !take("u2", now) {
		t.Fatal("another Account refused by u1's spent allowance")
	}
	if take("u1", now.Add(999*time.Millisecond)) {
		t.Fatal("allowance refilled before a second; 60/min refills one token per second")
	}
	if !take("u1", now.Add(time.Second)) {
		t.Fatal("allowance did not refill one token after a second")
	}
	if got := s.limits.recommend.Len(); got != 2 {
		t.Fatalf("entries = %d, want 2", got)
	}
	// Past the idle TTL, a different key's Take evicts both inactive entries.
	take("u3", now.Add(recommendationLimiterConfig.IdleTTL+time.Minute))
	if got := s.limits.recommend.Len(); got != 1 {
		t.Errorf("entries after idle expiry = %d, want 1", got)
	}
}

// The allowance is spent before the journal write lock is wanted, so a
// request beyond it is refused at once even while another connection holds
// that lock, rather than queueing behind it until the busy timeout.
func TestRecommendationLimitAnswersWhileTheWriteLockIsHeld(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	for i := 0; i < recommendationLimiterConfig.Burst; i++ {
		if result := f.s.limits.recommend.Take(string(recOwnerA), time.Now()); !result.Allowed {
			t.Fatalf("allowance token %d unavailable", i+1)
		}
	}
	headers := map[string]string{"X-CSRF-Token": csrfFor(t, f.a), "Content-Type": "application/json",
		idempotencyKeyHeader: uuid.NewString()}
	body := []byte(adviceTestBody(f.a.owner, `{"active_offers":[],"gold":1000000,"slots":4}`))

	conn, err := openJournalFile(t, f.s.journalPath).Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer conn.ExecContext(context.Background(), "ROLLBACK")

	start := time.Now()
	rr := f.a.do(http.MethodPost, f.a.char("/recommendations"), body, headers)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("refusal took %v, want it without waiting for the write lock", elapsed)
	}
	if rr.Code != http.StatusTooManyRequests || rr.Header().Get("Retry-After") == "" {
		t.Errorf("beyond the allowance with the lock held = %d %v %s, want 429 with Retry-After",
			rr.Code, rr.Header(), rr.Body.String())
	}
}
