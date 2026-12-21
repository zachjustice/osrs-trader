package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"weak"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/snapshot"
)

// installed is a Store holding g, judged fresh at the fixture's score time.
func installed(t *testing.T, tiers []int, g snapshot.Generation) *snapshot.Store {
	t.Helper()
	s := snapshot.NewStore(tiers, 5*time.Minute, func() int64 { return int64(tickNow * 1000) })
	if !s.Install(g) {
		t.Fatalf("generation %d discarded", g.Number)
	}
	return s
}

func roundTrip(t *testing.T, g snapshot.Generation) snapshot.Generation {
	t.Helper()
	dir := t.TempDir()
	if err := snapshot.PublishGeneration(dir, g); err != nil {
		t.Fatalf("PublishGeneration: %v", err)
	}
	loaded, err := snapshot.LoadGeneration(dir)
	if err != nil {
		t.Fatalf("LoadGeneration: %v", err)
	}
	return loaded
}

// A generation read back from its file answers every request exactly as the
// cycle's own generation does: the same Recommendations under profiles that
// disagree about members items, the blacklist and both floors, and the same
// on-demand measurement for every listed item.
func TestGenerationFileRoundTripsAScoredCycle(t *testing.T) {
	cfg := tickConfig()
	in := tickInputs(t)
	market := &marketScorer{cfg: cfg, fetch: func(context.Context) (*snapshot.Inputs, error) { return in, nil }}
	cycle := market.Cycle(context.Background(), 9, cfg.TradeHorizonMinutes)
	if cycle.Err != nil {
		t.Fatalf("Cycle: %v", cycle.Err)
	}
	loaded := roundTrip(t, cycle)
	if loaded.Number != 9 || loaded.StartedAtMs != cycle.StartedAtMs || loaded.CompletedAtMs != cycle.CompletedAtMs {
		t.Errorf("loaded generation %d [%d, %d], want 9 [%d, %d]",
			loaded.Number, loaded.StartedAtMs, loaded.CompletedAtMs, cycle.StartedAtMs, cycle.CompletedAtMs)
	}
	want, got := installed(t, cfg.TradeHorizonMinutes, cycle), installed(t, cfg.TradeHorizonMinutes, loaded)

	profiles := map[string]evaluate.Profile{"global": evaluate.GlobalAdmissionProfile()}
	for name, edit := range map[string]func(*config.Config){
		"exclusive":    func(*config.Config) {},
		"permissive":   func(c *config.Config) { c.Members = true; c.BlacklistIDs = nil; c.MinNetMargin = 0 },
		"profit floor": func(c *config.Config) { c.Members = true; c.MinProfitPerSlot = 20_000 },
	} {
		c := tickConfig()
		edit(c)
		profiles[name] = evaluate.ConfigProfile(c)
	}

	defaults := config.Default()
	profiles["operator defaults"] = evaluate.ConfigProfile(&defaults)

	recommended := 0
	for _, tier := range cfg.TradeHorizonMinutes {
		wantSnap, err := want.Lookup(tier)
		if err != nil {
			t.Fatalf("original tier %d: %v", tier, err)
		}
		gotSnap, err := got.Lookup(tier)
		if err != nil {
			t.Fatalf("loaded tier %d: %v", tier, err)
		}
		if gotSnap.GeneratedAtMs() != wantSnap.GeneratedAtMs() || gotSnap.LatestObservedAtMs() != wantSnap.LatestObservedAtMs() {
			t.Errorf("tier %d times = %d/%d, want %d/%d", tier, gotSnap.GeneratedAtMs(), gotSnap.LatestObservedAtMs(),
				wantSnap.GeneratedAtMs(), wantSnap.LatestObservedAtMs())
		}
		for name, p := range profiles {
			if g, w := gotSnap.ForProfile(p), wantSnap.ForProfile(p); !reflect.DeepEqual(g, w) {
				t.Errorf("tier %d %s: evaluated set differs after the trip:\n got %s\nwant %s", tier, name, summarize(g), summarize(w))
			}
			live := snapshot.Live{Profile: p, Personal: evaluate.PersonalContext{Gold: 2_000_000, Slots: 3, RecentBuys: map[int64]int64{freeItemID: 1_000}}}
			g, w := gotSnap.Recommend(live), wantSnap.Recommend(live)
			if !reflect.DeepEqual(g, w) {
				t.Errorf("tier %d %s: Recommendations differ after the trip:\n got %+v\nwant %+v", tier, name, g, w)
			}
			recommended += len(w)
		}
	}
	if recommended == 0 {
		t.Error("no profile recommended anything; the round trip compared only empty answers")
	}

	mapping, _ := tickMapping()
	for _, item := range append(mapping, evaluate.MappingItem{ID: 999}) {
		g, gotOK := got.View().Measurement(item.ID)
		w, wantOK := want.View().Measurement(item.ID)
		if gotOK != wantOK || !reflect.DeepEqual(g, w) {
			t.Errorf("Measurement(%d) = %+v %v after the trip, want %+v %v", item.ID, g, gotOK, w, wantOK)
		}
	}
}

