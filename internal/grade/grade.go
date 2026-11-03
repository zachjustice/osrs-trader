// Package grade closes the improvement loop: it replays a journaled
// Recommendation suggestion against the 5-minute data `flip collect` actually
// gathered, and reports whether the prediction came true.
//
// The replay is deliberately not a bespoke grading formula. It calls
// estimators.SimulateFlip — the same canonical fill event evaluate() and
// backtest use to decide whether a buy and then a sell would have touched —
// against a series.MarketSeries built from the real rows over
// [Recommendation start, Recommendation start + buy_window + sell_window].
// Grading a suggestion through
// the identical function that scored it in the first place is what makes
// the comparison meaningful: any drift between "what we predicted" and
// "what we're checking it against" would show up as false miscalibration,
// not a real one.
//
// A suggestion becomes gradeable once that whole span has elapsed — the buy
// may fill anywhere inside the buy window, and the sell then gets a full
// sell window measured from wherever the buy actually touched, so the
// worst-case span to search is horizon+sell_window measured from the
// Recommendation's
// created_at_ms, not from "now".
//
// That start is read from the Recommendation, never from its id.
// Recommendation ids are opaque
// database identities now (see internal/journal); the arithmetic that used
// to add durations to a recommendation id was only ever correct because the old schema
// overloaded a Unix second as identity, and it silently produced nonsense
// for the scheduler's tier-offset ids. Suggestions that haven't reached that point yet come back
// as pending, never guessed at on a still-open window. A suggestion whose
// searched span has too many missing 5-minute buckets in market.db — the
// store never backfills on its own — is downgraded to "no_data" rather than
// scored on holes, even if SimulateFlip found an apparent touch in what
// little data is there.
//
// Grade's profit is a touch diagnostic (TouchDiagnosticVersion), not a
// realized one: a touch credits the suggestion's whole quantity at its
// quoted prices, because the fill walk runs without a quantity. Touch rates,
// waits and holds are what grade measures; how much a Portfolio actually
// sells is the replay's question.
//
// Calibration aggregates (predicted vs. realized touch rates, hold time,
// touch-imputed profit) must be grouped by recommendations.semantics, never by comparing a
// suggestion's timestamp against git history. semantics is the version of
// what a journaled row's own columns *mean* — a rewrite that changes how
// e.g. p_buy or net_unit is computed bumps it — so two rows can sit next to
// each other in journal.db, look alike, and still be answering different
// questions. Averaging them together would silently corrupt the read that
// /tune depends on to decide whether a change actually helped. Every
// grouping function in this package takes that grouping as seriously as the
// fill simulation itself.
//
// The same argument applies a second time, on a second axis: the
// trade-horizon TIER a suggestion was scored under. A 30-minute round trip
// and an 8-hour round trip are asking the market different questions, and
// their fill rates are different measurements — pooling them yields a
// number that describes no tier. A scheduler tick journals one Recommendation
// row per
// configured tier, so a journal that has served a running web app holds four
// tiers interleaved in time; this is history in the operator's own database,
// not a hypothetical. Grouping is therefore
// by the (semantics, tier) pair: semantics for what a row's columns MEAN,
// tier for what deadline they were measured against. Neither dimension
// substitutes for the other.
//
// A Recommendation served on request (journal.ServedSemantics) adds a third
// concern: it is one Account's poll, and a client polling every few seconds
// saves the same Suggestion -- same item, same tier, same Market Snapshot --
// many times over. Those copies are one exposure of the strategy to the
// market, not many, so calibration counts each (semantics, item, tier,
// score_generated_at_ms) once per Account, keeping the earliest request as
// the exposure whose window opens at its created_at_ms. Every copy is still
// graded and reported (GradedSuggestion.PollingCopy); only aggregates that
// need independent exposures skip the copies. Rows of any other semantics,
// and served rows whose snapshot time is unknown, are never collapsed:
// nothing about them identifies two as one exposure. Decisions are not
// deduplicated by snapshot at all -- each is a real choice with its own
// identity (DecisionCalibration).
package grade

import (
	"context"
	"math"
	"sort"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/estimators"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/series"
	"github.com/zachjustice/osrs-trader/internal/store"
	"github.com/zachjustice/osrs-trader/internal/taxes"
)

// CalibrationWilsonZ is the confidence multiplier used for decision-level
// calibration intervals. It is deliberately separate from the strategy's
// WilsonZ: calibration reports a conventional 95% interval and must not
// change scoring semantics.
const CalibrationWilsonZ = 1.96

// DecisionTouch is the raw-market result for one operator decision. It is
// intentionally independent of SimulateFlip's participation/fill-rate
// assumptions: a decision calibration asks only whether the exact price on
// screen was touched in the collected market data.
type DecisionTouch struct {
	Decision    journal.Decision
	Semantics   int64
	Action      string
	BuyTouchTS  *int64
	SellTouchTS *int64
	Complete    bool
	Coverage    float64
}

// DecisionCalibrationSummary is one semantics/action cohort. Buy rates use
// every complete-coverage decision; sell rates are conditional on a buy
// touch. Predicted values are the journaled LCBs for the matching suggestion.
type DecisionCalibrationSummary struct {
	Semantics      int64
	TierMinutes    int
	Action         string
	N              int
	NoData         int
	Linked         int
	Unlinked       int
	BuyN           int
	SellN          int
	BuyPredLCB     float64
	BuyRealized    float64
	BuyGap         float64
	BuyWilsonLow   float64
	BuyWilsonHigh  float64
	SellPredLCB    float64
	SellRealized   float64
	SellGap        float64
	SellWilsonLow  float64
	SellWilsonHigh float64
	buyPredN       int
	sellPredN      int
}

