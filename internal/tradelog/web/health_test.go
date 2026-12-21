package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/mail"
	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
	"github.com/zachjustice/quality-flipping-algorithm/internal/snapshot"
)

// healthMarket scores every tier at the controlled clock, ageMs in the past,
// and counts every fetch-and-score call so a probe that caused one shows up.
type healthMarket struct {
	scores      atomic.Int64
	evaluations atomic.Int64
	ageMs       atomic.Int64
	fail        atomic.Bool
	// partial withholds the last tier's Snapshot.
	partial atomic.Bool
}

func (m *healthMarket) Cycle(_ context.Context, number uint64, tiers []int) snapshot.Generation {
	snaps, err := m.scoreTiers(tiers)
	return cycleOf(number, snaps, nil, err)
}

func (m *healthMarket) scoreTiers(tiers []int) ([]*snapshot.Snapshot, error) {
	m.scores.Add(1)
	if m.fail.Load() {
		return nil, errors.New("wiki unreachable")
	}
	at := snapshotClockMs() - m.ageMs.Load()
	out := make([]*snapshot.Snapshot, len(tiers))
	for i, tier := range tiers {
		out[i] = snapshot.New(tier, at, nil, nil)
	}
	if m.partial.Load() {
		out[len(out)-1] = nil
	}
	return out, nil
}

func (m *healthMarket) EvaluateItem(context.Context, int64, int) (*ItemScore, error) {
	m.evaluations.Add(1)
	return nil, nil
}

const healthEpoch = 1_700_000_000

// setHealthClock moves the FLIP_NOW clock to healthEpoch plus offset.
func setHealthClock(t *testing.T, offset time.Duration) {
	t.Helper()
	t.Setenv("FLIP_NOW", fmt.Sprintf("%d", healthEpoch+int64(offset/time.Second)))
}

func healthServer(t *testing.T) (*Server, *healthMarket) {
	t.Helper()
	setHealthClock(t, 0)
	cfg := config.Default()
	market := &healthMarket{}
	s := newTestServer(t, market, &cfg)
	s.security = SecurityConfig{Origin: "https://example.com", scheme: "https", host: "example.com",
		RecoveryKeys: testRecoveryKeys}
	return s, market
}

// healthLogin signs in a fresh Account with the given standing.
func healthLogin(t *testing.T, s *Server, id auth.UserID, status string, verified bool, role auth.Role) *authClient {
	t.Helper()
	email := string(id) + "@health.example.com"
	seedCredential(t, s.journalPath, id, email, authTestPassword, status, verified)
	if _, err := openJournalFile(t, s.journalPath).Exec(`UPDATE users SET role=? WHERE user_id=?`, string(role), string(id)); err != nil {
		t.Fatal(err)
	}
	c := newAuthClient(t, s)
	if rr := c.postCSRF("/api/auth/login", loginBody(email, authTestPassword)); rr.Code != http.StatusOK {
		t.Fatalf("login %s = %d: %s", email, rr.Code, rr.Body.String())
	}
	return c
}

type healthProbe struct {
	status int
	body   map[string]any
	header http.Header
}

func probeHealth(t *testing.T, c *authClient, headers map[string]string) healthProbe {
	t.Helper()
	rr := c.do(http.MethodGet, "/health", nil, headers)
	var body map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("GET /health = %d, body is not JSON: %s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("GET /health Cache-Control = %q, want no-store", got)
	}
	return healthProbe{status: rr.Code, body: body, header: rr.Header()}
}

