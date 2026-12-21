package main

// pipeline.go is the fetch/prefilter/evaluate/allocate pipeline used by
// `flip scorer`, flip web's on-demand Quotes and `flip explain`. Keeping one
// copy of the scoring path prevents those consumers from drifting apart.
//
// A scorer cycle fetches once (fetchStage) and scores every configured
// tier once into a shared Market Snapshot, all carried in one Generation
// (marketScorer.Cycle). The cycle reads and writes no Account data: an
// Account's shortlist is derived from a Snapshot on request.

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/clock"
	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
	"github.com/zachjustice/quality-flipping-algorithm/internal/snapshot"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
	tlweb "github.com/zachjustice/quality-flipping-algorithm/internal/tradelog/web"
	"github.com/zachjustice/quality-flipping-algorithm/internal/wiki"
)

// buildLatest converts one decoded /latest row (or its absence) into an
// evaluate.Latest, distinguishing "fetched but item absent" (LatestMissing,
// staleness FAILS) from a present row (staleness runs normally).
func buildLatest(latestMap map[int64]wikiLatestRow, itemID int64) evaluate.Latest {
	if le, ok := latestMap[itemID]; ok {
		return evaluate.Latest{High: le.High, Low: le.Low, HighTS: le.HighTime, LowTS: le.LowTime}
	}
	return evaluate.LatestMissing()
}

// seriesFromRaw builds the (s5m, s1h) pair evaluate.Evaluate/AdviseHolding
// want from one item's fetched timeseries result, falling back to
// s5m.To1h() when the wiki's own /timeseries?timestep=1h comes back empty.
func seriesFromRaw(r wiki.TimeseriesResult) (series.MarketSeries, series.MarketSeries, error) {
	rows5m, err := decodeTimeseries(r["5m"])
	if err != nil {
		return series.MarketSeries{}, series.MarketSeries{}, err
	}
	rows1h, err := decodeTimeseries(r["1h"])
	if err != nil {
		return series.MarketSeries{}, series.MarketSeries{}, err
	}
	s5m := series.FromAPI(rows5m, 300)
	s1hAPI := series.FromAPI(rows1h, 3600)
	s1h := s1hAPI
	if s1hAPI.Len() == 0 {
		s1h = s5m.To1h()
	}
	return s5m, s1h, nil
}

