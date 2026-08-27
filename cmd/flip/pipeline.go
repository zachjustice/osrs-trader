package main

// pipeline.go is the fetch/prefilter/evaluate/allocate pipeline shared by
// `flip run`, `flip explain`, and `flip web`'s Hooks implementation
// (web.go). Keeping one copy here, instead of duplicating it per command,
// means one fetch/evaluate path, no parallel logic to drift.

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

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

// runPipeline runs the fetch/prefilter/evaluate/allocate pipeline. logf, if
// non-nil, is called with the prefilter progress line (plain text, no rich
// markup) instead of the pipeline writing to stdout itself, so this
// function has no CLI-coupled side effects when called from `flip web`'s
// background scheduler (see web.go's Hooks impl).
//
// remainingGold/remainingSlots, if both non-nil, switch the final ranking
// from Allocate (the default browse leaderboard) to AllocateLive (a real
// joint shopping list). recentBuys rides along the same way.
//
// wideGrid selects evaluate.EvaluateWideGrid over evaluate.Evaluate for
// every item — the same experiment seam explain.go exposes via
// --wide-grid, threaded here so `flip run --wide-grid` scores the whole
// shortlist against it too. Default false keeps output bit-identical.
func runPipeline(ctx context.Context, cfg *config.Config, logf func(string),
	remainingGold *int64, remainingSlots *int, recentBuys map[int64]int64, wideGrid bool) (pipelineResult, error) {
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
		var ev evaluate.Evaluation
		if wideGrid {
			ev = evaluate.EvaluateWideGrid(meta, s5m, s1h, &live, cfg, now)
		} else {
			ev = evaluate.Evaluate(meta, s5m, s1h, &live, cfg, now)
		}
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

// evaluateItem resolves an item by exact id or case-insensitive name,
// fetches its data, and runs the SAME Evaluate() path the full pipeline
// uses. Returns (nil, nil) -- not an error -- when the item isn't in
// /mapping or its timeseries fetch fails (the 404 case for /api/quote,
// exit-1 case for `flip explain`).
//
// wideGrid selects evaluate.EvaluateWideGrid over evaluate.Evaluate — see
// runPipeline's doc comment. Default false keeps output bit-identical.
func evaluateItem(ctx context.Context, cfg *config.Config, itemKey string, wideGrid bool) (*evaluate.Evaluation, error) {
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
	var ev evaluate.Evaluation
	if wideGrid {
		ev = evaluate.EvaluateWideGrid(meta, s5m, s1h, &live, cfg, now)
	} else {
		ev = evaluate.Evaluate(meta, s5m, s1h, &live, cfg, now)
	}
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

// openOfferStates are the offer states that mean "still sitting in a GE
// slot right now".
var openOfferStates = map[string]bool{"BUYING": true, "SELLING": true}

// importGate suppresses a re-import of plugin history whose files have not
// changed since the last one. `flip web` calls liveRemaining on every
// /api/quote poll, every offer push, and every manual Refresh; without a
// gate each of those re-reads trades.json and re-upserts every row it
// holds, so a read-shaped endpoint the plugin polls on a timer turns into
// a whole-table write against the operator's irreplaceable journal.db.
//
// Deliberately keyed on (mtime, size) rather than a content hash: the
// point is to skip work, and a file the plugin has not rewritten is the
// overwhelmingly common case. The zero value is a gate that has seen
// nothing, so the first call through it always imports. A nil *importGate
// disables gating entirely -- what one-shot CLI paths want, since they
// have no earlier import in the same process to trust.
type importGate struct {
	mu   sync.Mutex
	seen map[string]fileStamp
}

type fileStamp struct {
	modTime time.Time
	size    int64
}

// changed reports whether any of paths differs from what this gate last
// recorded, and records the current stamps either way. A path that cannot
// be stat'ed (the usual case: a fresh install with no trades.json yet)
// stamps as the zero fileStamp, so its appearance later reads as a change.
func (g *importGate) changed(paths ...string) bool {
	if g == nil {
		return true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.seen == nil {
		g.seen = map[string]fileStamp{}
	}
	dirty := false
	for _, p := range paths {
		if p == "" {
			continue
		}
		var stamp fileStamp
		if info, err := os.Stat(offers.ExpandUser(p)); err == nil {
			stamp = fileStamp{modTime: info.ModTime(), size: info.Size()}
		}
		if prev, ok := g.seen[p]; !ok || prev != stamp {
			dirty = true
		}
		g.seen[p] = stamp
	}
	return dirty
}

// liveRemaining resolves real remaining gold/slots from GE offers currently
// open in the RuneLite plugin's own offer history, re-importing that
// history first. journalPath empty uses cfg.JournalPath. A non-nil gate
// skips the re-import when neither plugin file has changed since that
// gate's last call; pass nil from one-shot paths that must always import.
func liveRemaining(cfg *config.Config, journalPath, livePath, backupPath string, gate *importGate) (int64, int, liveSummary, error) {
	jp := journalPath
	if jp == "" {
		jp = cfg.JournalPath
	}
	st, err := offers.NewOfferStore(jp)
	if err != nil {
		return 0, 0, liveSummary{}, err
	}
	defer st.Close()

	if gate.changed(livePath, backupPath) {
		if _, err := offers.ImportOffers(st, livePath, backupPath, nil); err != nil {
			return 0, 0, liveSummary{}, err
		}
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
