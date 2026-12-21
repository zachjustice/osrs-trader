package panel

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/estimators"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
	"github.com/zachjustice/quality-flipping-algorithm/internal/taxes"
	"github.com/zachjustice/quality-flipping-algorithm/internal/wiki"
)

const (
	bucket5m int64 = 300
	bucket1h int64 = 3600

	// MinCoverage mirrors grade.MinCoverage: below this fraction of present
	// 5m buckets over the outcome span, a candidate is not labelled at all
	// rather than labelled from holes.
	MinCoverage = 0.5
)

// Sample is one (tick, item) candidate: the control's quote, the market
// state at the moment of the quote, and what actually happened afterwards.
//
// Features come from data at or before RunTS. Labels come from data after
// it. That split is the whole point of the struct, so the two groups are
// kept visually separate below and are populated by two different functions.
type Sample struct {
	RunTS  int64
	ItemID int64
	Name   string
	Limit  int64

	// --- control quote (recomputed, never read from journal.db) ---
	//
	// The WHOLE quote is carried, not a flattened copy of the numbers that
	// happened to be needed when this struct was written. Flattening is
	// what let the harness's objective drift away from the shipped one:
	// loose Qty/NetUnit/PBuyLCB/SlotHours fields still exist and still
	// multiply together after evaluate changes what they mean, so the
	// compiler has nothing to complain about and the arithmetic quietly
	// starts meaning something else. Every consumer reads the Quote (or an
	// accessor below that reads it) so there is exactly one objective.
	Quote evaluate.Quote
	// Reject is the name of the first failed check, or "" when the control
	// admits the candidate. Rows with a non-empty Reject are carried
	// through the dataset (they are still informative for fitting) but are
	// excluded from every ranking diagnostic (Tradable), so no ranking can
	// favour something the strategy would have refused.
	Reject string

	// --- state at the quote ---
	Feat Features

	// --- outcome ---
	//
	// The candidate's own label: SimulateFlip over its quote at its full
	// quantity, as if it were the only Offer. It is a conditional item
	// diagnostic, never a Portfolio outcome (see the package doc).
	Coverage float64
	Labelled bool
	YBuy     bool
	YSellOK  bool // the sell label is defined (i.e. the buy filled)
	YSell    bool
	TBuyH    float64 // NaN unless YBuy
	HoldH    float64 // NaN unless YSell
	PnL      float64
	// SoldPnL is the part of PnL that came from units actually sold at the
	// quoted sell price; MarkPnL is the part that is a mark-to-market of
	// inventory the sell window closed on. They sum to PnL. Keeping them
	// apart is what distinguishes "this flip lost money" from "this flip
	// never finished" — different problems with different fixes.
	SoldPnL  float64
	MarkPnL  float64
	Bought   int
	Sold     int
	BuyFrac  float64 // NaN when Qty == 0
	SellFrac float64 // NaN when Bought == 0
}

// --- quote accessors -----------------------------------------------------
//
// Plain numbers off the carried Quote, for the places that genuinely need
// one (a gold cost, a segment cut, a CSV column). They DERIVE from the
// Quote rather than being stored beside it, so there is no second copy to
// fall out of date. Anything that wants the OBJECTIVE calls Quote.Score()
// via BaselineScore instead of rebuilding it from these.

// Buy is the control's buy price.
func (s Sample) Buy() int { return s.Quote.Buy }

// Sell is the control's sell price.
func (s Sample) Sell() int { return s.Quote.Sell }

// Qty is the control's sized quantity.
func (s Sample) Qty() int { return s.Quote.Qty }

// NetUnit is the control's after-tax margin per unit.
func (s Sample) NetUnit() float64 { return s.Quote.NetUnit }

// FullFlow is the control's conservative fillable flow over the buy
// window, the segment variable every experiment so far has cut on.
func (s Sample) FullFlow() float64 { return s.Quote.FullFlow }

// SlotHours is the control's expected slot occupancy.
func (s Sample) SlotHours() float64 { return s.Quote.SlotHours() }