func keysOf(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func adminDetail(t *testing.T, p healthProbe) map[string]any {
	t.Helper()
	admin, ok := p.body["admin"].(map[string]any)
	if !ok {
		t.Fatalf("administrator body has no admin detail: %v", p.body)
	}
	return admin
}

func TestHealthShowsAdminDetailOnlyToACurrentAdministratorBrowser(t *testing.T) {
	s, market := healthServer(t)
	if err := runCycle(t, s, market); err != nil {
		t.Fatal(err)
	}
	admin := healthLogin(t, s, "40404040-4040-4040-8040-404040404040", "active", true, auth.RoleAdmin)
	pendingAdmin := healthLogin(t, s, "41414141-4141-4141-8141-414141414141", "pending", false, auth.RoleAdmin)
	user := healthLogin(t, s, "42424242-4242-4242-8242-424242424242", "active", true, auth.RoleUser)

	public := []string{"db", "http"}
	for name, tc := range map[string]struct {
		c       *authClient
		headers map[string]string
	}{
		"anonymous":                  {newAuthClient(t, s), nil},
		"pending administrator":      {pendingAdmin, nil},
		"non-administrator":          {user, nil},
		"Plugin bearer":              {newAuthClient(t, s), map[string]string{"Authorization": "Bearer anything"}},
		"bearer beside admin cookie": {admin, map[string]string{"Authorization": "Bearer anything"}},
	} {
		p := probeHealth(t, tc.c, tc.headers)
		if p.status != http.StatusOK || !reflect.DeepEqual(keysOf(p.body), public) ||
			p.body["http"] != "ok" || p.body["db"] != "ok" {
			t.Errorf("%s: GET /health = %d %v, want 200 with only http and db ok", name, p.status, p.body)
		}
	}

	p := probeHealth(t, admin, nil)
	if p.status != http.StatusOK || p.body["http"] != "ok" || p.body["db"] != "ok" {
		t.Fatalf("administrator: GET /health = %d %v", p.status, p.body)
	}
	detail := adminDetail(t, p)
	started, startedOK := detail["tick_started_at_ms"].(float64)
	completed, completedOK := detail["tick_completed_at_ms"].(float64)
	if !startedOK || !completedOK || started <= 0 || completed < started {
		t.Errorf("administrator tick timing = %v, want completed wall time after start", detail)
	}
	delete(detail, "tick_started_at_ms")
	delete(detail, "tick_completed_at_ms")
	want := map[string]any{
		"scheduler":           "ok",
		"market":              "ok",
		"last_scored_at_ms":   float64(healthEpoch * 1000),
		"latest_market_at_ms": nil,
		"mail_configured":     false,
	}
	if !reflect.DeepEqual(detail, want) {
		t.Errorf("administrator detail = %v, want %v", detail, want)
	}

	// The role is reread on every probe, like every administrator route.
	if _, err := openJournalFile(t, s.journalPath).Exec(`UPDATE users SET role='user' WHERE user_id=?`,
		"40404040-4040-4040-8040-404040404040"); err != nil {
		t.Fatal(err)
	}
	if p := probeHealth(t, admin, nil); p.body["admin"] != nil {
		t.Errorf("demoted administrator still sees admin detail: %v", p.body)
	}
}

func TestHealthMailConfigurationIsReportedButNeverChangesTheStatus(t *testing.T) {
	s, market := healthServer(t)
	if err := runCycle(t, s, market); err != nil {
		t.Fatal(err)
	}
	admin := healthLogin(t, s, "43434343-4343-4343-8343-434343434343", "active", true, auth.RoleAdmin)
	if p := probeHealth(t, admin, nil); p.status != http.StatusOK || adminDetail(t, p)["mail_configured"] != false {
		t.Errorf("unconfigured mail: %d %v, want 200 with mail_configured false", p.status, p.body)
	}
	links, err := mail.NewLinkBuilder("https://example.com")
	if err != nil {
		t.Fatal(err)
	}
	s.mail = mail.Service{Transport: &mail.Sink{}, Links: links, Limits: mail.NewLimiters(bytes.Repeat([]byte{0x55}, 32))}
	if p := probeHealth(t, admin, nil); p.status != http.StatusOK || adminDetail(t, p)["mail_configured"] != true {
		t.Errorf("configured mail: %d %v, want 200 with mail_configured true", p.status, p.body)
	}
}

// TestHealthReadinessFollowsEachConditionAndRecovers drives each failure
// independently under the controlled clock: 503 while it holds, 200 once it
// clears, with no restart.
func TestHealthReadinessFollowsEachConditionAndRecovers(t *testing.T) {
	s, market := healthServer(t)
	admin := healthLogin(t, s, "44444444-4444-4444-8444-444444444444", "active", true, auth.RoleAdmin)
	anon := newAuthClient(t, s)
	interval := MarketSnapshotIntervalSeconds * time.Second
	tick := func() { _ = runCycle(t, s, market) }

	expect := func(step string, status int, component, state string) {
		t.Helper()
		if p := probeHealth(t, anon, nil); p.status != status || !reflect.DeepEqual(keysOf(p.body), []string{"db", "http"}) {
			t.Errorf("%s: anonymous GET /health = %d %v, want %d with the public body only", step, p.status, p.body, status)
		}
		p := probeHealth(t, admin, nil)
		if p.status != status {
			t.Errorf("%s: administrator GET /health = %d, want %d", step, p.status, status)
		}
		got := p.body[component]
		if detail, ok := p.body["admin"].(map[string]any); ok && component != "db" {
			got = detail[component]
		}
		if got != state {
			t.Errorf("%s: %s = %v, want %q (%v)", step, component, got, state, p.body)
		}
	}

	expect("before the first tick", http.StatusServiceUnavailable, "scheduler", "starting")
	tick()
	expect("after a tick", http.StatusOK, "scheduler", "ok")

	// The scheduler stops completing ticks: its last one ages out together
	// with the Snapshots it published.
	setHealthClock(t, snapshot.MaxAgeIntervals*interval+time.Second)
	expect("no tick for two intervals", http.StatusServiceUnavailable, "scheduler", "stalled")
	tick()
	expect("a tick resumes", http.StatusOK, "scheduler", "ok")

	// A tick that fails publishes nothing usable.
	market.fail.Store(true)
	tick()
	expect("a failed tick", http.StatusServiceUnavailable, "scheduler", "failing")
	market.fail.Store(false)
	tick()
	expect("the next tick succeeds", http.StatusOK, "scheduler", "ok")

	// A tick that completes on time but scores data already past the bound
	// Recommendations enforce: only the market is unhealthy.
	market.ageMs.Store((snapshot.MaxAgeIntervals*interval + time.Second).Milliseconds())
	tick()
	expect("stale Snapshots, scheduler current", http.StatusServiceUnavailable, "market", string(snapshot.ReasonStale))
	expect("stale Snapshots, scheduler current", http.StatusServiceUnavailable, "scheduler", "ok")
	market.ageMs.Store(0)
	tick()
	expect("fresh Snapshots", http.StatusOK, "market", "ok")

	// The journal under the running server stops answering at this build's
	// schema version.
	db := openJournalFile(t, s.journalPath)
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", journal.SchemaVersion+1)); err != nil {
		t.Fatal(err)
	}
	if p := probeHealth(t, anon, nil); p.status != http.StatusServiceUnavailable || p.body["db"] != "unavailable" {
		t.Errorf("unusable journal: GET /health = %d %v, want 503 with db unavailable", p.status, p.body)
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", journal.SchemaVersion)); err != nil {
		t.Fatal(err)
	}
	expect("the journal answers again", http.StatusOK, "db", "ok")

	if market.evaluations.Load() != 0 {
		t.Errorf("probes ran %d on-demand evaluations", market.evaluations.Load())
	}
}

