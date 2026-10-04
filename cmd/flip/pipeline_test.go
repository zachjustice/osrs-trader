package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/series"
	"github.com/zachjustice/osrs-trader/internal/snapshot"
)

const (
	tickNow                 = 1_700_000_000.0
	freeItemID        int64 = 561
	membersItemID     int64 = 562
	blacklistedItemID int64 = 563
	thinItemID        int64 = 564
)

func limitOf(v int64) *int64 { return &v }
func priceOf(v float64) *float64 {
	return &v
}

// tickMapping is a market where a members item, a blacklisted item and a
// thin-margin item all clear every fixed gate: the global admission keeps
// them and the operator configuration below would not.
func tickMapping() ([]evaluate.MappingItem, map[int64]evaluate.OneHourSnapshot) {
	mapping := []evaluate.MappingItem{
		{ID: freeItemID, Name: "Free", Limit: limitOf(10_000)},
		{ID: membersItemID, Name: "Members", Limit: limitOf(10_000), Members: true},
		{ID: blacklistedItemID, Name: "Blacklisted", Limit: limitOf(10_000)},
		{ID: thinItemID, Name: "Thin", Limit: limitOf(10_000)},
	}
	oneHour := map[int64]evaluate.OneHourSnapshot{
		freeItemID:        {AvgHighPrice: priceOf(1200), AvgLowPrice: priceOf(1000), HighPriceVolume: 50_000, LowPriceVolume: 50_000},
		membersItemID:     {AvgHighPrice: priceOf(1300), AvgLowPrice: priceOf(1000), HighPriceVolume: 50_000, LowPriceVolume: 50_000},
		blacklistedItemID: {AvgHighPrice: priceOf(1250), AvgLowPrice: priceOf(1000), HighPriceVolume: 50_000, LowPriceVolume: 50_000},
		thinItemID:        {AvgHighPrice: priceOf(10_250), AvgLowPrice: priceOf(10_000), HighPriceVolume: 50_000, LowPriceVolume: 50_000},
	}
	return mapping, oneHour
}

func tickConfig() *config.Config {
	cfg := config.Default()
	cfg.Members = false
	cfg.BlacklistIDs = []int64{blacklistedItemID}
	cfg.MinNetMargin = 0.01
	cfg.MinProfitPerSlot = 0
	return &cfg
}

// syntheticSeries is a deterministic, two-sided market around mid with a
// spread wide enough to price: enough 5-minute history for Evaluate to
// compute every fact, so the equivalence test compares real Quotes rather
// than a table of identical rejections.
func syntheticSeries(seed int64, mid float64) snapshot.Series {
	const n = 7 * 24 * 12
	rng := rand.New(rand.NewSource(seed))
	bid := make([]float64, n)
	ask := make([]float64, n)
	bidVol := make([]float64, n)
	askVol := make([]float64, n)
	price := mid
	for i := 0; i < n; i++ {
		price += (mid - price) * 0.05
		price += rng.NormFloat64() * mid * 0.004
		half := mid * (0.03 + 0.01*rng.Float64())
		bid[i] = math.Round(price - half)
		ask[i] = math.Round(price + half)
		bidVol[i] = float64(200 + rng.Intn(400))
		askVol[i] = float64(200 + rng.Intn(400))
	}
	start := int64(tickNow) - n*300
	s5m := series.New(start, 300, bid, ask, bidVol, askVol)
	return snapshot.Series{S5m: s5m, S1h: s5m.To1h()}
}