// fetchStage does the horizon-independent half of a scorer cycle: the
// three concurrent bulk fetches (/mapping, /latest, /1h), the Prefilter's
// measurements against market.db under the global admission profile
// (evaluate.MeasurePrefilter: every members item, no blacklist, zero
// floors, untruncated), the same measurement of every listed item for
// on-demand Quotes (Inputs.Listed), the per-item timeseries fetch for every
// item that admits, and series construction. The expensive half --
// ~hundreds of HTTP GETs and a multi-hour prefilter scan over market.db --
// is horizon-INDEPENDENT, while scoring is not: the Prefilter's gates are all
// per-hour-normalised and its lookback is the fixed
// evaluate.PrefilterWindowHours constant, so one fetch serves every tier.
//
// Measuring under the global profile rather than the operator's own is
// what lets one fetch serve every Account: no Personal preference can have
// removed an item before it was fetched, and evaluate.AdmitPrefilter later
// recovers exactly the operator's own admitted set from these measurements.
//
// timer, if non-nil, records how long each of those steps took. cfg is read
// only for infrastructure (paths, user agent, concurrency); none of its
// trading values reach the result.
func fetchStage(ctx context.Context, cfg *config.Config, timer *stageTimer) (*snapshot.Inputs, error) {
	wc, err := wiki.NewClient(cfg.CacheDir, cfg.UserAgent, cfg.Concurrency)
	if err != nil {
		return nil, err
	}

	var mappingRaw, latestRaw, oneHourRaw []byte
	var errMapping, errLatest, errOneHour error
	var wg sync.WaitGroup
	wg.Add(3)
	go func() { defer wg.Done(); mappingRaw, errMapping = wc.Mapping(ctx) }()
	go func() { defer wg.Done(); latestRaw, errLatest = wc.Latest(ctx) }()
	go func() { defer wg.Done(); oneHourRaw, errOneHour = wc.OneHour(ctx) }()
	wg.Wait()
	if err := errors.Join(errMapping, errLatest, errOneHour); err != nil {
		return nil, err
	}

	mapping, err := decodeMapping(mappingRaw)
	if err != nil {
		return nil, err
	}
	latestMap, err := decodeLatest(latestRaw)
	if err != nil {
		return nil, err
	}
	oneHour, err := decodeOneHour(oneHourRaw)
	if err != nil {
		return nil, err
	}
	timer.mark("bulk fetch")

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	defer st.Close()

	hourly, err := evaluate.PrefilterHistory(st, clock.Now())
	if err != nil {
		return nil, err
	}
	timer.mark("prefilter history")
	measurements := evaluate.MeasurePrefilter(mapping, oneHour, hourly)
	listed := make([]evaluate.PrefilterMeasurement, len(mapping))
	for i, item := range mapping {
		listed[i] = evaluate.MeasureItem(item, hourly[item.ID], oneHour)
	}
	timer.mark(fmt.Sprintf("prefilter %d of %d items", len(measurements), len(mapping)))

	fetchIDs := make([]int, len(measurements))
	for i, m := range measurements {
		fetchIDs[i] = int(m.ID)
	}
	seriesMap, err := wc.FetchAllTimeseries(ctx, fetchIDs, []string{"5m", "1h"})
	if err != nil {
		return nil, err
	}
	timer.mark("timeseries fetch")

	in := &snapshot.Inputs{
		Now:          clock.Now(),
		Measurements: measurements,
		Listed:       listed,
		Series:       make(map[int64]snapshot.Series, len(seriesMap)),
		Latest:       make(map[int64]evaluate.Latest, len(seriesMap)),
	}
	for _, m := range measurements {
		r, ok := seriesMap[int(m.ID)]
		if !ok {
			continue
		}
		s5m, s1h, err := seriesFromRaw(r)
		if err != nil {
			return nil, err
		}
		in.Series[m.ID] = snapshot.Series{S5m: s5m, S1h: s1h}
		in.Latest[m.ID] = buildLatest(latestMap, m.ID)
	}
	timer.mark("series")
	return in, nil
}

// marketScorer is flip scorer's shared market pass (Cycle): one fetchStage,
// then one model pass per measured item per tier into that tier's Market
// Snapshot. flip web uses only its one-item path (EvaluateItem, tlweb.Market).
// It holds only the operator configuration, of which snapshot.Score reads
// nothing Account-dependent.
type marketScorer struct {
	cfg *config.Config
	// fetch and score are the cycle's market fetch and model pass. Nil
	// selects production's fetchStage and evaluate.EvaluateGlobal; a test
	// substitutes counting fakes.
	fetch func(ctx context.Context) (*snapshot.Inputs, error)
	score snapshot.Scorer
	// fetchItem is EvaluateItem's one-item fetch; nil selects production's
	// fetchItemStage.
	fetchItem func(ctx context.Context, itemID int64) (*itemInputs, error)
	// logf, if non-nil, receives one "market pass" line per cycle naming how
	// long each stage took, so a slow cycle on the host says where its time
	// went. The caller's logf names the process.
	logf func(format string, args ...any)
}

// Cycle is one scorer cycle as generation number: exactly one
// market fetch, snapshot.Score at every tier from those same inputs, and
// every listed item's Prefilter measurement. A fetch that fails, or leaves
// an admitted item without history, is a failed generation.
func (m *marketScorer) Cycle(ctx context.Context, number uint64, tiers []int) snapshot.Generation {
	g := snapshot.Generation{Number: number, StartedAtMs: time.Now().UnixMilli()}
	g.Snapshots, g.Listed, g.Err = m.scoreTiers(ctx, tiers)
	g.CompletedAtMs = time.Now().UnixMilli()
	return g
}

