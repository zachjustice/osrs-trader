package e2e

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

const runNow = 1787273002.0 // testdata/wiki/meta.json captured_at

// runJSONLive mirrors `run --json`'s "live" object (run.go's
// `liveSummaryToJSON`) -- nil when --live wasn't passed.
type runJSONLive struct {
	OpenOffers     int   `json:"open_offers"`
	CommittedGold  int64 `json:"committed_gold"`
	RemainingGold  int64 `json:"remaining_gold"`
	RemainingSlots int   `json:"remaining_slots"`
}

// runJSONRow mirrors one entry of `run --json`'s "shortlist" array
// (run.go's `shortlistRowToJSON`).
type runJSONRow struct {
	ItemID    int      `json:"item_id"`
	Name      string   `json:"name"`
	Members   *bool    `json:"members"`
	BuyLimit  int      `json:"buy_limit"`
	Buy       float64  `json:"buy"`
	Sell      float64  `json:"sell"`
	Qty       float64  `json:"qty"`
	FullFlow  float64  `json:"full_flow"`
	Capital   float64  `json:"capital"`
	NetUnit   float64  `json:"net_unit"`
	EProfit   float64  `json:"e_profit"`
	Score     float64  `json:"score"`
	HoldH     *float64 `json:"hold_h"`
	HalfLifeH *float64 `json:"half_life_h"`
	Q         float64  `json:"q"`
}

// runJSONOut mirrors the top-level object `run --json` prints (run.go's
// `runToJSON`): evaluated/passed counts, the live budget summary (nil
// outside --live), the shortlist rows, and the journaled run_id (nil when
// --no-journal or nothing journaled).
// runJSONHolding mirrors run.go's sellAdviceToJSON contract -- the
// machine-readable twin of the "SELL — held positions" table.
type runJSONHolding struct {
	ItemID     int     `json:"item_id"`
	Name       string  `json:"name"`
	Qty        int     `json:"qty"`
	AvgCost    float64 `json:"avg_cost"`
	Ask        int     `json:"ask"`
	NetUnit    float64 `json:"net_unit"`
	PFillSell  float64 `json:"p_fill_sell"`
	Underwater bool    `json:"underwater"`
	NoData     bool    `json:"no_data"`
}

type runJSONOut struct {
	Evaluated int              `json:"evaluated"`
	Passed    int              `json:"passed"`
	Live      *runJSONLive     `json:"live"`
	Shortlist []runJSONRow     `json:"shortlist"`
	Holdings  []runJSONHolding `json:"holdings"`
	// RunID is the journaled run's opaque identity and CreatedAtMs is when
	// it happened -- two fields, because they are two facts. Both null when
	// nothing was journaled.
	RunID       *int64 `json:"run_id"`
	CreatedAtMs *int64 `json:"created_at_ms"`
}

// parseRunJSON unmarshals `run --json`'s stdout, failing the test with the
// raw output on any parse error.
func parseRunJSON(t *testing.T, stdout string) runJSONOut {
	t.Helper()
	var out runJSONOut
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("run --json: invalid JSON: %v\nstdout: %s", err, stdout)
	}
	return out
}

// runBaseCfg is the config that reliably produces a non-empty shortlist
// against the 52-item testdata/wiki fixture. At the operator DEFAULTS
// (50,000 min_profit_per_slot), `flip run` shows nothing here -- but NOT
// because every item fails the `min_profit` check inside evaluate(): running
// every fixture item through `flip explain --json` at the same defaults
// (verified by hand) shows only 35/52 reject there as their FIRST failing
// check, 9/52 reject earlier on `positive_net`, 3/52 on `mean_reversion`,
// and 5/52 pass every evaluate() check outright. What actually empties
// `flip run`'s shortlist at defaults is the PREFILTER (the cheap first
// check evaluate() never even
// sees -- see the root CLAUDE.md's "Prefilter" entry): it judges an item
// against a week of `data/market.db` history, which a test workdir never
// seeds, so every item falls back to a thin one-hour check and drops there
// before most of them ever reach evaluate() at all. Every test below that
// wants a real shortlist lowers `min_profit_per_slot` and `min_net_margin`
// (both prefilter inputs, not just evaluate() inputs) far enough that this
// fixture's best items clear the fallback check too. The resulting passing
// set (Water rune 555, Rune arrow 892, Earth rune 557) is what
// testdata/golden/run_shortlist.json pins. Zulrah's scales (12934) was a
// fourth member until the stuck-position mark-out charge shipped
// (evaluate.StuckMarkoutFrac); at a ~1.25% margin it no longer clears
// min_profit once a stuck position is priced.
func runBaseCfg() harness.Config {
	minProfit := int64(1000)
	minMargin := 0.0
	return harness.Config{MinProfitPerSlot: &minProfit, MinNetMargin: &minMargin}
}

// The 22 columns `flip run --csv` writes, exact names and order
// (run.go's `writeRunCSV` header).
var wantRunCSVHeader = []string{
	"item", "id", "buy", "sell", "qty", "full_flow", "capital", "net_unit",
	"e_profit", "score", "hold_h", "slot_hours",
	"p_buy", "p_sell", "p_buy_lcb", "p_sell_lcb",
	"n_eff_buy", "n_eff_sell", "half_life_h", "drift", "q", "wiki",
}

// TestRunCSVHeader: the --csv header is a machine contract (this
// e2e suite and any operator tooling depend on the column set/order
// staying stable across the rewrite).
func TestRunCSVHeader(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, runBaseCfg())
	csvPath := w.Path("out.csv")
	w.MustRun(t, fw.BaseURL(), runNow, "run", "--no-journal", "--csv", csvPath)

	b, err := readFile(csvPath)
	if err != nil {
		t.Fatalf("read csv: %v", err)
	}
	header := harness.CSVHeader(t, string(b))
	if len(header) != 22 {
		t.Fatalf("expected 22 columns, got %d: %v", len(header), header)
	}
	for i, col := range wantRunCSVHeader {
		if header[i] != col {
			t.Errorf("column %d: got %q, want %q (full header: %v)", i, header[i], col, header)
		}
	}
}