func TestGenerationFileRoundTripsFailedAndPartialCycles(t *testing.T) {
	cfg := tickConfig()
	tiers := cfg.TradeHorizonMinutes
	unreachable := &marketScorer{cfg: cfg, fetch: func(context.Context) (*snapshot.Inputs, error) {
		return nil, errors.New("wiki unreachable")
	}}
	incomplete := &marketScorer{cfg: cfg, fetch: func(context.Context) (*snapshot.Inputs, error) {
		in := tickInputs(t)
		delete(in.Series, thinItemID)
		return in, nil
	}}
	scored := (&marketScorer{cfg: cfg, fetch: func(context.Context) (*snapshot.Inputs, error) { return tickInputs(t), nil }}).
		Cycle(context.Background(), 3, tiers)
	partial := scored
	partial.Snapshots = scored.Snapshots[1:]

	for name, g := range map[string]snapshot.Generation{
		"failed fetch":          unreachable.Cycle(context.Background(), 1, tiers),
		"incomplete timeseries": incomplete.Cycle(context.Background(), 2, tiers),
		"partial":               partial,
	} {
		t.Run(name, func(t *testing.T) {
			want, got := installed(t, tiers, g), installed(t, tiers, roundTrip(t, g))
			for _, tier := range tiers {
				_, wantErr := want.Lookup(tier)
				_, gotErr := got.Lookup(tier)
				if wantErr == nil || gotErr == nil || gotErr.Error() != wantErr.Error() {
					t.Errorf("tier %d after the trip: %v, want %v", tier, gotErr, wantErr)
				}
			}
		})
	}
}

// fakeCycles is a scorer's market: each Cycle returns a failed generation,
// or blocks until the scorer is told to stop when block is set.
type fakeCycles struct {
	mu      sync.Mutex
	numbers []uint64
	block   bool
	ran     chan struct{}
}

func (f *fakeCycles) Cycle(ctx context.Context, number uint64, tiers []int) snapshot.Generation {
	f.mu.Lock()
	f.numbers = append(f.numbers, number)
	f.mu.Unlock()
	f.ran <- struct{}{}
	if f.block {
		<-ctx.Done()
		return snapshot.Generation{Number: number, Err: ctx.Err()}
	}
	return snapshot.Generation{Number: number, Err: errors.New("wiki unreachable")}
}

// startScorer runs s until stop is called or the test ends, failing t if run
// errs.
func startScorer(t *testing.T, s *scorer) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.run(ctx) }()
	stop = sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("run: %v", err)
		}
	})
	t.Cleanup(stop)
	return stop
}