func (m *marketScorer) scoreTiers(ctx context.Context, tiers []int) (snaps []*snapshot.Snapshot, listed []evaluate.PrefilterMeasurement, err error) {
	timer := newStageTimer()
	if m.logf != nil {
		defer func() {
			outcome := "scored"
			if err != nil {
				outcome = "failed"
			}
			m.logf("market pass %s in %s: %s", outcome, timer.total(), timer)
		}()
	}
	fetch, score := m.fetch, m.score
	if fetch == nil {
		fetch = func(ctx context.Context) (*snapshot.Inputs, error) { return fetchStage(ctx, m.cfg, timer) }
	} else {
		injected := fetch
		fetch = func(ctx context.Context) (*snapshot.Inputs, error) {
			defer timer.mark("fetch")
			return injected(ctx)
		}
	}
	if score == nil {
		score = evaluate.EvaluateGlobal
	}
	in, err := fetch(ctx)
	if err != nil {
		return nil, nil, err
	}
	if fetched, complete := completeTimeseries(in); !complete {
		return nil, nil, fmt.Errorf("incomplete market timeseries: fetched %d of %d admitted items", fetched, len(in.Measurements))
	}
	snaps = make([]*snapshot.Snapshot, 0, len(tiers))
	for _, tier := range tiers {
		snap, err := snapshot.Score(*in, m.cfg, tier, score)
		if err != nil {
			return nil, nil, err
		}
		snaps = append(snaps, snap)
		timer.mark(fmt.Sprintf("score %dm", tier))
	}
	return snaps, in.Listed, nil
}

// stageTimer records consecutive stages of one cycle: each mark closes the
// stage that began at the previous mark (or at creation). A nil timer
// records nothing.
type stageTimer struct {
	start, last time.Time
	stages      []string
}

func newStageTimer() *stageTimer {
	now := time.Now()
	return &stageTimer{start: now, last: now}
}

func (t *stageTimer) mark(stage string) {
	if t == nil {
		return
	}
	now := time.Now()
	t.stages = append(t.stages, fmt.Sprintf("%s %s", stage, now.Sub(t.last).Round(time.Millisecond)))
	t.last = now
}

func (t *stageTimer) total() time.Duration { return time.Since(t.start).Round(time.Millisecond) }

func (t *stageTimer) String() string {
	if len(t.stages) == 0 {
		return "no stage completed"
	}
	return strings.Join(t.stages, ", ")
}

// EvaluateItem is one on-demand model pass: the shared scoring primitive
// (evaluate.EvaluateGlobal, under snapshot.MarketConfig for tier) over one
// item's own fetch, with no Prefilter run, no other item fetched, no
// market.db read and nothing published. (nil, nil) is an item the market
// does not list.
func (m *marketScorer) EvaluateItem(ctx context.Context, itemID int64, tier int) (*tlweb.ItemScore, error) {
	fetch, score := m.fetchItem, m.score
	if fetch == nil {
		fetch = func(ctx context.Context, itemID int64) (*itemInputs, error) {
			return fetchItemStage(ctx, m.cfg, itemID)
		}
	}
	if score == nil {
		score = evaluate.EvaluateGlobal
	}
	marketCfg, err := snapshot.MarketConfig(m.cfg, tier)
	if err != nil {
		return nil, err
	}
	in, err := fetch(ctx, itemID)
	if err != nil || in == nil {
		return nil, err
	}
	limit := int64(evaluate.DefaultBuyLimit)
	if in.Item.Limit != nil {
		limit = *in.Item.Limit
	}
	meta := evaluate.ItemMeta{ID: in.Item.ID, Name: in.Item.Name, Limit: limit, Members: in.Item.Members}
	ev := score(meta, in.Series.S5m, in.Series.S1h, &in.Latest, marketCfg, in.Now)
	return &tlweb.ItemScore{Evaluation: ev, ScoredAtMs: int64(in.Now * 1000)}, nil
}

// itemInputs is everything one item's on-demand fetch yields: the one-item
// counterpart of snapshot.Inputs, less the Prefilter measurement, which
// comes from the current generation instead.
type itemInputs struct {
	Item   evaluate.MappingItem
	Series snapshot.Series
	Latest evaluate.Latest
	Now    float64
}

