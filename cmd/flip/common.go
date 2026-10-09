package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/zachjustice/osrs-trader/internal/config"
)

func printJSON(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return
	}
	fmt.Println(string(b))
}

// DefaultConfigPath is the implicit config file loaded when --config isn't
// passed and the file exists.
const DefaultConfigPath = "config.yaml"

// scoringSemantics is bumped whenever a journaled column's *meaning* changes,
// so journal rows from before and after grade under different calibration
// strata rather than being silently blended together.
//
// 6 -> 7: the multi-hour prefilter gate now prices each hour at a
// volume-weighted intra-hour quantile spread (AskQ/BidQ at
// PrefilterBidQuantile) instead of the hourly VWAP spread. No journaled
// column changed meaning, but the CANDIDATE POPULATION behind those columns
// did, and substantially: the gate admits ~55% more items, skewed toward
// high-volume thin-margin commodities the VWAP spread scored as edgeless.
// Grading the newly-admitted items against pre-change rows would blend two
// different populations in exactly the stratum we most need to read
// cleanly, so they get their own.
//
// 7 -> 8: expected slot occupancy is now per item. The buy leg of
// `slot_hours` was a flat horizon/2 for every item; it is now
// p_buy_lcb * (median wait until the buy is touched) + (1-p_buy_lcb) *
// horizon, off estimators.TouchStats. `slot_hours` and `score`
// (gp/slot-hr, the sort key) therefore MEAN something different than they
// did in stratum 7, and the shortlist reorders: fast cheap items rise,
// slow expensive ones fall. Both the columns and the candidate population
// changed, so these rows grade on their own.
//
// 8 -> 9: the stuck branch is priced. `e_profit` was net * qty * p_buy_lcb
// * p_sell_lcb, which scored a filled buy whose sell never fills at
// exactly zero; it is now qty * p_buy_lcb * [ p_sell_lcb * net_unit +
// (1-p_sell_lcb) * evaluate.StuckMarkoutFrac * buy ], charging the median
// realized mark-out (-2.45% of the buy price) against that branch.
// `e_profit` and `score` therefore MEAN something different than they did
// in stratum 8 -- and can now be negative, which they could not be before.
// The candidate population changed too: the same charge applies to
// CycleProfit, so the `min_profit` gate is strictly tighter and admits
// fewer items. Two reasons, either one sufficient: these rows grade on
// their own.
// 9 -> 10: the order size is now CHOSEN, and both the money and the time
// depend on it (plans/done/2026_08_26-order-size-time.md).
//
// Three things moved together, and each one alone changes what a
// suggestion row means.
//
// `e_profit` is paid on the units the order is expected to ACQUIRE, not on
// the units it asks for, where "acquired" means INSIDE THE BUY WINDOW. The
// live path used to assume every ordered unit was bought; past some size it
// is ordering units the market will not supply inside that window. Most
// orders do eventually fill -- 65% of the operator's own terminal buy
// orders filled completely -- but only 52% did so inside a 1.5h window.
//
// The buy leg of `slot_hours` is now the median time to fill the WHOLE
// order, not the median time until the first trade at the price. Measured
// against the operator's own filled orders over 2026-08, the first-touch
// charge understated the realized buy-leg occupancy by 1.6x overall and
// 3.0x for orders of ten thousand units or more.
//
// `qty` is the best gp/slot-hour over a searched grid of candidate sizes,
// not min(limit, max(QueueShare*full_flow, min(full_flow, 8))). It moves
// substantially in BOTH directions: liquid items size up toward their buy
// limit, thin ones collapse to a unit or two.
//
// `e_profit`, `score`, `slot_hours` and `qty` therefore all MEAN something
// different than they did in stratum 9, and the candidate population
// changed as well -- a new `expected_fill` check rejects orders the market
// is not expected to supply one whole unit of. These rows grade on their
// own.
// 10 -> 11: the sell side saturates. Stratum 10 fixed the buy leg
// (plans/done/2026_08_26-order-size-time.md); this is its money-side twin
// (plans/done/2026_08_26-sell-leg-fill.md).
//
// `e_profit` split all-or-nothing at p_sell_lcb: the whole position sold,
// or none of it did and all of it marked out. p_sell is a TOUCH
// probability, so a large position was paid net_unit in full the moment the
// ask price traded at all. The split is now per unit, over a sell-side fill
// ladder that saturates with the position size, and the leftover is charged
// evaluate.PartialMarkoutFrac (-1.27%) rather than the fully-stuck
// StuckMarkoutFrac (-2.45%) — two measured rates for two different events.
//
// The candidate population changes with it. The same split applies to
// CycleProfit, so `min_profit` is strictly tighter: an item whose buy side
// can supply a whole cycle into a market that cannot take it back no longer
// clears the gate on the strength of the buy side alone. And the sizing
// search now sees a real maximum where before it saw a plateau, so it sizes
// DOWN into thin sell sides — Law rune from its full 18,000 buy limit to
// about 2,700 units, where ordering the limit scored -8,466 gp/slot-hr. The
// search also now refuses a size that expects less than one whole unit,
// which stops a thin item being discarded for a size the search itself
// picked.
//
// `slot_hours` is UNCHANGED. The sell leg's time is still charged to the
// first sell touch, not to the last unit. That half was built, measured and
// deliberately not shipped — see evaluate.Quote.sellLegHours for the
// evidence. `expected_hold_h` is unchanged for the same reason.
// 11 -> 12: the queue share splits. Stratum 11 shared one constant,
// estimators.QueueShare (0.15), between both fill ladders. Stratum 12
// replaces it with two per-leg constants: BuyQueueShare (0.15,
// unchanged) and SellQueueShare (0.22). The sell ladder therefore
// deepens by about 1.47x; the buy ladder is untouched.
//
// Why: a new in-repo instrument, `flip calibrate-fill`, scores
// predicted against realized fill fraction over the operator's own
// offer history on a fixed window, and reports the rate at which
// mean bias crosses zero. It reads ~0.17-0.18 on the buy leg and
// ~0.22-0.25 on the sell leg, stable across three data windows. One
// constant was serving two legs that calibrate about 1.3x apart.
//
// The buy leg is deliberately LEFT at 0.15 even though the
// instrument reads ~0.175 there, so that this stratum's change is
// attributable to the sell leg alone, and because under-capture is
// the conservative direction. That is recorded as a known follow-up,
// not an oversight.
//
// The sell ladder reports more units clearing inside the sell window
// at any given position size, so `qty`, `e_profit`, `slot_hours` and
// `score` all mean something different. The chosen `qty` moves up
// materially — measured at about +58% on one fixture item.
//
// It also moves PRICE selection, not just size: because the size
// search and the price-quantile search share one objective, a deeper
// sell ladder can change which `q` scores best. Measured on the
// backtest fixture, one item's chosen sell price moved about 11%.
//
// `qty`, `e_profit`, `slot_hours` and `score` therefore all MEAN
// something different than they did in stratum 11, and the candidate
// population changed as well. Rows from stratum 11 and 12 therefore
// grade on their own and must not be blended.
//
// 13: trade-horizon TIERS replace the single global window
// (plans/done/2026_08_29-trade-horizon-tiers.md).
//
// The operator surface changed: `horizon_hours` and `sell_window_hours`
// are gone, replaced by `trade_horizon_minutes` -- a list of round-trip
// deadlines in minutes, each covering BOTH legs and split 50/50. The
// windows themselves are unchanged in MEANING; what changed is that a
// run now names which tier it was priced under, and that several tiers
// are scored from one market snapshot per scheduler tick.
//
// Two things make stratum 12 rows non-comparable with stratum 13 rows.
//
// First, the default operating point moved. Stratum 12 priced every run
// at 1.5h/1.5h (a 180 tier); the shipped tier list is
// [30, 60, 240, 480] defaulting to 30, i.e. 0.25h/0.25h. That is a 6x
// shorter round trip, so `p_buy`, `p_sell`, `qty`, `e_profit`,
// `slot_hours` and `score` all describe a different trade.
//
// Second, and less obviously, the window doubles as the recency
// half-life inside the fill estimators (estimators/fill.go's startGrid
// and sellConditioning). A 0.25h window is therefore also a 0.25h
// half-life, which collapses the effective sample to roughly 9 starts
// and makes the Wilson lower bound shrink every probability hard. The
// short tiers are expected to admit few items for that reason. No
// estimator math changed in this stratum -- that coupling is a measured,
// documented follow-up -- but it means a 30-tier fill rate and a
// 480-tier fill rate are not the same measurement either, which is why
// `flip grade` now groups by tier as well as by semantics.
//
// 13 -> 14: /latest price divergence no longer rejects an otherwise valid
// quote. Suggested levels already come from cleaned, recency-weighted
// historical volume quantiles; a single last trade is too noisy to veto
// those estimates. /latest timestamps still gate staleness and its prices
// remain available as informational insta-buy/insta-sell values. The
// journaled column meanings are unchanged, but the admitted population can
// grow, so post-change rows need their own calibration stratum.
//
// 15 is taken, but not by this constant: it is
// journal.SemanticsServedRecommendation, the semantics of a Recommendation
// POST /api/recommendations saves (issue #165). The scoring model is the
// one 14 names, but each served row is one Account's request, filtered by
// its Personal preferences and sized to the gold and Slots it sent, and
// repeated polls can share one Market Snapshot -- so its rows grade on their
// own and are deduplicated into exposures (internal/grade). No writer stamps
// this constant any more; rows already journaled under it keep their stratum.
// The next scoring change bumps this past 15 and gives served rows a new
// value as well.
const scoringSemantics = 14

