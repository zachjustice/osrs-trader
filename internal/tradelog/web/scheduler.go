package web

// scheduler.go is the background tick loop that refreshes the shared Market
// Snapshots (market.go). It reads and writes no journal row.

import (
	"context"
	"time"

	"github.com/zachjustice/osrs-trader/internal/clock"
)

// -- background scheduler ---------------------------------------------------

// MarketSnapshotIntervalSeconds is the shared Market Snapshot refresh cadence
// (Config.MarketInterval's default). A request reads current Portfolio values
// and allocates on demand.
const MarketSnapshotIntervalSeconds = 300

// snapshotClockMs is the clock Market Snapshot freshness is judged by, in
// Unix milliseconds: clock.Now, the same FLIP_NOW-controlled clock every
// other scheduler time comes from.
func snapshotClockMs() int64 { return int64(clock.Now() * 1000) }

// StartScheduler launches the background tick loop and returns a stop
// function the caller must invoke on shutdown; calling it more than once
// without stopping the previous loop leaks a goroutine. The loop runs
// RunMarketTick, which publishes shared Market Snapshots and touches no
// journal. Without a Market it is a no-op.
func (s *Server) StartScheduler(ctx context.Context) (stop func()) {
	if s.market == nil {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.schedulerLoop(ctx, s.RunMarketTick)
	}()
	return func() {
		cancel()
		<-done
	}
}

func (s *Server) schedulerLoop(ctx context.Context, tick func(context.Context) error) {
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		if err := tick(ctx); err != nil && ctx.Err() == nil {
			// A failed tick (wiki API hiccup, etc) must not kill the loop --
			// the next tick tries again. Until then the snapshots answer
			// unavailable.
			s.logger.Printf("flip web: scheduler tick failed: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