// TestRunShortlistInvariants: rows sorted descending by score, len bounded
// by shortlist_size, and capital == buy*qty for every row -- structural
// invariants that must hold regardless of the quantile/estimator
// internals' exact numeric output (which can legitimately differ in the
// last few bits depending on evaluation order -- see the golden test below
// for the ordering+tolerance bar instead).
func TestRunShortlistInvariants(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	cfg := runBaseCfg()
	small := 2
	cfg.ShortlistSize = &small
	w.WriteConfig(t, cfg)
	csvPath := w.Path("out.csv")
	w.MustRun(t, fw.BaseURL(), runNow, "run", "--no-journal", "--csv", csvPath)

	b, err := readFile(csvPath)
	if err != nil {
		t.Fatalf("read csv: %v", err)
	}
	rows := harness.ParseCSV(t, string(b))
	if len(rows) == 0 {
		t.Fatal("expected a non-empty shortlist for this test's config")
	}
	if len(rows) > 2 {
		t.Errorf("shortlist_size=2: expected len<=2, got %d", len(rows))
	}
	lastScore := harness.MustParseFloat(t, "1e18") // start above any real score
	for _, r := range rows {
		score := harness.MustParseFloat(t, r["score"])
		if score > lastScore {
			t.Errorf("rows not sorted descending by score: %v came after a lower score", r)
		}
		lastScore = score

		buy := harness.MustParseFloat(t, r["buy"])
		qty := harness.MustParseFloat(t, r["qty"])
		capital := harness.MustParseFloat(t, r["capital"])
		harness.ApproxEqual(t, capital, buy*qty, 0.5, "capital != buy*qty for row", r["item"])
	}
}

// runGoldenRow mirrors one entry in testdata/golden/run_shortlist.json.
// Buy, Sell, and Qty are integers because writeRunCSV prints them as
// rounded whole numbers -- comparing them as floats within a percentage
// band let a sizing regression as large as thousands of units hide inside
// what looked like a floating-point tolerance.
type runGoldenRow struct {
	ID      int     `json:"id"`
	Item    string  `json:"item"`
	Buy     int64   `json:"buy"`
	Sell    int64   `json:"sell"`
	Qty     int64   `json:"qty"`
	NetUnit float64 `json:"net_unit"`
	Score   float64 `json:"score"`
}

type runGolden struct {
	Rows []runGoldenRow `json:"rows"`
}

// runGoldenCase runs `flip run --csv` against goldenPath's committed
// baseline and checks the parity bar (the plan's "Parity bar"): item IDs
// and their ORDER must match exactly. Numeric fields split two ways.
// buy/sell/qty are already whole numbers in the Quote itself -- the
// rounding happened upstream in sizing, not in the CSV writer -- so they
// are compared EXACTLY; a band there once let qty drift by thousands of
// units unnoticed. score and net_unit keep an epsilon sized to their
// displayed precision, because quantile/Wilson-LCB arithmetic can
// legitimately diverge in the last few digits and cross one rounding
// boundary. seedRows, if non-nil, is written into market.db via w.SeedMarket
// BEFORE `flip run` executes -- this is what routes the prefilter onto
// internal/evaluate's store-backed multi-hour persistence gate (`multiHourGate`)
// instead of the thin single-snapshot fallback (`oneHourGate`); see
// TestRunShortlistGolden vs TestRunShortlistGoldenSeeded below. wantPrefilter
// is asserted verbatim against the "Prefilter: N items → M" status line --
// the one line that proves WHICH gate ran, since a Go port implementing only
// the 1h gate would reach the exact same shortlist IDs on the unseeded case
// and give no other signal it took the wrong path.
func runGoldenCase(t *testing.T, goldenPath string, cfg harness.Config, seedRows []harness.FiveMinuteRow, wantPrefilter string) {
	t.Helper()
	goldenBytes, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	var golden runGolden
	if err := json.Unmarshal(goldenBytes, &golden); err != nil {
		t.Fatalf("parse golden: %v", err)
	}

	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, cfg)
	if seedRows != nil {
		w.SeedMarket(t, seedRows)
	}
	csvPath := w.Path("out.csv")
	res := w.MustRun(t, fw.BaseURL(), runNow, "run", "--no-journal", "--csv", csvPath)
	if !contains(res.Stdout, wantPrefilter) {
		t.Errorf("expected the prefilter status line to read %q (this is what proves which gate -- multi-hour persistence vs 1h fallback -- actually ran), got:\n%s", wantPrefilter, res.Stdout)
	}
	b, err := readFile(csvPath)
	if err != nil {
		t.Fatalf("read csv: %v", err)
	}
	rows := harness.ParseCSV(t, string(b))

	var gotIDs, wantIDs []int
	for _, r := range rows {
		gotIDs = append(gotIDs, int(harness.MustParseInt(t, r["id"])))
	}
	for _, g := range golden.Rows {
		wantIDs = append(wantIDs, g.ID)
	}
	harness.SameOrder(t, gotIDs, wantIDs, "shortlist item ids+order vs golden")

	if len(rows) != len(golden.Rows) {
		return // SameOrder already failed and reported the mismatch
	}
	for i, g := range golden.Rows {
		r := rows[i]
		// buy, sell, and qty are already whole numbers in the Quote, so
		// they're compared exactly rather than through ApproxEqual: there
		// is no serialization noise left to tolerate.
		//
		// qty is the one to think about if this ever fires. It is not a
		// rounded float but the argmax of evaluate's size search over a
		// geometric grid, so a last-ulp difference in Score() near a grid
		// boundary moves it a WHOLE grid step, not one unit. That is still
		// worth failing on: the band this replaced could hide a
		// multi-thousand-unit sizing regression, which is the defect the
		// exact compare exists to catch. Investigate a qty mismatch as a
		// real sizing change first; do not widen this back into a band.
		if got := harness.MustParseInt(t, r["buy"]); got != g.Buy {
			t.Errorf("%s buy: got %d, want %d", g.Item, got, g.Buy)
		}
		if got := harness.MustParseInt(t, r["sell"]); got != g.Sell {
			t.Errorf("%s sell: got %d, want %d", g.Item, got, g.Sell)
		}
		if got := harness.MustParseInt(t, r["qty"]); got != g.Qty {
			t.Errorf("%s qty: got %d, want %d", g.Item, got, g.Qty)
		}
		// net_unit is printed to one decimal place; 0.05 is a
		// formatting-sized tolerance on that rounding, not a tolerance on
		// the unrounded estimator.
		harness.ApproxEqual(t, harness.MustParseFloat(t, r["net_unit"]), g.NetUnit, 0.05, g.Item, "net_unit")
		// score is the one field allowed to move: a different (but still
		// valid) quantile/rounding implementation can cross one displayed
		// gp/slot-hour boundary.
		harness.ApproxEqual(t, harness.MustParseFloat(t, r["score"]), g.Score, 1.0, g.Item, "score")
	}
}