// BuyPredN and SellPredN expose whether a predicted population exists without
// making the bookkeeping counters part of the public report shape.
func (s DecisionCalibrationSummary) BuyPredN() int  { return s.buyPredN }
func (s DecisionCalibrationSummary) SellPredN() int { return s.sellPredN }

// WilsonInterval returns the inclusive Wilson score interval for successes /
// trials. Empty samples return zero bounds.
func WilsonInterval(successes, trials int, z float64) (float64, float64) {
	if trials <= 0 {
		return 0, 0
	}
	n := float64(trials)
	p := float64(successes) / n
	z2 := z * z
	denom := 1 + z2/n
	center := (p + z2/(2*n)) / denom
	half := z * math.Sqrt(p*(1-p)/n+z2/(4*n*n)) / denom
	return math.Max(0, center-half), math.Min(1, center+half)
}

// TouchDiagnosticVersion identifies the meaning of TouchImputedProfit, on a
// graded row and summed in a CalibrationSummary: the full quoted quantity at
// the quoted prices when both prices touched, and the full quantity marked
// at the last bid when only the buy did. It is a touch statistic, not a
// fill: a price touch says nothing about how many units the market would
// have taken, so the figure is reported under this name and version and is
// never called realized or Flip profit. Sold profit, from walking quantity
// through persistent resources, is `flip backtest`'s
// economics.sold_profit_gp. The version changes whenever the definition
// does.
const TouchDiagnosticVersion = 1

// MinCoverage is the floor on a graded suggestion's fraction of present
// (vs. expected) 5-minute buckets across its searched span. Below this, a
// suggestion is reported as "no_data" regardless of what SimulateFlip found
// in the sparse data that is there — a touch computed from mostly-missing
// buckets isn't an honest grade. This is a named constant, not an operator
// knob.
const MinCoverage = 0.5

// Status is a graded suggestion's outcome.
type Status string

const (
	// StatusFilled means both the buy and the sell touched within their
	// windows — a completed round trip.
	StatusFilled Status = "filled"
	// StatusBuyOnly means the buy touched but the sell never did within
	// its window — a stuck position, marked to the last observed bid.
	StatusBuyOnly Status = "buy_only"
	// StatusNoFill means the buy itself never touched.
	StatusNoFill Status = "no_fill"
	// StatusNoData means there wasn't enough 5-minute coverage over the
	// searched span to grade the suggestion honestly, whatever
	// SimulateFlip's raw touch result was.
	StatusNoData Status = "no_data"
)

// GradedSuggestion is one journaled suggestion's grading result.
type GradedSuggestion struct {
	// Sug is the journaled suggestion this result is for.
	Sug journal.Suggestion
	// RecommendationCreatedAtMs is when the Recommendation that produced Sug was created -- the
	// moment its buy window opens. It is carried on the result because
	// Sug.RecommendationID is opaque identity and cannot be read as a time.
	RecommendationCreatedAtMs int64
	// ScoreGeneratedAtMs is the Recommendation's own score-generation time, nil when
	// unknown. It is a separate fact from RecommendationCreatedAtMs (the Recommendation's event
	// time) and from RecommendationID (opaque identity) -- never inferred from either.
	// GradeSuggestion (which only ever sees a bare recommendationCreatedAtMs, not the
	// whole Recommendation) leaves this nil; GradeAll fills it in from the Recommendation row
	// after grading, the same way it already does for RecommendationCreatedAtMs.
	ScoreGeneratedAtMs *int64
	// Semantics is the Recommendation's recommendations.semantics. GradeAll
	// fills it in alongside the two times.
	Semantics int64
	// PollingCopy is true when an earlier request by the same Account
	// already saved this item, at this tier and semantics, from the same
	// Market Snapshot (see the package doc comment): the row is graded and
	// reported, but aggregates over independent exposures do not count it.
	// GradeAll sets it; only served semantics with a known snapshot time can
	// be a copy.
	PollingCopy bool
	// Status is the outcome bucket (see the Status constants).
	Status Status
	// BuyTouchTS/SellTouchTS are unix-second timestamps, nil when that
	// side never touched (or was never graded far enough to check).
	BuyTouchTS  *int64
	SellTouchTS *int64
	// TouchImputedProfit is the touch diagnostic (TouchDiagnosticVersion),
	// in gp. For StatusFilled it is the journaled net_unit*qty: the whole
	// quantity credited at the quoted prices because both prices touched,
	// however few units the touching buckets could actually have filled.
	// For StatusBuyOnly it is the whole quantity marked post-tax at the
	// last observed raw bid. Zero for StatusNoFill and StatusNoData. It is
	// not realized profit: no quantity is walked, so it is neither sold
	// units nor a Flip's profit.
	TouchImputedProfit float64
	// Coverage is the fraction (present buckets / expected buckets) of
	// the searched span actually found in market.db.
	Coverage float64
}

// ScoreAgeMs is the Market Snapshot's age when the Recommendation was
// requested: created_at_ms minus score_generated_at_ms, nil when the score
// time is unknown. It is the freshness fact; the window itself always opens
// at created_at_ms.
func (g GradedSuggestion) ScoreAgeMs() *int64 {
	if g.ScoreGeneratedAtMs == nil {
		return nil
	}
	age := g.RecommendationCreatedAtMs - *g.ScoreGeneratedAtMs
	return &age
}