func TestScorerContinuesFromTheHighestPublishedNumber(t *testing.T) {
	dir := t.TempDir()
	if err := snapshot.PublishGeneration(dir, snapshot.Generation{Number: 41, Err: errors.New("earlier run")}); err != nil {
		t.Fatal(err)
	}
	market := &fakeCycles{ran: make(chan struct{}, 8)}
	var logged []string
	var logMu sync.Mutex
	s := &scorer{market: market, tiers: []int{30}, dir: dir, interval: time.Millisecond,
		logf: func(format string, args ...any) {
			logMu.Lock()
			defer logMu.Unlock()
			logged = append(logged, strings.TrimSpace(fmt.Sprintf(format, args...)))
		}}
	stop := startScorer(t, s)
	for range 3 {
		<-market.ran
	}
	stop()
	market.mu.Lock()
	numbers := market.numbers
	market.mu.Unlock()
	for i, n := range numbers {
		if n != uint64(42+i) {
			t.Fatalf("cycle numbers %v, want 42, 43, ... after published generation 41", numbers)
		}
	}
	last, err := snapshot.LastPublished(dir)
	if err != nil || last < 43 {
		t.Errorf("LastPublished = %d, %v; want at least 43", last, err)
	}
	if g, err := snapshot.LoadGeneration(dir); err != nil || g.Number != last || g.Err == nil {
		t.Errorf("current generation = %d %v, %v; want failed generation %d", g.Number, g.Err, err, last)
	}
	logMu.Lock()
	defer logMu.Unlock()
	if len(logged) == 0 || logged[0] != "flip scorer: published generation 42: failed: wiki unreachable" {
		t.Errorf("logged %q, want each publication named with its outcome", logged)
	}
}

// A cycle cut short by shutdown is not a failed market: publishing it would
// make Recommendations unavailable for as long as the restart takes.
func TestScorerPublishesNothingForACycleCutShortByShutdown(t *testing.T) {
	dir := t.TempDir()
	market := &fakeCycles{block: true, ran: make(chan struct{}, 1)}
	s := &scorer{market: market, tiers: []int{30}, dir: dir, interval: time.Hour, logf: func(string, ...any) {}}
	stop := startScorer(t, s)
	<-market.ran
	stop()
	if last, err := snapshot.LastPublished(dir); err != nil || last != 0 {
		t.Errorf("LastPublished = %d, %v; want nothing published", last, err)
	}
}

// watchedCycles is a scorer's market that scores a real cycle and watches
// its Generation through weak pointers, so a test can tell when the scorer
// no longer holds it. It sends nil for a cycle that scored nothing to watch.
type watchedCycles struct {
	marketScorer
	held chan func() bool
}

func (f *watchedCycles) Cycle(ctx context.Context, number uint64, tiers []int) snapshot.Generation {
	g := f.marketScorer.Cycle(ctx, number, tiers)
	if len(g.Snapshots) == 0 || len(g.Listed) == 0 {
		f.held <- nil
		return g
	}
	snap, listed := weak.Make(g.Snapshots[0]), weak.Make(&g.Listed[0])
	f.held <- func() bool { return snap.Value() != nil || listed.Value() != nil }
	return g
}

// Go already treats a local the loop no longer uses as dead; this guards
// against the scorer keeping a reference to a published Generation anyway.
func TestScorerHoldsNoPublishedGenerationWhileItWaits(t *testing.T) {
	dir := t.TempDir()
	cfg := tickConfig()
	in := tickInputs(t)
	market := &watchedCycles{held: make(chan func() bool, 1), marketScorer: marketScorer{cfg: cfg,
		fetch: func(context.Context) (*snapshot.Inputs, error) {
			// Each cycle owns its Listed, so only the scorer can keep it alive.
			fresh := *in
			fresh.Listed = slices.Clone(in.Listed)
			return &fresh, nil
		}}}
	waiting := make(chan struct{}, 1)
	s := &scorer{market: market, tiers: cfg.TradeHorizonMinutes, dir: dir, interval: time.Hour, logf: func(string, ...any) {},
		release: func() { waiting <- struct{}{} }}
	stop := startScorer(t, s)
	held := <-market.held
	if held == nil {
		t.Fatal("the cycle scored no Snapshot or Listed item to watch")
	}
	<-waiting
	if last, err := snapshot.LastPublished(dir); err != nil || last != 1 {
		t.Fatalf("LastPublished = %d, %v; want generation 1 published", last, err)
	}
	cleared := false
	for range 10 {
		runtime.GC()
		if !held() {
			cleared = true
			break
		}
	}
	stop()
	if !cleared {
		t.Error("the published generation is still reachable while the scorer waits for the next tick")
	}
}