func tickInputs(t *testing.T) *snapshot.Inputs {
	t.Helper()
	mapping, oneHour := tickMapping()
	in := &snapshot.Inputs{
		Now:          tickNow,
		Measurements: evaluate.MeasurePrefilter(mapping, oneHour, nil),
		Series:       map[int64]snapshot.Series{},
		Latest:       map[int64]evaluate.Latest{},
	}
	if len(in.Measurements) != len(mapping) {
		t.Fatalf("global admission measured %d of %d items; the fixture no longer clears the fixed gates", len(in.Measurements), len(mapping))
	}
	for i, m := range in.Measurements {
		in.Series[m.ID] = syntheticSeries(int64(i+1), map[int64]float64{
			freeItemID: 1100, membersItemID: 1150, blacklistedItemID: 1125, thinItemID: 10_125,
		}[m.ID])
		hi, lo, ts := int64(1150), int64(1050), int64(tickNow-60)
		in.Latest[m.ID] = evaluate.Latest{High: &hi, Low: &lo, HighTS: &ts, LowTS: &ts}
	}
	return in
}

type scoreKey struct {
	item     int64
	horizonH float64
}

// TestTickFetchesOnceAndScoresEachItemOncePerTier is the scheduler tick's
// cost contract: one market fetch, one model pass per item per tier, and
// both the Market Snapshot and the live shortlist come out of that pass.
func TestTickFetchesOnceAndScoresEachItemOncePerTier(t *testing.T) {
	cfg := tickConfig()
	in := tickInputs(t)

	fetches := 0
	scores := map[scoreKey]int{}
	hooks := &localWebHooks{
		cfg: cfg,
		fetch: func(context.Context) (*snapshot.Inputs, error) {
			fetches++
			return in, nil
		},
		score: func(item evaluate.ItemMeta, s5m, s1h series.MarketSeries, latest *evaluate.Latest, c *config.Config, now float64) evaluate.Evaluation {
			scores[scoreKey{item.ID, c.HorizonHours}]++
			return evaluate.EvaluateGlobal(item, s5m, s1h, latest, c, now)
		},
	}

	scored, err := hooks.RunPipelineTiers(context.Background(), 50_000_000, 8, map[int64]int64{}, cfg.TradeHorizonMinutes)
	if err != nil {
		t.Fatalf("RunPipelineTiers: %v", err)
	}
	if fetches != 1 {
		t.Errorf("market fetches per tick = %d, want 1", fetches)
	}
	if want := len(in.Measurements) * len(cfg.TradeHorizonMinutes); len(scores) != want {
		t.Errorf("scored %d (item, tier) pairs, want %d", len(scores), want)
	}
	for k, n := range scores {
		if n != 1 {
			t.Errorf("item %d at %vh scored %d times, want once", k.item, k.horizonH, n)
		}
	}

	for _, tier := range cfg.TradeHorizonMinutes {
		ts, ok := scored[tier]
		if !ok || ts.Snapshot == nil {
			t.Fatalf("tier %d: no Market Snapshot", tier)
		}
		if ts.Snapshot.Tier() != tier || ts.Snapshot.GeneratedAtMs() != int64(tickNow*1000) {
			t.Errorf("tier %d: snapshot tier %d generated %d", tier, ts.Snapshot.Tier(), ts.Snapshot.GeneratedAtMs())
		}
		// Global admission: every item is in the shared Snapshot, including
		// the members and blacklisted items the operator's own profile
		// excludes from its shortlist.
		for _, id := range []int64{freeItemID, membersItemID, blacklistedItemID, thinItemID} {
			if _, ok := ts.Snapshot.Evaluation(id); !ok {
				t.Errorf("tier %d: snapshot is missing item %d", tier, id)
			}
		}
		for _, ev := range ts.Evaluated {
			if ev.Item.ID != freeItemID {
				t.Errorf("tier %d: live shortlist evaluated item %d, which the operator profile excludes", tier, ev.Item.ID)
			}
		}
	}
}