// sellWindowHoursOf returns the sell window a suggestion was scored under.
// Older journal rows, from before sell_window_hours was tracked, have no
// stored value; those fall back to horizon_hours, the semantics those rows
// were journaled under.
func sellWindowHoursOf(sug journal.Suggestion) float64 {
	if sug.SellWindowHours != nil {
		return *sug.SellWindowHours
	}
	return sug.HorizonHours
}

// TierMinutesOf derives the trade-horizon tier a suggestion was scored
// under, in minutes covering BOTH legs, from the window stored on the row
// itself. A tier splits 50/50 (config.tierWindows), so the tier is
// horizon_hours * 120.
//
// It reads horizon_hours rather than the configured tier list on purpose:
// journal.db is an operator record that outlives any one config. Rows
// journaled before tiers existed carry 1.5h/1.5h — a 180-minute tier that
// may match nothing currently configured — and rows survive a config edit
// that drops a tier entirely. Such rows are reported under their OWN
// derived tier: never dropped, and never snapped to the nearest configured
// tier, which would silently file a measurement under a deadline it was not
// taken at. The rounding to whole minutes only absorbs float noise in the
// stored hours (2.0000000001h is still 240), not a genuinely different
// window.
func TierMinutesOf(sug journal.Suggestion) int {
	return tierMinutesFromHours(sug.HorizonHours)
}

// tierMinutesFromHours is TierMinutesOf's arithmetic, shared with the
// decision path, which reads its horizon out of a Recommendation's config_json
// rather than off a suggestion row. A non-positive horizon (an unreadable or
// pre-tier Recommendation config) yields 0, the "unknown tier" bucket, rather than a
// nonsense negative stratum.
func tierMinutesFromHours(horizonH float64) int {
	if horizonH <= 0 {
		return 0
	}
	return int(math.Round(horizonH * 120.0))
}

// postTaxExit is the per-unit P&L of exiting a stuck buy_only position at
// exitPrice, routed through the real taxes package (with exemptions) rather
// than a bespoke tax calc — the same function evaluate() and backtest use,
// so a buy_only mark and a real trade agree on what tax would be owed.
func postTaxExit(sug journal.Suggestion, exitPrice float64) float64 {
	tax := taxes.GeTaxDefault(int(exitPrice), int(sug.ItemID))
	return exitPrice - float64(tax) - float64(sug.BuyPrice)
}

// toSeriesRows adapts store.SeriesPoint (market.db's row shape) to
// series.Row (the shape series.FromDB consumes), widening the integer
// price/volume columns to float64 as series.MarketSeries requires.
func toSeriesRows(pts []store.SeriesPoint) []series.Row {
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
		r.LowPriceVolume = &lv
		hv := float64(p.HighPriceVolume)
		r.HighPriceVolume = &hv
		out[i] = r
	}
	return out
}

// GradeSuggestion scores one suggestion against its item's 5-minute series
// via SimulateFlip — the canonical fill event, the same function
// evaluate()/backtest call.
//
// recommendationCreatedAtMs is the Recommendation's own created_at_ms: the moment the buy window
// opens, and the only thing a window may be measured from.
//
// seriesRows are store.LoadItemSeries/LoadAllSeries-shaped rows spanning at
// least [Recommendation start, Recommendation start + buy_window + sell_window]; a shorter or
// empty span still works — series.FromDB builds whatever grid the rows
// cover, and SimulateFlip's censoring naturally reports low coverage via
// NPresent/NExpected rather than erroring.
func GradeSuggestion(sug journal.Suggestion, recommendationCreatedAtMs int64, seriesRows []store.SeriesPoint) GradedSuggestion {
	recommendationTS := recommendationCreatedAtMs / 1000
	buyWindowH := sug.HorizonHours
	sellWindowH := sellWindowHoursOf(sug)

	if len(seriesRows) == 0 {
		return GradedSuggestion{Sug: sug, RecommendationCreatedAtMs: recommendationCreatedAtMs, Status: StatusNoData, Coverage: 0.0}
	}

	start := recommendationTS
	if seriesRows[0].Timestamp < start {
		start = seriesRows[0].Timestamp
	}
	end := recommendationTS + int64((buyWindowH+sellWindowH)*3600)
	if last := seriesRows[len(seriesRows)-1].Timestamp; last > end {
		end = last
	}
	s := series.FromDB(toSeriesRows(seriesRows), start, end, store.BucketSeconds)

	outcome := estimators.SimulateFlip(
		s, int(sug.BuyPrice), int(sug.SellPrice), float64(recommendationTS),
		buyWindowH, sellWindowH, nil, estimators.ReplayFillRate,
	)

	var coverage float64
	if outcome.NExpected > 0 {
		coverage = float64(outcome.NPresent) / float64(outcome.NExpected)
	}

	if outcome.BuyTouchTS == nil {
		return GradedSuggestion{Sug: sug, RecommendationCreatedAtMs: recommendationCreatedAtMs, Status: StatusNoFill, Coverage: coverage}
	}

	if outcome.SellTouchTS != nil {
		return GradedSuggestion{
			Sug:                       sug,
			RecommendationCreatedAtMs: recommendationCreatedAtMs,
			Status:                    StatusFilled,
			BuyTouchTS:                outcome.BuyTouchTS,
			SellTouchTS:               outcome.SellTouchTS,
			TouchImputedProfit:        sug.NetUnit * float64(sug.Qty),
			Coverage:                  coverage,
		}
	}

	// Buy filled, sell didn't: mark the stuck position to the last
	// observed raw bid in the sell window (approximate exit, not a
	// realized trade), via the real taxes package.
	mark := 0.0
	if outcome.ExitBid != nil {
		mark = postTaxExit(sug, *outcome.ExitBid) * float64(sug.Qty)
	}
	return GradedSuggestion{
		Sug:                       sug,
		RecommendationCreatedAtMs: recommendationCreatedAtMs,
		Status:                    StatusBuyOnly,
		BuyTouchTS:                outcome.BuyTouchTS,
		TouchImputedProfit:        mark,
		Coverage:                  coverage,
	}
}

