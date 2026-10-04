package main

// pipeline.go is the fetch/prefilter/evaluate/allocate pipeline used by the
// web scheduler and `flip explain`. Keeping one copy of the scoring path
// prevents those consumers from drifting apart.
//
// A scheduler tick fetches once (fetchStage) and scores every configured
// tier once into a shared Market Snapshot (scoreTiers); the live shortlist
// is then derived from each Snapshot by applying the operator
// configuration's own Profile, so the shortlist and the Snapshot share one
// model pass per item per tier.

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/zachjustice/osrs-trader/internal/clock"
	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/series"
	"github.com/zachjustice/osrs-trader/internal/snapshot"
	"github.com/zachjustice/osrs-trader/internal/store"
	"github.com/zachjustice/osrs-trader/internal/tradelog/flipcopilot"
	tlweb "github.com/zachjustice/osrs-trader/internal/tradelog/web"
	"github.com/zachjustice/osrs-trader/internal/wiki"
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

// fetchStage does the horizon-independent half of a scheduler tick: the
// three concurrent bulk fetches (/mapping, /latest, /1h), the Prefilter's
// measurements against market.db under the global admission profile
// (evaluate.MeasurePrefilter: every members item, no blacklist, zero
// floors, untruncated), the per-item timeseries fetch for every item that
// admits, and series construction. The expensive half -- ~hundreds of HTTP
// GETs and a multi-hour prefilter scan over market.db -- is
// horizon-INDEPENDENT, while scoring is not: the Prefilter's gates are all
// per-hour-normalised and its lookback is the fixed
// evaluate.PrefilterWindowHours constant, so one fetch serves every tier
// (plans/done/2026_08_29-trade-horizon-tiers.md, section 2).
//
// Measuring under the global profile rather than the operator's own is
// what lets one fetch serve every Account: no Personal preference can have
// removed an item before it was fetched, and evaluate.AdmitPrefilter later
// recovers exactly the operator's own admitted set from these measurements.
//
// logf, if non-nil, receives the prefilter progress line (plain text, no
// rich markup) instead of this function writing to stdout, so it has no
// CLI-coupled side effects when called from a background scheduler rather
// than a terminal. cfg is read only for infrastructure (paths, user agent,
// concurrency); none of its trading values reach the result.
func fetchStage(ctx context.Context, cfg *config.Config, logf func(string)) (*snapshot.Inputs, error) {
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
	if errMapping != nil {
		return nil, errMapping
	}
	if errLatest != nil {
		return nil, errLatest
	}
	if errOneHour != nil {
		return nil, errOneHour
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

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	defer st.Close()

	hourly, err := evaluate.PrefilterHistory(st, clock.Now())
	if err != nil {
		return nil, err
	}
	measurements := evaluate.MeasurePrefilter(mapping, oneHour, hourly)
	if logf != nil {
		logf(fmt.Sprintf("Prefilter: %d items → %d (global admission); fetching timeseries…", len(mapping), len(measurements)))
	}

	fetchIDs := make([]int, len(measurements))
	for i, m := range measurements {
		fetchIDs[i] = int(m.ID)
	}
	seriesMap := wc.FetchAllTimeseries(ctx, fetchIDs, []string{"5m", "1h"})

	in := &snapshot.Inputs{
		Now:          clock.Now(),
		Measurements: measurements,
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
	return in, nil
}

// marketScorer is the production scheduler's shared market pass
// (tlweb.Market): one fetchStage, then one model pass per measured item per
// tier into that tier's Market Snapshot. It holds only the operator
// configuration, of which snapshot.Score reads nothing Account-dependent.
type marketScorer struct {
	cfg *config.Config
	// fetch and score are the tick's market fetch and model pass. Nil
	// selects production's fetchStage and evaluate.EvaluateGlobal; a test
	// substitutes counting fakes.
	fetch func(ctx context.Context) (*snapshot.Inputs, error)
	score snapshot.Scorer
	// fetchItem is EvaluateItem's one-item fetch; nil selects production's
	// fetchItemStage.
	fetchItem func(ctx context.Context, itemID int64) (*itemInputs, error)
}

// ScoreTiers is one production tick: exactly one market fetch, then
// snapshot.Score at every tier from those same inputs.
func (m *marketScorer) ScoreTiers(ctx context.Context, tiers []int) ([]*snapshot.Snapshot, error) {
	fetch, score := m.fetch, m.score
	if fetch == nil {
		fetch = func(ctx context.Context) (*snapshot.Inputs, error) { return fetchStage(ctx, m.cfg, nil) }
	}
	if score == nil {
		score = evaluate.EvaluateGlobal
	}
	in, err := fetch(ctx)
	if err != nil {
		return nil, err
	}
	if fetched, complete := completeTimeseries(in); !complete {
		return nil, fmt.Errorf("incomplete market timeseries: fetched %d of %d admitted items", fetched, len(in.Measurements))
	}
	snaps := make([]*snapshot.Snapshot, 0, len(tiers))
	for _, tier := range tiers {
		snap, err := snapshot.Score(*in, m.cfg, tier, score)
		if err != nil {
			return nil, err
		}
		snaps = append(snaps, snap)
	}
	return snaps, nil
}

// EvaluateItem is one on-demand model pass: the shared scoring primitive
// (evaluate.EvaluateGlobal, under snapshot.MarketConfig for tier) over one
// item's own fetch, with no Prefilter run, no other item fetched and nothing
// published. (nil, nil) is an item the market does not list.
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
	if limit <= 0 {
		// The Prefilter's own fixed structural check; no profile relaxes it.
		ev.Checks = append([]evaluate.Check{{Name: "limit", Passed: false,
			Detail: fmt.Sprintf("reported buy limit %d is not positive", limit)}}, ev.Checks...)
	}
	return &tlweb.ItemScore{
		Evaluation:  ev,
		Measurement: evaluate.MeasureItem(in.Item, in.Hourly, in.OneHour),
		ScoredAtMs:  int64(in.Now * 1000),
	}, nil
}

// itemInputs is everything one item's on-demand fetch yields: the one-item
// counterpart of snapshot.Inputs.
type itemInputs struct {
	Item   evaluate.MappingItem
	Hourly []store.HourlyMetric
	// OneHour is the whole /1h snapshot, read only for Item's entry.
	OneHour map[int64]evaluate.OneHourSnapshot
	Series  snapshot.Series
	Latest  evaluate.Latest
	Now     float64
}

// fetchItemStage is fetchStage for one item: the bulk /mapping, /latest and
// /1h reads (the wiki client's own cache serves repeats), the item's stored
// hourly history, and its two timeseries. It returns (nil, nil) for an id
// /mapping does not list, and an error when the item is listed but its
// history cannot be fetched -- the item exists, the answer is just not
// available.
func fetchItemStage(ctx context.Context, cfg *config.Config, itemID int64) (*itemInputs, error) {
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
	if errOneHour != nil {
		return nil, errOneHour
	}
	latestMap, err := decodeLatest(latestRaw)
	if err != nil {
		return nil, err
	}
	oneHour, err := decodeOneHour(oneHourRaw)
	if err != nil {
		return nil, err
	}

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	now := clock.Now()
	hourly, err := evaluate.PrefilterHistoryFor(st, now, []int64{itemID})
	if err != nil {
		return nil, err
	}

	seriesMap := wc.FetchAllTimeseries(ctx, []int{int(itemID)}, []string{"5m", "1h"})
	r, ok := seriesMap[int(itemID)]
	if !ok {
		return nil, fmt.Errorf("timeseries for item %d could not be fetched", itemID)
	}
	s5m, s1h, err := seriesFromRaw(r)
	if err != nil {
		return nil, err
	}
	return &itemInputs{
		Item: *item, Hourly: hourly[itemID], OneHour: oneHour,
		Series: snapshot.Series{S5m: s5m, S1h: s1h}, Latest: buildLatest(latestMap, itemID), Now: now,
	}, nil
}

// completeTimeseries reports whether every globally admitted item has the
// history snapshot.Score needs. fetchStage intentionally leaves a failed item
// out so the localhost compatibility scheduler can retain its legacy partial
// shortlist; the production market scorer alone turns that partial input into
// a failed shared Snapshot generation.
func completeTimeseries(in *snapshot.Inputs) (fetched int, complete bool) {
	for _, m := range in.Measurements {
		if _, ok := in.Series[m.ID]; ok {
			fetched++
		}
	}
	return fetched, fetched == len(in.Measurements)
}

// scoreTiers is the per-tier half of a scheduler tick. Each tier is scored
// exactly once, item by item, into a shared Market Snapshot
// (snapshot.Score, under the global admission profile); the live shortlist
// for that tier is then derived from the Snapshot rather than scored again:
// the operator configuration's own Profile is applied to it
// (Snapshot.ForProfile, which re-admits, ranks and truncates as the
// Prefilter does and re-runs min_profit), and the passing set is sized in
// session mode against remainingGold/remainingSlots/recentBuys
// (evaluate.AllocateLive). That is the same evaluated set and the same
// picks the Prefilter and Evaluate under the operator configuration would
// have produced from this fetch; internal/evaluate's profile_test.go pins
// the equivalence.
//
// score is the model pass; production passes evaluate.EvaluateGlobal.
func scoreTiers(in *snapshot.Inputs, cfg *config.Config, score snapshot.Scorer,
	remainingGold int64, remainingSlots int, recentBuys map[int64]int64, tiers []int) (map[int]tlweb.TierScored, error) {
	out := make(map[int]tlweb.TierScored, len(tiers))
	for _, minutes := range tiers {
		tierCfg, err := cfg.TierConfig(minutes)
		if err != nil {
			return nil, err
		}
		snap, err := snapshot.Score(*in, cfg, minutes, score)
		if err != nil {
			return nil, err
		}
		profile := evaluate.ConfigProfile(tierCfg)
		evaluated := snap.ForProfile(profile)
		passed := make([]evaluate.Evaluation, 0, len(evaluated))
		for _, e := range evaluated {
			if e.Rejected() == nil {
				passed = append(passed, e)
			}
		}
		picks := evaluate.AllocateLive(passed, tierCfg, profile, remainingGold, remainingSlots, recentBuys)
		out[minutes] = tlweb.TierScored{Evaluated: evaluated, Picks: picks, Snapshot: snap}
	}
	return out, nil
}

// evaluateItem resolves an item by exact id or case-insensitive name,
// fetches its data, and runs the SAME Evaluate() path the full pipeline
// uses. Returns (nil, nil) -- not an error -- when the item isn't in
// /mapping or its timeseries fetch fails (the 404 case for /api/quote,
// exit-1 case for `flip explain`).
//
// wideGrid selects evaluate.EvaluateWideGrid over evaluate.Evaluate — see
// Default false keeps output bit-identical.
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

// liveRemaining resolves ONE Account's real remaining gold/slots from the GE
// offers currently open in the Account's journal. It reads no server-local
// file: the Offer History File is carried in once by a throwaway script, and
// live state arrives through uploads.
//
// userJournal is the caller's already-scoped journal and is never closed
// here: every command that reaches this point has already validated its
// owner, so there is no path that could open a journal and pick one.
func liveRemaining(cfg *config.Config, userJournal *journal.UserJournal) (int64, int, liveSummary, error) {
	all, err := userJournal.Offers().AllOffers()
	if err != nil {
		return 0, 0, liveSummary{}, err
	}
	sinceMs := int64((clock.Now() - flipcopilot.BuyLimitWindowHours*3600) * 1000)
	recentBuys, err := userJournal.Offers().RecentBuyQtyByItem(sinceMs)
	if err != nil {
		return 0, 0, liveSummary{}, err
	}
	if recentBuys == nil {
		recentBuys = map[int64]int64{}
	}

	// Keep only the latest row per physical slot (offers already sorted
	// newest-first); rows with no slot number are judged individually.
	seen := make(map[string]bool, len(all))
	var latestPerSlot []journal.Offer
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

	var openOffers []journal.Offer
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