func TestHealthBoundsASlowJournal(t *testing.T) {
	s, market := healthServer(t)
	if err := runCycle(t, s, market); err != nil {
		t.Fatal(err)
	}
	if err := s.OpenJournal(); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	defer close(release)
	s.journalReadiness = func(ctx context.Context, _ *journal.Journal) error {
		select {
		case <-release:
		case <-time.After(time.Minute):
		}
		return nil
	}
	anon := newAuthClient(t, s)
	for i := range 2 {
		start := time.Now()
		p := probeHealth(t, anon, nil)
		if elapsed := time.Since(start); elapsed > healthJournalTimeout+time.Second {
			t.Errorf("probe %d took %v against a hung journal", i, elapsed)
		}
		if p.status != http.StatusServiceUnavailable || p.body["db"] != "unavailable" {
			t.Errorf("probe %d: GET /health = %d %v, want 503 with db unavailable", i, p.status, p.body)
		}
	}
}

func TestHealthCookieNeverOpensJournal(t *testing.T) {
	s, market := healthServer(t)
	if err := runCycle(t, s, market); err != nil {
		t.Fatal(err)
	}
	admin := healthLogin(t, s, "45454545-4545-4545-8545-454545454545", "active", true, auth.RoleAdmin)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for name, headers := range map[string]map[string]string{
		"cookie":            nil,
		"cookie and bearer": {"Authorization": "Bearer anything"},
	} {
		p := probeHealth(t, admin, headers)
		if p.status != http.StatusServiceUnavailable || !reflect.DeepEqual(keysOf(p.body), []string{"db", "http"}) || p.body["db"] != healthUnavailable {
			t.Errorf("%s: GET /health = %d %v, want public 503", name, p.status, p.body)
		}
	}
	if s.openJournal.Load() != nil {
		t.Error("cookie health probe reopened the journal")
	}
}

