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

	// ImpactFreeUnits is the floor below which a quote sizes to the full
	// conservative flow rather than the QueueShare fraction of it, keeping
	// thin high-value gear usable at a small size.
	ImpactFreeUnits = 8.0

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
)

// QGrid is the grid of buy-side quantiles a Quote is priced at; the sell
// side prices at 1-q. Not a code constant slice (Go has no const slice) but
// never mutated by anything in this package.
var QGrid = []float64{0.10, 0.20, 0.30, 0.40, 0.50}