// TestRunShortlistGolden is the UNSEEDED golden case: no test workdir seeds
// market.db, so every item's history in the store is empty and the
// prefilter falls back to internal/evaluate's single-snapshot `oneHourGate` for
// all 52 items (see runBaseCfg's doc comment). This is NOT the gate a real
// operator runs under -- see TestRunShortlistGoldenSeeded for that -- but it
// stays as its own pinned case because `flip explain` and other one-shot
// paths that never see a populated store hit exactly this fallback.
//
// HAZARD (review Change 8): all four golden rows have distinct scores and
// none of the 200-item MaxPrefilterItems truncation is exercised by this
// 52-item fixture, so the stable sort in internal/evaluate/allocate.go
// (`sort.SliceStable(picked, ...)`, itself breaking ties on the prefilter's
// own stable `edge_flow` sort in prefilter.go) is never actually observed
// here. Go map iteration order is randomized, so a real market (the
// prefilter routinely admits >200 candidates and cheap items tie at
// identical rounded prices) could see a differently-ordered admit set /
// pick at a tie if the stability were ever accidentally dropped, with
// nothing in this suite to catch it. Fixing this needs either fixture items
// that genuinely tie in score (not
// achievable from the existing captured wiki fixture without hand-editing
// prices in testdata/wiki, which risks invalidating every other golden that
// shares that fixture) or new harness support for injecting a controlled
// price tie -- both judged out of scope for this pass; flagging so the Go
// implementer knows `sort.SliceStable` (not `sort.Slice`) is load-bearing
// here even though nothing currently fails if they get it wrong.
func TestRunShortlistGolden(t *testing.T) {
	runGoldenCase(t, "testdata/golden/run_shortlist.json", runBaseCfg(), nil, "Prefilter: 52 items → 9")
}

// TestRunShortlistGoldenSeeded is the SEEDED golden case (review Change 1):
// market.db is pre-loaded with the full testdata/market/five_minute.jsonl
// corpus (~74h, well over PrefilterMinHistoryHours=24h) before `flip run`
// executes, so the prefilter routes every item through internal/evaluate's
// store-backed multi-hour persistence gate (`multiHourGate`) instead of
// the thin single-snapshot fallback the unseeded golden above exercises.
// This is the gate a real operator actually runs under (they always have at
// least a week of collected history) -- and, since the intra-hour
// quantile-spread prefilter pricing change (each hour priced by
// volume-weighted AskQ/BidQ at PrefilterBidQuantile=0.30/0.70, matching
// evaluate's cleanLevel quoter, instead of the hourly VWAP spread that
// collapsed intra-hour dispersion), it admits many more high-volume
// thin-margin items (runes, logs, scales, arrows) than the 1h fallback
// gate, changing the observable shortlist from 3 items to 9. A Go port
// that implements only the 1h gate passes TestRunShortlistGolden above but
// fails here.
//
// Stratum 12 (the per-leg queue-share split, estimators.SellQueueShare
// 0.15 -> 0.22) moved Dragonfire shield's numbers here, and moved them in
// a way worth understanding: `qty` is UNCHANGED at 8, but the chosen PRICE
// widened -- buy 3,221,191 -> 3,211,857 and sell 3,314,574 -> 3,322,990,
// so net_unit rose 27,092 -> 44,674. A deeper sell ladder means a higher
// ask still clears inside the sell window, so the objective's argmax moves
// to a wider spread. Size and price are chosen by ONE objective
// (evaluate.SizeQty searches both), which is why a capture-rate change on
// one leg shows up as a price change on this row rather than a size change.
//
// Removing the /latest divergence gate admits Fire rune (554) and Chaos
// rune (562) on their robust historical quotes. That fills the 10-item
// shortlist_size cap and displaces Yew logs (1515), the prior ninth row.
func TestRunShortlistGoldenSeeded(t *testing.T) {
	rows := harness.LoadMarketJSONL(t, "testdata/market/five_minute.jsonl")
	runGoldenCase(t, "testdata/golden/run_shortlist_seeded.json", runBaseCfg(), rows, "Prefilter: 52 items → 29")
}