// TestTickShortlistMatchesDirectEvaluation pins that deriving the live
// shortlist from the Market Snapshot changes nothing: the evaluated set and
// the allocated picks are exactly what the Prefilter and Evaluate under the
// operator configuration produce from the same fetch.
func TestTickShortlistMatchesDirectEvaluation(t *testing.T) {
	in := tickInputs(t)
	mapping, oneHour := tickMapping()
	for name, edit := range map[string]func(*config.Config){
		"exclusive":  func(*config.Config) {},
		"permissive": func(c *config.Config) { c.Members = true; c.BlacklistIDs = nil; c.MinNetMargin = 0 },
		"profit floor": func(c *config.Config) {
			c.Members = true
			c.MinProfitPerSlot = 20_000
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := tickConfig()
			edit(cfg)
			recentBuys := map[int64]int64{freeItemID: 1_000}
			scored, err := scoreTiers(in, cfg, evaluate.EvaluateGlobal, 2_000_000, 3, recentBuys, cfg.TradeHorizonMinutes)
			if err != nil {
				t.Fatalf("scoreTiers: %v", err)
			}
			candidates, err := evaluate.Prefilter(mapping, oneHour, cfg, nil, tickNow)
			if err != nil {
				t.Fatalf("Prefilter: %v", err)
			}
			passedAny := false
			for _, tier := range cfg.TradeHorizonMinutes {
				tierCfg, _ := cfg.TierConfig(tier)
				var want, passed []evaluate.Evaluation
				for _, c := range candidates {
					sp := in.Series[c.ID]
					live := in.Latest[c.ID]
					ev := evaluate.Evaluate(evaluate.ItemMeta{ID: c.ID, Name: c.Name, Limit: c.Limit, Members: c.Members},
						sp.S5m, sp.S1h, &live, tierCfg, in.Now)
					want = append(want, ev)
					if ev.Rejected() == nil {
						passed = append(passed, ev)
					}
				}
				wantPicks := evaluate.AllocateLive(passed, tierCfg, evaluate.ConfigProfile(tierCfg), 2_000_000, 3, recentBuys)
				got := scored[tier]
				if !reflect.DeepEqual(got.Evaluated, want) {
					t.Errorf("tier %d evaluated set differs:\n got %s\nwant %s", tier, summarize(got.Evaluated), summarize(want))
				}
				if !reflect.DeepEqual(got.Picks, wantPicks) {
					t.Errorf("tier %d picks differ:\n got %+v\nwant %+v", tier, got.Picks, wantPicks)
				}
				passedAny = passedAny || len(passed) > 0
			}
			if name != "profit floor" && !passedAny {
				t.Error("no item passed at any tier; the fixture no longer exercises allocation")
			}
		})
	}
}

func summarize(evs []evaluate.Evaluation) string {
	out := ""
	for _, ev := range evs {
		rejected := "pass"
		if r := ev.Rejected(); r != nil {
			rejected = *r
		}
		out += fmt.Sprintf("[%d %s] ", ev.Item.ID, rejected)
	}
	return out
}