func TestHealthCookieReturnsPublicBodyWhileJournalBlocked(t *testing.T) {
	s, market := healthServer(t)
	if err := runCycle(t, s, market); err != nil {
		t.Fatal(err)
	}
	admin := healthLogin(t, s, "46464646-4646-4646-8646-464646464646", "active", true, auth.RoleAdmin)
	release := make(chan struct{})
	defer close(release)
	s.journalReadiness = func(context.Context, *journal.Journal) error {
		<-release
		return nil
	}
	// rawJournal waits on this lock, while the health path must use the
	// already-open pool and return within its deadline.
	s.journalMu.Lock()
	defer s.journalMu.Unlock()
	for name, headers := range map[string]map[string]string{
		"cookie":            nil,
		"cookie and bearer": {"Authorization": "Bearer anything"},
	} {
		result := make(chan healthProbe, 1)
		go func() { result <- probeHealth(t, admin, headers) }()
		select {
		case p := <-result:
			if p.status != http.StatusServiceUnavailable || !reflect.DeepEqual(keysOf(p.body), []string{"db", "http"}) || p.body["db"] != healthUnavailable {
				t.Errorf("%s: GET /health = %d %v, want public 503", name, p.status, p.body)
			}
		case <-time.After(healthJournalTimeout + time.Second):
			t.Fatalf("%s: health probe blocked behind journal open mutex", name)
		}
	}
}

func TestHealthOverlappingProbesShareSuccessfulJournalRead(t *testing.T) {
	s, market := healthServer(t)
	if err := runCycle(t, s, market); err != nil {
		t.Fatal(err)
	}
	if err := s.OpenJournal(); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var reads atomic.Int64
	s.journalReadiness = func(context.Context, *journal.Journal) error {
		reads.Add(1)
		once.Do(func() { close(started) })
		<-release
		return nil
	}
	results := make(chan healthProbe, 2)
	go func() { results <- probeHealth(t, newAuthClient(t, s), nil) }()
	<-started
	go func() { results <- probeHealth(t, newAuthClient(t, s), nil) }()
	awaitHealthJournalProbeWaiters(t, s, 2)
	close(release)
	for range 2 {
		p := <-results
		if p.status != http.StatusOK || p.body["db"] != healthOK {
			t.Errorf("overlapping GET /health = %d %v, want 200", p.status, p.body)
		}
	}
	if got := reads.Load(); got != 1 {
		t.Errorf("overlapping probes ran %d journal reads, want one", got)
	}
}