// TestRunPrefilterFallbackBelowHistoryFloor pins the multi-hour/1h fallback
// BOUNDARY itself (internal/evaluate's PrefilterMinHistoryHours=24): seeding
// market.db with only the most recent 12h of the same corpus
// TestRunShortlistGoldenSeeded seeds in full must NOT be enough history to
// route onto the multi-hour gate, so the result must be indistinguishable
// from the fully-unseeded case -- same "→ 9" prefilter count, same 3-item
// admit set, Mind rune (558) still absent. A Go port that mis-implements the
// >= 24h threshold (e.g. treats "some history" as "enough history") would
// wrongly admit 558 here.
func TestRunPrefilterFallbackBelowHistoryFloor(t *testing.T) {
	all := harness.LoadMarketJSONL(t, "testdata/market/five_minute.jsonl")
	cutoff := int64(runNow) - 12*3600
	var recent []harness.FiveMinuteRow
	for _, r := range all {
		if r.TS >= cutoff {
			recent = append(recent, r)
		}
	}
	if len(recent) == 0 {
		t.Fatal("expected some rows within the last 12h of runNow -- fixture may have changed")
	}
	runGoldenCase(t, "testdata/golden/run_shortlist.json", runBaseCfg(), recent, "Prefilter: 52 items → 9")
}

// TestRunMinNetMarginDropsThinMargin: min_net_margin (review Change 3) is an
// operator-config prefilter input (`hourGate`'s `margin >= cfg.
// MinNetMargin` term, internal/evaluate/prefilter.go) that every OTHER run-producing
// test in this suite sets to 0, so nothing exercises it actually filtering
// anything. Raising it to 0.01 (1% after-tax take-home per unit) drops
// Zulrah's scales (12934, net_unit=2 on a buy price of 160 -> ~1.25% margin,
// right at the edge) at the PREFILTER, while leaving the thicker-margin
// items (555 Water rune, 892 Rune arrow, 557 Earth rune) untouched -- a Go
// port that never reads this key would silently drop the operator's drift
// buffer.
//
// The load-bearing assertion here is the "Prefilter: 52 items → 5" line,
// not 12934's absence from the shortlist. Since the stuck-position mark-out
// charge shipped (evaluate.StuckMarkoutFrac), 12934 fails min_profit inside
// evaluate() anyway, so the shortlist check alone would now pass even for a
// port that ignored min_net_margin entirely. The prefilter count still
// distinguishes them: it reads 9 at min_net_margin=0 and 5 at 0.01.
func TestRunMinNetMarginDropsThinMargin(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	minProfit := int64(1000)
	minMargin := 0.01
	w.WriteConfig(t, harness.Config{MinProfitPerSlot: &minProfit, MinNetMargin: &minMargin})
	csvPath := w.Path("out.csv")
	res := w.MustRun(t, fw.BaseURL(), runNow, "run", "--no-journal", "--csv", csvPath)
	if !contains(res.Stdout, "Prefilter: 52 items → 5") {
		t.Errorf("expected 'Prefilter: 52 items → 5' at min_net_margin=0.01, got:\n%s", res.Stdout)
	}
	b, _ := readFile(csvPath)
	rows := harness.ParseCSV(t, string(b))
	got := map[string]bool{}
	for _, r := range rows {
		got[r["id"]] = true
	}
	if got["12934"] {
		t.Errorf("expected thin-margin Zulrah's scales (12934, ~1.25%% margin) to drop at min_net_margin=0.01; got rows: %v", rows)
	}
	for _, want := range []string{"555", "892", "557"} {
		if !got[want] {
			t.Errorf("expected thicker-margin item %s to still pass at min_net_margin=0.01; got rows: %v", want, rows)
		}
	}
}

// TestRunTimeseriesFailureDropsOnlyThatItem: the most likely real-world
// upstream fault is the wiki flaking on ONE item, not the whole API going
// down. internal/wiki's FetchAllTimeseries fetches "5m"+"1h" per item
// concurrently and catches a fetch error PER ITEM (its `worker` closure,
// wiki.go) -- a failing item is simply dropped from the returned map, never
// raised up to fail the whole gather/run. A port that lets one item's error
// propagate out of FetchAllTimeseries would kill `flip run` entirely
// whenever the API hiccups on a single item, which -- unlike a wholesale
// API outage -- is the kind of fault an operator would hit routinely.
//
// FailTimeseries(555, "5m") makes every request for Water rune's "5m"
// series 500 (retried 3x at 1.5s/3s ~4.5s before fetch_all_timeseries's
// per-item catch gives up and drops it -- this is the one test that pays
// that real cost, deliberately, using the harness's existing knob rather
// than a new one). Water rune (555) is the #1 golden row (runBaseCfg's doc
// comment); the rest of the passing set (892, 557) must still appear, and
// the run must still exit 0, proving the failure is isolated to the one
// item rather than aborting the run.
//
// Zulrah's scales (12934) used to be in that list. It left the passing set
// when the stuck-position mark-out charge shipped (evaluate.
// StuckMarkoutFrac): net_unit 2 on a buy of ~160 is a ~1.25% margin, well
// under the 2.45% the charge prices a stuck position at, so its cycle
// profit now goes negative and min_profit rejects it. That is the change
// working, not a regression in fault isolation -- which is what the two
// remaining ids still assert.
func TestRunTimeseriesFailureDropsOnlyThatItem(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, runBaseCfg())
	fw.FailTimeseries(555, "5m")
	t.Cleanup(func() { fw.ResetFailTimeseries(555, "5m") })

	csvPath := w.Path("out.csv")
	res := w.Run(t, fw.BaseURL(), runNow, "run", "--no-journal", "--csv", csvPath)
	if res.ExitCode != 0 {
		t.Fatalf("a single item's timeseries failure must not fail the whole run, got exit %d\nstdout:%s\nstderr:%s",
			res.ExitCode, res.Stdout, res.Stderr)
	}

	b, err := readFile(csvPath)
	if err != nil {
		t.Fatalf("read csv: %v", err)
	}
	rows := harness.ParseCSV(t, string(b))
	got := map[string]bool{}
	for _, r := range rows {
		got[r["id"]] = true
	}
	if got["555"] {
		t.Errorf("item 555 (Water rune), whose timeseries fetch was made to fail, must be dropped from the shortlist, got rows: %v", rows)
	}
	for _, want := range []string{"892", "557"} {
		if !got[want] {
			t.Errorf("expected unaffected item %s to still pass despite 555's failure; got rows: %v", want, rows)
		}
	}
}

