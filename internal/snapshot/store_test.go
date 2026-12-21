package snapshot

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
)

var testTiers = []int{30, 60, 240}

const testInterval = 300 * time.Second

// testClock is a controlled clock in Unix milliseconds.
type testClock struct{ ms atomic.Int64 }

func (c *testClock) now() int64 { return c.ms.Load() }

func tierSet(generatedAtMs int64, tiers ...int) []*Snapshot {
	out := make([]*Snapshot, len(tiers))
	for i, tier := range tiers {
		out[i] = New(tier, generatedAtMs, measurements(), evaluations())
	}
	return out
}

// publish installs a cycle that produced snapshots; fail installs one
// that failed with err.
func publish(s *Store, gen uint64, snapshots []*Snapshot) bool {
	return s.Install(Generation{Number: gen, Snapshots: snapshots})
}

func fail(s *Store, gen uint64, err error) bool {
	return s.Install(Generation{Number: gen, Err: err})
}

func wantReason(t *testing.T, s *Store, tier int, want Reason) {
	t.Helper()
	snap, err := s.Lookup(tier)
	var unavailable *UnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("Lookup(%d) = %v, %v; want unavailable %s", tier, snap, err, want)
	}
	if snap != nil || unavailable.Reason != want || unavailable.Tier != tier {
		t.Fatalf("Lookup(%d) = %v, reason %s tier %d; want nil, %s", tier, snap, unavailable.Reason, unavailable.Tier, want)
	}
}

func wantAvailable(t *testing.T, s *Store, tier int, gen uint64) *Snapshot {
	t.Helper()
	snap, err := s.Lookup(tier)
	if err != nil {
		t.Fatalf("Lookup(%d): %v", tier, err)
	}
	if snap.Tier() != tier || snap.Generation() != gen {
		t.Fatalf("Lookup(%d) = tier %d generation %d, want generation %d", tier, snap.Tier(), snap.Generation(), gen)
	}
	return snap
}

func TestLookupReportsEveryUnavailableReason(t *testing.T) {
	clock := &testClock{}
	const generatedAt = 1_700_000_000_000
	clock.ms.Store(generatedAt)
	s := NewStore(testTiers, testInterval, clock.now)

	t.Run("before the first tick", func(t *testing.T) {
		for _, tier := range testTiers {
			wantReason(t, s, tier, ReasonNotReady)
		}
	})

	if !publish(s, 1, tierSet(generatedAt, testTiers...)) {
		t.Fatal("first publish discarded")
	}
	t.Run("missing tier", func(t *testing.T) {
		wantAvailable(t, s, 30, 1)
		wantReason(t, s, 120, ReasonMissingTier)
	})

	t.Run("freshness boundary", func(t *testing.T) {
		boundary := generatedAt + 2*testInterval.Milliseconds()
		clock.ms.Store(boundary)
		for _, tier := range testTiers {
			wantAvailable(t, s, tier, 1)
		}
		clock.ms.Store(boundary + 1)
		for _, tier := range testTiers {
			wantReason(t, s, tier, ReasonStale)
		}
		clock.ms.Store(generatedAt)
	})

	t.Run("scheduler error", func(t *testing.T) {
		boom := errors.New("wiki unreachable")
		if !fail(s, 2, boom) {
			t.Fatal("Fail discarded")
		}
		for _, tier := range testTiers {
			wantReason(t, s, tier, ReasonSchedulerError)
		}
		if _, err := s.Lookup(30); !errors.Is(err, boom) {
			t.Errorf("scheduler-error lookup does not carry the tick's error: %v", err)
		}
		wantReason(t, s, 120, ReasonMissingTier)
	})

	t.Run("recovers on the next good tick", func(t *testing.T) {
		if !publish(s, 3, tierSet(generatedAt, testTiers...)) {
			t.Fatal("publish discarded")
		}
		wantAvailable(t, s, 240, 3)
	})

	t.Run("partial tick", func(t *testing.T) {
		if !publish(s, 4, tierSet(generatedAt, 30, 60)) {
			t.Fatal("partial publish discarded")
		}
		// Every tier is withheld, including the two the tick did produce:
		// publishing them would pair this tick's 30/60 with nothing at 240.
		for _, tier := range testTiers {
			wantReason(t, s, tier, ReasonPartialTick)
		}
		for gen, set := range map[uint64][]*Snapshot{
			5: append(tierSet(generatedAt, testTiers...), nil),
			6: append(tierSet(generatedAt, testTiers...), tierSet(generatedAt, 60)...),
		} {
			publish(s, gen, set)
		}
		wantReason(t, s, 60, ReasonPartialTick)
	})
}

