package evaluate

// --- code constants (were operator config knobs on an earlier version of
// the tool; see the package doc comment, "Config surface") -----------------
//
// Every value below is a deliberately chosen strategy constant, not an
// inferred default. Six of them (marked TRAP below) are frozen at a value
// that differs from the nearest operator-config default in Config, so a
// reimplementer reaching for that default instead would get it wrong.
// TestConstantsPinned pins all of them against a fixture, so a change to
// any of them is a visible diff, never a silent drift.

const (
	// BuyLimitWindowHours is the fixed GE rolling purchase-limit window.
	BuyLimitWindowHours = 4.0

	// LookbackHours is the estimation window: how far back a MarketSeries is
	// sliced before cleaning and scoring.
	LookbackHours = 24.0

	// LevelHalfLifeH weights the PRICE LEVELS only (the vw_quantile buy/sell
	// price quantiles) with this recency half-life.
	// TRAP: the nearest config.Default() analog would suggest 8.0; this
	// frozen value is 1.0, because an operator config.yaml once pinned it
	// there.
	LevelHalfLifeH = 1.0

	// VolumeHalfLifeH is the recency half-life for the SIZING volume flow
	// (SizeQty), matched to the buy window rather than to LevelHalfLifeH:
	// the size step measures how much you can buy/sell at your price over
	// the buy window, and a 1h half-life would decay that flow ~4x too fast
	// for a 4h horizon.
	VolumeHalfLifeH = 4.0

	// VolumeQuantile is the low per-bucket volume quantile (~Q25) SizeQty
	// sizes on, not the mean — see the package doc comment.
	VolumeQuantile = 0.25

	// SizeSearchRatio is the geometric step of SizeQty's candidate order
	// sizes. 1.25 resolves the peak of gp/slot-hr to within about 25% in
	// SIZE, which because the objective is flat near its peak is a far
	// smaller error in score — and a ratio grid is what lets one setting
	// serve both an eight-unit gear order and a thirty-thousand-unit rune
	// order.
	SizeSearchRatio = 1.25

	// SizeSearchMinGain is how much better a LARGER order must score
	// before the search prefers it, as a fraction of the incumbent's
	// gp/slot-hour.
	//
	// It is hysteresis on an ascending walk, and it exists because the
	// objective is STEPPED. The buy-fill time is a median over historical
	// starts, so it moves in whole buckets, and the ratio dips at every
	// step. Without the band the walk stops in a dip.
	//
	// 2% sits just under the resolution of the fill ladders themselves
	// (estimators.FillLadderPoints = 33 equal-probability bands, about 3%
	// each), so the search never trades a real gain away; it only declines
	// to chase differences the fill model cannot resolve. Where two sizes
	// tie inside the band the smaller wins, which is the right tiebreak: it
	// ties up less gold and is exposed to adverse drift for less of the
	// window, for the same gp/slot-hour.
	//
	// The shape it walks over changed when the sell side started saturating
	// (plans/done/2026_08_26-sell-leg-fill.md). Inside the GE buy limit the objective now
	// has a sharp interior maximum for any item whose sell side is thinner
	// than its buy side, and that is most of them — the sell capacity is
	// below the buy capacity for 67% of candidates on the experiment panel.
	// Measured on real 5m history, horizon 1.5h, sell window 1h:
	//
	//	Law rune (buy cap 29,478, sell cap 8,247): 1,951 gp/slot-hr at
	//	3,600 units, 202 at 5,400, and MINUS 8,466 at its full 18,000 buy
	//	limit — the size the tool ordered before this change.
	//
	//	Yew logs (buy cap 10,825, sell cap 4,492): 387 at 1,300 units,
	//	-2,467 at its 13,000 limit.
	//
	//	Nature rune (buy cap 22,239, sell cap 78,939) is the counterexample:
	//	its sell side is deeper than its buy side, nothing binds, and the
	//	score climbs monotonically to the limit. The tool orders 18,000.
	//
	// So the band rarely decides anything now — the peak does. It still
	// earns its place on the flat-topped items, where it picks the smallest
	// size that reaches the top, and on the stepped dips everywhere else.
	//
	SizeSearchMinGain = 0.02

	// SizeSearchOvershoot is how far past the expected fill capacity the
	// search is willing to look, as a multiple. Capacity is a mean over
	// historical starts, so the best size can legitimately sit above it —
	// ordering more than you typically capture is how you win the good
	// windows — but past 2x the extra units are ones the market is not
	// going to supply, and they buy slot time and nothing else.
	SizeSearchOvershoot = 2.0

	// OUSparseMinMids is the minimum number of same-bucket 5-minute mids
	// required to fit the OU half-life on the 5m series; below this, the
	// fit runs on the cleaned hourly series instead (sparse 5m fits
	// misread multi-hour gaps as adjacent steps).
	OUSparseMinMids = 24

	// MinHourlyVolume is the per-hour volume floor both prefilter gates
	// apply.
	MinHourlyVolume = 5.0

	// MinHourlyEdgeGP is the per-hour edge-flow (volume * after-tax margin)
	// floor both prefilter gates apply.
	// TRAP: the nearest config.Default() analog would suggest 5,000; this
	// frozen value is 25,000.
	MinHourlyEdgeGP = 25_000.0

	// MaxPrefilterItems caps Prefilter's output after sorting by edge_flow
	// descending — see the package doc comment on why the sort's stability
	// and tie-break matter here.
	MaxPrefilterItems = 200

	// PrefilterWindowHours is how much stored history (hours) the
	// multi-hour prefilter gate reads.
	PrefilterWindowHours = 168.0

	// PrefilterPassFraction is the minimum fraction of an item's data hours
	// that must clear the per-hour gate for the multi-hour gate to pass it.
	PrefilterPassFraction = 0.5

	// PrefilterMinHistoryHours is the minimum number of stored data hours
	// an item must have before the multi-hour gate is used at all; below
	// this, Prefilter falls back to the single-snapshot gate.
	PrefilterMinHistoryHours = 24

	// PrefilterBidQuantile is the volume-weighted bid quantile the
	// multi-hour prefilter gate prices an hour at; the ask side prices at
	// 1-PrefilterBidQuantile. This makes the gate ask the same question
	// quoteAt/cleanLevel answers when it prices a live quote: a limit
	// order sits and waits, so the tradeable level within an hour is a
	// quantile of the hour's bid/ask buckets, not their volume-weighted
	// average. Averaging collapses the intra-hour price dispersion the
	// quoter actually harvests, and for high-volume items (runes, ores)
	// the averaged hourly spread goes negative after tax even when a real
	// quantile edge exists throughout the hour — see the package doc
	// comment on hourGate/multiHourGate. 0.30 is the midpoint of QGrid,
	// the same buy-side quantile grid the quoter's own q sweep centers
	// on.
	PrefilterBidQuantile = 0.30

	// DefaultBuyLimit is the safe stand-in buy limit for an item whose
	// mapping entry carries no `limit` field at all (~11% of items, mostly
	// rare teleport scrolls/tablets) — a missing limit means "unknown", not
	// "untradeable", so Prefilter keeps the item instead of dropping it.
	DefaultBuyLimit = 100

	// MinCoverage is the minimum fraction of lookback-window buckets that
	// must have a trade on both sides.
	// TRAP: the nearest config.Default() analog would suggest 0.5; this
	// frozen value is 0.10.
	MinCoverage = 0.10

	// MaxStalenessMin is the maximum age, in minutes, of the most recent
	// /latest trade on either side.
	// TRAP: the nearest config.Default() analog would suggest 30.0; this
	// frozen value is 60.0.
	MaxStalenessMin = 60.0

	// MaxBucketVolumeFrac is the maximum share of an item's cleaned window
	// volume that may sit in a single bucket (guards against one large
	// trade skewing the estimate).
	MaxBucketVolumeFrac = 0.30

	// DriftGuardFrac is the fraction of net_unit the adverse drift over
	// DriftWindowHours may erase before the drift_guard check fails.
	DriftGuardFrac = 0.5

	// DriftWindowHours is the lookback window (hours) the Theil-Sen drift
	// slope is fit over.
	// TRAP: the nearest config.Default() analog would suggest 48.0; this
	// frozen value is 12.0.
	DriftWindowHours = 12.0

	// MinFillableFlow is the liquidity gate's floor on Quote.FullFlow (the
	// conservative Q25 fillable volume), independent of the queue-share-
	// capped Qty.
	MinFillableFlow = 1.0

	// LongSellWindowH is the sell-window threshold above which sell-side
	// estimation switches from the raw 5-minute series to the cleaned
	// hourly rollup (divergence #3, package doc comment).
	LongSellWindowH = 12.0

	// RTMinConditioning is the minimum number of conditioning buckets a 5m
	// RoundTrip fit needs before it is trusted; below this, the fit is
	// re-run on the cleaned hourly series.
	RTMinConditioning = 8

	// Bucket5mHours is 5 minutes expressed in hours.
	Bucket5mHours = 5.0 / 60.0

	// Bucket5mSeconds is 5 minutes expressed in seconds.
	Bucket5mSeconds = 300

	// StuckMarkoutFrac is the mark-out charged, as a fraction of the buy
	// price, against the branch where the buy fills and the sell does not.
	// Negative: a stuck position is worth less than what was paid for it.
	//
	// It is the median realized mark-out on stuck positions, measured on
	// the three training splits of the 2026-08 fill-model experiment
	// (plans/done/2026_08_25-markout-charge.md). The three splits produced -0.0245 /
	// -0.0248 / -0.0246 independently, so the single constant is not a
	// simplification of a varying quantity -- the quantity is flat. A
	// per-liquidity-quintile variant was validated too and lost to this
	// flat one in all three windows, so no fitting machinery ships with
	// it.
	//
	// The distribution is one-sided, which is what motivates charging it
	// at all: the median is -2.33% while the p90 is exactly +0.00%. A
	// stuck position essentially never marks UP -- being stuck IS the
	// adverse selection, not noise around zero.
	//
	// It is deliberately weighted by (1 - p_sell_lcb), the LOWER bound,
	// not by (1 - p_sell). That makes the charge larger exactly when the
	// evidence for the sell leg is thin, which is the conservative
	// direction and matches how the slot cost already charges the same
	// leg.
	//
	// Rollback is this constant to 0, which reproduces the pre-charge
	// expression exactly (pinned by TestMarkoutZeroReproducesOldEProfit).
	StuckMarkoutFrac = -0.0245

	// PartialMarkoutFrac is the mark-out charged, as a fraction of the buy
	// price, against each unit left over when the sell price WAS reached
	// and the market only absorbed part of the position.
	//
	// It is a second rate because it is a second event, and the two are
	// measurably different. StuckMarkoutFrac was fitted on positions that
	// never sold a single unit — the ask was never touched, which usually
	// means the price moved away. A position that sold some of itself and
	// then ran out of window is a different situation: the price was right,
	// there was simply not enough depth before the deadline, and the
	// leftover is worth much more.
	//
	// Measured on the experiment panel at end_ts=1787625000, per unsold
	// unit as a fraction of the buy price, over TRAINING ticks only:
	// partially sold -0.0127 (n=1,493) against fully stuck -0.0224
	// (n=4,233), the latter a useful check since it should and does land
	// near the shipped StuckMarkoutFrac. Whole-panel, -0.0098 and -0.0221.
	//
	// The fit moved to -0.0137 on a later panel build, because changing the
	// charge changes which candidates are admitted and so which rows the
	// next fit sees. It is held at -0.0127 rather than chased around that
	// loop: the two differ by less than the spread between the panel and
	// training estimates, and re-baselining every fixture for an 8% shift
	// in a secondary term would buy precision the measurement does not
	// have.
	//
	// Charging the fully-stuck rate against partial leftovers over-penalised
	// them by roughly 2x, and that over-charge is what made the sell-side
	// fill model size orders down too hard on its first pass
	// (plans/done/2026_08_26-sell-leg-fill-log.md).
	//
	// The two rates cannot be collapsed by "just averaging": which one
	// applies is decided by an event the quote already prices separately,
	// p_sell — see Quote.value.
	PartialMarkoutFrac = -0.0127
)

