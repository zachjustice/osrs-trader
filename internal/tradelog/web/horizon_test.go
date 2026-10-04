package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/clock"
	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/snapshot"
)

// A trade-horizon tier is the deadline an item was priced against, and two
// tiers are two different questions asked of the same market -- so a caller
// served the wrong one gets numbers that look right and answer something
// else. These tests pin which tier a request resolves to, and pin that an
// unconfigured tier is refused rather than snapped to a neighbour.
//
// fakeHooks deliberately scores every tier identically (it exists to
// exercise the server's tier bookkeeping), so these use their own hooks that
// give each tier a distinct item. That item id is the whole signal: it says
// which tier's cached set the response was actually allocated from.

// tierItems maps a tier (minutes) to the item id its scored set holds.
var tierItems = map[int]int64{30: 30_001, 60: 60_001, 240: 240_001, 480: 480_001}

// tierHooks scores a different item per tier, so a response's item id names
// the tier it came from.
type tierHooks struct{}

func (tierHooks) RunPipelineTiers(_ context.Context, tiers []int) (map[int]*snapshot.Snapshot, error) {
	out := make(map[int]*snapshot.Snapshot, len(tiers))
	for _, tier := range tiers {
		ev := makeEval(tierItems[tier], "Tier item", 18_000, 145, 149, 100)
		measured := []evaluate.PrefilterMeasurement{{ID: ev.Item.ID, Name: ev.Item.Name, Limit: ev.Item.Limit, Hours: []evaluate.HourMeasurement{{Fixed: true, Vol: 10000, EdgeFlow: 100000, NetMargin: 1}}}}
		out[tier] = snapshot.New(tier, int64(clock.Now()*1000), measured, []evaluate.Evaluation{ev})
	}
	return out, nil
}

// LiveRemaining reports room for every tier's one item, so a response that
// is empty means the tier resolved wrong -- never that allocation ran out.
func (tierHooks) LiveRemaining(ctx context.Context, _ *journal.UserJournal) (int64, int, LiveRemainingSummary, error) {
	return 50_000_000, 8, LiveRemainingSummary{RecentBuys: map[int64]int64{}}, nil
}

func (tierHooks) EvaluateItem(ctx context.Context, query string, horizonMinutes int) (*evaluate.Evaluation, error) {
	return nil, nil
}

// tieredServer is a ticked server over the shipped four-tier config, so
// every configured tier has a distinct cached set to be resolved to.
func tieredServer(t *testing.T) (*Server, *config.Config) {
	t.Helper()
	cfg := config.Default()
	cfg.MinProfitPerSlot = 0
	s := newTestServer(t, tierHooks{}, &cfg)
	if err := s.RunPipelineTick(context.Background()); err != nil {
		t.Fatalf("RunPipelineTick: %v", err)
	}
	return s, &cfg
}

func TestPipelineTickPublishesPerTierScoredSet(t *testing.T) {
	s, cfg := tieredServer(t)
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

// TestUnconfiguredHorizonIsRefusedNotSnapped is the rule that keeps a caller
// from being quietly answered under a window it did not ask for. 120 minutes
// sits between two shipped tiers, which is exactly when "snap to the nearest"
// looks harmless: the response would be well-formed, correctly priced, and
// about the wrong deadline.
func TestUnconfiguredHorizonIsRefusedNotSnapped(t *testing.T) {
	s, cfg := tieredServer(t)

	for _, path := range []string{
		"/api/quote/561?horizon=120",
		"/api/quote/561?horizon=notanumber",
	} {
		rr := httptest.NewRecorder()
		s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
		if rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("GET %s = %d, want 422: an unconfigured tier is never snapped to the nearest one\nbody: %s",
				path, rr.Code, rr.Body.String())
			continue
		}
		// The body names the tiers this server actually has, so drift between
		// the plugin's compiled-in constants and the operator's config is
		// readable here rather than showing up as a mispriced quote.
		if want := config.FormatTiers(cfg.TradeHorizonMinutes); !strings.Contains(rr.Body.String(), want) {
			t.Errorf("GET %s 422 body does not name the configured tiers (%s): %s", path, want, rr.Body.String())
		}
	}
}

// TestQuoteRequiresAnExplicitHorizon pins that /api/quote never falls back
// to a configured default tier: it prices one item on demand, and a quote
// priced under an unasked-for window is indistinguishable from a correct
// one at the call site, so an absent `horizon` is always a refusal there.
func TestQuoteRequiresAnExplicitHorizon(t *testing.T) {
	s, _ := tieredServer(t)

	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/quote/561", nil))
	if rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("GET /api/quote/561 with no horizon = %d, want 422\nbody: %s", rr.Code, rr.Body.String())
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
