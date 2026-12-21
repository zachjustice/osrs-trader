package web

// market.go is the one market dependency flip web keeps after the cutover
// to flip scorer (ADR 0021): GET /api/quote/{item_id} (quote_api.go) falls
// back to Market.EvaluateItem for an item the installed generation's
// Snapshot does not hold, with that item's Prefilter measurement from the
// same generation. Everything else the server knows about the market comes
// from the generations generations.go installs.

import (
	"context"

	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
)

// Market is the on-demand item path: cmd/flip implements it over one item's
// wiki fetch and model pass.
type Market interface {
	// EvaluateItem scores one item at tier on demand, with the same fetch
	// and model pass a scorer cycle runs for it but for that item alone, under
	// the global admission profile. It publishes nothing: the result belongs to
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