// QGrid is the grid of buy-side quantiles a Quote is priced at; the sell
// side prices at 1-q. Not a code constant slice (Go has no const slice) but
// never mutated by anything in this package.
var QGrid = []float64{0.10, 0.20, 0.30, 0.40, 0.50}

// SpreadAlphas is the widened price grid's offsets, as fractions of the
// bid-ask spread: spreadPlans' diagonal candidates are
// buy_k = round(bidRef + a_k*spread) and sell_k = round(askRef - a_k*spread),
// where bidRef/askRef are cleanLevel at q=0.50 on each side. Used ONLY when
// the wide-grid experiment seam is on (evaluate.EvaluateWideGrid); the
// default path prices QGrid alone.
//
// It exists because QGrid samples the wrong axis. Its levels are quantiles
// of the item's OWN traded-price series, and that series is the 5-minute
// avgLowPrice/avgHighPrice — a volume-weighted CENTROID over hundreds of
// trades per bucket, whose dispersion is far smaller than the spread. So
// the grid samples where trades happened, not where you could quote.
// Measured over 396 items with real activity in 24h of market.db, the five
// q points produce a median price-search span of 1gp, which is 31% of the
// median spread, and for 34% of items they collapse to a SINGLE integer —
// no price search at all. Law rune's five q points are all 124; the grid
// cannot express "bid 125", and on a 124gp item carrying a 2gp margin that
// one gp is the entire decision.
//
// Anchored on the SPREAD rather than on the price distribution because the
// spread is the quantity that scales correctly across the universe: one gp
// is 20% of a Fire rune and 0.00003% of a Dragonfire shield, while "15% of
// the spread" means the same thing to both.
//
// A capped alpha does NOT guarantee buy_k < sell_k, and does not even
// guarantee the two stay distinct after rounding: spreadPlans' DIAGONAL
// pairing (buy_k with sell_k, same k) spends the same fraction of the
// spread on both legs at once, so its margin is spread*(1-2*a) — at a=0.45
// that is 10% of the spread, and the levels collapse onto each other
// entirely whenever spread < 1/(1-2a) (10gp at a=0.45), which is most
// liquid items. Law rune (bidRef 124, askRef 126, spread 2) collapses at
// every alpha above 0: a=0.30 and a=0.45 both round to buy=125, sell=125,
// net -2 after tax — the diagonal grid's own flagship example produces
// nothing tradable. What actually removes a bad plan is candidatePlans'
// net > 0 screen (quoteAt's `net <= 0` check, applied early as crossScreen)
// — not the alpha cap, which guarantees nothing on its own.
//
// candidatePlans does NOT price the diagonal plans directly. It collects
// spreadPlans' buy_k and sell_k levels into the SAME union it builds from
// QGrid's own quantile levels, then prices the CROSS PRODUCT of that union
// — every (buy, sell) combination, not just same-k pairs. This is the
// point of the wide grid: a diagonal pairing cannot express "bid up one gp
// but keep the greedy ask", and that is exactly the trade an operator
// wants on a thin-margin item. Law rune's (125, 128) — a spread-derived buy
// crossed with a QGrid-derived sell — is net +1 and is reachable only this
// way; diagonally it does not exist at any alpha. Measured on 214 items
// with a positive spread, counting plans that survive the net > 0 screen:
// 1.94 tradable plans/item diagonally, 5.55 by cross product.
//
// Plans are DEDUPLICATED on the integer (buy, sell) pair, and that is what
// makes this free where it should be: at a 2gp spread every alpha rounds
// onto the same one or two integers, so a thin item gains no new LEVELS
// (though it can still gain new cross-product PAIRS from its existing
// levels) and a 47gp-spread item gains about four levels it has never
// priced. The a=0 entry reproduces QGrid's own q=0.50 point exactly and is
// therefore always deduplicated away as a LEVEL — it is kept in SpreadAlphas
// so the ladder reads as a complete fraction-of-spread sweep rather than
// starting at an arbitrary offset.
//
// A naive cross product is |buy levels| x |sell levels|, up to 9x9=81
// candidates. candidatePlans screens each pair with crossScreen (pure
// integer arithmetic, no series or estimator) before pricing it, which
// changes no outcome — a screened-out pair was always going to be
// discarded by quoteAt — and brings the measured cost down to a median of
// about 14 priced plans/item, versus 5 with the (buggy) diagonal grid.
//
// Rollback: an empty slice, which makes the wide-grid seam identical to the
// default path.
var SpreadAlphas = []float64{0, 0.15, 0.30, 0.45}