// TestProductionTickFetchesOnceAndScoresEachItemOncePerTier is the
// production scheduler's cost contract (issue #158): the shared market pass
// behind POST /api/recommendations is one market fetch and one model pass
// per item per tier, and every tier's Market Snapshot comes out of it
// under the global admission profile.
func TestProductionTickFetchesOnceAndScoresEachItemOncePerTier(t *testing.T) {
	cfg := tickConfig()
	in := tickInputs(t)
	fetches := 0
	scores := map[scoreKey]int{}
	market := &marketScorer{
		cfg: cfg,
		fetch: func(context.Context) (*snapshot.Inputs, error) {
			fetches++
			return in, nil
		},
		score: func(item evaluate.ItemMeta, s5m, s1h series.MarketSeries, latest *evaluate.Latest, c *config.Config, now float64) evaluate.Evaluation {
			scores[scoreKey{item.ID, c.HorizonHours}]++
			return evaluate.EvaluateGlobal(item, s5m, s1h, latest, c, now)
		},
	}

	snaps, err := market.ScoreTiers(context.Background(), cfg.TradeHorizonMinutes)
	if err != nil {
		t.Fatalf("ScoreTiers: %v", err)
	}
	if fetches != 1 {
		t.Errorf("market fetches per tick = %d, want 1", fetches)
	}
	if want := len(in.Measurements) * len(cfg.TradeHorizonMinutes); len(scores) != want {
		t.Errorf("scored %d (item, tier) pairs, want %d", len(scores), want)
	}
	for k, n := range scores {
		if n != 1 {
			t.Errorf("item %d at %vh scored %d times, want once", k.item, k.horizonH, n)
		}
	}
	if len(snaps) != len(cfg.TradeHorizonMinutes) {
		t.Fatalf("snapshots = %d, want one per tier", len(snaps))
	}
	for i, tier := range cfg.TradeHorizonMinutes {
		snap := snaps[i]
		if snap.Tier() != tier || snap.GeneratedAtMs() != int64(tickNow*1000) {
			t.Errorf("snapshot %d: tier %d generated %d", i, snap.Tier(), snap.GeneratedAtMs())
		}
		for _, id := range []int64{freeItemID, membersItemID, blacklistedItemID, thinItemID} {
			if _, ok := snap.Evaluation(id); !ok {
				t.Errorf("tier %d: snapshot is missing item %d the global admission keeps", tier, id)
			}
		}
	}

	boom := errors.New("wiki unreachable")
	failing := &marketScorer{cfg: cfg, fetch: func(context.Context) (*snapshot.Inputs, error) { return nil, boom }}
	if _, err := failing.ScoreTiers(context.Background(), cfg.TradeHorizonMinutes); !errors.Is(err, boom) {
		t.Errorf("a failed fetch = %v, want it reported", err)
	}

	// fetchStage keeps a per-item Wiki failure out of Inputs so the localhost
	// compatibility scheduler can refresh the remainder of its legacy
	// shortlist. Production must reject those partial inputs before it scores
	// or publishes a shared Snapshot.
	partial := tickInputs(t)
	delete(partial.Series, freeItemID)
	partialScores := 0
	partialMarket := &marketScorer{
		cfg:   cfg,
		fetch: func(context.Context) (*snapshot.Inputs, error) { return partial, nil },
		score: func(item evaluate.ItemMeta, s5m, s1h series.MarketSeries, latest *evaluate.Latest, c *config.Config, now float64) evaluate.Evaluation {
			partialScores++
			return evaluate.EvaluateGlobal(item, s5m, s1h, latest, c, now)
		},
	}
	if _, err := partialMarket.ScoreTiers(context.Background(), cfg.TradeHorizonMinutes); err == nil {
		t.Error("partial market inputs scored successfully, want an incomplete-timeseries failure")
	}
	if partialScores != 0 {
		t.Errorf("partial market inputs scored %d items, want production to fail before scoring", partialScores)
	}
}

