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
	// (plans/sell-leg-fill.md). Inside the GE buy limit the objective now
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
	// (plans/markout-charge.md). The three splits produced -0.0245 /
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
	// (plans/sell-leg-fill-log.md).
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