func TestOvertakenTickDiscardsItsResult(t *testing.T) {
	clock := &testClock{}
	s := NewStore(testTiers, testInterval, clock.now)

	if !publish(s, 2, tierSet(0, testTiers...)) {
		t.Fatal("tick 2 discarded")
	}
	if publish(s, 1, tierSet(0, testTiers...)) {
		t.Error("tick 1 published over tick 2")
	}
	if fail(s, 1, errors.New("late failure")) {
		t.Error("tick 1's failure replaced tick 2")
	}
	if publish(s, 2, tierSet(0, testTiers...)) {
		t.Error("tick 2 published twice")
	}
	wantAvailable(t, s, 60, 2)

	// A newer failure does replace it, and an older success cannot undo
	// that.
	if !fail(s, 3, errors.New("boom")) {
		t.Fatal("tick 3's failure discarded")
	}
	if publish(s, 2, tierSet(0, testTiers...)) {
		t.Error("tick 2 published over tick 3's failure")
	}
	wantReason(t, s, 60, ReasonSchedulerError)
}

// TestPublicationRacingReadersNeverMixesGenerations publishes many
// generations while readers look up every tier through one View. Each
// generation's snapshots carry its number as their score time, so a reader
// that saw two ticks at once would see two different times.
func TestPublicationRacingReadersNeverMixesGenerations(t *testing.T) {
	clock := &testClock{}
	clock.ms.Store(1 << 40)
	s := NewStore(testTiers, time.Duration(1<<40)*time.Millisecond, clock.now)

	const generations = 400
	var stop atomic.Bool
	var wg sync.WaitGroup
	for r := 0; r < 8; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var last uint64
			for !stop.Load() {
				v := s.View()
				gen := v.Generation()
				if gen < last {
					t.Errorf("generation went backwards: %d after %d", gen, last)
					return
				}
				last = gen
				for _, tier := range testTiers {
					snap, err := v.Lookup(tier)
					if gen == 0 {
						if err == nil {
							t.Errorf("tier %d available before the first tick", tier)
						}
						continue
					}
					if err != nil {
						t.Errorf("generation %d tier %d: %v", gen, tier, err)
						return
					}
					if snap.Generation() != gen || snap.GeneratedAtMs() != int64(gen) {
						t.Errorf("view of generation %d returned tier %d from generation %d (generated %d)",
							gen, tier, snap.Generation(), snap.GeneratedAtMs())
						return
					}
				}
			}
		}()
	}

	var pubs sync.WaitGroup
	for p := 0; p < 4; p++ {
		pubs.Add(1)
		go func(p int) {
			defer pubs.Done()
			for gen := uint64(p + 1); gen <= generations; gen += 4 {
				publish(s, gen, tierSet(int64(gen), testTiers...))
			}
		}(p)
	}
	pubs.Wait()
	stop.Store(true)
	wg.Wait()

	if got := s.View().Generation(); got != generations {
		t.Errorf("final generation = %d, want %d", got, generations)
	}
}

