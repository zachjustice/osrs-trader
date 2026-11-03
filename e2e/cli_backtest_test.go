package e2e

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// TestBacktestBogusSource: --source only accepts "api" or "db" -- cmd/flip's
// `backtest` command checks this BEFORE doing anything else (no config load,
// no network), so this needs neither a workdir config nor a fake wiki.
func TestBacktestBogusSource(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	res := w.Run(t, "", 0, "backtest", "--source", "bogus")
	if res.ExitCode != 1 {
		t.Errorf("expected exit 1 for an unrecognized --source, got %d\nstdout:%s\nstderr:%s",
			res.ExitCode, res.Stdout, res.Stderr)
	}
	// Loosened to a regex over the load-bearing parts (the flag name and the
	// two valid values) rather than an exact contiguous substring -- there's
	// no --json seam over this pre-config validation error, so a correctly
	// behaving Go rewrite phrasing this differently (e.g. "source must be
	// one of: api, db") must not fail here.
	if !sourceValidationRe.MatchString(res.Stdout) {
		t.Errorf("expected a --source validation message naming 'api' and 'db', got:\n%s", res.Stdout)
	}
}

var sourceValidationRe = regexp.MustCompile(`(?i)--?source\b.*\bapi\b.*\bdb\b`)

// TestBacktestNegativeTopNRejected: cmd/flip validates --top-n before any
// config load, DB open, or network access -- internal/backtest/api.go slices
// universe[:topN], which panics for a negative topN, and SQLite silently
// treats LIMIT -1 as "no limit" for the DB source, so this must fail fast
// at the CLI edge rather than reach either backend. No fake Wiki URL and no
// seeded database is deliberate evidence that validation runs first.
func TestBacktestNegativeTopNRejected(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	res := w.Run(t, "", 0, "backtest", "--top-n=-1")
	if res.ExitCode == 0 {
		t.Errorf("expected a nonzero exit for --top-n=-1, got %d\nstdout:%s\nstderr:%s",
			res.ExitCode, res.Stdout, res.Stderr)
	}
	combined := res.Stdout + res.Stderr
	if !topNValidationRe.MatchString(combined) {
		t.Errorf("expected a --top-n validation message naming the flag and a positive-value requirement, got:\n%s", combined)
	}
	if strings.Contains(combined, "panic:") || strings.Contains(combined, "goroutine ") {
		t.Errorf("expected a clean validation error, not a Go panic/stack trace:\n%s", combined)
	}
}

var topNValidationRe = regexp.MustCompile(`(?i)--?top-n\b.*\b(greater than zero|positive|>\s*0)\b`)

// An explicit item list states the DB universe outright, so --top-n is
// never consulted -- but a flag's validity must not depend on another
// flag, so an invalid --top-n is still refused here, while the default
// (valid) --top-n stays irrelevant and the command reaches the normal
// empty-DB outcome.
func TestBacktestExplicitItemsStillValidateTopN(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})

	res := w.Run(t, "", 0, "backtest", "--source", "db", "--item-ids", "555", "--top-n", "0")
	if res.ExitCode == 0 {
		t.Errorf("an invalid --top-n must be refused even alongside --item-ids; exit=%d stdout=%s stderr=%s",
			res.ExitCode, res.Stdout, res.Stderr)
	}
	if !topNValidationRe.MatchString(res.Stdout + res.Stderr) {
		t.Errorf("expected a --top-n validation message, got:\n%s", res.Stdout+res.Stderr)
	}

	res = w.Run(t, "", 0, "backtest", "--source", "db", "--item-ids", "555")
	if res.ExitCode != 0 {
		t.Fatalf("explicit item IDs with a valid --top-n should reach the empty-DB path; exit=%d stdout=%s stderr=%s",
			res.ExitCode, res.Stdout, res.Stderr)
	}
	if !dbCoverageShortRe.MatchString(res.Stdout) && !strings.Contains(res.Stdout, "No collected data") {
		t.Fatalf("command did not reach the normal empty-DB path: %s", res.Stdout)
	}
}

// TestBacktestDBCoverageTooShort: --source db needs
// LOOKBACK_HOURS(24h) + horizon + sell window = 32h of collected span at
// the suite's 480-minute tier (4h + 4h); seeding only the OLDEST 100 rows of the
// fixture (well under an hour) must produce the exact "DB coverage too
// short" message and exit 0 -- this is a normal/expected outcome ("not
// enough data yet"), not a CLI error, so the process must not fail.
func TestBacktestDBCoverageTooShort(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	rows := harness.LoadMarketJSONL(t, "testdata/market/five_minute.jsonl")
	w.SeedMarket(t, rows[:100])

	res := w.Run(t, "", 1787273002, "backtest", "--source", "db")
	if res.ExitCode != 0 {
		t.Errorf("short DB coverage is an expected outcome, not an error -- expected exit 0, got %d\nstderr:%s",
			res.ExitCode, res.Stderr)
	}
	// Loosened to a regex over the load-bearing parts (mentions coverage AND
	// shortfall) rather than an exact contiguous substring -- no --json seam
	// exists over this path, so a differently-worded but correct message
	// (e.g. "insufficient DB coverage") must still pass.
	if !dbCoverageShortRe.MatchString(res.Stdout) {
		t.Errorf("expected a 'DB coverage too short' style message, got:\n%s", res.Stdout)
	}
}

var dbCoverageShortRe = regexp.MustCompile(`(?i)coverage\b.*\b(too short|insufficient|not enough)\b`)

var (
	cyclesRe = regexp.MustCompile(`Cycles: (\d+)\s+GP/cycle: ([\d,-]+)\s+GP/hour: ([\d,-]+)`)
	totalsRe = regexp.MustCompile(`Profitable cycles: (\d+)%\s+Total: ([\d,-]+)\s+Max drawdown: ([\d,-]+)`)
	traceRe  = regexp.MustCompile(`trace cycle=(\d+) item=(\d+):.* buy=(\d+) sell=(\d+) bought=(\d+) sold=(\d+) pnl=(-?\d+)`)
	// The persistent-portfolio tail of the same line. Kept as its own
	// pattern so traceRe stays the pre-existing contract and this can be
	// asserted independently.
	traceDisposalRe = regexp.MustCompile(`bought=(\d+) sold=(\d+) pnl=-?\d+ .*liquidated=(\d+) held=(\d+) unresolved=(\d+) status=(\S+)`)
	// The top-volume universe identity line. A prefilter replay prints its
	// equivalent inside the Admission line instead (the two hashes are the
	// same field), so this pattern is specific to top-volume mode.
	backtestUniverseRe = regexp.MustCompile(`Universe: union (\d+) items\s+SHA-256: ([0-9a-f]{64})`)
)

// traceStatuses is the closed set TraceLine.Status documents.
var traceStatuses = map[string]bool{
	"sold": true, "held": true, "liquidated": true, "no-fill": true, "unknown": true,
	"open-buy": true, "open-sell": true, "unsold": true,
}