// TestProductionEvaluateItemScoresOneItemWithoutTheTickPipeline is issue
// #161's on-demand contract: one item's own fetch and one model pass under
// the global profile and the tier's windows, returning the Prefilter evidence
// an Account's checks read, and nothing else -- no tick fetch, no other
// item, no published Snapshot.
func TestProductionEvaluateItemScoresOneItemWithoutTheTickPipeline(t *testing.T) {
	cfg := tickConfig()
	in := tickInputs(t)
	mapping, oneHour := tickMapping()
	var item evaluate.MappingItem
	for _, m := range mapping {
		if m.ID == freeItemID {
			item = m
		}
	}
	fetched := []int64{}
	scores := 0
	market := &marketScorer{
		cfg: cfg,
		fetch: func(context.Context) (*snapshot.Inputs, error) {
			t.Error("EvaluateItem ran the tick's market fetch")
			return nil, nil
		},
		fetchItem: func(_ context.Context, id int64) (*itemInputs, error) {
			fetched = append(fetched, id)
			if id != freeItemID {
				return nil, nil
			}
			return &itemInputs{
				Item: item, OneHour: oneHour, Series: in.Series[id], Latest: in.Latest[id], Now: tickNow,
			}, nil
		},
		score: func(meta evaluate.ItemMeta, s5m, s1h series.MarketSeries, latest *evaluate.Latest, c *config.Config, now float64) evaluate.Evaluation {
			scores++
			if c.Members != true || c.MinProfitPerSlot != 0 || c.AvailableGold != 0 || len(c.BlacklistIDs) != 0 {
				t.Errorf("scored under a config carrying trading values: %+v", c)
			}
			return evaluate.EvaluateGlobal(meta, s5m, s1h, latest, c, now)
		},
	}
	tier := cfg.TradeHorizonMinutes[0]

	got, err := market.EvaluateItem(context.Background(), freeItemID, tier)
	if err != nil || got == nil {
		t.Fatalf("EvaluateItem = %v, %v", got, err)
	}
	if got.Evaluation.Item.ID != freeItemID || got.Evaluation.Best == nil || got.ScoredAtMs != int64(tickNow*1000) {
		t.Errorf("evaluation = %+v scored at %d", got.Evaluation, got.ScoredAtMs)
	}
	if got.Measurement.ID != freeItemID || got.Measurement.Limit != 10_000 || len(got.Measurement.Hours) == 0 {
		t.Errorf("measurement = %+v, want the item's own retained evidence", got.Measurement)
	}
	if scores != 1 || len(fetched) != 1 {
		t.Errorf("scored %d times over %d item fetches, want exactly one of each", scores, len(fetched))
	}

	// The same pass the tick runs: its Snapshot's own evaluation is identical.
	snap, err := snapshot.Score(*in, cfg, tier, evaluate.EvaluateGlobal)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := snap.Evaluation(freeItemID)
	if canonicalEval(got.Evaluation) != canonicalEval(want) {
		t.Errorf("on-demand evaluation differs from the Snapshot's own:\n got %s\nwant %s", canonicalEval(got.Evaluation), canonicalEval(want))
	}

	if unknown, err := market.EvaluateItem(context.Background(), 999_999, tier); unknown != nil || err != nil {
		t.Errorf("unlisted item = %v, %v, want (nil, nil)", unknown, err)
	}
	boom := errors.New("timeseries unreachable")
	broken := &marketScorer{cfg: cfg, fetchItem: func(context.Context, int64) (*itemInputs, error) { return nil, boom }}
	if _, err := broken.EvaluateItem(context.Background(), freeItemID, tier); !errors.Is(err, boom) {
		t.Errorf("a failed item fetch = %v, want it reported", err)
	}
	if _, err := market.EvaluateItem(context.Background(), freeItemID, 7); err == nil {
		t.Error("an unconfigured tier scored, want an error")
	}
}

// Mapping is authoritative for existence even when a bulk price endpoint
// happens to fail during an on-demand lookup.
func TestFetchItemStageUnknownItemIgnoresUnrelatedPriceFailure(t *testing.T) {
	for _, failed := range []string{"/latest", "/1h"} {
		t.Run(failed, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == failed {
					http.Error(w, "unavailable", http.StatusInternalServerError)
					return
				}
				switch r.URL.Path {
				case "/mapping":
					w.Write([]byte(`[]`))
				case "/latest", "/1h":
					w.Write([]byte(`{"data":{}}`))
				default:
					t.Errorf("unexpected fetch %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			t.Setenv("FLIP_API_BASE", server.URL)
			cfg := tickConfig()
			cfg.CacheDir = t.TempDir()
			got, err := fetchItemStage(context.Background(), cfg, 999_999)
			if got != nil || err != nil {
				t.Errorf("unknown item with %s unavailable = %v, %v, want (nil, nil)", failed, got, err)
			}
		})
	}
}

func canonicalEval(ev evaluate.Evaluation) string {
	b, err := json.Marshal(ev)
	if err != nil {
		panic(err)
	}
	return string(b)
}
