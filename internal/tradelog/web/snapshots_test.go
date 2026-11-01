package web

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/internal/clock"
	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/snapshot"
)

// snapshotMarket is a Market that publishes a Market Snapshot per tier.
// Each ScoreTiers call stamps every tier's Snapshot with the same score time,
// one millisecond later than the previous call's, so a reader that saw tiers
// from two ticks would see two different times.
type snapshotMarket struct {
	calls   atomic.Int64
	baseMs  int64
	fail    atomic.Pointer[error]
	skipped int // a tier this market produces no Snapshot for; 0 for none
}

// cycleOf is a test Market's generation number: snapshots, or err when the
// cycle failed, and the listed items' measurements, stamped as a cycle that
// ran just now.
func cycleOf(number uint64, snapshots []*snapshot.Snapshot, listed []evaluate.PrefilterMeasurement, err error) snapshot.Generation {
	now := time.Now().UnixMilli()
	return snapshot.Generation{Number: number, StartedAtMs: now, CompletedAtMs: now, Snapshots: snapshots, Err: err, Listed: listed}
}

func (m *snapshotMarket) Cycle(_ context.Context, number uint64, tiers []int) snapshot.Generation {
	snaps, err := m.scoreTiers(tiers)
	return cycleOf(number, snaps, nil, err)
}

func (m *snapshotMarket) scoreTiers(tiers []int) ([]*snapshot.Snapshot, error) {
	if err := m.fail.Load(); err != nil {
		return nil, *err
	}
	at := m.baseMs + m.calls.Add(1)
	ev := makeEval(561, "Nature rune", 18000, 145, 149, 100)
	out := make([]*snapshot.Snapshot, len(tiers))
	for i, tier := range tiers {
		if tier != m.skipped {
			out[i] = snapshot.New(tier, at, nil, []evaluate.Evaluation{ev})
		}
	}
	return out, nil
}

func (m *snapshotMarket) EvaluateItem(context.Context, int64, int) (*ItemScore, error) {
	return nil, nil
}

func lookupReason(t *testing.T, s *Server, tier int) snapshot.Reason {
	t.Helper()
	_, err := s.snapshots.Lookup(tier)
	var unavailable *snapshot.UnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("Lookup(%d) = %v, want unavailable", tier, err)
	}
	return unavailable.Reason
}

func TestTickPublishesMarketSnapshotForEveryTier(t *testing.T) {
	cfg := config.Default()
	market := &snapshotMarket{baseMs: int64(clock.Now() * 1000)}
	s := newTestServer(t, market, &cfg)

	if got := lookupReason(t, s, 30); got != snapshot.ReasonNotReady {
		t.Fatalf("before the first tick: %s, want %s", got, snapshot.ReasonNotReady)
	}
	if err := s.RunMarketTick(context.Background()); err != nil {
		t.Fatalf("RunMarketTick: %v", err)
	}

	view := s.snapshots.View()
	for _, tier := range cfg.TradeHorizonMinutes {
		snap, err := view.Lookup(tier)
		if err != nil {
			t.Fatalf("tier %d: %v", tier, err)
		}
		if snap.Tier() != tier || snap.Generation() != view.Generation() || snap.Len() != 1 {
			t.Errorf("tier %d: got tier %d generation %d (view %d) len %d",
				tier, snap.Tier(), snap.Generation(), view.Generation(), snap.Len())
		}
	}
	if got := lookupReason(t, s, 15); got != snapshot.ReasonMissingTier {
		t.Errorf("unconfigured tier: %s, want %s", got, snapshot.ReasonMissingTier)
	}
	boom := errors.New("wiki unreachable")
	market.fail.Store(&boom)
	if err := s.RunMarketTick(context.Background()); !errors.Is(err, boom) {
		t.Fatalf("failing tick returned %v", err)
	}
	if got := lookupReason(t, s, 30); got != snapshot.ReasonSchedulerError {
		t.Errorf("after a failed tick: %s, want %s", got, snapshot.ReasonSchedulerError)
	}

}

func TestTickMissingAnySnapshotIsPartial(t *testing.T) {
	cfg := config.Default()
	s := newTestServer(t, &snapshotMarket{baseMs: int64(clock.Now() * 1000), skipped: 240}, &cfg)
	if err := s.RunMarketTick(context.Background()); err != nil {
		t.Fatalf("RunMarketTick: %v", err)
	}
	for _, tier := range cfg.TradeHorizonMinutes {
		if got := lookupReason(t, s, tier); got != snapshot.ReasonPartialTick {
			t.Errorf("tier %d: %s, want %s", tier, got, snapshot.ReasonPartialTick)
		}
	}
}

// TestTickPublicationRacingReadersNeverMixesGenerations drives overlapping
// scheduler ticks while readers look up every tier through one View.
func TestTickPublicationRacingReadersNeverMixesGenerations(t *testing.T) {
	cfg := config.Default()
	s := newTestServer(t, &snapshotMarket{baseMs: int64(clock.Now() * 1000)}, &cfg)

	var stop atomic.Bool
	var readers sync.WaitGroup
	for r := 0; r < 4; r++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for !stop.Load() {
				view := s.snapshots.View()
				if view.Generation() == 0 {
					continue
				}
				var at int64
				for i, tier := range cfg.TradeHorizonMinutes {
					snap, err := view.Lookup(tier)
					if err != nil {
						t.Errorf("generation %d tier %d: %v", view.Generation(), tier, err)
						return
					}
					if snap.Generation() != view.Generation() || (i > 0 && snap.GeneratedAtMs() != at) {
						t.Errorf("view of generation %d mixed tiers: tier %d is generation %d generated %d (first tier %d)",
							view.Generation(), tier, snap.Generation(), snap.GeneratedAtMs(), at)
						return
					}
					at = snap.GeneratedAtMs()
				}
			}
		}()
	}

	var ticks sync.WaitGroup
	for w := 0; w < 4; w++ {
		ticks.Add(1)
		go func() {
			defer ticks.Done()
			for i := 0; i < 15; i++ {
				if err := s.RunMarketTick(context.Background()); err != nil {
					t.Errorf("RunMarketTick: %v", err)
				}
			}
		}()
	}
	ticks.Wait()
	stop.Store(true)
	readers.Wait()

	s.mu.Lock()
	last := s.tickGen
	s.mu.Unlock()
	if got := s.snapshots.View().Generation(); got != last {
		t.Errorf("published generation %d, want the last tick's %d", got, last)
	}
}