// PBuy/PBuyLCB and PSell/PSellLCB are the two probability heads, point
// estimate and Wilson lower bound.
func (s Sample) PBuy() float64     { return s.Quote.PBuy.P }
func (s Sample) PBuyLCB() float64  { return s.Quote.PBuy.LCB() }
func (s Sample) PSell() float64    { return s.Quote.RT.Est.P }
func (s Sample) PSellLCB() float64 { return s.Quote.RT.Est.LCB() }

// realizedPnL turns one Outcome into gp, taxing the sold units and marking
// any leftover to the exit bid. Same arithmetic as backtest.applyPnL,
// re-expressed here because that function is unexported and this package
// must not widen the shipped API surface for an experiment.
func realizedPnL(itemID int64, buy, sell int, o estimators.Outcome) (sold, mark float64) {
	if o.Bought == 0 {
		return 0, 0
	}
	tax := taxes.GeTaxDefault(sell, int(itemID))
	sold = float64(o.Sold) * float64(sell-tax-buy)
	if leftover := o.Bought - o.Sold; leftover > 0 && o.ExitBid != nil {
		exit := *o.ExitBid
		exitTax := taxes.GeTaxDefault(int(exit), int(itemID))
		mark = float64(leftover) * (exit - float64(exitTax) - float64(buy))
	}
	return sold, mark
}

type itemData struct {
	meta evaluate.ItemMeta
	s5m  series.MarketSeries
	s1h  series.MarketSeries
}

type wikiMappingRow struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Limit   *int64 `json:"limit"`
	Members bool   `json:"members"`
}

// loadMapping fetches /mapping (cached ~3 days by the wiki client) for buy
// limits and members flags.
func loadMapping(ctx context.Context, cfg *config.Config) (map[int64]wikiMappingRow, error) {
	wc, err := wiki.NewClient(cfg.CacheDir, cfg.UserAgent, cfg.Concurrency)
	if err != nil {
		return nil, err
	}
	raw, err := wc.Mapping(ctx)
	if err != nil {
		return nil, err
	}
	var rows []wikiMappingRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, fmt.Errorf("panel: decode mapping: %w", err)
	}
	out := make(map[int64]wikiMappingRow, len(rows))
	for _, r := range rows {
		out[r.ID] = r
	}
	return out, nil
}

// Tick is one historical scoring moment and the candidate set journaled for
// it.
type Tick struct {
	RunTS   int64
	ItemIDs []int64
}

