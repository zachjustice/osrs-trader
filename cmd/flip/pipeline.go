package main

// pipeline.go ports flip/cli.py's `_run_pipeline`, `_live_remaining`, and
// `_evaluate_item` -- the fetch/prefilter/evaluate/allocate pipeline shared
// by `flip run`, `flip explain`, and `flip web`'s Hooks implementation
// (web.go). Keeping one copy here, instead of duplicating it per command,
// is the same rule the Python module states explicitly: one fetch/evaluate
// path, no parallel logic to drift.

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/zachjustice/osrs-trader/internal/clock"
	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/series"
	"github.com/zachjustice/osrs-trader/internal/store"
	"github.com/zachjustice/osrs-trader/internal/tradelog/offers"
	"github.com/zachjustice/osrs-trader/internal/wiki"
)

// pipelineResult is _run_pipeline's return value.
type pipelineResult struct {
	Evaluated []evaluate.Evaluation
	Picks     []evaluate.Pick
	Sells     []evaluate.SellAdvice
}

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
// want from one item's fetched timeseries result, applying the same
// to_1h() fallback flip/cli.py applies when the wiki's own /timeseries?
// timestep=1h comes back empty.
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

// runPipeline ports flip/cli.py's `_run_pipeline`. logf, if non-nil, is
// called with the prefilter progress line (no rich markup -- this is a
// plain-text CLI, not flip's Rich console) instead of the pipeline writing
// to stdout itself, so this function has no CLI-coupled side effects when
// called from `flip web`'s background scheduler (see web.go's Hooks impl).
//
// remainingGold/remainingSlots, if both non-nil, switch the final ranking
// from Allocate (the default browse leaderboard) to AllocateLive (a real
// joint shopping list). recentBuys rides along the same way.
func runPipeline(ctx context.Context, cfg *config.Config, logf func(string),
	remainingGold *int64, remainingSlots *int, recentBuys map[int64]int64) (pipelineResult, error) {
	wc, err := wiki.NewClient(cfg.CacheDir, cfg.UserAgent, cfg.Concurrency)
	if err != nil {
		return pipelineResult{}, err
	}

	var mappingRaw, latestRaw, oneHourRaw []byte
	var errMapping, errLatest, errOneHour error
	var wg sync.WaitGroup
	wg.Add(3)
	go func() { defer wg.Done(); mappingRaw, errMapping = wc.Mapping(ctx) }()
	go func() { defer wg.Done(); latestRaw, errLatest = wc.Latest(ctx) }()
	go func() { defer wg.Done(); oneHourRaw, errOneHour = wc.OneHour(ctx) }()
	wg.Wait()
	if errMapping != nil {
		return pipelineResult{}, errMapping
	}
	if errLatest != nil {
		return pipelineResult{}, errLatest
	}
	if errOneHour != nil {
		return pipelineResult{}, errOneHour
	}

	mapping, err := decodeMapping(mappingRaw)
	if err != nil {
		return pipelineResult{}, err
	}
	latestMap, err := decodeLatest(latestRaw)
	if err != nil {
		return pipelineResult{}, err
	}
	oneHour, err := decodeOneHour(oneHourRaw)
	if err != nil {
		return pipelineResult{}, err
	}

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return pipelineResult{}, err
	}
	defer st.Close()

	candidates, err := evaluate.Prefilter(mapping, oneHour, cfg, st, clock.Now())
	if err != nil {
		return pipelineResult{}, err
	}
	if logf != nil {
		logf(fmt.Sprintf("Prefilter: %d items → %d; fetching timeseries…", len(mapping), len(candidates)))
	}

	idSet := make(map[int64]struct{}, len(candidates)+len(cfg.Holdings))
	for _, c := range candidates {
		idSet[c.ID] = struct{}{}
	}
	for _, h := range cfg.Holdings {
		idSet[int64(h.ID)] = struct{}{}
	}
	fetchIDs := make([]int, 0, len(idSet))
	for id := range idSet {
		fetchIDs = append(fetchIDs, int(id))
	}

	seriesMap := wc.FetchAllTimeseries(ctx, fetchIDs, []string{"5m", "1h"})

	now := clock.Now()
	mapByID := make(map[int64]evaluate.MappingItem, len(mapping))
	for _, m := range mapping {
		mapByID[m.ID] = m
	}

	evaluated := make([]evaluate.Evaluation, 0, len(candidates))
	for _, item := range candidates {
		r, ok := seriesMap[int(item.ID)]
		if !ok {
			continue
		}
		s5m, s1h, err := seriesFromRaw(r)
		if err != nil {
			return pipelineResult{}, err
		}
		meta := evaluate.ItemMeta{ID: item.ID, Name: item.Name, Limit: item.Limit, Members: item.Members}
		live := buildLatest(latestMap, item.ID)
		ev := evaluate.Evaluate(meta, s5m, s1h, &live, cfg, now)
		evaluated = append(evaluated, ev)
	}

	passed := make([]evaluate.Evaluation, 0, len(evaluated))
	for _, e := range evaluated {
		if e.Rejected() == nil {
			passed = append(passed, e)
		}
	}

	var picks []evaluate.Pick
	if remainingGold != nil && remainingSlots != nil {
		picks = evaluate.AllocateLive(passed, cfg, *remainingGold, *remainingSlots, recentBuys)
	} else {
		picks = evaluate.Allocate(passed, cfg, nil)
		if len(picks) > cfg.ShortlistSize {
			picks = picks[:cfg.ShortlistSize]
		}
	}

	sells := make([]evaluate.SellAdvice, 0, len(cfg.Holdings))
	for _, h := range cfg.Holdings {
		r, ok := seriesMap[h.ID]
		if !ok {
			continue
		}
		s5m, s1h, err := seriesFromRaw(r)
		if err != nil {
			return pipelineResult{}, err
		}
		mi, hasMi := mapByID[int64(h.ID)]
		name := strconv.Itoa(h.ID)
		var limit int64
		var members bool
		if hasMi {
			name = mi.Name
			members = mi.Members
			if mi.Limit != nil {
				limit = *mi.Limit
			}
		}
		meta := evaluate.ItemMeta{ID: int64(h.ID), Name: name, Limit: limit, Members: members}
		sells = append(sells, evaluate.AdviseHolding(meta, s5m, s1h, h, cfg, now))
	}

	return pipelineResult{Evaluated: evaluated, Picks: picks, Sells: sells}, nil
}