// awaitHealthJournalProbeWaiters waits until n callers have selected the
// current shared journal read and are waiting for its result.
func awaitHealthJournalProbeWaiters(t *testing.T, s *Server, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		s.journalProbeMu.Lock()
		got := 0
		if read := s.journalProbe; read != nil {
			got = read.waiters
		}
		s.journalProbeMu.Unlock()
		if got == n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("shared journal read has %d waiters, want %d", got, n)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestHealthObservationTimeFollowsSuccessfulTick(t *testing.T) {
	s, _ := healthServer(t)
	cfg := config.Default()
	snaps := func(at int64) []*snapshot.Snapshot {
		latest := map[int64]evaluate.Latest{}
		if at != 0 {
			latest[1] = evaluate.Latest{HighTS: &at}
		}
		var out []*snapshot.Snapshot
		for _, tier := range cfg.TradeHorizonMinutes {
			got, err := snapshot.Score(snapshot.Inputs{
				Now: float64(healthEpoch), Measurements: []evaluate.PrefilterMeasurement{{ID: 1}},
				Series: map[int64]snapshot.Series{1: {}}, Latest: latest,
			}, &cfg, tier, func(evaluate.ItemMeta, series.MarketSeries, series.MarketSeries, *evaluate.Latest, *config.Config, float64) evaluate.Evaluation {
				return evaluate.Evaluation{}
			})
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, got)
		}
		return out
	}
	install := func(g snapshot.Generation) {
		t.Helper()
		if !s.snapshots.Install(g) {
			t.Fatalf("generation %d discarded", g.Number)
		}
		s.recordGeneration(s.snapshots.View())
	}
	install(cycleOf(1, snaps(300), nil, nil))
	install(cycleOf(2, snaps(100), nil, nil))
	if got := s.lastGeneration.observedAtMs; got != 100_000 {
		t.Errorf("older successful tick observation = %d, want 100000", got)
	}
	install(cycleOf(3, nil, nil, errors.New("market unavailable")))
	if got := s.lastGeneration.observedAtMs; got != 100_000 {
		t.Errorf("failed tick observation = %d, want retained 100000", got)
	}
	install(cycleOf(4, snaps(500)[1:], nil, nil))
	if got := s.lastGeneration.observedAtMs; got != 100_000 {
		t.Errorf("partial tick observation = %d, want retained 100000", got)
	}
	install(cycleOf(5, snaps(0), nil, nil))
	if got := s.lastGeneration.observedAtMs; got != 0 {
		t.Errorf("unobserved successful tick observation = %d, want 0", got)
	}
}

// TestHealthScoreTimeFollowsTheInstalledOutcome installs complete, partial,
// failed and recovered generations. Only a generation the Store serves
// advances last_scored_at_ms, and the scheduler and market states name the
// same outcome.
func TestHealthScoreTimeFollowsTheInstalledOutcome(t *testing.T) {
	s, market := healthServer(t)
	admin := healthLogin(t, s, "47474747-4747-4747-8747-474747474747", "active", true, auth.RoleAdmin)
	step := func(name string, offset time.Duration, status int, scheduler, marketState string, scoredOffset time.Duration) {
		t.Helper()
		setHealthClock(t, offset)
		_ = runCycle(t, s, market)
		p := probeHealth(t, admin, nil)
		detail := adminDetail(t, p)
		want := float64((healthEpoch + int64(scoredOffset/time.Second)) * 1000)
		if p.status != status || detail["scheduler"] != scheduler || detail["market"] != marketState ||
			detail["last_scored_at_ms"] != want {
			t.Errorf("%s: GET /health = %d %v, want %d, scheduler %s, market %s, last_scored_at_ms %.0f",
				name, p.status, detail, status, scheduler, marketState, want)
		}
	}

	step("complete", 0, http.StatusOK, "ok", "ok", 0)
	market.partial.Store(true)
	step("partial", time.Minute, http.StatusServiceUnavailable, "partial", string(snapshot.ReasonPartialTick), 0)
	market.partial.Store(false)
	market.fail.Store(true)
	step("failed", 2*time.Minute, http.StatusServiceUnavailable, "failing", string(snapshot.ReasonSchedulerError), 0)
	market.fail.Store(false)
	step("recovered", 3*time.Minute, http.StatusOK, "ok", "ok", 3*time.Minute)
}

// TestHealthNeverOpensTheJournalOrRunsTheMarket pins that a probe reads only
// state the server already holds: no journal pool appears because of one,
// and no fetch or scoring pass runs however often it is asked.
func TestHealthNeverOpensTheJournalOrRunsTheMarket(t *testing.T) {
	s, market := healthServer(t)
	if err := runCycle(t, s, market); err != nil {
		t.Fatal(err)
	}
	anon := newAuthClient(t, s)
	for range 5 {
		if p := probeHealth(t, anon, nil); p.status != http.StatusServiceUnavailable || p.body["db"] != "unavailable" {
			t.Errorf("unopened journal: GET /health = %d %v, want 503 with db unavailable", p.status, p.body)
		}
	}
	if s.openJournal.Load() != nil {
		t.Error("a health probe opened the journal")
	}
	if err := s.OpenJournal(); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if p := probeHealth(t, anon, nil); p.status != http.StatusOK {
			t.Errorf("GET /health = %d %v, want 200", p.status, p.body)
		}
	}
	if got := market.scores.Load(); got != 1 {
		t.Errorf("market scored %d times, want only the one tick", got)
	}
	if got := market.evaluations.Load(); got != 0 {
		t.Errorf("market evaluated %d items on demand, want none", got)
	}
}