// A generation's listed measurements are what an on-demand Quote reads for
// an item outside every Snapshot: each generation answers with its own, and
// an item it did not measure, or any item before the first generation, has
// none.
func TestViewMeasurementReadsTheInstalledGenerationsListedItems(t *testing.T) {
	clock := &testClock{}
	s := NewStore(testTiers, testInterval, clock.now)
	if _, ok := s.View().Measurement(561); ok {
		t.Error("an item is measured before the first generation")
	}

	listed := func(limit int64) []evaluate.PrefilterMeasurement {
		return []evaluate.PrefilterMeasurement{
			{ID: 561, Name: "Nature rune", Limit: limit, PrefilterPath: "1h", Hours: []evaluate.HourMeasurement{{Spread: 3, Vol: 900}}},
			{ID: 314, Name: "Feather", Limit: 30_000, PrefilterPath: "1h"},
		}
	}
	if !s.Install(Generation{Number: 1, Snapshots: tierSet(0, testTiers...), Listed: listed(18_000)}) {
		t.Fatal("generation 1 discarded")
	}
	first := s.View()
	got, ok := first.Measurement(561)
	if !ok || got.Limit != 18_000 || len(got.Hours) != 1 || got.Hours[0].Vol != 900 {
		t.Fatalf("Measurement(561) = %+v, %v; want generation 1's", got, ok)
	}
	got.Hours[0].Vol = 0
	if again, _ := first.Measurement(561); again.Hours[0].Vol != 900 {
		t.Error("a caller's write reached the installed measurement")
	}
	if _, ok := first.Measurement(2); ok {
		t.Error("an item generation 1 did not list is measured")
	}

	if !s.Install(Generation{Number: 2, Snapshots: tierSet(0, testTiers...), Listed: listed(25_000)[:1]}) {
		t.Fatal("generation 2 discarded")
	}
	if got, ok := s.View().Measurement(561); !ok || got.Limit != 25_000 {
		t.Errorf("Measurement(561) after generation 2 = %+v, %v; want generation 2's", got, ok)
	}
	if _, ok := s.View().Measurement(314); ok {
		t.Error("generation 2 answers for an item only generation 1 measured")
	}
	if got, _ := first.Measurement(561); got.Limit != 18_000 {
		t.Errorf("a View of generation 1 changed to %+v", got)
	}
}

// A View reports its generation's outcome, cycle times and score times from
// what the Store installed: a partial or failed generation has no usable
// score time even when it carries Snapshots, and a Snapshot for an
// unconfigured tier never counts.
func TestViewReportsTheInstalledOutcome(t *testing.T) {
	clock := &testClock{}
	s := NewStore(testTiers, testInterval, clock.now)
	want := func(step string, outcome Outcome, scoredAtMs int64) {
		t.Helper()
		v := s.View()
		if got := v.Outcome(); got != outcome {
			t.Errorf("%s: Outcome() = %q, want %q", step, got, outcome)
		}
		if got := v.ScoredAtMs(); got != scoredAtMs {
			t.Errorf("%s: ScoredAtMs() = %d, want %d", step, got, scoredAtMs)
		}
	}
	want("before the first generation", OutcomeNone, 0)

	s.Install(Generation{Number: 1, StartedAtMs: 10, CompletedAtMs: 20,
		Snapshots: append(tierSet(100, testTiers...), tierSet(900, 120)...)})
	want("complete", OutcomeScored, 100)
	if started, completed := s.View().CycleTimes(); started != 10 || completed != 20 {
		t.Errorf("CycleTimes() = %d, %d; want 10, 20", started, completed)
	}

	s.Install(Generation{Number: 2, Snapshots: tierSet(200, 30, 60)})
	want("partial", OutcomePartial, 0)
	s.Install(Generation{Number: 3, Snapshots: tierSet(300, testTiers...), Err: errors.New("boom")})
	want("failed", OutcomeFailed, 0)
	s.Install(Generation{Number: 4, Snapshots: tierSet(400, testTiers...)})
	want("recovered", OutcomeScored, 400)
}