func parseGP(s string) int64 {
	s = strings.ReplaceAll(s, ",", "")
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

// TestBacktestDBSeededAggregatesAndTrace: --source db against the full
// testdata/market fixture (73.8h -- enough for 11 four-hour cycles once
// sell_window is narrowed to 4h so more of that span fits the "lookback +
// horizon + sell_window" requirement) reproduces the same replay every time
// FLIP_NOW and the seeded rows are held fixed: no live-clock, no random
// sampling anywhere in internal/backtest's replay loop (replay.go). This baselines the
// aggregate summary line AND several --trace lines against a known-good
// run (see the header comment on re-baselining).
//
// Config: min_profit_per_slot lowered to 100 so the replay actually clears
// its filters and chooses candidates within this small 52-item fixture --
// at the operator default (50,000 min profit / slot) every cycle in this
// dataset comes back empty
// (verified separately), which would make this test assert nothing useful.
//
// Re-baselining: run
//
//	FLIP_BIN=<path to a known-good flip binary> go test ./... -run TestBacktestDBSeededAggregatesAndTrace -v
//
// and copy the printed Cycles/GP-cycle/GP-hour/Profitable/Total/
// Max-drawdown figures and a couple of `trace` lines into the `want*`
// values below. Copy every value from the SAME run: the bands here are 2 gp,
// so a figure carried over from an earlier baseline fails even when it looks
// individually plausible. That is the point -- it is how a stale wantGPHour
// went unnoticed under the old 50 gp band.
func TestBacktestDBSeededAggregatesAndTrace(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki") // only /mapping is used (names/limits)
	minProfit := int64(100)
	minMargin := 0.0
	w.WriteConfig(t, harness.Config{MinProfitPerSlot: &minProfit, MinNetMargin: &minMargin})
	rows := harness.LoadMarketJSONL(t, "testdata/market/five_minute.jsonl")
	w.SeedMarket(t, rows)

	res := w.MustRun(t, fw.BaseURL(), 1787273002, "backtest", "--source", "db", "--trace")

	m := cyclesRe.FindStringSubmatch(res.Stdout)
	if m == nil {
		t.Fatalf("could not find the Cycles/GP-cycle/GP-hour summary line in:\n%s", res.Stdout)
	}
	cycles, _ := strconv.Atoi(m[1])
	gpCycle, gpHour := parseGP(m[2]), parseGP(m[3])

	const wantCycles = 11
	// Re-baselined for score-ranked replay allocation: candidates are capped
	// by their current rolling buy limit, re-scored, and then selected against
	// the shared slot/gold budget. This intentionally differs from the former
	// input-order allocation and changes both the aggregate P&L and drawdown.
	//
	// Re-baselined again for causal sell inventory (SimulateFlip no longer
	// lets a sell bucket clear units bought later). Exactly three trades in
	// this replay sell less than they used to, and nothing else moved: no
	// trace line appeared or disappeared, so selection is unchanged.
	//
	//	cycle 1787193900 Iron ore    sold 5578 -> 5538   pnl 11156 -> 11036
	//	cycle 1787193900 Hammer      sold   13 ->    5   pnl   357 ->   285
	//	cycle 1787222700 Earth rune  sold 49355 -> 48790 pnl 49355 -> 48790
	//
	// Those pnl deltas sum to -757, which is exactly Total's move.
	//
	// Re-baselined a third time for the persistent cross-cycle portfolio
	// (ADR-0010, causal cross-cycle replay policy). The replay no longer
	// hands every cycle a fresh 8 slots and a fresh 50M: one portfolio now
	// carries slots, reserved gold and realized cash across the whole grid,
	// and a trade's P&L is credited when the gold actually moves rather than
	// to the cycle that picked it.
	//
	// Selection changes, all of them slot carry-over. At cycle 1787208300
	// four of the seven offers opened at 1787193900 were still live (Water
	// rune, Mind rune, Iron ore, Hammer), so that cycle got 4 free slots,
	// not 8, and its four lowest-ranked base picks were never opened. At
	// 1787222700 three offers were still live (Adamantite bar, Monkfish,
	// Iron ore), so it got 5 slots and its bottom two picks -- Zulrah's
	// scales and Mind rune -- fell off. Zulrah's is re-picked at 1787237100
	// instead, bigger (23,717 units, not 19,541) because it is a different
	// cycle's quote. Picks per cycle, base -> new: 1787208300 8 -> 4,
	// 1787222700 7 -> 5, 1787237100 4 -> 3; every other cycle unchanged.
	//
	//	item / cycle                       base pnl -> new pnl     delta
	//	11840 Dragon boots  1787208300     -86,940  -> not picked  +86,940
	//	  453 Coal          1787208300     +25,874  -> not picked  -25,874
	//	 1513 Magic logs    1787237100     +39,730  -> not picked  -39,730
	//	  565 Blood rune    1787237100          +5  -> not picked       -5
	//	12934 Zulrah's      1787222700 -> 1787237100 +39,082 -> +47,434  +8,352
	//	  558 Mind rune     both cycles        +164 -> +48          -116
	//	 2361 Adamantite    1787208300     -36,225  -> -47,565     -11,340
	//	  440 Iron ore      1787193900     +11,036  -> +1,268       -9,768
	//	  440 Iron ore      1787208300      -7,422  -> 0            +7,422
	//	 2347 Hammer        1787193900        +285  -> +266            -19
	//	  557 Earth rune    1787222700     +48,790  -> +49,355        +565
	//
	// Those deltas sum to +16,427, which is exactly Total's move
	// (1,831,789 -> 1,848,216). Two of 1787208300's four dropped picks
	// (Nature rune, Mind shield) are omitted from the table: both scored 0
	// pnl in the base run, so they change no total; and the two Mind rune
	// rows (dropped at 1787222700, reduced at 1787237100) are shown merged. The four pnl-only rows are the sell offer's
	// window moving: it now opens when a physical slot is actually free and
	// runs sell_window_hours from THERE, so both the units it clears and the
	// terminal bid its leftovers mark at come from different buckets than
	// SimulateFlip's buy-touch-anchored window used. Adamantite's 2,835
	// leftover units mark 4 gp lower per unit; Iron ore's cycle-1787208300
	// 7,422 leftovers mark 1 gp higher and come out to exactly zero.
	//
	// Max drawdown collapses because P&L is attributed to when the cash
	// moved. It used to be the single cycle 1787208300, whose eight
	// same-cycle picks netted -165,403 on the old attribution. Now that
	// cycle opens four offers whose proceeds and mark-outs land in later
	// cycles, and the deepest excursion left is the 2-unit Mind shield
	// mark-out (-7,690), terminal at 1787172000 and so charged to cycle
	// 1787165100, before any cycle has booked a profit.
	//
	// Re-baselined a fourth time for sequential buy-then-sell (ADR-0010). A
	// trade's sell offer is no longer placed at its buy's first fill in a
	// second slot; it is placed when the buy CLOSES, in the slot the buy
	// releases.
	//
	// Selection does not change at all: the same 24 trades are chosen at the
	// same 11 cycles in the same order, so no trace line appeared or
	// disappeared. What moves is each sell offer's window, and -- through the
	// cash those sales return later -- three order SIZES.
	//
	//	cycle / item                        old pnl -> new pnl       delta
	//	1787193900   440 Iron ore            +1,268 ->   -11,156    -12,424
	//	1787193900  2347 Hammer                +266 ->       311        +45
	//	1787208300  2361 Adamantite bar     -47,565 ->   -74,580    -27,015
	//	1787208300  7946 Monkfish           -60,690 ->   +31,120    +91,810
	//	1787208300   440 Iron ore                 0 ->    +7,422     +7,422
	//	1787222700   892 Rune arrow          42,176 ->    40,700     -1,476
	//	1787237100 13190 Old school bond  1,069,504 ->   802,128   -267,376
	//	1787237100 12934 Zulrah's scales     47,434 ->    39,370     -8,064
	//	1787237100   558 Mind rune               48 ->        37        -11
	//
	// Those deltas sum to -217,089, which is exactly Total's move
	// (1,848,216 -> 1,631,127). The other 15 trades are unchanged to the gp.
	//
	// Two mechanisms, in opposite directions, and both are visible per trade
	// in --trace. Six rows are the sell window moving to the buy's close:
	// Iron ore at 1787193900 sells at 1787208300 instead of 1787201100 and
	// clears nothing where it used to clear 3,106, while Monkfish sells at
	// 1787222700 instead of 1787208900 and clears 4,201 where it used to
	// clear nothing -- a later window is not a worse one, it is a different
	// one. The last three rows are capital timing: each sale now returns its
	// gold later, so cycle 1787237100 has less free cash and its orders are
	// smaller (bond 4 -> 3 units, Zulrah's 23,717 -> 19,685, Mind rune
	// 48 -> 37) at an unchanged profit per unit -- 267,376 gp/unit on the
	// bond accounts for that row on its own.
	//
	// The effect that did NOT appear here is more concurrency: one trade
	// holding one slot instead of two should let a fixed n_slots carry more
	// trades, but this fixture's cycles were not slot-bound at the margin,
	// so the selection set is identical.
	//
	// Re-baselined a fifth time for Holdings (#535). A sell's deadline no
	// longer dumps its unsold units at the window's last bid: they stay
	// held, at cost, and earn nothing. The eight marked-out trades lose
	// their mark (old "Marked out: 40803 units for -79.6k"), and because
	// those dumps no longer return gold, cycle 1787237100 has millions less
	// free cash: the bond order shrinks and the gold it no longer takes buys
	// more Zulrah's scales and Mind runes and a Magic logs order.
	//
	//	cycle / item                        old pnl -> new pnl       delta
	//	1787150700  9731 Mind shield         -7,690 ->         0     +7,690
	//	1787193900   440 Iron ore           -11,156 ->         0    +11,156
	//	1787193900  2347 Hammer                 311 ->       361        +50
	//	1787208300  2361 Adamantite bar     -74,580 ->         0    +74,580
	//	1787208300  7946 Monkfish            31,120 ->    25,206     -5,914
	//	1787208300   440 Iron ore             7,422 ->         0     -7,422
	//	1787222700   892 Rune arrow          40,700 ->    40,208       -492
	//	1787237100 13190 Old school bond    802,128 ->   534,752   -267,376
	//	1787237100 12934 Zulrah's scales     39,370 ->    60,000    +20,630
	//	1787237100  1513 Magic logs      not picked ->    23,960    +23,960
	//	1787237100   558 Mind rune               37 ->       145       +108
	//
	// The first seven rows sum to +79,648, the old mark-out with its sign
	// flipped; all rows sum to -143,030, which is exactly Total's move
	// (1,631,127 -> 1,488,097). The 1787193900 Mind rune mark-out was worth
	// 0 and its row is unchanged.
	//
	// Re-baselined a sixth time for production eligibility (#536). A decision
	// allocates through the personal Recommendation's policy: an item held,
	// or in an active Offer, gets no new Offer. Four orders go, and the slots
	// and gold they took buy others:
	//
	//	cycle / item                        old pnl -> new pnl       delta
	//	1787165100  9731 Mind shield    0 (no fill) -> excluded          0
	//	1787179500  9731 Mind shield    0 (no fill) -> excluded          0
	//	1787208300   440 Iron ore         0 (held)  -> excluded          0
	//	1787208300   453 Coal            not picked ->    25,874    +25,874
	//	1787237100 13190 Old school bond    534,752 -> excluded    -534,752
	//	1787237100   558 Mind rune              145 -> excluded        -145
	//	1787237100  1513 Magic logs          23,960 ->    39,730    +15,770
	//	1787237100   565 Blood rune      not picked ->   125,000   +125,000
	//	1787237100  2359 Mithril bar     not picked ->     8,170     +8,170
	//	1787237100   560 Death rune      not picked ->    50,000    +50,000
	//
	// Mind shield's 1787150700 sell is active at 1787165100 and its 2 unsold
	// units are held from then on; Iron ore's and Mind rune's 1787193900
	// buys left units held; and the 1787222700 bond's buy is collected, and
	// its sell placed, at 1787237100 itself. The rows sum to -310,083, which
	// is exactly Total's move (1,488,097 -> 1,178,014).
	const wantGPCycle = 107092
	const wantGPHour = 26773
	if cycles != wantCycles {
		t.Errorf("Cycles: got %d, want %d (baselined)", cycles, wantCycles)
	}
	// GP/cycle and GP/hour are truncated to whole gold by the CLI's own
	// printer (commaInt(int64(...)), cmd/flip/backtest.go), so the only
	// legitimate divergence is the truncation boundary. A wider band would
	// hide a model change, which is exactly what happened here before: this
	// band used to be 50, and a 69 gp shift from a real model change
	// (98610c7) passed unnoticed, barely over it.
	// GPPerHour is defined as GPPerCycle / HorizonHours (replay.go), so these
	// two are not independent: a re-baseline that pastes one from an old run
	// and one from a new one is a mistake. At this band that needs no separate
	// check -- each want* is compared against the real output, so the stale
	// one fails on its own. (The 17 gp stale wantGPHour that 98610c7 shipped
	// fails here by 17 against a band of 2.)
	harness.ApproxEqual(t, float64(gpCycle), wantGPCycle, 2, "GP/cycle")
	harness.ApproxEqual(t, float64(gpHour), wantGPHour, 2, "GP/hour")

	tm := totalsRe.FindStringSubmatch(res.Stdout)
	if tm == nil {
		t.Fatalf("could not find the Profitable/Total/Max-drawdown line in:\n%s", res.Stdout)
	}
	profitablePct, _ := strconv.Atoi(tm[1])
	total, drawdown := parseGP(tm[2]), parseGP(tm[3])
	// 3/11 -> 4/11 cycles net positive, and the drawdown is the Mind shield
	// mark-out rather than cycle 1787208300's whole basket -- both are the
	// cash-flow attribution described above, not a change in what was
	// earned. Sequential buy-then-sell left both of those alone: the same
	// 4/11 cycles are net positive, and the deepest excursion is still that
	// same -7,690 mark-out, which no sell-window move touches. Holdings
	// removed that mark-out, and with it the only loss any cycle realizes:
	// the drawdown is now 0.
	const wantProfitablePct = 36
	const wantTotal = 1178014
	const wantDrawdown = 0
	if profitablePct != wantProfitablePct {
		t.Errorf("Profitable cycles: got %d%%, want %d%%", profitablePct, wantProfitablePct)
	}
	// Total and Max drawdown are truncated to whole gold the same way GP/cycle
	// and GP/hour are (commaInt(int64(...))), so the same 2 gp band applies.
	harness.ApproxEqual(t, float64(total), wantTotal, 2, "Total")
	harness.ApproxEqual(t, float64(drawdown), wantDrawdown, 2, "Max drawdown")

	// --trace lines: assert the shape and a couple of pinned data points
	// rather than the full 38-line dump, so a legitimate small quantile
	// change in the Go rewrite doesn't force updating every line -- but the
	// CHOSEN item at a given cycle, and buy<=sell (a flip is never priced
	// backwards), must hold for every line.
	traceLines := traceRe.FindAllStringSubmatch(res.Stdout, -1)
	if len(traceLines) == 0 {
		t.Fatalf("expected --trace to print at least one candidate line, found none in:\n%s", res.Stdout)
	}
	for _, tl := range traceLines {
		buy, _ := strconv.ParseInt(tl[3], 10, 64)
		sell, _ := strconv.ParseInt(tl[4], 10, 64)
		bought, _ := strconv.ParseInt(tl[5], 10, 64)
		sold, _ := strconv.ParseInt(tl[6], 10, 64)
		if buy >= sell {
			t.Errorf("trace line has buy(%d) >= sell(%d), a flip should never be priced backwards: %s", buy, sell, tl[0])
		}
		if sold > bought {
			t.Errorf("trace line sold(%d) > bought(%d), can't sell more than was bought: %s", sold, bought, tl[0])
		}
	}
	// Pin the very first trace line's item/cycle -- internal/backtest
	// iterates items in a stable order (db.go sorts orderedIDs, itself
	// derived from the schedule's stable volume/item-ID ordering) and cycles
	// start at a fixed `first_start`, so the first candidate chosen is fully
	// deterministic given fixed seed data + FLIP_NOW.
	// Every acquired unit has exactly one fate: sold at the quote, sold by a
	// liquidation, held, or still in an Offer -- the last two deliberately
	// not scored. This is the accounting identity the persistent portfolio
	// has to keep, and it is what makes the reported Total readable next to
	// the unresolved tail.
	disposal := traceDisposalRe.FindAllStringSubmatch(res.Stdout, -1)
	if len(disposal) != len(traceLines) {
		t.Fatalf("disposal fields parsed on %d of %d trace lines -- the trace line's tail changed shape", len(disposal), len(traceLines))
	}
	for _, dl := range disposal {
		bought := harness.MustParseInt(t, dl[1])
		sold := harness.MustParseInt(t, dl[2])
		liquidated := harness.MustParseInt(t, dl[3])
		held := harness.MustParseInt(t, dl[4])
		unresolved := harness.MustParseInt(t, dl[5])
		if sold+liquidated+held+unresolved != bought {
			t.Errorf("trace line accounts for %d+%d+%d+%d units but bought %d: %s",
				sold, liquidated, held, unresolved, bought, dl[0])
		}
		if !traceStatuses[dl[6]] {
			t.Errorf("trace line has an undocumented status %q: %s", dl[6], dl[0])
		}
	}

	first := traceLines[0]
	if first[1] != "1787107500" || first[2] != "9731" {
		t.Errorf("first trace line: got cycle=%s item=%s, want cycle=1787107500 item=9731 (baselined)", first[1], first[2])
	}

	// A top-volume DB replay reports the identity of the hourly candidate
	// schedule it replayed, the way a prefilter replay reports its admission
	// schedule's. The union count is not pinned here -- it is a fact of the
	// fixture that other assertions above already bound -- but the line must
	// carry a real union and a real SHA-256.
	um := backtestUniverseRe.FindStringSubmatch(res.Stdout)
	if um == nil {
		t.Fatalf("expected a top-volume universe identity line, got:\n%s", res.Stdout)
	}
	if harness.MustParseInt(t, um[1]) <= 0 {
		t.Errorf("universe union: got %s, want a positive item count", um[1])
	}
}

var (
	backtestCyclesRe    = regexp.MustCompile(`(?i)cycles:\s*([0-9,]+)`)
	backtestMaxWindowRe = regexp.MustCompile(`(?i)max window ts reached:\s*([0-9]+)`)
	backtestBuyTouchRe  = regexp.MustCompile(`(?i)buy touch:\s*predicted\s*([0-9]+)%\s*realized\s*([0-9]+)%`)
)

// TestBacktestAPISourceReplays covers `--source api`, which had no test at
// all before this: only `--source db` and the bogus-source case were
// covered. It pins a deterministic replay with useful calibration output,
// not the shipped operator default -- see
// TestBacktestPlainInvocationUsesShippedDefault for that contract.
//
// The fixture's 5m history spans only ~30.3h, and api mode walks the 5m
// series for its cycle grid while requiring
// LOOKBACK_HOURS(24) + horizon + sell_window of span. At the suite's
// default 480-minute tier (4h + 4h = 32h) that gate trips, so this test
// names a shorter tier -- 120 minutes, i.e. 24 + 1 + 1 = 26h, comfortably
// inside the fixture -- to exercise the actual replay rather than the
// bail-out branch.
// (The 1h series is 364h deep and is NOT the cycle grid; api mode uses it
// per-cycle for the round-trip/OU fallback, which is what earns that
// fixture depth its place.)
//
// Assertions are deliberately structural: the cycle COUNT and the final
// window timestamp pin that the Go port walked the same grid, and the
// calibration percentages are only bounds-checked, because their exact
// values depend on quantile arithmetic that the rewrite is explicitly
// allowed to differ on (the ordering+tolerance parity bar).
func TestBacktestAPISourceReplays(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	cfg := marketFixtureConfig()
	// 120 minutes = 1h buy / 1h sell. The old config wrote 1h buy / 4h
	// sell, which a 50/50 tier cannot express; the cycle grid steps by the
	// BUY horizon, which is what this test's cycle count pins.
	cfg.TradeHorizonMinutes = []int{120}
	w.WriteConfig(t, cfg)

	res := w.MustRun(t, fw.BaseURL(), marketFixtureNow, "backtest", "--source", "api")

	m := backtestCyclesRe.FindStringSubmatch(res.Stdout)
	if m == nil {
		t.Fatalf("expected a cycle count in the api-mode report, got:\n%s", res.Stdout)
	}
	if got := strings.ReplaceAll(m[1], ",", ""); got != "5" {
		t.Errorf("api replay over the fixture's 5m span must produce exactly 5 cycles, got %s\n%s",
			got, res.Stdout)
	}

	// The grid's last t0 is deterministic given FLIP_NOW and the fixture, so
	// a port that walked a differently-aligned or differently-truncated grid
	// lands somewhere else even if the cycle count coincidentally matches.
	mw := backtestMaxWindowRe.FindStringSubmatch(res.Stdout)
	if mw == nil {
		t.Fatalf("expected a 'max window ts reached' line, got:\n%s", res.Stdout)
	}
	// Re-baselined for the persistent portfolio: the replay's furthest read
	// used to be `last cycle start + horizon + sell_window` unconditionally,
	// because every selected trade was resolved over that whole span. Now a
	// sell offer's window starts when a slot frees for it and the report
	// names the last bucket any offer ACTUALLY reached, which here is 2,100s
	// (7 buckets) short of the grid's theoretical edge. The replay reads
	// strictly less data than before, never more, so this cannot hide
	// lookahead.
	//
	// Re-baselined for production eligibility (#536): at 1787252400 the
	// Zulrah's scales and Earth rune buys from 1787248800 are collected and
	// their sells placed, so neither item gets a new Offer there. Zulrah's
	// Buy limit that order used to take is then still free at the last
	// decision, 1787263200, whose order's sell (placed 1787264100) reads to
	// 1787267700 -- still inside that decision's two windows, so no read
	// past the grid's own edge.
	if mw[1] != "1787267700" {
		t.Errorf("max window ts: got %s, want 1787267700 (last bucket an offer window actually reached)", mw[1])
	}

	bt := backtestBuyTouchRe.FindStringSubmatch(res.Stdout)
	if bt == nil {
		t.Fatalf("expected a buy-touch calibration line, got:\n%s", res.Stdout)
	}
	for i, label := range []string{"predicted", "realized"} {
		v := harness.MustParseInt(t, bt[i+1])
		if v < 0 || v > 100 {
			t.Errorf("buy touch %s must be a percentage in [0,100], got %d", label, v)
		}
	}
}

// TestBacktestPlainInvocationUsesShippedDefault covers the command AGENTS.md
// actually documents: plain `flip backtest`, with no config file and no
// --horizon override. Omitting WriteConfig is what exercises
// internal/config.Default rather than any tier a test authored --
// Default's 30-minute tier (see config.go's tierWindows) prices a 0.25h buy
// window and a 0.25h sell window, so together with
// evaluate.LookbackHours(24h) a cycle needs only ~24.5h of 5m history --
// comfortably inside the fixture's ~30.3h span (see
// TestBacktestAPISourceReplays). Assertions are deliberately structural
// (cycle count, timestamp ordering, a max window inside the replay
// boundary) rather than pinned values: docs/model.md notes a short tier can be
// data-starved, so a trade-shaped oracle here would confuse valid model
// output with command availability, which is the only thing this test is
// about. That is why MaxWindowTS is only required to be nonzero when
// HasBuyTouch says some cycle actually chose a candidate -- at the shipped
// 30-minute tier this fixture selects nothing, which is a legitimate model
// outcome and must not read as the command being broken.
func TestBacktestPlainInvocationUsesShippedDefault(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")

	res := w.MustRun(t, fw.BaseURL(), marketFixtureNow, "backtest", "--source", "api", "--json")

	if strings.Contains(strings.ToLower(res.Stdout), "not enough history to backtest") {
		t.Fatalf("shipped default failed the history-span gate against the fixture, contradicting the ~24.5h vs ~30.3h arithmetic:\n%s", res.Stdout)
	}

	var got backtestJSONResult
	if err := json.Unmarshal([]byte(res.Stdout), &got); err != nil {
		t.Fatalf("backtest --json under the shipped default: invalid JSON: %v\n%s", err, res.Stdout)
	}
	if got.Cycles <= 0 {
		t.Errorf("Cycles: got %d, want > 0", got.Cycles)
	}
	if got.EndTS < got.StartTS {
		t.Errorf("end_ts=%d precedes start_ts=%d", got.EndTS, got.StartTS)
	}
	// universe_size is the live oracle here. Every trade-shaped field below
	// is inert at the shipped tier (nothing is selected), so without this a
	// regression that shrank the api panel to one item -- or built no panel
	// at all -- would still pass. 5 is a deterministic fact of the frozen
	// testdata/wiki fixture at marketFixtureNow, not a strategy claim: the api
	// universe is evaluate.Prefilter over the /1h snapshot, which does not
	// read the horizon tier, so changing the shipped default cannot move
	// it. If a deliberate prefilter change does, re-baseline this number.
	const wantUniverseSize = 5
	if got.UniverseSize != wantUniverseSize {
		t.Errorf("universe_size: got %d, want %d (the fixture's prefilter panel)",
			got.UniverseSize, wantUniverseSize)
	}
	// NOTE: do not bound MaxWindowTS by EndTS. EndTS is the LAST CYCLE
	// START of the decision grid (see backtest.Result), not a data cap, and
	// a chosen candidate's event window runs horizon + sell_window PAST its
	// own cycle -- the db replay reports MaxWindowTS 14,700s beyond end_ts
	// perfectly legitimately. Such a check passes here only because the
	// shipped tier selects nothing and MaxWindowTS stays 0, and would start
	// failing the moment a fixture item cleared the gates, i.e. exactly
	// when this test began doing its job.
	// MaxWindowTS and HasBuyTouch must agree in both directions: each is
	// set exactly when some cycle chose a candidate.
	if got.MaxWindowTS != 0 {
		if got.MaxWindowTS < got.StartTS {
			t.Errorf("MaxWindowTS=%d precedes the first cycle start %d", got.MaxWindowTS, got.StartTS)
		}
		if !got.HasBuyTouch {
			t.Errorf("MaxWindowTS=%d names a bucket some window reached, so a candidate was chosen -- HasBuyTouch must be set", got.MaxWindowTS)
		}
	} else if got.HasBuyTouch {
		t.Errorf("HasBuyTouch is set, so some candidate was chosen -- MaxWindowTS must name the bucket its window reached, got 0")
	}
	// The persistent portfolio can end a replay with offers still live and
	// inventory it never sold. ADR-0010 requires that to be reported
	// rather than silently scored, so when the key is present it must
	// actually say something: a boundary with nothing outstanding is a bug
	// (the field would have been omitted), and no count may be negative.
	if b := got.Boundary; b != nil {
		if b.OpenBuys < 0 || b.OpenSells < 0 || b.InventoryUnits < 0 ||
			b.ReservedGP < 0 || b.InventoryCostGP < 0 || b.FreeCashGP < 0 {
			t.Errorf("boundary has a negative resource: %+v", b)
		}
		if b.OpenBuys == 0 && b.OpenSells == 0 && b.InventoryUnits == 0 && b.UncollectedGP == 0 {
			t.Errorf("boundary reported with nothing outstanding: %+v", b)
		}
		if b.TS < got.EndTS {
			t.Errorf("boundary ts=%d precedes the last decision at %d", b.TS, got.EndTS)
		}
	}
}

type backtestJSONTrace struct {
	CycleTS int64   `json:"CycleTS"`
	ItemID  int64   `json:"ItemID"`
	Bought  int     `json:"Bought"`
	Sold    int     `json:"Sold"`
	PnL     float64 `json:"PnL"`
	// The persistent-portfolio fields. A trade no longer resolves inside the
	// cycle that picked it, so the line carries when its sell offer actually
	// got a slot, when the trade ended, and how its units were disposed of.
	// All are omitempty, so a zero here means "did not happen".
	SellPlacedTS int64  `json:"SellPlacedTS"`
	TerminalTS   int64  `json:"TerminalTS"`
	Liquidated   int    `json:"Liquidated"`
	Held         int    `json:"Held"`
	Unresolved   int    `json:"Unresolved"`
	Status       string `json:"Status"`
}

// backtestJSONBoundary is the replay's unresolved tail. It is absent from
// the JSON entirely when every offer closed and every unit was sold, which
// is what keeps a clean replay's report identical to the pre-portfolio one.
type backtestJSONBoundary struct {
	TS              int64                 `json:"ts"`
	OpenBuys        int                   `json:"open_buys"`
	OpenSells       int                   `json:"open_sells"`
	ReservedGP      int64                 `json:"reserved_gp"`
	TerminalOffers  int                   `json:"terminal_offers"`
	UncollectedGP   int64                 `json:"uncollected_gp"`
	InventoryUnits  int                   `json:"inventory_units"`
	InventoryCostGP int64                 `json:"inventory_cost_gp"`
	FreeCashGP      int64                 `json:"free_cash_gp"`
	Offers          []backtestJSONOffer   `json:"offers"`
	Holdings        []backtestJSONHolding `json:"holdings"`
	Equity          backtestJSONEquity    `json:"equity"`
}

// backtestJSONValuation is one owned position's boundary mark. unit_gp and
// value_gp are null, not zero, when there is no mark.
type backtestJSONValuation struct {
	Mark      string            `json:"mark"`
	Status    string            `json:"status"`
	Reason    string            `json:"reason"`
	UnitGP    *int64            `json:"unit_gp"`
	MarkTS    int64             `json:"mark_ts"`
	TaxUnitGP int64             `json:"tax_unit_gp"`
	ValueGP   *int64            `json:"value_gp"`
	Window    *backtestJSONSpan `json:"window"`
}

// backtestJSONSpan is a window's coverage with its bounds, (from_ts, to_ts].
type backtestJSONSpan struct {
	backtestJSONWindow
	FromTS int64 `json:"from_ts"`
	ToTS   int64 `json:"to_ts"`
}

type backtestJSONOffer struct {
	ItemID        int64                  `json:"item_id"`
	Side          string                 `json:"side"`
	Liquidation   bool                   `json:"liquidation"`
	State         string                 `json:"state"`
	PlacedTS      int64                  `json:"placed_ts"`
	Qty           int                    `json:"qty"`
	Filled        int                    `json:"filled"`
	Units         int                    `json:"units"`
	UnitCostGP    int64                  `json:"unit_cost_gp"`
	ReservedGP    int64                  `json:"reserved_gp"`
	UncollectedGP int64                  `json:"uncollected_gp"`
	Window        *backtestJSONWindow    `json:"window"`
	Valuation     *backtestJSONValuation `json:"valuation"`
}

type backtestJSONHolding struct {
	ItemID     int64                 `json:"item_id"`
	CycleTS    int64                 `json:"cycle_ts"`
	SinceTS    int64                 `json:"since_ts"`
	Units      int                   `json:"units"`
	UnitCostGP int64                 `json:"unit_cost_gp"`
	CostGP     int64                 `json:"cost_gp"`
	Valuation  backtestJSONValuation `json:"valuation"`
}

type backtestJSONEquity struct {
	Mark             string `json:"mark"`
	CashGP           int64  `json:"cash_gp"`
	MarkedUnits      int    `json:"marked_units"`
	InventoryValueGP int64  `json:"inventory_value_gp"`
	UnvaluedUnits    int    `json:"unvalued_units"`
	EquityGP         *int64 `json:"equity_gp"`
}

type backtestJSONItem struct {
	ItemID     int64   `json:"item_id"`
	Selections int     `json:"selections"`
	Ordered    int     `json:"ordered"`
	Bought     int     `json:"bought"`
	Sold       int     `json:"sold"`
	PnL        float64 `json:"pnl"`
}

type backtestJSONResult struct {
	StartTS int64 `json:"start_ts"`
	EndTS   int64 `json:"end_ts"`
	// The decision-grid fields: StepHours is the grid spacing (the buy
	// horizon), LastDecisionTS the CAP on the last cycle start (the caller's
	// --last-decision-ts if given, else the derived data limit), and
	// UniverseSize the count of items offered to the selection loop. A sweep
	// driver reads these to prove two arms were scored over the same period;
	// EndTS is only the last grid POINT and moves with the step.
	StepHours      float64 `json:"step_hours"`
	LastDecisionTS int64   `json:"last_decision_ts"`
	UniverseSize   int     `json:"universe_size"`
	// UniverseSHA256 identifies the ordered per-hour candidate schedule
	// UniverseSize only counts the union of. Both DB universe modes set it;
	// it is absent in compatibility mode (--source api, or --item-ids),
	// where the caller stated the panel.
	UniverseSHA256 *string `json:"universe_sha256"`
	Cycles         int     `json:"Cycles"`
	Total          float64 `json:"Total"`
	MaxWindowTS    int64   `json:"MaxWindowTS"`
	// HasBuyTouch is false when no cycle ever chose a candidate, which is a
	// legitimate outcome on a data-starved short tier -- it is the guard on
	// any assertion that presumes a trade was actually deployed.
	HasBuyTouch bool `json:"HasBuyTouch"`
	// Boundary is what was still outstanding at the replay's end edge, and
	// is NOT in Total at all.
	Boundary *backtestJSONBoundary `json:"boundary"`
	Trace    []backtestJSONTrace   `json:"Trace"`
	Items    []backtestJSONItem    `json:"Items"`
}

type backtestJSONAdmission struct {
	FirstEpoch int64  `json:"first_epoch"`
	LastEpoch  int64  `json:"last_epoch"`
	Epochs     int    `json:"epochs"`
	MinItems   int    `json:"min_items"`
	MaxItems   int    `json:"max_items"`
	SHA256     string `json:"sha256"`
}

type backtestJSONAdmissionAudit struct {
	ItemID       int64 `json:"item_id"`
	Epoch        int64 `json:"epoch"`
	TopNRank     int   `json:"top_n_rank"`
	Admitted     bool  `json:"admitted"`
	HistoryHours int   `json:"history_hours"`
	PassingHours int   `json:"passing_hours"`
	Denominator  int   `json:"denominator"`
	MaxAdmitted  bool  `json:"max_admitted"`
}

// TestBacktestDBHistoricalPrefilter is the black-box contract for the new
// replay universe. It seeds exactly enough completed clock hours for two
// admission epochs and proves the CLI emits the causal schedule identity,
// its admitted union, and requested per-item audit rows in JSON.
func TestBacktestDBHistoricalPrefilter(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, harness.Config{TradeHorizonMinutes: []int{120}})

	const (
		first  int64 = 500_000 * 3600
		itemID       = 556 // Air rune, present in the fake mapping.
	)
	high, low := int64(200), int64(100)
	rows := make([]harness.FiveMinuteRow, 0, 172)
	for hour := int64(0); hour <= 171; hour++ {
		rows = append(rows, harness.FiveMinuteRow{
			TS: first + hour*3600, ItemID: itemID,
			AvgHighPrice: &high, AvgLowPrice: &low,
			HighPriceVolume: 500, LowPriceVolume: 500,
		})
	}
	w.SeedMarket(t, rows)

	res := w.MustRun(t, fw.BaseURL(), float64(first+172*3600), "backtest",
		"--source", "db", "--universe", "prefilter", "--top-n", "1",
		"--admission-audit", strconv.Itoa(itemID), "--json")
	var got struct {
		StartTS        int64                        `json:"start_ts"`
		UniverseSize   int                          `json:"universe_size"`
		UniverseSHA256 *string                      `json:"universe_sha256"`
		Admission      *backtestJSONAdmission       `json:"admission"`
		AdmissionAudit []backtestJSONAdmissionAudit `json:"admission_audit"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &got); err != nil {
		t.Fatalf("historical-prefilter JSON is invalid: %v\n%s", err, res.Stdout)
	}
	if got.Admission == nil {
		t.Fatalf("historical-prefilter result omitted admission metadata: %s", res.Stdout)
	}
	wantFirst := first + 168*3600
	wantLast := first + 169*3600
	if got.StartTS != wantFirst || got.Admission.FirstEpoch != wantFirst || got.Admission.LastEpoch != wantLast {
		t.Errorf("period/admission bounds = start %d admission %+v, want %d..%d", got.StartTS, *got.Admission, wantFirst, wantLast)
	}
	if got.Admission.Epochs != 2 || got.Admission.MinItems != 1 || got.Admission.MaxItems != 1 || got.UniverseSize != 1 {
		t.Errorf("admission counts = %+v universe=%d, want two 1-item epochs and 1-item union", *got.Admission, got.UniverseSize)
	}
	if len(got.Admission.SHA256) != 64 {
		t.Errorf("admission SHA-256 length = %d, want 64", len(got.Admission.SHA256))
	}
	// universe_sha256 is the field a sweep asserts on WHICHEVER universe mode
	// produced the arm; in prefilter mode it is the admission schedule's hash.
	if got.UniverseSHA256 == nil {
		t.Errorf("historical-prefilter result omitted universe_sha256: %s", res.Stdout)
	} else if *got.UniverseSHA256 != got.Admission.SHA256 {
		t.Errorf("universe_sha256=%s is not the admission schedule hash %s", *got.UniverseSHA256, got.Admission.SHA256)
	}
	if len(got.AdmissionAudit) != 2 {
		t.Fatalf("admission audit rows = %d, want one per epoch", len(got.AdmissionAudit))
	}
	for _, row := range got.AdmissionAudit {
		if row.ItemID != itemID || row.TopNRank != 1 || !row.Admitted || !row.MaxAdmitted {
			t.Errorf("unexpected admission audit row: %+v", row)
		}
		if row.HistoryHours != 168 || row.PassingHours != 168 || row.Denominator != 168 {
			t.Errorf("audit did not use the complete 168-hour window: %+v", row)
		}
	}

	// --decisions exports the same universe row by row: every decision's
	// admitted rows are the schedule's items, here the lone 1-item epoch.
	exported := w.MustRun(t, fw.BaseURL(), float64(first+172*3600), "backtest",
		"--source", "db", "--universe", "prefilter", "--top-n", "1", "--decisions", "--json")
	var decisions backtestDecisionsReport
	if err := json.Unmarshal([]byte(exported.Stdout), &decisions); err != nil {
		t.Fatalf("prefilter --decisions JSON is invalid: %v\n%s", err, exported.Stdout)
	}
	if len(decisions.Decisions) == 0 {
		t.Fatalf("prefilter --decisions exported no decisions: %s", exported.Stdout)
	}
	for _, d := range decisions.Decisions {
		if d.Items == nil || d.Epoch != d.TS-d.TS%3600 {
			t.Errorf("decision %+v lacks items or its hourly epoch", d)
			continue
		}
		admitted := 0
		for _, row := range *d.Items {
			if row.Admission == "admitted" {
				admitted++
				if row.ItemID != itemID || row.Evaluation == "" {
					t.Errorf("decision %d: admitted row %+v is not the scheduled item, evaluated", d.TS, row)
				}
			}
		}
		if admitted != 1 || d.Admitted != admitted {
			t.Errorf("decision %d: admitted=%d with %d admitted rows, want the schedule's 1", d.TS, d.Admitted, admitted)
		}
	}
}

// TestBacktestJSONPeriodAndReconciliation covers the machine-readable replay
// contract and the period seam together. History before --start-ts remains
// available to the evaluator, while reported cycles, traces, and item totals
// are restricted to the requested period and reconcile to the aggregate P&L.
func TestBacktestJSONPeriodAndReconciliation(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	minProfit := int64(100)
	minMargin := 0.0
	w.WriteConfig(t, harness.Config{MinProfitPerSlot: &minProfit, MinNetMargin: &minMargin,
		TradeHorizonMinutes: []int{120}})
	w.SeedMarket(t, harness.LoadMarketJSONL(t, "testdata/market/five_minute.jsonl"))

	const startTS int64 = 1787193900
	res := w.MustRun(t, fw.BaseURL(), marketFixtureNow, "backtest", "--source", "db", "--item-ids", "555", "--start-ts", strconv.FormatInt(startTS, 10), "--trace", "--json")
	var got backtestJSONResult
	if err := json.Unmarshal([]byte(res.Stdout), &got); err != nil {
		t.Fatalf("backtest --json: invalid JSON: %v\n%s", err, res.Stdout)
	}
	if got.StartTS < startTS {
		t.Errorf("reported start_ts=%d precedes requested start=%d", got.StartTS, startTS)
	}
	if got.EndTS < got.StartTS || got.Cycles == 0 {
		t.Fatalf("invalid period metadata: start=%d end=%d cycles=%d", got.StartTS, got.EndTS, got.Cycles)
	}
	for _, line := range got.Trace {
		if line.CycleTS < startTS {
			t.Errorf("trace contains pre-period cycle %d", line.CycleTS)
		}
	}
	var itemPnL float64
	for _, item := range got.Items {
		itemPnL += item.PnL
	}
	// Through ApproxEqual, not a hand-rolled math.Abs > eps: a one-sided
	// NaN makes that comparison false and passes the assertion silently,
	// which is the exact hole approximatelyEqual was extracted to close.
	harness.ApproxEqual(t, itemPnL, got.Total, 0.01, "item P&L does not reconcile to total")

	// The decision-grid fields the report now carries. This run pins no
	// --last-decision-ts, so LastDecisionTS is the DERIVED cap, which EndTS
	// (the last grid point) must sit at or below by less than one step.
	if got.StepHours != 1 {
		t.Errorf("step_hours: got %v, want 1 (the 120-minute tier's buy horizon)", got.StepHours)
	}
	if got.LastDecisionTS < got.EndTS {
		t.Errorf("last_decision_ts=%d must be >= the last cycle start end_ts=%d", got.LastDecisionTS, got.EndTS)
	}
	if gap := float64(got.LastDecisionTS - got.EndTS); gap >= got.StepHours*3600 {
		t.Errorf("end_ts=%d is more than one step (%.0fs) below the cap %d", got.EndTS, got.StepHours*3600, got.LastDecisionTS)
	}
	// --item-ids 555 states the universe outright, so it is exactly one item.
	if got.UniverseSize != 1 {
		t.Errorf("universe_size: got %d, want 1 (--item-ids named a single item)", got.UniverseSize)
	}
	// ...and there is no per-hour schedule to identify, so the compatibility
	// path must leave universe_sha256 out entirely rather than report a hash
	// of a universe nothing selected.
	if got.UniverseSHA256 != nil {
		t.Errorf("universe_sha256=%s reported for a caller-stated --item-ids panel", *got.UniverseSHA256)
	}
}

// TestBacktestDBUniverseIdentityIsHorizonIndependent is the black-box form of
// the invariant a horizon sweep rests on: over ONE pinned decision span, two
// arms with different buy/sell windows must be offered the identical ordered
// candidate schedule, and must be able to PROVE it with one field rather than
// with a count of its union.
//
// Keyed on the exact cycle start, the candidate schedule moved with the horizon
// -- the parameter the sweep varies -- and six arms over one real span produced
// three different universes. Both pins must be supplied: unpinned, the epoch
// range falls back to the decision grid, which legitimately differs between the
// arms.
func TestBacktestDBUniverseIdentityIsHorizonIndependent(t *testing.T) {
	t.Parallel()
	const (
		startTS        = "1787193900"
		lastDecisionTS = "1787230500"
	)
	rows := harness.LoadMarketJSONL(t, "testdata/market/five_minute.jsonl")

	armSHA := func(t *testing.T, tierMinutes int) (sha string, universeSize, cycles int) {
		t.Helper()
		w := harness.NewWorkdir(t)
		fw := harness.NewFakeWiki(t, "testdata/wiki")
		w.WriteConfig(t, harness.Config{TradeHorizonMinutes: []int{tierMinutes}})
		w.SeedMarket(t, rows)

		res := w.MustRun(t, fw.BaseURL(), marketFixtureNow, "backtest", "--source", "db",
			"--start-ts", startTS, "--last-decision-ts", lastDecisionTS, "--json")
		var got struct {
			UniverseSize   int     `json:"universe_size"`
			UniverseSHA256 *string `json:"universe_sha256"`
			StepHours      float64 `json:"step_hours"`
			Cycles         int     `json:"Cycles"`
		}
		if err := json.Unmarshal([]byte(res.Stdout), &got); err != nil {
			t.Fatalf("tier %d: invalid JSON: %v\n%s", tierMinutes, err, res.Stdout)
		}
		if got.UniverseSHA256 == nil {
			t.Fatalf("tier %d: db replay omitted universe_sha256: %s", tierMinutes, res.Stdout)
		}
		if got.Cycles == 0 {
			t.Fatalf("tier %d: pinned span produced no cycles, so the arms share nothing to compare", tierMinutes)
		}
		t.Logf("tier %d: step %gh, %d cycles, universe %d, sha %s",
			tierMinutes, got.StepHours, got.Cycles, got.UniverseSize, *got.UniverseSHA256)
		return *got.UniverseSHA256, got.UniverseSize, got.Cycles
	}

	shortSHA, shortSize, shortCycles := armSHA(t, 30) // 0.25h buy window
	longSHA, longSize, longCycles := armSHA(t, 120)   // 1h buy window
	// Assert the arms are actually two arms first. The equality checks below
	// are only evidence if the tiers really did produce different decision
	// grids; if a config change ever collapsed them onto the same grid, the
	// test would keep passing while measuring nothing.
	if shortCycles == longCycles {
		t.Fatalf("both tiers ran %d cycles, so the arms differ in nothing and the universe equality below proves nothing", shortCycles)
	}
	if shortSHA != longSHA {
		t.Errorf("the candidate universe moved with the horizon: 30-minute tier %s, 120-minute tier %s", shortSHA, longSHA)
	}
	if shortSize != longSize {
		t.Errorf("universe_size moved with the horizon: 30-minute tier %d, 120-minute tier %d", shortSize, longSize)
	}
}

// TestBacktestLastDecisionOverRunRefuses: --last-decision-ts pins the right
// edge of the decision grid, and a cap the collected data cannot cover is a
// REFUSAL rather than a quietly shorter replay -- the silent truncation is
// exactly what makes a horizon sweep believe two arms were compared when
// they were not. The fixture's 5m data ends at 1787272500; asking to decide
// three hours before that, at the suite's default 480-minute tier (4h buy +
// 4h sell), needs 5 more hours than exist -- while the 120-minute tier
// (1h + 1h) covers the same cap, which is what makes the refusal per-arm.
//
// Like every other InsufficientDataError path this is an expected outcome,
// not a CLI error: exit 0, message on stdout, and no report at all.
func TestBacktestLastDecisionOverRunRefuses(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	minProfit := int64(100)
	minMargin := 0.0
	// Two tiers, defaulting to the suite's 480: the second run below names
	// 120 to show the SAME cap is coverable by a narrower outcome window,
	// and --horizon only accepts a configured tier.
	defaultTier := harness.SuiteTradeHorizonMinutes
	w.WriteConfig(t, harness.Config{MinProfitPerSlot: &minProfit, MinNetMargin: &minMargin,
		TradeHorizonMinutes:        []int{120, harness.SuiteTradeHorizonMinutes},
		DefaultTradeHorizonMinutes: &defaultTier})
	w.SeedMarket(t, harness.LoadMarketJSONL(t, "testdata/market/five_minute.jsonl"))

	res := w.Run(t, fw.BaseURL(), 1787273002, "backtest", "--source", "db",
		"--last-decision-ts", "1787261700")

	if res.ExitCode != 0 {
		t.Fatalf("an uncoverable --last-decision-ts is an expected outcome, not an error -- want exit 0, got %d"+
			"\nstdout:%s\nstderr:%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	if !lastDecisionOverRunRe.MatchString(res.Stdout) {
		t.Errorf("expected a refusal naming --last-decision-ts and the shortfall, got:\n%s", res.Stdout)
	}
	// No report: a truncated-but-plausible answer is the failure mode this
	// flag exists to prevent, so nothing summary-shaped may be printed.
	if backtestCyclesRe.MatchString(res.Stdout) {
		t.Errorf("a refused replay must print no report, got:\n%s", res.Stdout)
	}
	// The same pinned cap is fine for a tier whose outcome window fits: the
	// refusal is per-arm, which is what tells a sweep operator WHICH arm
	// could not honour the pinned triple.
	ok := w.MustRun(t, fw.BaseURL(), 1787273002, "backtest", "--source", "db",
		"--horizon", "120", "--last-decision-ts", "1787261700")
	if !backtestCyclesRe.MatchString(ok.Stdout) {
		t.Errorf("the 120-minute tier covers this cap and must produce a report, got:\n%s", ok.Stdout)
	}
}

// Matches the refusal without pinning its exact phrasing: the flag name and
// a stated shortfall in hours are the load-bearing parts.
var lastDecisionOverRunRe = regexp.MustCompile(`(?i)--last-decision-ts\b.*\bshort by [0-9.]+h`)