// evaluateItem ports flip/cli.py's `_evaluate_item`: resolve item by exact
// id or case-insensitive name, fetch its data, and run the SAME Evaluate()
// path the full pipeline uses. Returns (nil, nil) -- not an error -- when
// the item isn't in /mapping or its timeseries fetch fails, matching the
// Python's None return (the 404 case for /api/quote, exit-1 case for
// `flip explain`).
func evaluateItem(ctx context.Context, cfg *config.Config, itemKey string) (*evaluate.Evaluation, error) {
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

	seriesMap := wc.FetchAllTimeseries(ctx, []int{int(match.ID)}, []string{"5m", "1h"})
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
	now := clock.Now()
	ev := evaluate.Evaluate(meta, s5m, s1h, &live, cfg, now)
	return &ev, nil
}

// liveSummary is _live_remaining's returned summary dict, reified.
type liveSummary struct {
	OpenOffers     int
	CommittedGold  int64
	RemainingGold  int64
	RemainingSlots int
	RecentBuys     map[int64]int64
}

// openOfferStates mirrors cli.py's _OPEN_OFFER_STATES: offer states that
// mean "still sitting in a GE slot right now".
var openOfferStates = map[string]bool{"BUYING": true, "SELLING": true}

// liveRemaining ports flip/cli.py's `_live_remaining`: resolves real
// remaining gold/slots from GE offers currently open in the RuneLite
// plugin's own offer history, re-importing that history first. journalPath
// empty uses cfg.JournalPath.
func liveRemaining(cfg *config.Config, journalPath, livePath, backupPath string) (int64, int, liveSummary, error) {
	jp := journalPath
	if jp == "" {
		jp = cfg.JournalPath
	}
	st, err := offers.NewOfferStore(jp)
	if err != nil {
		return 0, 0, liveSummary{}, err
	}
	defer st.Close()

	if _, err := offers.ImportOffers(st, livePath, backupPath, nil); err != nil {
		return 0, 0, liveSummary{}, err
	}
	all, err := st.AllOffers()
	if err != nil {
		return 0, 0, liveSummary{}, err
	}
	sinceMs := int64((clock.Now() - offers.BuyLimitWindowHours*3600) * 1000)
	recentBuys, err := st.RecentBuyQtyByItem(sinceMs)
	if err != nil {
		return 0, 0, liveSummary{}, err
	}
	if recentBuys == nil {
		recentBuys = map[int64]int64{}
	}

	// Keep only the latest row per physical slot (offers already sorted
	// newest-first); rows with no slot number are judged individually.
	seen := make(map[string]bool, len(all))
	var latestPerSlot []offers.OfferRow
	for _, o := range all {
		var key string
		if o.Slot != nil {
			key = "slot:" + strconv.FormatInt(*o.Slot, 10)
		} else {
			key = "uuid:" + o.UUID
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		latestPerSlot = append(latestPerSlot, o)
	}

	var openOffers []offers.OfferRow
	for _, o := range latestPerSlot {
		if openOfferStates[o.State] {
			openOffers = append(openOffers, o)
		}
	}
	var committedGold int64
	for _, o := range openOffers {
		if o.IsBuy {
			committedGold += o.Price * o.QtyTotal
		}
	}
	remainingGold := cfg.AvailableGold - committedGold
	if remainingGold < 0 {
		remainingGold = 0
	}
	remainingSlots := cfg.NSlots - len(openOffers)
	if remainingSlots < 0 {
		remainingSlots = 0
	}

	summary := liveSummary{
		OpenOffers: len(openOffers), CommittedGold: committedGold,
		RemainingGold: remainingGold, RemainingSlots: remainingSlots, RecentBuys: recentBuys,
	}
	return remainingGold, remainingSlots, summary, nil
}