func TestHealthRefusesQueryAndBody(t *testing.T) {
	s, market := healthServer(t)
	if err := runCycle(t, s, market); err != nil {
		t.Fatal(err)
	}
	if err := s.OpenJournal(); err != nil {
		t.Fatal(err)
	}
	c := newAuthClient(t, s)
	for name, rr := range map[string]interface {
		Result() *http.Response
	}{
		"query": c.do(http.MethodGet, "/health?verbose=1", nil, nil),
		"body":  c.do(http.MethodGet, "/health", []byte(`{}`), nil),
	} {
		res := rr.Result()
		if res.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("%s: GET /health = %d, want 422", name, res.StatusCode)
		}
		if got := res.Header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: Cache-Control = %q, want no-store", name, got)
		}
	}
	rr := c.do(http.MethodPost, "/health", nil, nil)
	if rr.Code == http.StatusOK || rr.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("POST /health = %d Cache-Control %q, want a refusal that is not cached", rr.Code, rr.Header().Get("Cache-Control"))
	}
}

// Probes racing a loader install must describe either whole generation, not
// the scheduler record from one and the Store view from the other.
func TestHealthProbeCapturesOneGenerationAcrossInstall(t *testing.T) {
	s, _ := healthServer(t)
	admin := healthLogin(t, s, "48484848-4848-4848-8848-484848484848", "active", true, auth.RoleAdmin)
	makeGeneration := func(n uint64) snapshot.Generation {
		g := snapshot.Generation{Number: n, StartedAtMs: int64(n) * 1000, CompletedAtMs: int64(n) * 1000}
		for _, tier := range s.cfg.TradeHorizonMinutes {
			g.Snapshots = append(g.Snapshots, snapshot.New(tier, healthEpoch*1000+int64(n), nil, nil))
		}
		if n%2 == 0 {
			g.Snapshots = g.Snapshots[:len(g.Snapshots)-1]
		}
		return g
	}
	if err := snapshot.PublishGeneration(s.generations.dir, makeGeneration(1)); err != nil {
		t.Fatal(err)
	}
	if err := s.LoadGeneration(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		for n := uint64(2); n <= 20; n++ {
			if err := snapshot.PublishGeneration(s.generations.dir, makeGeneration(n)); err != nil {
				done <- err
				return
			}
			if err := s.LoadGeneration(); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	check := func() {
		p := probeHealth(t, admin, nil)
		detail := adminDetail(t, p)
		started, ok := detail["tick_started_at_ms"].(float64)
		if !ok {
			t.Fatalf("missing tick time: %v", detail)
		}
		n := int64(started) / 1000
		if n < 1 || n > 20 || detail["tick_completed_at_ms"] != started {
			t.Fatalf("mixed generation times: %v", detail)
		}
		wantScore := healthEpoch*1000 + n
		if n%2 == 0 {
			wantScore--
			if p.status != http.StatusServiceUnavailable || detail["scheduler"] != schedulerPartial || detail["market"] != string(snapshot.ReasonPartialTick) {
				t.Fatalf("partial generation %d: %d %v", n, p.status, detail)
			}
		} else if p.status != http.StatusOK || detail["scheduler"] != schedulerOK || detail["market"] != healthOK {
			t.Fatalf("complete generation %d: %d %v", n, p.status, detail)
		}
		if detail["last_scored_at_ms"] != float64(wantScore) {
			t.Fatalf("generation %d score time: %v, want %d", n, detail, wantScore)
		}
	}
	for {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			check()
			return
		default:
			check()
		}
	}
}
