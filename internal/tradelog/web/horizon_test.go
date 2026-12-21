package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/clock"
	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/snapshot"
)

// A trade-horizon tier is the deadline an item was priced against, and two
// tiers are two different questions asked of the same market, so a Market
// Snapshot published for one tier must hold that tier's own scored set. The
// fake Market gives each tier a distinct item; that item id is the whole
// signal, saying which tier's set a Snapshot actually holds.

// tierItems maps a tier (minutes) to the item id its scored set holds.
var tierItems = map[int]int64{30: 30_001, 60: 60_001, 240: 240_001, 480: 480_001}

// tierMarket scores a different item per tier.
type tierMarket struct{}

func (tierMarket) Cycle(_ context.Context, number uint64, tiers []int) snapshot.Generation {
	snaps, err := tierMarket{}.scoreTiers(tiers)
	return cycleOf(number, snaps, nil, err)
}

func (tierMarket) scoreTiers(tiers []int) ([]*snapshot.Snapshot, error) {
	out := make([]*snapshot.Snapshot, 0, len(tiers))
	for _, tier := range tiers {
		ev := makeEval(tierItems[tier], "Tier item", 18_000, 145, 149, 100)
		measured := []evaluate.PrefilterMeasurement{{ID: ev.Item.ID, Name: ev.Item.Name, Limit: ev.Item.Limit, Hours: []evaluate.HourMeasurement{{Fixed: true, Vol: 10000, EdgeFlow: 100000, NetMargin: 1}}}}
		out = append(out, snapshot.New(tier, int64(clock.Now()*1000), measured, []evaluate.Evaluation{ev}))
	}
	return out, nil
}

func (tierMarket) EvaluateItem(context.Context, int64, int) (*ItemScore, error) { return nil, nil }

func TestMarketTickPublishesPerTierScoredSet(t *testing.T) {
	cfg := config.Default()
	cfg.MinProfitPerSlot = 0
	s := newTestServer(t, tierMarket{}, &cfg)
	if err := runCycle(t, s, tierMarket{}); err != nil {
		t.Fatalf("runCycle: %v", err)
	}
	for _, tier := range cfg.TradeHorizonMinutes {
		snap, err := s.snapshots.Lookup(tier)
		if err != nil {
			t.Fatal(err)
		}
		ev, ok := snap.Evaluation(tierItems[tier])
		if !ok || ev.Item.ID != tierItems[tier] {
			t.Errorf("tier %d missing its item", tier)
		}
	}
}

// TestSwaggerUIIsRouted pins that the generated specification is actually
// reachable on the server that serves the API it describes. docs_contract_test
// proves the checked-in artifacts are valid and aligned; only this proves a
// running server would hand them to anybody.
func TestSwaggerUIIsRouted(t *testing.T) {
	cfg := config.Default()
	s := newTestServer(t, nil, &cfg)

	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/swagger/index.html", nil))
	if rr.Code != http.StatusOK {
		t.Errorf("GET /swagger/index.html = %d, want 200 -- the spec must be browsable on the same process\nbody: %s",
			rr.Code, rr.Body.String())
	}
}