// TestRunBlacklist: an item id listed in blacklist_ids must never reach the
// shortlist, even though it would otherwise be the top-ranked row (evaluate.
// prefilter drops blacklisted ids before scoring even starts) -- 555 (Water
// rune) is the #1 row in the golden above.
func TestRunBlacklist(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	cfg := runBaseCfg()
	cfg.BlacklistIDs = []int{555}
	w.WriteConfig(t, cfg)
	csvPath := w.Path("out.csv")
	w.MustRun(t, fw.BaseURL(), runNow, "run", "--no-journal", "--csv", csvPath)
	b, _ := readFile(csvPath)
	rows := harness.ParseCSV(t, string(b))
	for _, r := range rows {
		if r["id"] == "555" {
			t.Errorf("blacklisted item 555 appeared in the shortlist: %v", r)
		}
	}
	if len(rows) == 0 {
		t.Error("expected the OTHER passing items to still appear; got an empty shortlist")
	}
}

// TestRunMembersFalse: --no-members must drop every members-only item from
// the prefilter (evaluate.prefilter: `if item.members and not cfg.members:
// drop`) -- Rune arrow (892) and Zulrah's scales (12934) are members-only in
// the fixture mapping and are in the passing set at this config; Water rune
// (555) and Earth rune (557) are not.
func TestRunMembersFalse(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, runBaseCfg())
	csvPath := w.Path("out.csv")
	w.MustRun(t, fw.BaseURL(), runNow, "run", "--no-journal", "--csv", csvPath, "--no-members")
	b, _ := readFile(csvPath)
	rows := harness.ParseCSV(t, string(b))
	for _, r := range rows {
		if r["id"] == "892" || r["id"] == "12934" {
			t.Errorf("members-only item %s appeared in the shortlist under --no-members: %v", r["id"], r)
		}
	}
	got := map[string]bool{}
	for _, r := range rows {
		got[r["id"]] = true
	}
	if !got["555"] || !got["557"] {
		t.Errorf("expected the non-members items (555, 557) to still pass under --no-members; got rows: %v", rows)
	}
}

// TestRunHugeMinProfitNoItemsPass: an unreachable min_profit_per_slot floor
// must produce exit 0 and an empty shortlist -- a normal outcome, not a CLI
// error. Asserted structurally via `--json` (empty `shortlist` array)
// rather than pinning the Rich prose's exact wording ("No items passed all
// filters"), which a correct-but-differently-worded Go rewrite could fail.
func TestRunHugeMinProfitNoItemsPass(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	huge := int64(1_000_000_000)
	w.WriteConfig(t, harness.Config{MinProfitPerSlot: &huge})
	res := w.Run(t, fw.BaseURL(), runNow, "run", "--no-journal", "--json")
	if res.ExitCode != 0 {
		t.Errorf("expected exit 0 for an empty (not failed) shortlist, got %d\nstderr:%s", res.ExitCode, res.Stderr)
	}
	out := parseRunJSON(t, res.Stdout)
	if len(out.Shortlist) != 0 {
		t.Errorf("expected an empty shortlist, got %d rows: %+v", len(out.Shortlist), out.Shortlist)
	}
}

// TestRunJSONIncludesBuyLimit pins the metadata the public GitHub Pages data
// generator needs: the resolved GE limit for max profit and the membership
// flag for its account-type filter. A pointer distinguishes a present false
// value from a missing JSON field. Items with a missing mapping limit receive
// the same safe default as the scoring path.
func TestRunJSONIncludesBuyLimit(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, runBaseCfg())

	res := w.MustRun(t, fw.BaseURL(), runNow, "run", "--no-journal", "--json")
	out := parseRunJSON(t, res.Stdout)
	if len(out.Shortlist) == 0 {
		t.Fatal("expected a non-empty shortlist")
	}
	for _, row := range out.Shortlist {
		if row.Members == nil {
			t.Errorf("item %d (%s): members field is missing", row.ItemID, row.Name)
		}
		if row.BuyLimit <= 0 {
			t.Errorf("item %d (%s): buy_limit=%d, want a positive resolved limit", row.ItemID, row.Name, row.BuyLimit)
		}
	}
}

// TestRunJournaling: `flip run` (journal on by default) writes exactly one
// `runs` row (git_sha, semantics, config_json) and journals only the top
// `n_slots` suggestions -- FEWER than the printed shortlist table when
// shortlist_size > n_slots (run.go: `journaled := result.Picks[:
// cfg.NSlots]`), since the operator can only actually run n_slots trades at
// once even though the browse table shows more candidates. --no-journal
// must write nothing at all.
func TestRunJournaling(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	cfg := runBaseCfg()
	slots := 2 // < the 3-item passing set, so this also proves the "≤ n_slots" bound
	cfg.NSlots = &slots
	w.WriteConfig(t, cfg)
	w.MustRun(t, fw.BaseURL(), runNow, "run") // journal on by default

	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()

	var runCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM runs").Scan(&runCount); err != nil {
		t.Fatalf("count runs: %v", err)
	}
	if runCount != 1 {
		t.Fatalf("expected exactly 1 runs row, got %d", runCount)
	}
	var gitSHA, configJSON string
	var semantics int
	if err := db.QueryRow("SELECT git_sha, semantics, config_json FROM runs").Scan(&gitSHA, &semantics, &configJSON); err != nil {
		t.Fatalf("read runs row: %v", err)
	}
	if gitSHA == "" {
		t.Error("expected a non-empty git_sha")
	}
	if semantics <= 0 {
		t.Errorf("expected a positive semantics version, got %d", semantics)
	}
	var cfgMap map[string]any
	if err := json.Unmarshal([]byte(configJSON), &cfgMap); err != nil {
		t.Fatalf("config_json is not valid JSON: %v\n%s", err, configJSON)
	}
	if _, ok := cfgMap["available_gold"]; !ok {
		t.Errorf("expected config_json to carry the resolved operator config (e.g. available_gold); got: %s", configJSON)
	}

	var sugCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM suggestions").Scan(&sugCount); err != nil {
		t.Fatalf("count suggestions: %v", err)
	}
	if sugCount == 0 {
		t.Fatal("expected at least one journaled suggestion")
	}
	if sugCount > 2 {
		t.Errorf("n_slots=2: expected <=2 journaled suggestions (only the top n_slots, even though the printed table shows more), got %d", sugCount)
	}
}

