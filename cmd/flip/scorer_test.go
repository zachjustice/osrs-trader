package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"weak"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/preferences"
	"github.com/zachjustice/osrs-trader/internal/snapshot"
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
	template, err := evaluate.PersonalProfile(preferences.FallbackTemplate())
	if err != nil {
		t.Fatal(err)
	}
	profiles["personal template"] = template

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
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.run(ctx) }()
	for range 3 {
		<-market.ran
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("run: %v", err)
	}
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
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.run(ctx) }()
	<-market.ran
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("run: %v", err)
	}
	if last, err := snapshot.LastPublished(dir); err != nil || last != 0 {
		t.Errorf("LastPublished = %d, %v; want nothing published", last, err)
	}
}

// listedCycles is a scorer's market whose every Cycle lists items in a
// fresh allocation, watched through a weak pointer so a test can tell when
// the scorer no longer holds that cycle.
type listedCycles struct {
	ran     chan struct{}
	watched chan weak.Pointer[evaluate.PrefilterMeasurement]
}

func (f *listedCycles) Cycle(ctx context.Context, number uint64, tiers []int) snapshot.Generation {
	listed := make([]evaluate.PrefilterMeasurement, 1024)
	for i := range listed {
		listed[i] = evaluate.PrefilterMeasurement{ID: int64(i + 1), Name: fmt.Sprintf("item %d", i+1)}
	}
	f.watched <- weak.Make(&listed[0])
	f.ran <- struct{}{}
	return snapshot.Generation{Number: number, Listed: listed}
}

// On one host the scorer's leftover heap overlaps flip web's install of the
// generation just published, so nothing of a published cycle may outlive
// its publication into the wait for the next tick.
func TestScorerHoldsNoPublishedGenerationWhileItWaits(t *testing.T) {
	dir := t.TempDir()
	market := &listedCycles{ran: make(chan struct{}, 1), watched: make(chan weak.Pointer[evaluate.PrefilterMeasurement], 1)}
	waiting := make(chan struct{}, 1)
	s := &scorer{market: market, tiers: []int{30}, dir: dir, interval: time.Hour, logf: func(string, ...any) {},
		release: func() { waiting <- struct{}{} }}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.run(ctx) }()
	<-market.ran
	watched := <-market.watched
	<-waiting
	if last, err := snapshot.LastPublished(dir); err != nil || last != 1 {
		t.Fatalf("LastPublished = %d, %v; want generation 1 published", last, err)
	}
	cleared := false
	for range 10 {
		runtime.GC()
		if watched.Value() == nil {
			cleared = true
			break
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("run: %v", err)
	}
	if !cleared {
		t.Error("the published generation's Listed is still reachable while the scorer waits for the next tick")
	}
}

// Every publication, failed or not, returns the cycle's freed heap to the OS
// before the scorer waits: Go otherwise keeps it resident for minutes.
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
			var published []string
			released := make(chan []string, 1)
			s := &scorer{market: market, tiers: []int{30}, dir: dir, interval: time.Hour,
				logf: func(format string, args ...any) {
					published = append(published, fmt.Sprintf(format, args...))
				},
				release: func() { released <- published }}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- s.run(ctx) }()
			<-market.ran
			logged := <-released
			cancel()
			if err := <-done; err != nil {
				t.Fatalf("run: %v", err)
			}
			want := "flip scorer: published generation 1: failed: wiki unreachable"
			if !publishable {
				want = "flip scorer: publish generation 1: "
			}
			if len(logged) != 1 || !strings.HasPrefix(logged[0], want) {
				t.Errorf("logged %q before returning memory, want only %q", logged, want)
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