// LoadTicks reads one Account's journaled candidate sets: one Tick per
// scoring MOMENT, carrying every item any Recommendation at or above minSemantics
// scored at that moment, ascending by timestamp.
//
// A tick is a moment and not a Recommendation because several Recommendations legitimately share
// one created_at_ms: a scheduled Recommendation
// (journal.SemanticsScheduledRecommendation and earlier) was scored once per
// trade-horizon tier off ONE snapshot, and all of them were journaled at
// that single instant. The old schema could not say
// that -- Recommendation ids were unix seconds, so each tier had to be nudged to its
// own second -- and the rest of this package still assumes what that nudge
// faked: panel.ByTick and validate both key candidates by Tick.RunTS, so
// two ticks at one timestamp would double-count every item the tiers share
// and would order nondeterministically against each other. Unioning them
// here keeps one moment one tick, and makes the returned order total.
//
// owner is required. The panel harness compares scoring changes against a
// record of what was actually scored, and two Portfolios' shortlists are two
// different records -- pooling them would measure nobody's strategy.
//
// A Recommendation served on request (journal.ServedSemantics) is never a
// tick, whatever minSemantics says: its created_at_ms is a poll, not a
// scoring moment, and its items are what the operator filters and the Character's gold
// left of the snapshot, not the candidate set that was scored.
//
// The journal supplies ONLY the (Recommendation, item) pairs. Its stored p_buy/p_sell
// columns are deliberately not read — see the package doc comment.
//
// outcomeSpanH is the outcome window width in hours (typically
// cfg.HorizonHours + cfg.SellWindowHours). endTS caps the panel: only ticks
// whose ENTIRE outcome window (runTS + outcomeSpanH) closed at or before
// endTS are returned. Pass endTS=0 for "no cap".
//
// outcomeSpanH is a fact about the COMPARISON, not about the configuration
// being compared: a parameter sweep passes the widest arm's span for every
// arm, so all arms share one tick set; a single-configuration caller passes
// its own and nothing changes. The cap exists because market.db and
// journal.db are live: a collector is appending 5m buckets and the web
// scheduler is journaling Recommendations while an experiment is being analysed.
// Without pinning, two builds of "the same" panel differ at the recent end —
// newly arrived buckets flip still-uncovered candidates from unlabelled to
// labelled and shift the newest evaluation window. That is not a small
// effect: it moved a window-3 control result by 9% between two builds an
// hour apart. Any number meant to be compared against another must come from
// a panel built with the same cap.
func LoadTicks(cfg *config.Config, owner journal.PortfolioOwner, minSemantics int64, minCandidates int, outcomeSpanH float64, endTS int64) ([]Tick, error) {
	j, err := journal.Open(cfg.JournalPath)
	if err != nil {
		return nil, err
	}
	defer j.Close()
	pf, err := j.PortfolioFor(context.Background(), owner)
	if err != nil {
		return nil, err
	}

	recommendations, err := pf.AllRecommendations()
	if err != nil {
		return nil, err
	}
	// A Recommendation's identity says nothing about when it happened, so semantics
	// and the tick's own timestamp are both read off the Recommendation row.
	sem := make(map[int64]int64, len(recommendations))
	tickTS := make(map[int64]int64, len(recommendations))
	for _, recommendation := range recommendations {
		sem[recommendation.RecommendationID] = recommendation.Semantics
		tickTS[recommendation.RecommendationID] = recommendation.CreatedAtMs / 1000
	}

	sugs, err := pf.LoadSuggestions(nil, nil)
	if err != nil {
		return nil, err
	}
	cutoff := int64(math.MaxInt64)
	if endTS > 0 {
		cutoff = endTS - int64(outcomeSpanH*3600)
	}
	// Keyed by the moment, not the Recommendation, and a SET rather than a slice: two
	// tiers of one tick overlap heavily, and the same item scored twice at
	// one instant is one candidate, not two.
	byTickTS := map[int64]map[int64]struct{}{}
	for _, s := range sugs {
		if sem[s.RecommendationID] < minSemantics || journal.ServedSemantics(sem[s.RecommendationID]) ||
			tickTS[s.RecommendationID] > cutoff {
			continue
		}
		ts := tickTS[s.RecommendationID]
		ids, ok := byTickTS[ts]
		if !ok {
			ids = map[int64]struct{}{}
			byTickTS[ts] = ids
		}
		ids[s.ItemID] = struct{}{}
	}

	out := make([]Tick, 0, len(byTickTS))
	for ts, idSet := range byTickTS {
		if len(idSet) < minCandidates {
			continue
		}
		ids := make([]int64, 0, len(idSet))
		for id := range idSet {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		out = append(out, Tick{RunTS: ts, ItemIDs: ids})
	}
	// Total, because RunTS is now unique across the returned ticks.
	sort.Slice(out, func(i, j int) bool { return out[i].RunTS < out[j].RunTS })
	return out, nil
}

// BuildOptions selects which evaluator builds the panel's control column.
//
// The ZERO VALUE IS THE SHIPPED CONTROL -- evaluate.Evaluate itself, with
// each leg's recency half-life coupled to its window -- and that must stay
// true. Every number in tuning/CHANGELOG.md that came off this harness was
// measured against it, so a zero value that quietly meant something else
// would silently invalidate the record rather than fail.
//
// Experiment names any other arm by its identity, e.g. the recency floor as
// recency-half-life with both legs' half-lives stated explicitly. A
// half-life <= 0 means no recency weighting at all, which is a legitimate
// arm and is not rejected.
//
// The WINDOWS are deliberately not settable here. LoadTicks' outcome span,
// labelSample's SimulateFlip windows and the slot accounting each derive
// their windows from cfg independently, and a quote scored over one window
// whose label was simulated over another measures nothing. Sweeping a
// window means sweeping cfg, one panel build per cell.
//
// It is read-only and copied by value into Build's workers, so it is safe
// under the per-tick fan-out.
type BuildOptions struct {
	Experiment evaluate.Experiment
}

// control runs the evaluator these options select. The zero Experiment is
// evaluate.Evaluate itself (see evaluate.EvaluateExperiment), so the
// default arm cannot drift away from the shipped path even by a rounding.
func (o BuildOptions) control(meta evaluate.ItemMeta, s5m, s1h series.MarketSeries, cfg *config.Config, now float64) evaluate.Evaluation {
	return evaluate.EvaluateExperiment(o.Experiment, meta, s5m, s1h, nil, cfg, now)
}

// Build produces one Sample per (tick, candidate) pair.
//
// For each pair it reconstructs the market as of the tick from market.db,
// runs the unmodified control evaluator on it, extracts the state features
// from the same strictly-past series, and derives the labels from the
// buckets after the tick via SimulateFlip.
//
// The 1h series handed to the control is sliced to FULLY COMPLETED hours
// (ts + 3600 <= tick). The hour bucket a tick falls inside is a rollup of
// 5m buckets on both sides of the tick, so admitting it would feed the
// evaluator data from after the moment it is supposed to be deciding at.
// endTS and the ticks (from LoadTicks) must be consistent: endTS bounds the
// market data loaded, and the outcomeSpanH passed to LoadTicks determines
// which ticks are included. Both must match the comparison's pinned outcome
// boundary, so a rebuild sees exactly the buckets the first build saw.
func Build(ctx context.Context, cfg *config.Config, ticks []Tick, endTS int64, opts BuildOptions, progress func(done, total int)) ([]Sample, error) {
	// Pin first so the labelled windows below are the ones the Quote is
	// priced at; EvaluateExperiment pins again, which is idempotent.
	cfg = opts.Experiment.PinWindows(cfg)
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	defer st.Close()

	idSet := map[int64]struct{}{}
	for _, t := range ticks {
		for _, id := range t.ItemIDs {
			idSet[id] = struct{}{}
		}
	}
	ids := make([]int64, 0, len(idSet))
	for id := range idSet {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })

	var upto *int64
	if endTS > 0 {
		upto = &endTS
	}
	raw, err := st.LoadAllSeries(ids, nil, upto)
	if err != nil {
		return nil, err
	}
	mapping, err := loadMapping(ctx, cfg)
	if err != nil {
		return nil, err
	}

	items := make(map[int64]*itemData, len(ids))
	for _, id := range ids {
		pts := raw[id]
		if len(pts) == 0 {
			continue
		}
		m, ok := mapping[id]
		if !ok || m.Limit == nil || *m.Limit == 0 {
			continue
		}
		rows := toRows(pts)
		s5m := series.FromDB(rows, rows[0].Timestamp, rows[len(rows)-1].Timestamp, bucket5m)
		items[id] = &itemData{
			meta: evaluate.ItemMeta{ID: id, Name: m.Name, Limit: *m.Limit, Members: m.Members},
			s5m:  s5m,
			s1h:  s5m.To1h(),
		}
	}

	lookbackS := int64(evaluate.LookbackHours * 3600)
	horizonS := int64(cfg.HorizonHours * 3600)
	sellWindowS := int64(cfg.SellWindowHours * 3600)

	// Ticks are independent: each reads its own strictly-past slice of an
	// immutable series and writes only its own bucket of results. Fanning
	// them out keeps a full-panel rebuild (tens of thousands of evaluator
	// calls) to something a person will actually wait for. Results are
	// collected per tick and concatenated in tick order afterwards, so the
	// output is deterministic regardless of completion order.
	perTick := make([][]Sample, len(ticks))
	workers := runtime.NumCPU()
	if workers > len(ticks) {
		workers = len(ticks)
	}
	if workers < 1 {
		workers = 1
	}
	var next int64 = -1
	var done int64
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				ti := int(atomic.AddInt64(&next, 1))
				if ti >= len(ticks) {
					return
				}
				perTick[ti] = buildTick(ticks[ti], items, cfg, opts, lookbackS, horizonS, sellWindowS)
				if progress != nil {
					progress(int(atomic.AddInt64(&done, 1)), len(ticks))
				}
			}
		}()
	}
	wg.Wait()

	var out []Sample
	for _, rows := range perTick {
		out = append(out, rows...)
	}
	return out, nil
}