// readyTS is the wall-clock timestamp (unix seconds) at which a suggestion
// becomes gradeable: its Recommendation's creation time + horizon + sell_window. The
// buy may fill anywhere in the buy window, and the sell then gets a full
// sell window after wherever it actually touched, so the worst-case
// searched span is horizon + sell_window measured from the Recommendation's start.
func readyTS(sug journal.Suggestion, recommendationCreatedAtMs int64) float64 {
	return float64(recommendationCreatedAtMs)/1000 + (sug.HorizonHours+sellWindowHoursOf(sug))*3600
}

// GradeAll grades every gradeable suggestion ONE Account journaled in
// cfg.JournalPath against cfg.DBPath, and returns (graded, pending). Each
// graded row carries its Recommendation's times and semantics, and served
// rows that repeat an earlier poll's exposure are marked PollingCopy. now is
// the caller's wall-clock read (through internal/clock at the CLI edge) —
// this function itself stays pure so it is testable without the
// environment.
//
// owner is required and has no default: market.db is shared and
// rebuildable, but a suggestion and its grade are one Character's record, and
// blending two Portfolios' rows would corrupt exactly the calibration /tune
// reads. sinceHours bounds by the Recommendation's created_at_ms, not by its id.
//
// A suggestion is gradeable once readyTS(suggestion) <= now. Suggestions
// whose market.db coverage over the searched span is below MinCoverage come
// back with Status StatusNoData rather than being scored on holes, even if
// GradeSuggestion found an apparent touch in the fragment that is there.
func GradeAll(cfg *config.Config, owner journal.PortfolioOwner, sinceHours *float64, now float64) ([]GradedSuggestion, []journal.Suggestion, error) {
	j, err := journal.Open(cfg.JournalPath, journal.WithOperatorConfig(cfg))
	if err != nil {
		return nil, nil, err
	}
	defer j.Close()
	pf, err := j.PortfolioFor(context.Background(), owner)
	if err != nil {
		return nil, nil, err
	}

	var sinceMs *int64
	if sinceHours != nil {
		v := int64((now - *sinceHours*3600) * 1000)
		sinceMs = &v
	}
	recommendationTimes, err := recommendationTimesByID(pf)
	if err != nil {
		return nil, nil, err
	}
	rows, err := pf.LoadSuggestions(sinceMs, nil)
	if err != nil {
		return nil, nil, err
	}

	var pending, ready []journal.Suggestion
	for _, s := range rows {
		rt, ok := recommendationTimes[s.RecommendationID]
		if !ok {
			// Unreachable while the composite foreign key stands: a
			// suggestion cannot outlive its Recommendation. Skipping beats grading it
			// from a start time this code would have to invent.
			continue
		}
		if readyTS(s, rt.CreatedAtMs) > now {
			pending = append(pending, s)
		} else {
			ready = append(ready, s)
		}
	}

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return nil, nil, err
	}
	defer st.Close()

	seriesByItem := map[int64][]store.SeriesPoint{}
	if len(ready) > 0 {
		itemIDSet := map[int64]struct{}{}
		minRecommendationTS := recommendationTimes[ready[0].RecommendationID].CreatedAtMs / 1000
		for _, s := range ready {
			itemIDSet[s.ItemID] = struct{}{}
			if ts := recommendationTimes[s.RecommendationID].CreatedAtMs / 1000; ts < minRecommendationTS {
				minRecommendationTS = ts
			}
		}
		itemIDs := make([]int64, 0, len(itemIDSet))
		for id := range itemIDSet {
			itemIDs = append(itemIDs, id)
		}
		sort.Slice(itemIDs, func(i, j int) bool { return itemIDs[i] < itemIDs[j] })

		seriesByItem, err = st.LoadAllSeries(itemIDs, &minRecommendationTS, nil)
		if err != nil {
			return nil, nil, err
		}
	}

	graded := make([]GradedSuggestion, 0, len(ready))
	for _, s := range ready {
		rt := recommendationTimes[s.RecommendationID]
		g := GradeSuggestion(s, rt.CreatedAtMs, seriesByItem[s.ItemID])
		if g.Status != StatusNoData && g.Coverage < MinCoverage {
			g = GradedSuggestion{Sug: s, RecommendationCreatedAtMs: rt.CreatedAtMs, Status: StatusNoData, Coverage: g.Coverage}
		}
		g.ScoreGeneratedAtMs = rt.ScoreGeneratedAtMs
		g.Semantics = rt.Semantics
		graded = append(graded, g)
	}
	markPollingCopies(graded)
	return graded, pending, nil
}

