package web

// market.go is the production scheduler's tick (issue #158): the shared,
// Account-free half of the pipeline, publishing one Market Snapshot per
// configured tier and nothing else. It reads and writes no journal row --
// there is no owner to scope one to -- and holds no personal state, so the
// normal `flip web` process can run it for every Account at once.
// POST /api/recommendations (recommendations_api.go) is its reader, and
// GET /api/quote/{item_id} (quote_api.go) reads it too, falling back to
// Market.EvaluateItem for an item the Snapshot does not hold.
//
// The loopback compatibility adapter keeps its own legacy tick
// (RunPipelineTick, shortlist.go) until issue #157 moves it here too.

import (
	"context"

	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/snapshot"
)

// Market is the shared market pass a production scheduler tick runs:
// exactly one market fetch, scored once per item at every tier in tiers
// under the global admission profile (cmd/flip implements it over
// fetchStage and snapshot.Score). It returns one Snapshot per requested
// tier, or an error when the tick could not score at all. It must read no
// Account data; nothing it returns carries any.
type Market interface {
	ScoreTiers(ctx context.Context, tiers []int) ([]*snapshot.Snapshot, error)

	// EvaluateItem scores one item at tier on demand, with the same fetch
	// and model pass a tick runs for it but for that item alone, under the
	// global admission profile. It publishes nothing: the result belongs to
	// the one request that asked, and no Snapshot or Prefilter set changes.
	// An item the market does not list is (nil, nil); an item that cannot be
	// scored right now (an upstream fetch failed) is an error. It must read
	// no Account data.
	EvaluateItem(ctx context.Context, itemID int64, tier int) (*ItemScore, error)
}

// ItemScore is one on-demand evaluation: the global-profile Evaluation of one
// item, the Prefilter evidence an Account's own admission checks read
// (evaluate.MeasureItem), and when it was scored, in Unix milliseconds.
type ItemScore struct {
	Evaluation  evaluate.Evaluation
	Measurement evaluate.PrefilterMeasurement
	ScoredAtMs  int64
}

// RunMarketTick runs one shared market pass and publishes its snapshots as
// the next generation -- the production scheduler's unit of work, exported
// so a test can drive a tick directly. A failed pass is published as a
// failed generation (snapshot.Store.Fail), so every lookup answers
// unavailable until a later tick succeeds. Either way the tick rotates the
// on-demand Quote cache (quote_evaluations.go), so no cached evaluation
// outlives the generation it was made in. A no-op without a Market.
func (s *Server) RunMarketTick(ctx context.Context) error {
	if s.market == nil || s.cfg == nil {
		return nil
	}
	s.mu.Lock()
	s.tickGen++
	gen := s.tickGen
	s.mu.Unlock()

	// Whatever this tick installs, the on-demand Quote results evaluated
	// against the generation it replaces are dropped with it.
	defer s.quoteEvals.rotate(gen)
	snaps, err := s.market.ScoreTiers(ctx, s.cfg.TradeHorizonMinutes)
	if err != nil {
		s.snapshots.Fail(gen, err)
		return err
	}
	s.snapshots.Publish(gen, snaps)
	return nil
}