// buildTick evaluates every candidate at one tick. It is pure with respect
// to the shared inputs: items' series are immutable (series.MarketSeries
// hands out copies), so concurrent ticks cannot interfere.
func buildTick(tick Tick, items map[int64]*itemData, cfg *config.Config, opts BuildOptions, lookbackS, horizonS, sellWindowS int64) []Sample {
	t0 := tick.RunTS
	out := make([]Sample, 0, len(tick.ItemIDs))
	for _, id := range tick.ItemIDs {
		it, ok := items[id]
		if !ok {
			continue
		}
		// Strictly-past inputs. The 5m series ends one bucket before the
		// tick; the 1h series ends at the last fully completed hour.
		hist5m := it.s5m.Slice(t0-lookbackS, t0-bucket5m)
		hist1h := it.s1h.Slice(it.s1h.Start, t0-bucket1h)
		if hist5m.Len() == 0 {
			continue
		}

		ev := opts.control(it.meta, hist5m, hist1h, cfg, float64(t0))
		if ev.Best == nil {
			continue
		}
		q := ev.Best

		s := Sample{
			RunTS: t0, ItemID: id, Name: it.meta.Name, Limit: it.meta.Limit,
			Quote: *q,
			TBuyH: math.NaN(), HoldH: math.NaN(),
			BuyFrac: math.NaN(), SellFrac: math.NaN(),
		}
		if r := ev.Rejected(); r != nil {
			s.Reject = *r
		}
		s.Feat = ExtractFeatures(hist5m, q.Buy, q.Sell, q.PBuy.P, q.BuyWaitH, float64(t0))

		labelSample(&s, it, t0, horizonS, sellWindowS, cfg)
		out = append(out, s)
	}
	return out
}