// Exposure identifies one market exposure of a served Suggestion within
// one Account (GradeAll never sees two Accounts): the semantics, the item,
// the tier it was priced under and the Market Snapshot it was scored from.
// A Recommendation id is deliberately absent -- every poll has its own.
type Exposure struct {
	semantics          int64
	itemID             int64
	tierMinutes        int
	scoreGeneratedAtMs int64
}

// ServedExposure is the Exposure of an item served under semantics and tier
// from the snapshot scored at scoreGeneratedAtMs. It reports false for any
// other semantics or an unknown snapshot time: nothing then identifies two
// rows as one exposure.
func ServedExposure(semantics, itemID int64, tierMinutes int, scoreGeneratedAtMs *int64) (Exposure, bool) {
	if !journal.ServedSemantics(semantics) || scoreGeneratedAtMs == nil {
		return Exposure{}, false
	}
	return Exposure{semantics, itemID, tierMinutes, *scoreGeneratedAtMs}, true
}

// markPollingCopies marks every served row whose exposure an earlier
// request already holds. The exposure is the copy with the earliest
// created_at_ms; two requests in one millisecond are ordered by id only to
// make the choice deterministic, never as a time.
func markPollingCopies(graded []GradedSuggestion) {
	first := map[Exposure]int{}
	for i, g := range graded {
		k, ok := ServedExposure(g.Semantics, g.Sug.ItemID, TierMinutesOf(g.Sug), g.ScoreGeneratedAtMs)
		if !ok {
			continue
		}
		j, ok := first[k]
		if !ok {
			first[k] = i
			continue
		}
		held := graded[j]
		if g.RecommendationCreatedAtMs < held.RecommendationCreatedAtMs ||
			(g.RecommendationCreatedAtMs == held.RecommendationCreatedAtMs && g.Sug.RecommendationID < held.Sug.RecommendationID) {
			graded[j].PollingCopy = true
			first[k] = i
		} else {
			graded[i].PollingCopy = true
		}
	}
}

// recommendationTimes is the set of a Recommendation's facts that a suggestion needs to be
// dated and stratified without asking its opaque identity to mean a time: created_at_ms is
// the Recommendation's event time, score_generated_at_ms its separate, nullable
// score-generation time, and semantics what its columns mean. They always travel together, so recommendationTimesByID
// indexes them as one value rather than parallel maps that could drift.
type recommendationTimes struct {
	CreatedAtMs        int64
	ScoreGeneratedAtMs *int64
	Semantics          int64
}

// recommendationTimesByID indexes one Portfolio's Recommendations by id.
func recommendationTimesByID(pf *journal.Portfolio) (map[int64]recommendationTimes, error) {
	recommendations, err := pf.AllRecommendations()
	if err != nil {
		return nil, err
	}
	out := make(map[int64]recommendationTimes, len(recommendations))
	for _, recommendation := range recommendations {
		out[recommendation.RecommendationID] = recommendationTimes{CreatedAtMs: recommendation.CreatedAtMs,
			ScoreGeneratedAtMs: recommendation.ScoreGeneratedAtMs, Semantics: recommendation.Semantics}
	}
	return out, nil
}

// CalibrationSummary is predicted-vs-realized fill rates, profit, and hold
// time aggregated over a set of graded suggestions. Zero value fields
// (PredHoldH/RealHoldH nil, everything else 0) when N is 0.
type CalibrationSummary struct {
	// N is the number of scored (non-StatusNoData) suggestions this
	// summary was built from. NoData is how many more were excluded.
	N      int
	NoData int
	// PredPBuy/RealPBuy are the mean journaled p_buy vs. the observed buy
	// fill rate over all scored suggestions.
	PredPBuy float64
	RealPBuy float64
	// PredPSell/RealPSell are conditional on the buy having filled,
	// matching how P(sell) is consumed in E[profit]: the mean journaled
	// p_sell vs. the observed sell rate, both over buy-filled rows only.
	PredPSell float64
	RealPSell float64
	// ExpectedProfit is the journaled e_profit and TouchImputedProfit the
	// touch diagnostic, both gp summed over scored rows.
	ExpectedProfit     float64
	TouchImputedProfit float64
	// PredHoldH/RealHoldH are medians (hours) over completed round trips
	// only — predicted expected_hold_h vs. realized buy-touch->sell-touch
	// gap. nil when there are no filled round trips (or, for PredHoldH,
	// none of them carried a journaled expected_hold_h).
	PredHoldH *float64
	RealHoldH *float64
	// PredBuyWaitH/RealBuyWaitH are the buy leg's twin of the two above:
	// medians (hours) over BUY-FILLED rows only — predicted
	// expected_buy_wait_h vs. the realized Recommendation-start->buy-touch gap. The
	// population is buy-filled rather than round-trip because a buy_only
	// row still dated its buy, and conditioning on the sell would bias the
	// wait toward items that happened to sell. Both nil before schema v4
	// (PredBuyWaitH) or with no buy fills at all (both).
	PredBuyWaitH *float64
	RealBuyWaitH *float64
	// PollingCopies is how many graded rows CalibrationByStratum left out of
	// this stratum because an earlier poll already held their exposure.
	// CalibrationSummarize never sets it.
	PollingCopies int
}

