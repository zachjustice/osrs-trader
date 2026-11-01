package web

// market.go is the production scheduler's tick: the shared,
// Account-free half of the pipeline, installing one generation per tick:
// a Market Snapshot per configured tier and every listed item's Prefilter
// measurement, and nothing else. It reads and writes no journal row --
// there is no owner to scope one to -- and holds no personal state, so the
// normal `flip web` process can run it for every Account at once.
// POST /api/recommendations (recommendations_api.go) is its reader, and
// GET /api/quote/{item_id} (quote_api.go) reads it too, falling back to
// Market.EvaluateItem for an item the Snapshot does not hold, with that
// item's Prefilter measurement from the same generation.

import (
	"context"

	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/snapshot"
)

// Market is the shared market pass a production scheduler tick runs. Cycle
// is exactly one market fetch, scored once per item at every tier in tiers
// under the global admission profile (cmd/flip implements it over
// fetchStage and snapshot.Score), returned whole as generation number: one
// Snapshot per requested tier and every listed item's Prefilter
// measurement, or the cause when the tick could not score at all. It must
// read no Account data; nothing it returns carries any.
type Market interface {
	Cycle(ctx context.Context, number uint64, tiers []int) snapshot.Generation

	// EvaluateItem scores one item at tier on demand, with the same fetch
	// and model pass a tick runs for it but for that item alone, under the
	// global admission profile. It publishes nothing: the result belongs to
	// the one request that asked, and no Snapshot or Prefilter set changes.
	// An item the market does not list is (nil, nil); an item that cannot be
	// scored right now (an upstream fetch failed) is an error. It must read
	// no Account data, and needs no market.db: the item's Prefilter
	// measurement is the current generation's (snapshot.View.Measurement).
	EvaluateItem(ctx context.Context, itemID int64, tier int) (*ItemScore, error)
}

// ItemScore is one on-demand evaluation: the global-profile Evaluation of one
// item and when it was scored, in Unix milliseconds.
type ItemScore struct {
	Evaluation evaluate.Evaluation
	ScoredAtMs int64
}

// RunMarketTick runs one shared market pass and installs its Generation
// whole -- the production scheduler's unit of work, exported so a test can
// drive a tick directly. A failed pass installs a failed generation, so
// every lookup answers unavailable until a later tick succeeds. Every
// install rotates the on-demand Quote cache (quote_evaluations.go), so no
// cached evaluation outlives the generation it was made in. A no-op without
// a Market.
func (s *Server) RunMarketTick(ctx context.Context) error {
	if s.market == nil || s.cfg == nil {
		return nil
	}
	s.mu.Lock()
	s.tickGen++
	gen := s.tickGen
	s.mu.Unlock()

	g := s.market.Cycle(ctx, gen, s.cfg.TradeHorizonMinutes)
	if s.snapshots.Install(g) {
		// The on-demand Quote results evaluated against the generation this
		// one replaces are dropped with it.
		s.quoteEvals.rotate(g.Number)
		s.recordTick(g)
	}
	return g.Err
}
