package conformance

import (
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/conformance/harness"
)

// TestBacktestBogusSource: --source only accepts "api" or "db" -- cli.py's
// `backtest` command checks this BEFORE doing anything else (no config load,
// no network), so this needs neither a workdir config nor a fake wiki.
func TestBacktestBogusSource(t *testing.T) {
	w := harness.NewWorkdir(t)
	res := w.Run(t, "", 0, "backtest", "--source", "bogus")
	if res.ExitCode != 1 {
		t.Errorf("expected exit 1 for an unrecognized --source, got %d\nstdout:%s\nstderr:%s",
			res.ExitCode, res.Stdout, res.Stderr)
	}
	if !contains(res.Stdout, "--source must be") {
		t.Errorf("expected the --source validation message, got:\n%s", res.Stdout)
	}
}

// TestBacktestDBCoverageTooShort: --source db needs
// LOOKBACK_HOURS(24h) + horizon_hours(4h default) + sell_window_hours(36h
// default) = 64h of collected span; seeding only the OLDEST 100 rows of the
// fixture (well under an hour) must produce the exact "DB coverage too
// short" message and exit 0 -- this is a normal/expected outcome ("not
// enough data yet"), not a CLI error, so the process must not fail.
func TestBacktestDBCoverageTooShort(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	rows := harness.LoadMarketJSONL(t, "testdata/market/five_minute.jsonl")
	w.SeedMarket(t, rows[:100])

	res := w.Run(t, "", 1787273002, "backtest", "--source", "db")
	if res.ExitCode != 0 {
		t.Errorf("short DB coverage is an expected outcome, not an error -- expected exit 0, got %d\nstderr:%s",
			res.ExitCode, res.Stderr)
	}
	if !contains(res.Stdout, "DB coverage too short") {
		t.Errorf("expected the 'DB coverage too short' message, got:\n%s", res.Stdout)
	}
}

var (
	cyclesRe = regexp.MustCompile(`Cycles: (\d+)\s+GP/cycle: ([\d,-]+)\s+GP/hour: ([\d,-]+)`)
	totalsRe = regexp.MustCompile(`Profitable cycles: (\d+)%\s+Total: ([\d,-]+)\s+Max drawdown: ([\d,-]+)`)
	traceRe  = regexp.MustCompile(`trace cycle=(\d+) item=(\d+):.* buy=(\d+) sell=(\d+) bought=(\d+) sold=(\d+) pnl=(-?\d+)`)
)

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
// sampling anywhere in backtest.py's replay loop. This baselines the
// aggregate summary line AND several --trace lines against a real run of
// the Python implementation (see the header comment on re-baselining).
//
// Config: min_profit_per_slot lowered to 100 and sell_window_hours to 4h so
// the replay actually clears its filters and chooses candidates within this
// small 52-item fixture -- at the operator defaults (50,000 min profit /
// slot, 36h sell window) every cycle in this dataset comes back empty
// (verified separately), which would make this test assert nothing useful.
//
// Re-baselining: run
//
//	FLIP_BIN="uv run flip" go test ./... -run TestBacktestDBSeededAggregatesAndTrace -v
//
// against a known-good Python `flip` and copy the printed Cycles/GP-cycle/
// GP-hour/Profitable/Total/Max-drawdown figures and a couple of `trace`
// lines into the `want*` values below.
func TestBacktestDBSeededAggregatesAndTrace(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki") // only /mapping is used (names/limits)
	minProfit := int64(100)
	minMargin := 0.0
	sellWindow := 4.0
	w.WriteConfig(t, harness.Config{MinProfitPerSlot: &minProfit, MinNetMargin: &minMargin, SellWindowHours: &sellWindow})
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
	const wantGPCycle = 10082
	const wantGPHour = 2521
	if cycles != wantCycles {
		t.Errorf("Cycles: got %d, want %d (baselined against Python)", cycles, wantCycles)
	}
	// GP/cycle and GP/hour are rounded (":,.0f") by the Rich printer already,
	// so an integer tolerance of a few gp covers any last-bit float
	// divergence between Python's and Go's arithmetic without masking a real
	// regression.
	harness.ApproxEqual(t, float64(gpCycle), wantGPCycle, 50, "GP/cycle")
	harness.ApproxEqual(t, float64(gpHour), wantGPHour, 50, "GP/hour")

	tm := totalsRe.FindStringSubmatch(res.Stdout)
	if tm == nil {
		t.Fatalf("could not find the Profitable/Total/Max-drawdown line in:\n%s", res.Stdout)
	}
	profitablePct, _ := strconv.Atoi(tm[1])
	total, drawdown := parseGP(tm[2]), parseGP(tm[3])
	const wantProfitablePct = 27
	const wantTotal = 110906
	const wantDrawdown = 54143
	if profitablePct != wantProfitablePct {
		t.Errorf("Profitable cycles: got %d%%, want %d%%", profitablePct, wantProfitablePct)
	}
	harness.ApproxEqual(t, float64(total), wantTotal, 500, "Total")
	harness.ApproxEqual(t, float64(drawdown), wantDrawdown, 500, "Max drawdown")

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
	// Pin the very first trace line's item/cycle -- backtest.py iterates
	// series.items() in a stable order (dict insertion, itself derived from
	// store.top_items_by_volume's stable SQL ordering) and cycles start at a
	// fixed `first_start`, so the first candidate chosen is fully
	// deterministic given fixed seed data + FLIP_NOW.
	first := traceLines[0]
	if first[1] != "1787107500" || first[2] != "9731" {
		t.Errorf("first trace line: got cycle=%s item=%s, want cycle=1787107500 item=9731 (baselined)", first[1], first[2])
	}
}