// TestRunJournalSuggestionsMatchCSV round-trips the writer (internal/journal's
// `InsertSuggestions`, fed by run.go's `run` command) against the reader
// (a raw SELECT on `suggestions`) by cross-checking BOTH against a THIRD,
// independent rendering of the exact same shortlist: `--csv`. Every other
// test in this file either checks row COUNTS (TestRunJournaling) or checks
// the CSV in isolation (TestRunCSVHeader) -- nothing compares a journaled
// row's VALUES to anything, so a port that writes buy_price where
// sell_price belongs (or any other column transposition among the row's 18
// fields, internal/journal/journal.go's `suggestions` table) would pass
// both today. `--csv` and journaling both come from the SAME `result.Picks`
// in the SAME `flip run` invocation (run.go: the csv writer and the
// journaled-suggestion rows are built from the same `evaluate.Pick` values),
// so this is a same-process,
// same-data comparison, not two separate runs that could drift for
// unrelated reasons.
//
// buy_price/sell_price/qty are written to both CSV and DB from the exact
// same unrounded source values (q.buy, q.sell, q.qty) -- these must match
// EXACTLY. net_unit and e_profit are rounded for CSV display (round(x,1)
// and round(x), respectively) but not for the DB, so those use a tolerance
// wide enough to absorb the rounding but far too tight to let a
// transposition slip through undetected.
func TestRunJournalSuggestionsMatchCSV(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, runBaseCfg())
	csvPath := w.Path("out.csv")
	w.MustRun(t, fw.BaseURL(), runNow, "run", "--csv", csvPath) // journal on by default

	b, err := readFile(csvPath)
	if err != nil {
		t.Fatalf("read csv: %v", err)
	}
	rows := harness.ParseCSV(t, string(b))
	if len(rows) == 0 {
		t.Fatal("expected a non-empty shortlist for this test's config")
	}

	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()

	var sugCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM suggestions").Scan(&sugCount); err != nil {
		t.Fatalf("count suggestions: %v", err)
	}
	if sugCount == 0 {
		t.Fatal("expected at least one journaled suggestion")
	}

	checked := 0
	for _, r := range rows {
		itemID := int(harness.MustParseInt(t, r["id"]))

		var buyPrice, sellPrice, qty int64
		var netUnit, eProfit float64
		err := db.QueryRow(
			`SELECT buy_price, sell_price, qty, net_unit, e_profit
			 FROM suggestions WHERE item_id = ?`, itemID,
		).Scan(&buyPrice, &sellPrice, &qty, &netUnit, &eProfit)
		if err == sql.ErrNoRows {
			// Not every printed shortlist row is journaled (only the top
			// n_slots, per TestRunJournaling) -- skip rows that weren't.
			continue
		}
		if err != nil {
			t.Fatalf("query suggestions for item_id=%d: %v", itemID, err)
		}
		checked++

		csvBuy := harness.MustParseFloat(t, r["buy"])
		csvSell := harness.MustParseFloat(t, r["sell"])
		csvQty := harness.MustParseFloat(t, r["qty"])
		csvNetUnit := harness.MustParseFloat(t, r["net_unit"])
		csvEProfit := harness.MustParseFloat(t, r["e_profit"])

		// buy_price/sell_price/qty: unrounded in both CSV and DB -- exact.
		harness.ApproxEqual(t, float64(buyPrice), csvBuy, 0.0, r["item"], "buy_price (DB) vs buy (CSV)")
		harness.ApproxEqual(t, float64(sellPrice), csvSell, 0.0, r["item"], "sell_price (DB) vs sell (CSV)")
		harness.ApproxEqual(t, float64(qty), csvQty, 0.0, r["item"], "qty (DB) vs qty (CSV)")
		// net_unit: CSV is round(x, 1) of the same DB value -- 0.05 eps.
		harness.ApproxEqual(t, netUnit, csvNetUnit, 0.05, r["item"], "net_unit (DB) vs net_unit (CSV, rounded to 1dp)")
		// e_profit: CSV is round(x) (nearest integer) of the same DB value -- 0.5 eps.
		harness.ApproxEqual(t, eProfit, csvEProfit, 0.5, r["item"], "e_profit (DB) vs e_profit (CSV, rounded)")

		// A transposition check that ApproxEqual alone can miss if two
		// fields happen to be numerically close: buy must stay strictly
		// less than sell for every real suggestion in this fixture (net_unit
		// > 0 is a shortlist precondition), so swapped buy_price/sell_price
		// columns would show up as buyPrice > sellPrice here even when both
		// individually pass their eps check against the wrong CSV column.
		if buyPrice >= sellPrice {
			t.Errorf("%s: buy_price(%d) >= sell_price(%d) in the DB row -- looks transposed", r["item"], buyPrice, sellPrice)
		}
	}
	if checked == 0 {
		t.Fatal("no CSV row matched a journaled suggestion by item_id -- test setup is broken")
	}
}