// commonFlags is the --config/--gold/--slots/--members(/--no-members)
// options used by `flip explain`.
type commonFlags struct {
	configPath string
	gold       int64
	slots      int
	members    bool
	noMembers  bool
	// horizon is the trade-horizon tier in minutes (--horizon). Zero means
	// "the config's default tier" -- see resolveTier.
	horizon int
}

func addCommonConfigFlags(cmd *cobra.Command) *commonFlags {
	cf := &commonFlags{}
	cmd.Flags().StringVarP(&cf.configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	cmd.Flags().Int64Var(&cf.gold, "gold", 0, "Available gold (overrides config)")
	cmd.Flags().IntVar(&cf.slots, "slots", 0, "GE slots (overrides config)")
	cmd.Flags().BoolVar(&cf.members, "members", false, "Members account (overrides config)")
	cmd.Flags().BoolVar(&cf.noMembers, "no-members", false, "Members account (overrides config)")
	addHorizonFlag(cmd, &cf.horizon)
	return cf
}

func (cf *commonFlags) resolve(cmd *cobra.Command) (*config.Config, error) {
	var membersOverride *bool
	if cmd.Flags().Changed("members") {
		v := true
		membersOverride = &v
	}
	if cmd.Flags().Changed("no-members") {
		v := false
		membersOverride = &v
	}
	cfg, err := resolveConfig(cf.configPath, cf.gold, cmd.Flags().Changed("gold"),
		cf.slots, cmd.Flags().Changed("slots"), membersOverride)
	if err != nil {
		return nil, err
	}
	return resolveTier(cfg, cf.horizon)
}

// horizonFlagHelp is the shared --horizon flag description. The valid
// values are not listed here because they are the OPERATOR's tier list, not
// a compiled-in set; naming a wrong one prints the configured list.
const horizonFlagHelp = "Trade-horizon tier in minutes, covering both legs (default: config's default_trade_horizon_minutes)"

func addHorizonFlag(cmd *cobra.Command, target *int) {
	cmd.Flags().IntVar(target, "horizon", 0, horizonFlagHelp)
}

// resolveTier prices cfg at the tier the caller named, or leaves it at the
// config's own default tier when minutes is zero (the flag's unset value).
// A tier the config does not list is a hard error naming the ones it does
// -- never snapped to the nearest, since the caller would then silently
// receive numbers priced under a window they did not ask for.
func resolveTier(cfg *config.Config, minutes int) (*config.Config, error) {
	if minutes == 0 {
		minutes = cfg.DefaultTradeHorizonMinutes
	}
	return cfg.TierConfig(minutes)
}

// resolveConfigOnly loads the operator config with no strategy overrides at
// all -- for commands like `accounts bootstrap` that need a path out of the
// config (the journal) but have no gold, slots, members or horizon of their
// own. It exists so those callers don't have to spell six placeholder
// arguments whose values they don't have.
func resolveConfigOnly(configPath string) (*config.Config, error) {
	return resolveConfig(configPath, 0, false, 0, false, nil)
}

// resolveConfig loads DefaultConfigPath if --config wasn't given and the
// file exists, then applies any CLI overrides (which bypass the
// operator-surface check entirely).
func resolveConfig(configPath string, gold int64, goldSet bool, slots int, slotsSet bool, membersOverride *bool) (*config.Config, error) {
	path := configPath
	if path == "" {
		if _, err := os.Stat(DefaultConfigPath); err == nil {
			path = DefaultConfigPath
		}
	}
	var ov config.Overrides
	if goldSet {
		ov.AvailableGold = &gold
	}
	if slotsSet {
		ov.NSlots = &slots
	}
	ov.Members = membersOverride
	return config.LoadConfig(path, ov)
}

// fmtGP is 1.00M-style formatting above 1M, 1.0k-style above 10k,
// comma-grouped integer below that.
func fmtGP(v float64) string {
	av := math.Abs(v)
	if av >= 1_000_000 {
		return fmt.Sprintf("%.2fM", v/1_000_000)
	}
	if av >= 10_000 {
		return fmt.Sprintf("%.1fk", v/1_000)
	}
	return commaInt(int64(math.Round(v)))
}

// commaInt formats n with thousands separators (e.g. "1,234,567").
func commaInt(n int64) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := strconv.FormatInt(n, 10)
	var out []byte
	for i, c := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, c)
	}
	if neg {
		return "-" + string(out)
	}
	return string(out)
}

func wikiURL(id int64) string {
	return fmt.Sprintf("https://prices.runescape.wiki/osrs/item/%d", id)
}

// gitSHA is the commit of the code actually running, read via
// `git rev-parse HEAD` from the directory the compiled binary lives in,
// falling back to "(unknown)" on any failure -- git missing, not a repo,
// dirty worktree with no HEAD, etc.
func gitSHA() string {
	dir := "."
	if exe, err := os.Executable(); err == nil {
		dir = filepath.Dir(exe)
	}
	cmd := exec.Command("git", "rev-parse", "HEAD")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "(unknown)"
	}
	return strings.TrimSpace(string(out))
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }
func round2(v float64) float64 { return math.Round(v*100) / 100 }
func round3(v float64) float64 { return math.Round(v*1000) / 1000 }

// formatFloat renders v with the minimal digits needed (no trailing
// zeros/exponent surprises), matching what --csv output needs for a float.
func formatFloat(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func trimFloat(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}