// Every publication, failed or not, returns memory to the OS before the
// scorer waits.
func TestScorerReturnsMemoryAfterEveryPublication(t *testing.T) {
	for name, publishable := range map[string]bool{"published": true, "publish failed": false} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if !publishable {
				// No file can be renamed over a directory, even by root.
				if err := os.Mkdir(snapshot.GenerationPath(dir), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			market := &fakeCycles{ran: make(chan struct{}, 1)}
			var logs []string
			released := make(chan []string, 1)
			s := &scorer{market: market, tiers: []int{30}, dir: dir, interval: time.Hour,
				logf: func(format string, args ...any) {
					logs = append(logs, fmt.Sprintf(format, args...))
				},
				release: func() { released <- logs }}
			stop := startScorer(t, s)
			<-market.ran
			logged := <-released
			stop()
			want := "flip scorer: published generation 1: "
			if !publishable {
				want = "flip scorer: publish generation 1: "
			}
			if len(logged) != 1 || !strings.HasPrefix(logged[0], want) {
				t.Errorf("logged %q before returning memory, want only a line starting %q", logged, want)
			}
			select {
			case <-released:
				t.Error("returned memory twice for one cycle")
			default:
			}
		})
	}
}

func TestGenerationDirComesFromItsSetting(t *testing.T) {
	t.Setenv(generationDirEnv, "")
	if got := generationDir(); got != defaultGenerationDir {
		t.Errorf("unset generation dir = %q, want %q", got, defaultGenerationDir)
	}
	t.Setenv(generationDirEnv, "/var/lib/flip-market/generations")
	if got := generationDir(); got != "/var/lib/flip-market/generations" {
		t.Errorf("generation dir = %q", got)
	}
}

func TestScorerKeepsCurrentGenerationAfterOversizedMarketUpdates(t *testing.T) {
	cfg := tickConfig()
	cfg.CacheDir = t.TempDir()
	cfg.DBPath = filepath.Join(t.TempDir(), "market.db")
	s := &scorer{dir: t.TempDir(), tiers: cfg.TradeHorizonMinutes, market: &marketScorer{cfg: cfg}, logf: t.Logf}

	cycle := func(number uint64, oversized string, want uint64) {
		t.Helper()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == oversized {
				_, _ = fmt.Fprint(w, `{"data":[]}`, strings.Repeat(" ", 2<<20))
				return
			}
			switch r.URL.Path {
			case "/mapping":
				_, _ = fmt.Fprint(w, `[{"id":1079,"name":"Rune platebody","limit":10000}]`)
			case "/latest":
				_, _ = fmt.Fprint(w, `{"data":{}}`)
			case "/1h":
				_, _ = fmt.Fprint(w, `{"data":{"1079":{"avgHighPrice":1200,"avgLowPrice":1000,"highPriceVolume":50000,"lowPriceVolume":50000}}}`)
			case "/timeseries":
				_, _ = fmt.Fprint(w, `{"data":[]}`)
			default:
				t.Errorf("unexpected fetch %s", r.URL.Path)
			}
		}))
		defer server.Close()
		t.Setenv("FLIP_API_BASE", server.URL)
		if s.publishCycle(context.Background(), number) {
			t.Fatal("scorer stopped")
		}
		g, err := snapshot.LoadGeneration(s.dir)
		if err != nil || g.Err != nil || g.Number != want {
			t.Errorf("cycle %d: current generation %d, %v, %v; want %d", number, g.Number, g.Err, err, want)
		}
		if n, err := snapshot.LastPublished(s.dir); err != nil || n != want {
			t.Errorf("cycle %d: published %d, %v; want %d", number, n, err, want)
		}
	}
	cycle(1, "", 1)
	cycle(2, "/timeseries", 1)
	cycle(3, "/latest", 1)
	cycle(4, "", 4)
}