func median(xs []float64) *float64 {
	if len(xs) == 0 {
		return nil
	}
	sorted := make([]float64, len(xs))
	copy(sorted, xs)
	sort.Float64s(sorted)
	m := len(sorted) / 2
	var v float64
	if len(sorted)%2 == 1 {
		v = sorted[m]
	} else {
		v = (sorted[m-1] + sorted[m]) / 2
	}
	return &v
}

// CalibrationSummarize computes predicted-vs-realized calibration over
// graded. Callers slice graded by recommendations.semantics BEFORE calling this (see
// the package doc comment) — this function itself is semantics-agnostic,
// just an aggregate over whatever slice it's given.
func CalibrationSummarize(graded []GradedSuggestion) CalibrationSummary {
	scored := make([]GradedSuggestion, 0, len(graded))
	for _, g := range graded {
		if g.Status != StatusNoData {
			scored = append(scored, g)
		}
	}
	n := len(scored)
	if n == 0 {
		return CalibrationSummary{N: 0}
	}

	var buyFilled, roundTrips []GradedSuggestion
	for _, g := range scored {
		if g.Status == StatusFilled || g.Status == StatusBuyOnly {
			buyFilled = append(buyFilled, g)
		}
		if g.Status == StatusFilled {
			roundTrips = append(roundTrips, g)
		}
	}

	// Realized hold (buy-touch -> sell-touch, hours) over completed round
	// trips vs. the journaled prediction; both medians over the same set
	// of filled rows.
	var realizedHolds, predictedHolds []float64
	for _, g := range roundTrips {
		if g.BuyTouchTS != nil && g.SellTouchTS != nil {
			realizedHolds = append(realizedHolds, float64(*g.SellTouchTS-*g.BuyTouchTS)/3600.0)
		}
		if g.Sug.ExpectedHoldH != nil {
			predictedHolds = append(predictedHolds, *g.Sug.ExpectedHoldH)
		}
	}

	// Realized buy wait (Recommendation start -> buy touch, hours) over rows whose buy
	// filled at all, vs. the journaled prediction. The Recommendation's created_at_ms
	// is the moment the buy window opens (GradeSuggestion starts
	// SimulateFlip there), so the two timestamps subtract directly once the
	// Recommendation start is converted to the touch's unix seconds.
	var realizedWaits, predictedWaits []float64
	for _, g := range buyFilled {
		if g.BuyTouchTS != nil {
			realizedWaits = append(realizedWaits, float64(*g.BuyTouchTS-g.RecommendationCreatedAtMs/1000)/3600.0)
		}
		if g.Sug.ExpectedBuyWaitH != nil {
			predictedWaits = append(predictedWaits, *g.Sug.ExpectedBuyWaitH)
		}
	}

	sumPBuy := 0.0
	sumEProfit := 0.0
	sumTouchImputedProfit := 0.0
	for _, g := range scored {
		sumPBuy += g.Sug.PBuy
		sumEProfit += g.Sug.EProfit
		sumTouchImputedProfit += g.TouchImputedProfit
	}

	summ := CalibrationSummary{
		N:                  n,
		NoData:             len(graded) - n,
		PredPBuy:           sumPBuy / float64(n),
		RealPBuy:           float64(len(buyFilled)) / float64(n),
		ExpectedProfit:     sumEProfit,
		TouchImputedProfit: sumTouchImputedProfit,
		PredHoldH:          median(predictedHolds),
		RealHoldH:          median(realizedHolds),
		PredBuyWaitH:       median(predictedWaits),
		RealBuyWaitH:       median(realizedWaits),
	}
	if len(buyFilled) > 0 {
		sumPSell := 0.0
		for _, g := range buyFilled {
			sumPSell += g.Sug.PSell
		}
		summ.PredPSell = sumPSell / float64(len(buyFilled))
		summ.RealPSell = float64(len(roundTrips)) / float64(len(buyFilled))
	}
	return summ
}

// CalibrationKey is one calibration stratum: a (semantics, tier) pair.
// Both dimensions are load-bearing — see the package doc comment. Rows are
// never pooled across either.
type CalibrationKey struct {
	Semantics int64
	// TierMinutes is the round-trip deadline the suggestion was scored
	// under, covering both legs (see TierMinutesOf). Historical rows whose
	// window matches no configured tier get their own stratum.
	TierMinutes int
}

// CalibrationByStratum groups graded suggestions by (recommendations.semantics,
// trade-horizon tier) and returns one CalibrationSummarize per stratum.
// semantics is read from this Portfolio's Recommendations keyed by Recommendation id; the tier
// is derived from each suggestion's own stored horizon_hours, so a Recommendation
// carrying several tiers (or a journal spanning a config change) still
// strata cleanly. A graded suggestion whose Recommendation has no matching row
// (shouldn't normally happen) is silently excluded rather than crashing or
// falling into a wrong bucket. A PollingCopy is one exposure already counted
// (see the package doc comment): it is left out of its stratum's summary and
// counted in PollingCopies instead.
func CalibrationByStratum(cfg *config.Config, owner journal.PortfolioOwner, graded []GradedSuggestion) (map[CalibrationKey]CalibrationSummary, error) {
	j, err := journal.Open(cfg.JournalPath, journal.WithOperatorConfig(cfg))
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
	recommendationSemantics := make(map[int64]int64, len(recommendations))
	for _, recommendation := range recommendations {
		recommendationSemantics[recommendation.RecommendationID] = recommendation.Semantics
	}

	byKey := map[CalibrationKey][]GradedSuggestion{}
	copies := map[CalibrationKey]int{}
	for _, g := range graded {
		sem, ok := recommendationSemantics[g.Sug.RecommendationID]
		if !ok {
			continue
		}
		k := CalibrationKey{Semantics: sem, TierMinutes: TierMinutesOf(g.Sug)}
		if g.PollingCopy {
			copies[k]++
			continue
		}
		byKey[k] = append(byKey[k], g)
	}

	out := make(map[CalibrationKey]CalibrationSummary, len(byKey))
	for k, rows := range byKey {
		summ := CalibrationSummarize(rows)
		summ.PollingCopies = copies[k]
		out[k] = summ
	}
	return out, nil
}

