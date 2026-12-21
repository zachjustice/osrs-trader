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
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
	"github.com/zachjustice/quality-flipping-algorithm/internal/snapshot"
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
		Listed:       listedOf(mapping, oneHour),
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

// listedOf is every mapping item's Prefilter measurement with no stored
// history, as fetchStage measures it.
func listedOf(mapping []evaluate.MappingItem, oneHour map[int64]evaluate.OneHourSnapshot) []evaluate.PrefilterMeasurement {
	listed := make([]evaluate.PrefilterMeasurement, len(mapping))
	for i, item := range mapping {
		listed[i] = evaluate.MeasureItem(item, nil, oneHour)
	}
	return listed
}

type scoreKey struct {
	item     int64
	horizonH float64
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
			scored := map[int]*snapshot.Snapshot{}
			for _, tier := range cfg.TradeHorizonMinutes {
				snap, err := snapshot.Score(*in, cfg, tier, evaluate.EvaluateGlobal)
				if err != nil {
					t.Fatalf("snapshot.Score(%d): %v", tier, err)
				}
				scored[tier] = snap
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
				got := scored[tier].ForProfile(evaluate.ConfigProfile(tierCfg))
				if !reflect.DeepEqual(got, want) {
					t.Errorf("tier %d evaluated set differs:\n got %s\nwant %s", tier, summarize(got), summarize(want))
				}
				var gotPassed []evaluate.Evaluation
				for _, ev := range got {
					if ev.Rejected() == nil {
						gotPassed = append(gotPassed, ev)
					}
				}
				gotPicks := evaluate.AllocateLive(gotPassed, tierCfg, evaluate.ConfigProfile(tierCfg), 2_000_000, 3, recentBuys)
				if !reflect.DeepEqual(gotPicks, wantPicks) {
					t.Errorf("tier %d picks differ", tier)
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
// production scheduler's cost contract: the shared market pass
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

	g := market.Cycle(context.Background(), 7, cfg.TradeHorizonMinutes)
	if g.Err != nil {
		t.Fatalf("Cycle: %v", g.Err)
	}
	if g.Number != 7 || g.StartedAtMs == 0 || g.CompletedAtMs < g.StartedAtMs {
		t.Errorf("generation %d ran %d..%d, want number 7 and its own start and completion", g.Number, g.StartedAtMs, g.CompletedAtMs)
	}
	if !reflect.DeepEqual(g.Listed, in.Listed) {
		t.Errorf("generation listed %d measurements, want the fetch's %d", len(g.Listed), len(in.Listed))
	}
	snaps := g.Snapshots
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
	if g := failing.Cycle(context.Background(), 8, cfg.TradeHorizonMinutes); !errors.Is(g.Err, boom) || g.Snapshots != nil || g.Number != 8 {
		t.Errorf("a failed fetch = generation %d %v with %d snapshots, want its cause and none", g.Number, g.Err, len(g.Snapshots))
	}

	// fetchStage keeps a per-item Wiki failure out of Inputs. The scheduler
	// must reject those partial inputs before it scores or publishes a shared
	// Snapshot.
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
	if g := partialMarket.Cycle(context.Background(), 9, cfg.TradeHorizonMinutes); g.Err == nil {
		t.Error("partial market inputs scored successfully, want an incomplete-timeseries failure")
	}
	if partialScores != 0 {
		t.Errorf("partial market inputs scored %d items, want production to fail before scoring", partialScores)
	}
}

// TestProductionEvaluateItemScoresOneItemWithoutTheTickPipeline is the
// on-demand contract: one item's own fetch and one model pass under
// the global profile and the tier's windows, and nothing else -- no tick
// fetch, no other item, no published Snapshot.
func TestProductionEvaluateItemScoresOneItemWithoutTheTickPipeline(t *testing.T) {
	cfg := tickConfig()
	in := tickInputs(t)
	mapping, _ := tickMapping()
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
			return &itemInputs{Item: item, Series: in.Series[id], Latest: in.Latest[id], Now: tickNow}, nil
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
	for _, failed := range []string{"/latest"} {
		t.Run(failed, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// A body that is not a {"data": ...} object fails on the
				// first attempt, where an HTTP error would sit through the wiki
				// client's retry backoff. fetchItemStage treats every price
				// error alike; the client's retries are internal/wiki's to test.
				if r.URL.Path == failed {
					w.Write([]byte(`[]`))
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
				t.Errorf("unknown item with %s failing = %v, %v, want (nil, nil)", failed, got, err)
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

// TestProductionTickLogsEachStage is the scheduler's own measurement: every
// tick, scored or failed, logs one line naming how long each stage took, so
// a slow cycle on the host says what it waited on (#456).
func TestProductionTickLogsEachStage(t *testing.T) {
	cfg := tickConfig()
	in := tickInputs(t)
	var lines []string
	logf := func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	market := &marketScorer{cfg: cfg, logf: logf, fetch: func(context.Context) (*snapshot.Inputs, error) { return in, nil }}
	if g := market.Cycle(context.Background(), 1, cfg.TradeHorizonMinutes); g.Err != nil {
		t.Fatalf("Cycle: %v", g.Err)
	}
	if len(lines) != 1 {
		t.Fatalf("logged %d lines for one tick, want 1: %q", len(lines), lines)
	}
	want := []string{"market pass scored in ", ": fetch "}
	for _, tier := range cfg.TradeHorizonMinutes {
		want = append(want, fmt.Sprintf(", score %dm ", tier))
	}
	for _, w := range want {
		if !strings.Contains(lines[0], w) {
			t.Errorf("tick line %q does not contain %q", lines[0], w)
		}
	}

	lines = nil
	failing := &marketScorer{cfg: cfg, logf: logf, fetch: func(context.Context) (*snapshot.Inputs, error) {
		return nil, errors.New("wiki unreachable")
	}}
	if g := failing.Cycle(context.Background(), 2, cfg.TradeHorizonMinutes); g.Err == nil {
		t.Fatal("a failed fetch scored")
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "market pass failed in ") || strings.Contains(lines[0], "score ") {
		t.Errorf("failed tick logged %q, want one failed line with no score stage", lines)
	}
}

// fakeMarketWiki serves /mapping, /latest, /1h and empty timeseries for
// mapping, with oneHour as the /1h snapshot.
func fakeMarketWiki(t *testing.T, mapping []evaluate.MappingItem, oneHour map[int64]evaluate.OneHourSnapshot) *httptest.Server {
	t.Helper()
	type row struct {
		ID      int64  `json:"id"`
		Name    string `json:"name"`
		Limit   *int64 `json:"limit"`
		Members bool   `json:"members"`
	}
	rows := make([]row, len(mapping))
	for i, m := range mapping {
		rows[i] = row{m.ID, m.Name, m.Limit, m.Members}
	}
	type hour struct {
		AvgHighPrice    *float64 `json:"avgHighPrice"`
		AvgLowPrice     *float64 `json:"avgLowPrice"`
		HighPriceVolume float64  `json:"highPriceVolume"`
		LowPriceVolume  float64  `json:"lowPriceVolume"`
	}
	hours := map[string]hour{}
	for id, h := range oneHour {
		hours[fmt.Sprint(id)] = hour{h.AvgHighPrice, h.AvgLowPrice, h.HighPriceVolume, h.LowPriceVolume}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body any
		switch r.URL.Path {
		case "/mapping":
			body = rows
		case "/latest":
			body = map[string]any{"data": map[string]any{}}
		case "/1h":
			body = map[string]any{"data": hours}
		case "/timeseries":
			body = map[string]any{"data": []any{}}
		default:
			t.Errorf("unexpected fetch %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// A cycle measures every item /mapping lists, not only the ones the global
// Prefilter admits, so an on-demand Quote of any listed item finds its
// evidence in the generation: here an item outside the /1h snapshot and an
// item with a zero buy limit, neither of which the Prefilter admits.
func TestFetchStageMeasuresEveryListedItem(t *testing.T) {
	mapping, oneHour := tickMapping()
	mapping = append(mapping,
		evaluate.MappingItem{ID: 565, Name: "Unpriced", Limit: limitOf(100)},
		evaluate.MappingItem{ID: 566, Name: "Zero limit", Limit: limitOf(0)},
	)
	oneHour[566] = oneHour[freeItemID]
	t.Setenv("FLIP_API_BASE", fakeMarketWiki(t, mapping, oneHour).URL)
	cfg := tickConfig()
	cfg.CacheDir = t.TempDir()
	cfg.DBPath = filepath.Join(t.TempDir(), "market.db")

	in, err := fetchStage(context.Background(), cfg, nil)
	if err != nil {
		t.Fatalf("fetchStage: %v", err)
	}
	if len(in.Measurements) != 4 {
		t.Errorf("admitted %d items, want the 4 the global Prefilter keeps", len(in.Measurements))
	}
	if want := listedOf(mapping, oneHour); !reflect.DeepEqual(in.Listed, want) {
		t.Errorf("listed = %+v\nwant every mapping item measured: %+v", in.Listed, want)
	}
}

// The on-demand fetch reads only the wiki: the item's Prefilter measurement
// is the generation's, so no market.db is opened (or created) for it.
func TestFetchItemStageOpensNoMarketDB(t *testing.T) {
	mapping, oneHour := tickMapping()
	t.Setenv("FLIP_API_BASE", fakeMarketWiki(t, mapping, oneHour).URL)
	cfg := tickConfig()
	cfg.CacheDir = t.TempDir()
	cfg.DBPath = filepath.Join(t.TempDir(), "data", "market.db")

	in, err := fetchItemStage(context.Background(), cfg, freeItemID)
	if err != nil || in == nil || in.Item.ID != freeItemID {
		t.Fatalf("fetchItemStage = %+v, %v", in, err)
	}
	if _, err := os.Stat(filepath.Dir(cfg.DBPath)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("market.db's directory exists after an on-demand fetch (stat err %v)", err)
	}
}

// TestProductionScorerEvaluatesTheControl pins that the market scorer's own
// model pass -- the one flip scorer publishes and flip web serves, both the
// tick and the on-demand item -- is the shipped control, never a research
// experiment. It is the production default (score left nil) compared with
// evaluate.EvaluateGlobal; a relative-touch arm is checked to price these
// items differently, so the comparison would catch production quietly
// running an experiment.
func TestProductionScorerEvaluatesTheControl(t *testing.T) {
	cfg := tickConfig()
	in := tickInputs(t)
	mapping, _ := tickMapping()
	byID := map[int64]evaluate.MappingItem{}
	for _, m := range mapping {
		byID[m.ID] = m
	}
	market := &marketScorer{
		cfg:   cfg,
		fetch: func(context.Context) (*snapshot.Inputs, error) { return in, nil },
		fetchItem: func(_ context.Context, id int64) (*itemInputs, error) {
			return &itemInputs{Item: byID[id], Series: in.Series[id], Latest: in.Latest[id], Now: tickNow}, nil
		},
	}
	g := market.Cycle(context.Background(), 1, cfg.TradeHorizonMinutes)
	if g.Err != nil {
		t.Fatalf("Cycle: %v", g.Err)
	}
	relativeTouch, err := evaluate.ParseExperiment("relative-touch")
	if err != nil {
		t.Fatal(err)
	}
	experimentDiffers := false
	for i, tier := range cfg.TradeHorizonMinutes {
		control, err := snapshot.Score(*in, cfg, tier, evaluate.EvaluateGlobal)
		if err != nil {
			t.Fatal(err)
		}
		marketCfg, err := snapshot.MarketConfig(cfg, tier)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range in.Measurements {
			got, _ := g.Snapshots[i].Evaluation(m.ID)
			want, _ := control.Evaluation(m.ID)
			if canonicalEval(got) != canonicalEval(want) {
				t.Errorf("tier %d item %d: scorer's evaluation is not the control", tier, m.ID)
			}
			item, err := market.EvaluateItem(context.Background(), m.ID, tier)
			if err != nil || item == nil {
				t.Fatalf("EvaluateItem(%d, %d) = %v, %v", m.ID, tier, item, err)
			}
			if canonicalEval(item.Evaluation) != canonicalEval(want) {
				t.Errorf("tier %d item %d: on-demand evaluation is not the control", tier, m.ID)
			}
			sp, latest := in.Series[m.ID], in.Latest[m.ID]
			arm := evaluate.EvaluateExperiment(relativeTouch, got.Item, sp.S5m, sp.S1h, &latest, marketCfg, in.Now)
			if !reflect.DeepEqual(arm.Best, got.Best) {
				experimentDiffers = true
			}
		}
	}
	if !experimentDiffers {
		t.Error("the relative-touch experiment prices every item exactly as the control; this fixture cannot tell them apart")
	}
}