// TestRunNoJournal: --no-journal must write neither a runs row nor any
// suggestions, even though the shortlist itself is non-empty.
func TestRunNoJournal(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, runBaseCfg())
	res := w.MustRun(t, fw.BaseURL(), runNow, "run", "--no-journal")
	if contains(res.Stdout, "Journaled") {
		t.Errorf("--no-journal should not print a Journaled line: %s", res.Stdout)
	}

	// journal.db is only created lazily on first write, so its absence is
	// itself proof nothing was journaled; if it happens to exist (e.g. a
	// prior SeedRuns call in this test), assert it's empty instead.
	if _, err := os.Stat(w.JournalPath()); err != nil {
		return
	}
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	var runCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM runs").Scan(&runCount); err != nil {
		t.Fatalf("count runs: %v", err)
	}
	if runCount != 0 {
		t.Errorf("--no-journal: expected 0 runs rows, got %d", runCount)
	}
}

// --- run --live ------------------------------------------------------------

// TestRunLiveOpenBuyReservesFullQtyTotalAndSellReservesNoGold: an open
// BUYING offer reserves its FULL qty_total * price, not qty_filled * price
// -- the GE takes the whole order's gold up front when the offer is placed,
// so a partially-filled buy still has the rest of its gold locked up.
// testdata/plugin/in_flight.json's Mind shield offer is qty_filled=0,
// qty_total=2, price=350 -> 700 committed (NOT 0, which is what a
// qty_filled-based reservation would wrongly show). The same fixture's open
// SELLING offer (Old school bond) occupies a slot but commits no gold
// (selling doesn't cost the operator anything up front): 2 open offers but
// only 700 committed (from the BUYING one alone), and 8-2=6 slots free.
func TestRunLiveOpenBuyReservesFullQtyTotalAndSellReservesNoGold(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, runBaseCfg())
	inflight, err := readFile("testdata/plugin/in_flight.json")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	w.WriteTrades(t, inflight)

	res := w.MustRun(t, fw.BaseURL(), runNow, "run", "--no-journal", "--live", "--json")
	out := parseRunJSON(t, res.Stdout)
	if out.Live == nil {
		t.Fatalf("expected a non-nil live summary under --live, got:\n%s", res.Stdout)
	}
	// in_flight.json: BUYING Mind shield (price 350, qty_total 2) -> 700 gp
	// committed; SELLING Old school bond ties up a slot but 0 gold -> total
	// committed_gold is exactly 700, not 0 and not (350*0=0 from qty_filled).
	if out.Live.CommittedGold != 700 {
		t.Errorf("expected committed_gold=700 (350 price * 2 qty_total, the full reservation), got %+v", out.Live)
	}
	if out.Live.OpenOffers != 2 {
		t.Errorf("expected 2 open offers (1 BUYING + 1 SELLING), got %+v", out.Live)
	}
	if out.Live.RemainingSlots != 6 {
		t.Errorf("expected 6 slots free (8 - 2 open offers, the SELLING one still costs a slot), got %+v", out.Live)
	}
}

// TestRunLiveTerminalStatesNotOpen: BOUGHT/SOLD/CANCELLED_* offers are
// terminal -- they must not count toward committed gold or occupied slots.
// happy.json is a fully completed round trip (BOUGHT then SOLD); partial_
// fill.json is CANCELLED_BUY/CANCELLED_SELL. Both should show 0 open offers.
func TestRunLiveTerminalStatesNotOpen(t *testing.T) {
	for _, fixture := range []string{"happy.json", "partial_fill.json"} {
		t.Run(fixture, func(t *testing.T) {
			w := harness.NewWorkdir(t)
			fw := harness.NewFakeWiki(t, "testdata/wiki")
			w.WriteConfig(t, runBaseCfg())
			b, err := readFile("testdata/plugin/" + fixture)
			if err != nil {
				t.Fatalf("read fixture: %v", err)
			}
			w.WriteTrades(t, b)
			res := w.MustRun(t, fw.BaseURL(), runNow, "run", "--no-journal", "--live", "--json")
			out := parseRunJSON(t, res.Stdout)
			if out.Live == nil {
				t.Fatalf("expected a non-nil live summary under --live, got:\n%s", res.Stdout)
			}
			if out.Live.OpenOffers != 0 {
				t.Errorf("terminal-state-only fixture %s should show 0 open offers, got %+v", fixture, out.Live)
			}
			if out.Live.RemainingSlots != 8 {
				t.Errorf("terminal-state-only fixture %s should show all 8 slots free, got %+v", fixture, out.Live)
			}
		})
	}
}

// TestRunLiveStalePerSlotHistorySuperseded: a physical GE slot holds one
// offer at a time, but a missed EMPTY transition can leave an OLD uuid's row
// stuck at a non-terminal state forever in the offer history. pipeline.go's
// `liveRemaining` keeps only the LATEST row per slot number (offers sorted
// newest-first) and judges openness from that one row alone -- so a stale
// BUYING row in slot 0, superseded by a later terminal SOLD row also in slot
// 0, must NOT count as an open offer.
func TestRunLiveStalePerSlotHistorySuperseded(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, runBaseCfg())

	older := int64(1787260000000)
	newer := int64(1787270000000)
	stale := harness.PluginOffer("stale-buying", true, 100, 10, "BUYING", &older, harness.PluginOfferOpts{Started: &older})
	stale["s"] = 0
	fresh := harness.PluginOffer("fresh-sold", false, 100, 10, "SOLD", &newer, harness.PluginOfferOpts{Started: &newer})
	fresh["s"] = 0
	trades := harness.PluginJSON([]harness.TradeOffers{
		{ItemID: 554, Name: "Fire rune", Offers: []map[string]any{stale, fresh}},
	})
	w.WriteTrades(t, trades)

	res := w.MustRun(t, fw.BaseURL(), runNow, "run", "--no-journal", "--live", "--json")
	out := parseRunJSON(t, res.Stdout)
	if out.Live == nil {
		t.Fatalf("expected a non-nil live summary under --live, got:\n%s", res.Stdout)
	}
	if out.Live.OpenOffers != 0 {
		t.Errorf("the stale BUYING row in slot 0 should be superseded by the later terminal SOLD row in the same slot; got %+v", out.Live)
	}
	if out.Live.RemainingSlots != 8 {
		t.Errorf("expected all 8 slots free once the stale row is superseded, got %+v", out.Live)
	}
}