// fetchItemStage is fetchStage for one item: the bulk /mapping and /latest
// reads (the wiki client's own cache serves repeats) and its two
// timeseries. It returns (nil, nil) for an id /mapping does not list, and an
// error when the item is listed but its history cannot be fetched -- the
// item exists, the answer is just not available. It opens no market.db: the
// item's Prefilter measurement is the current generation's (ADR 0021).
func fetchItemStage(ctx context.Context, cfg *config.Config, itemID int64) (*itemInputs, error) {
	wc, err := wiki.NewClient(cfg.CacheDir, cfg.UserAgent, cfg.Concurrency)
	if err != nil {
		return nil, err
	}
	var mappingRaw, latestRaw []byte
	var errMapping, errLatest error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); mappingRaw, errMapping = wc.Mapping(ctx) }()
	go func() { defer wg.Done(); latestRaw, errLatest = wc.Latest(ctx) }()
	wg.Wait()
	if errMapping != nil {
		return nil, errMapping
	}
	mapping, err := decodeMapping(mappingRaw)
	if err != nil {
		return nil, err
	}
	var item *evaluate.MappingItem
	for i := range mapping {
		if mapping[i].ID == itemID {
			item = &mapping[i]
			break
		}
	}
	if item == nil {
		return nil, nil
	}
	if errLatest != nil {
		return nil, errLatest
	}
	latestMap, err := decodeLatest(latestRaw)
	if err != nil {
		return nil, err
	}

	now := clock.Now()
	seriesMap, err := wc.FetchAllTimeseries(ctx, []int{int(itemID)}, []string{"5m", "1h"})
	if err != nil {
		return nil, err
	}
	r, ok := seriesMap[int(itemID)]
	if !ok {
		return nil, fmt.Errorf("timeseries for item %d could not be fetched", itemID)
	}
	s5m, s1h, err := seriesFromRaw(r)
	if err != nil {
		return nil, err
	}
	return &itemInputs{
		Item: *item, Series: snapshot.Series{S5m: s5m, S1h: s1h}, Latest: buildLatest(latestMap, itemID), Now: now,
	}, nil
}

// completeTimeseries reports whether every globally admitted item has the
// history snapshot.Score needs. fetchStage intentionally leaves a failed item
// out; the market scorer turns that partial input into a failed shared
// Snapshot generation.
func completeTimeseries(in *snapshot.Inputs) (fetched int, complete bool) {
	for _, m := range in.Measurements {
		if _, ok := in.Series[m.ID]; ok {
			fetched++
		}
	}
	return fetched, fetched == len(in.Measurements)
}

// evaluateItem resolves an item by exact id or case-insensitive name,
// fetches its data, and runs one model pass over it with score. Returns
// (nil, nil) -- not an error -- when the item isn't in /mapping or its
// timeseries fetch fails (the 404 case for /api/quote, exit-1 case for
// `flip explain`).
//
// `flip explain` passes evaluate.Evaluate, or a named research experiment
// (evaluate.EvaluateExperiment), under the operator configuration.
func evaluateItem(ctx context.Context, cfg *config.Config, itemKey string, score snapshot.Scorer) (*evaluate.Evaluation, error) {
	wc, err := wiki.NewClient(cfg.CacheDir, cfg.UserAgent, cfg.Concurrency)
	if err != nil {
		return nil, err
	}

	var mappingRaw, latestRaw []byte
	var errMapping, errLatest error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); mappingRaw, errMapping = wc.Mapping(ctx) }()
	go func() { defer wg.Done(); latestRaw, errLatest = wc.Latest(ctx) }()
	wg.Wait()
	if errMapping != nil {
		return nil, errMapping
	}
	if errLatest != nil {
		return nil, errLatest
	}

	mapping, err := decodeMapping(mappingRaw)
	if err != nil {
		return nil, err
	}
	latestMap, err := decodeLatest(latestRaw)
	if err != nil {
		return nil, err
	}

	var match *evaluate.MappingItem
	for i := range mapping {
		m := mapping[i]
		if strconv.FormatInt(m.ID, 10) == itemKey || strings.EqualFold(m.Name, itemKey) {
			match = &m
			break
		}
	}
	if match == nil {
		return nil, nil
	}

	seriesMap, err := wc.FetchAllTimeseries(ctx, []int{int(match.ID)}, []string{"5m", "1h"})
	if err != nil {
		return nil, err
	}
	r, ok := seriesMap[int(match.ID)]
	if !ok {
		return nil, nil
	}
	s5m, s1h, err := seriesFromRaw(r)
	if err != nil {
		return nil, err
	}

	limit := int64(evaluate.DefaultBuyLimit)
	if match.Limit != nil {
		limit = *match.Limit
	}
	meta := evaluate.ItemMeta{ID: match.ID, Name: match.Name, Limit: limit, Members: match.Members}
	live := buildLatest(latestMap, match.ID)
	ev := score(meta, s5m, s1h, &live, cfg, clock.Now())
	return &ev, nil
}