// DecisionCalibrationKey is one decision cohort. Like CalibrationKey it
// carries the trade-horizon tier alongside semantics: a skip rate under a
// 30-minute deadline and one under an 8-hour deadline are different
// measurements of the operator, not two samples of one.
type DecisionCalibrationKey struct {
	Semantics   int64
	TierMinutes int
	Action      string
}

// DecisionCalibration evaluates one Character's independent operator
// decisions against raw five-minute touches. Decisions with incomplete
// coverage are retained in NoData but excluded from both rate denominators.
// Accepts are deduplicated by offer UUID, then decision ID; skips are
// deduplicated only by decision ID, as a skip has no other safe identity.
// Rows whose client sent no decision id of its own carry the per-Account id
// the repository minted for them, which is unique by construction and so
// leaves them independent samples, exactly as the older nullable column
// did. Nothing else collapses Decisions: two Decisions on two polls of one
// Market Snapshot are two real choices, unlike the polls' Suggestions
// (markPollingCopies), and each keeps its own sample.
//
// The predicted side reads only the linked Suggestion's stored LCBs. A
// historical row whose p_buy_lcb or p_sell_lcb is NULL contributes its
// realized touch but no prediction on that leg -- its point estimate is not
// an LCB, and averaging the two would report a bound nobody predicted.
func DecisionCalibration(cfg *config.Config, owner journal.PortfolioOwner, period ...float64) (map[DecisionCalibrationKey]DecisionCalibrationSummary, error) {
	j, err := journal.Open(cfg.JournalPath, journal.WithOperatorConfig(cfg))
	if err != nil {
		return nil, err
	}
	defer j.Close()
	pf, err := j.PortfolioFor(context.Background(), owner)
	if err != nil {
		return nil, err
	}

	decisions, err := pf.AllDecisions()
	if err != nil {
		return nil, err
	}
	recommendations, err := pf.AllRecommendations()
	if err != nil {
		return nil, err
	}
	recommendationByID := make(map[int64]journal.Recommendation, len(recommendations))
	for _, recommendation := range recommendations {
		recommendationByID[recommendation.RecommendationID] = recommendation
	}
	suggestions, err := pf.LoadSuggestions(nil, nil)
	if err != nil {
		return nil, err
	}
	sugByKey := make(map[[2]int64]journal.Suggestion, len(suggestions))
	for _, s := range suggestions {
		sugByKey[[2]int64{s.RecommendationID, s.ItemID}] = s
	}

	unique := make([]journal.Decision, 0, len(decisions))
	if len(period) >= 2 && period[0] > 0 {
		cutoff := int64(period[1]-period[0]*3600) * 1000
		filtered := decisions[:0]
		for _, d := range decisions {
			if d.DecidedAtMs >= cutoff {
				filtered = append(filtered, d)
			}
		}
		decisions = filtered
	}
	seenAccept := map[string]bool{}
	seenSkip := map[string]bool{}
	for _, d := range decisions {
		var key string
		if d.Action == "accept" {
			if d.OfferUUID != nil {
				key = "offer:" + *d.OfferUUID
			} else if d.DecisionID != nil {
				key = "decision:" + *d.DecisionID
			}
			if key != "" && seenAccept[key] {
				continue
			}
			if key != "" {
				seenAccept[key] = true
			}
		} else if d.Action == "skip" && d.DecisionID != nil {
			key = *d.DecisionID
			if seenSkip[key] {
				continue
			}
			seenSkip[key] = true
		}
		unique = append(unique, d)
	}

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	ids := map[int64]bool{}
	for _, d := range unique {
		ids[d.ItemID] = true
	}
	itemIDs := make([]int64, 0, len(ids))
	for id := range ids {
		itemIDs = append(itemIDs, id)
	}
	sort.Slice(itemIDs, func(i, j int) bool { return itemIDs[i] < itemIDs[j] })
	seriesByItem, err := st.LoadAllSeries(itemIDs, nil, nil)
	if err != nil {
		return nil, err
	}

	out := map[DecisionCalibrationKey]DecisionCalibrationSummary{}
	for _, d := range unique {
		r, ok := recommendationByID[d.RecommendationID]
		if !ok {
			continue
		}
		var linked *journal.Suggestion
		if s, ok := sugByKey[[2]int64{d.RecommendationID, d.ItemID}]; ok {
			linked = &s
		}
		horizon := decisionHorizonHours(r, linked)
		sellWindow := configNumber(r.Config, "sell_window_hours", horizon)
		if sellWindow <= 0 {
			if s, ok := sugByKey[[2]int64{d.RecommendationID, d.ItemID}]; ok {
				sellWindow = sellWindowHoursOf(s)
			}
		}
		g := rawDecisionTouch(d, horizon, sellWindow, seriesByItem[d.ItemID])
		tier := tierMinutesFromHours(horizon)
		key := DecisionCalibrationKey{Semantics: r.Semantics, TierMinutes: tier, Action: d.Action}
		s := out[key]
		s.Semantics, s.TierMinutes, s.Action = r.Semantics, tier, d.Action
		s.N++
		if _, ok := sugByKey[[2]int64{d.RecommendationID, d.ItemID}]; ok {
			s.Linked++
		} else {
			s.Unlinked++
		}
		if !g.Complete {
			s.NoData++
			out[key] = s
			continue
		}
		s.BuyN++
		if g.BuyTouchTS != nil {
			s.SellN++
		}
		if sug, ok := sugByKey[[2]int64{d.RecommendationID, d.ItemID}]; ok {
			if sug.PBuyLCB != nil {
				s.BuyPredLCB += *sug.PBuyLCB
				s.buyPredN++
			}
			if g.BuyTouchTS != nil && sug.PSellLCB != nil {
				s.SellPredLCB += *sug.PSellLCB
				s.sellPredN++
			}
		}
		if g.BuyTouchTS != nil {
			s.BuyRealized++
		}
		if g.BuyTouchTS != nil && g.SellTouchTS != nil {
			s.SellRealized++
		}
		out[key] = s
	}
	for key, s := range out {
		// Realized counts become rates whether or not any sample carried a
		// prediction; a cohort of unlinked or LCB-less rows still has a
		// measured touch rate, just no gap.
		if s.BuyN > 0 {
			s.BuyRealized /= float64(s.BuyN)
		}
		if s.SellN > 0 {
			s.SellRealized /= float64(s.SellN)
		}
		if s.buyPredN > 0 {
			s.BuyPredLCB /= float64(s.buyPredN)
			s.BuyGap = s.BuyRealized - s.BuyPredLCB
		}
		if s.sellPredN > 0 {
			s.SellPredLCB /= float64(s.sellPredN)
			s.SellGap = s.SellRealized - s.SellPredLCB
		}
		buySuccess := int(math.Round(s.BuyRealized * float64(s.BuyN)))
		s.BuyWilsonLow, s.BuyWilsonHigh = WilsonInterval(buySuccess, s.BuyN, CalibrationWilsonZ)
		sellSuccess := int(math.Round(s.SellRealized * float64(s.SellN)))
		s.SellWilsonLow, s.SellWilsonHigh = WilsonInterval(sellSuccess, s.SellN, CalibrationWilsonZ)
		out[key] = s
	}
	return out, nil
}