// TestRunLiveAllSlotsBusy: 8 open offers across all 8 physical slots must
// produce "No GE slots free" and exit 0 (an expected outcome, not an
// error) -- and critically, `run --live` must exit BEFORE spending time
// fetching/scoring the market at all once it knows no slot is free
// (run.go's `run` command checks `rs == 0` right after
// `liveRemaining` and exits before `runPipeline`).
func TestRunLiveAllSlotsBusy(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, runBaseCfg())

	var offers []map[string]any
	for i := 0; i < 8; i++ {
		tqit := int64(10)
		off := harness.PluginOffer(fmt.Sprintf("busy-%d", i), true, 100, 0, "BUYING", nil, harness.PluginOfferOpts{TQIT: &tqit})
		off["s"] = i
		offers = append(offers, off)
	}
	trades := harness.PluginJSON([]harness.TradeOffers{{ItemID: 554, Name: "Fire rune", Offers: offers}})
	w.WriteTrades(t, trades)

	res := w.Run(t, fw.BaseURL(), runNow, "run", "--no-journal", "--live")
	if res.ExitCode != 0 {
		t.Errorf("all slots busy is an expected outcome, not an error -- expected exit 0, got %d\nstderr:%s", res.ExitCode, res.Stderr)
	}
	if contains(res.Stdout, "Prefilter:") {
		t.Errorf("expected the pipeline to short-circuit before fetching/scoring once slots==0, but prefilter ran:\n%s", res.Stdout)
	}

	// Structural check of the same outcome via --json, rather than pinning
	// the Rich prose's exact wording ("No GE slots free").
	resJSON := w.Run(t, fw.BaseURL(), runNow, "run", "--no-journal", "--live", "--json")
	if resJSON.ExitCode != 0 {
		t.Errorf("all slots busy is an expected outcome, not an error -- expected exit 0, got %d\nstderr:%s", resJSON.ExitCode, resJSON.Stderr)
	}
	out := parseRunJSON(t, resJSON.Stdout)
	if out.Live == nil {
		t.Fatalf("expected a non-nil live summary under --live, got:\n%s", resJSON.Stdout)
	}
	if out.Live.RemainingSlots != 0 {
		t.Errorf("expected 0 slots free with all 8 physical slots busy, got %+v", out.Live)
	}
	if len(out.Shortlist) != 0 {
		t.Errorf("expected an empty shortlist when no slots are free, got %d rows", len(out.Shortlist))
	}
}

// TestRunHoldingsAdvice pins the `holdings` operator key and the SELL-advice
// path (internal/evaluate's AdviseHolding), which had no coverage at all: a
// Go port that ignored `holdings` entirely, or never emitted the "SELL —
// held positions" table, passed the whole suite.
//
// The two positions are chosen so `underwater` DISCRIMINATES. AdviseHolding
// sets underwater = net_unit < avg_cost, so the assertion is only meaningful
// with one position on each side of that line:
//   - 561 Nature rune at avg_cost 1gp: net_unit lands ~147, so 147 < 1 is
//     false -> underwater false.
//   - 565 Blood rune at avg_cost 99999gp: net_unit lands ~338, so 338 < 99999
//     is true -> underwater true.
//
// A port that hardcoded either value, or inverted the comparison, fails.
//
// Both items are held-only: neither is in the shortlist, which is the point
// -- advise_holding runs over cfg.holdings independently of what passed the
// filters, so a port that only advised on shortlisted items would return an
// empty holdings list here.
func TestRunHoldingsAdvice(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	cfg := runBaseCfg()
	cfg.Holdings = []harness.Holding{
		{ID: 561, Qty: 100, AvgCost: 1.0},
		{ID: 565, Qty: 50, AvgCost: 99999.0},
	}
	w.WriteConfig(t, cfg)
	res := w.MustRun(t, fw.BaseURL(), runNow, "run", "--no-journal", "--json")

	out := decodeJSON[runJSONOut](t, []byte(res.Stdout))
	if len(out.Holdings) != 2 {
		t.Fatalf("expected advice for both held positions, got %d: %+v", len(out.Holdings), out.Holdings)
	}
	byID := map[int]runJSONHolding{}
	for _, h := range out.Holdings {
		byID[h.ItemID] = h
	}

	cheap, ok := byID[561]
	if !ok {
		t.Fatalf("no advice row for held item 561: %+v", out.Holdings)
	}
	if cheap.Qty != 100 {
		t.Errorf("held qty must round-trip from config: got %d, want 100", cheap.Qty)
	}
	if cheap.NoData {
		t.Errorf("item 561 has fixture data; no_data must be false: %+v", cheap)
	}
	if cheap.Underwater {
		t.Errorf("avg_cost 1gp is far below net_unit %v: underwater must be false: %+v",
			cheap.NetUnit, cheap)
	}
	if cheap.NetUnit >= float64(cheap.Ask) {
		t.Errorf("net_unit (%v) must be strictly below ask (%d) -- GE tax is subtracted",
			cheap.NetUnit, cheap.Ask)
	}
	if cheap.PFillSell < 0 || cheap.PFillSell > 1 {
		t.Errorf("p_fill_sell must be a probability, got %v", cheap.PFillSell)
	}

	pricey, ok := byID[565]
	if !ok {
		t.Fatalf("no advice row for held item 565: %+v", out.Holdings)
	}
	if !pricey.Underwater {
		t.Errorf("avg_cost 99999gp is far above net_unit %v: underwater must be true: %+v",
			pricey.NetUnit, pricey)
	}
}
