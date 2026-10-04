package snapshot

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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

	if !s.Publish(1, tierSet(generatedAt, testTiers...)) {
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
		if !s.Fail(2, boom) {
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
		if !s.Publish(3, tierSet(generatedAt, testTiers...)) {
			t.Fatal("publish discarded")
		}
		wantAvailable(t, s, 240, 3)
	})

	t.Run("partial tick", func(t *testing.T) {
		if !s.Publish(4, tierSet(generatedAt, 30, 60)) {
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
			s.Publish(gen, set)
		}
		wantReason(t, s, 60, ReasonPartialTick)
	})
}

func TestOvertakenTickDiscardsItsResult(t *testing.T) {
	clock := &testClock{}
	s := NewStore(testTiers, testInterval, clock.now)

	if !s.Publish(2, tierSet(0, testTiers...)) {
		t.Fatal("tick 2 discarded")
	}
	if s.Publish(1, tierSet(0, testTiers...)) {
		t.Error("tick 1 published over tick 2")
	}
	if s.Fail(1, errors.New("late failure")) {
		t.Error("tick 1's failure replaced tick 2")
	}
	if s.Publish(2, tierSet(0, testTiers...)) {
		t.Error("tick 2 published twice")
	}
	wantAvailable(t, s, 60, 2)

	// A newer failure does replace it, and an older success cannot undo
	// that.
	if !s.Fail(3, errors.New("boom")) {
		t.Fatal("tick 3's failure discarded")
	}
	if s.Publish(2, tierSet(0, testTiers...)) {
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
				s.Publish(gen, tierSet(int64(gen), testTiers...))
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