// labelSample fills in the outcome half of a Sample from the buckets after
// the tick, via the canonical SimulateFlip.
func labelSample(s *Sample, it *itemData, t0, horizonS, sellWindowS int64, cfg *config.Config) {
	spanEnd := t0 + horizonS + sellWindowS
	span := it.s5m.Slice(t0, spanEnd)
	if span.Len() == 0 {
		return
	}
	qty := s.Qty()
	o := estimators.SimulateFlip(span, s.Buy(), s.Sell(), float64(t0),
		cfg.HorizonHours, cfg.SellWindowHours, &qty, estimators.ReplayFillRate)

	if o.NExpected > 0 {
		s.Coverage = float64(o.NPresent) / float64(o.NExpected)
	}
	if s.Coverage < MinCoverage {
		return
	}
	s.Labelled = true
	s.YBuy = o.BuyTouchTS != nil
	if s.YBuy {
		s.TBuyH = float64(*o.BuyTouchTS-t0) / 3600.0
		s.YSellOK = true
		s.YSell = o.SellTouchTS != nil
		if s.YSell && o.HoldH != nil {
			s.HoldH = *o.HoldH
		}
	}
	s.SoldPnL, s.MarkPnL = realizedPnL(s.ItemID, s.Buy(), s.Sell(), o)
	s.PnL = s.SoldPnL + s.MarkPnL
	s.Bought, s.Sold = o.Bought, o.Sold
	if s.Qty() > 0 {
		s.BuyFrac = float64(o.Bought) / float64(s.Qty())
	}
	if o.Bought > 0 {
		s.SellFrac = float64(o.Sold) / float64(o.Bought)
	}
}

func toRows(pts []store.SeriesPoint) []series.Row {
	out := make([]series.Row, len(pts))
	for i, p := range pts {
		r := series.Row{Timestamp: p.Timestamp}
		if p.AvgLowPrice != nil {
			v := float64(*p.AvgLowPrice)
			r.AvgLowPrice = &v
		}
		if p.AvgHighPrice != nil {
			v := float64(*p.AvgHighPrice)
			r.AvgHighPrice = &v
		}
		lv := float64(p.LowPriceVolume)
		hv := float64(p.HighPriceVolume)
		r.LowPriceVolume = &lv
		r.HighPriceVolume = &hv
		out[i] = r
	}
	return out
}