// decisionHorizonHours is the buy window a Decision's item was priced under:
// its Recommendation's configured horizon_hours, else the linked Suggestion's
// own stored window. 0 means neither records one.
func decisionHorizonHours(r journal.Recommendation, sug *journal.Suggestion) float64 {
	horizon := configNumber(r.Config, "horizon_hours", 0)
	if horizon <= 0 && sug != nil {
		horizon = sug.HorizonHours
	}
	return horizon
}

// DecisionTierMinutes is the trade-horizon tier a Decision's item was priced
// under, derived exactly as DecisionCalibration strata it; 0 is the unknown
// tier.
func DecisionTierMinutes(r journal.Recommendation, sug *journal.Suggestion) int {
	return tierMinutesFromHours(decisionHorizonHours(r, sug))
}

func configNumber(cfg map[string]any, key string, fallback float64) float64 {
	if v, ok := cfg[key].(float64); ok {
		return v
	}
	if v, ok := cfg[key].(int); ok {
		return float64(v)
	}
	return fallback
}

// rawDecisionTouch uses the collector's five-minute grid. A row with zero
// volume is present coverage and therefore a valid non-touch; a missing row
// is the only reason a sample is incomplete.
func rawDecisionTouch(d journal.Decision, buyWindowH, sellWindowH float64, rows []store.SeriesPoint) DecisionTouch {
	t0 := d.DecidedAtMs / 1000
	gridStart := (t0/store.BucketSeconds + 1) * store.BucketSeconds
	buyN := estimators.WindowBuckets(buyWindowH, store.BucketSeconds)
	byTS := make(map[int64]store.SeriesPoint, len(rows))
	for _, p := range rows {
		byTS[p.Timestamp] = p
	}
	result := DecisionTouch{Decision: d, Action: d.Action}
	for i := 0; i < buyN; i++ {
		p, ok := byTS[gridStart+int64(i)*store.BucketSeconds]
		if !ok {
			return result
		}
		if p.LowPriceVolume >= 1 && p.AvgLowPrice != nil && *p.AvgLowPrice <= d.Buy && result.BuyTouchTS == nil {
			ts := p.Timestamp
			result.BuyTouchTS = &ts
		}
	}
	if result.BuyTouchTS == nil {
		result.Complete = true
		result.Coverage = 1
		return result
	}
	sellN := estimators.WindowBuckets(sellWindowH, store.BucketSeconds)
	firstSell := *result.BuyTouchTS + store.BucketSeconds
	for i := 0; i < sellN; i++ {
		p, ok := byTS[firstSell+int64(i)*store.BucketSeconds]
		if !ok {
			return result
		}
		if p.HighPriceVolume >= 1 && p.AvgHighPrice != nil && *p.AvgHighPrice >= d.Sell && result.SellTouchTS == nil {
			ts := p.Timestamp
			result.SellTouchTS = &ts
		}
	}
	result.Complete, result.Coverage = true, 1
	return result
}
