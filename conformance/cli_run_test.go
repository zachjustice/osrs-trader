package conformance

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/zachjustice/osrs-trader/conformance/harness"
)

const runNow = 1787273002.0 // testdata/wiki/meta.json captured_at

// runBaseCfg is the config that reliably produces a non-empty shortlist
// against the 52-item testdata/wiki fixture: at the operator DEFAULTS
// (50,000 min_profit_per_slot) every item in this small fixture is rejected
// on the `min_profit` check (verified by hand against the real Python impl
// -- see cli_backtest_test.go's header comment on the same fixture), so
// every test below that wants a real shortlist lowers the floor. The
// resulting passing set (Water rune 555, Rune arrow 892, Earth rune 557,
// Zulrah's scales 12934) is what testdata/golden/run_shortlist.json pins.
func runBaseCfg() harness.Config {
	minProfit := int64(1000)
	minMargin := 0.0
	return harness.Config{MinProfitPerSlot: &minProfit, MinNetMargin: &minMargin}
}

// The 22 columns `flip run --csv` writes, exact names and order (cli.py's
// `run` command, the `w.writerow([...])` header under `if csv_out:`).
var wantRunCSVHeader = []string{
	"item", "id", "buy", "sell", "qty", "full_flow", "capital", "net_unit",
	"e_profit", "score", "hold_h", "slot_hours",
	"p_buy", "p_sell", "p_buy_lcb", "p_sell_lcb",
	"n_eff_buy", "n_eff_sell", "half_life_h", "drift", "q", "wiki",
}

// TestRunCSVHeader: the --csv header is a machine contract (this
// conformance suite and any operator tooling depend on the column set/order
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
// invariants the Go rewrite must hold regardless of its own quantile/
// estimator internals (which will legitimately differ from Python's -- see
// the golden test below for the ordering+tolerance parity bar instead).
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
type runGoldenRow struct {
	ID      int     `json:"id"`
	Item    string  `json:"item"`
	Buy     float64 `json:"buy"`
	Sell    float64 `json:"sell"`
	Qty     float64 `json:"qty"`
	NetUnit float64 `json:"net_unit"`
	Score   float64 `json:"score"`
}

type runGolden struct {
	Rows []runGoldenRow `json:"rows"`
}

// TestRunShortlistGolden is the ordering+tolerance parity gate (the plan's
// "Parity bar"): item IDs and their ORDER must match a committed golden
// baselined against Python exactly; numeric fields land within an epsilon,
// never byte-compared, since the Go rewrite's own quantile/Wilson-LCB
// arithmetic will legitimately diverge in the last few digits.
func TestRunShortlistGolden(t *testing.T) {
	goldenBytes, err := os.ReadFile("testdata/golden/run_shortlist.json")
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	var golden runGolden
	if err := json.Unmarshal(goldenBytes, &golden); err != nil {
		t.Fatalf("parse golden: %v", err)
	}

	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, runBaseCfg())
	csvPath := w.Path("out.csv")
	w.MustRun(t, fw.BaseURL(), runNow, "run", "--no-journal", "--csv", csvPath)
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
		harness.ApproxEqual(t, harness.MustParseFloat(t, r["buy"]), g.Buy, 0.5, g.Item, "buy")
		harness.ApproxEqual(t, harness.MustParseFloat(t, r["sell"]), g.Sell, 0.5, g.Item, "sell")
		// qty/score can legitimately move more than a whole-number epsilon
		// under a different (but still valid) quantile/rounding
		// implementation, so these use a looser relative-ish band rather
		// than the tight buy/sell price tolerance.
		harness.ApproxEqual(t, harness.MustParseFloat(t, r["qty"]), g.Qty, g.Qty*0.15+5, g.Item, "qty")
		harness.ApproxEqual(t, harness.MustParseFloat(t, r["net_unit"]), g.NetUnit, 1.0, g.Item, "net_unit")
		harness.ApproxEqual(t, harness.MustParseFloat(t, r["score"]), g.Score, g.Score*0.15+5, g.Item, "score")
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
// must produce the exact "No items passed all filters" message and exit 0
// -- an empty shortlist is a normal outcome, not a CLI error.
func TestRunHugeMinProfitNoItemsPass(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	huge := int64(1_000_000_000)
	w.WriteConfig(t, harness.Config{MinProfitPerSlot: &huge})
	res := w.Run(t, fw.BaseURL(), runNow, "run", "--no-journal")
	if res.ExitCode != 0 {
		t.Errorf("expected exit 0 for an empty (not failed) shortlist, got %d\nstderr:%s", res.ExitCode, res.Stderr)
	}
	if !contains(res.Stdout, "No items passed all filters") {
		t.Errorf("expected the empty-shortlist message, got:\n%s", res.Stdout)
	}
}

// TestRunJournaling: `flip run` (journal on by default) writes exactly one
// `runs` row (git_sha, semantics, config_json) and journals only the top
// `n_slots` suggestions -- FEWER than the printed shortlist table when
// shortlist_size > n_slots (cli.py: `journaled = shortlist_pairs[:
// cfg.n_slots]`), since the operator can only actually run n_slots trades at
// once even though the browse table shows more candidates. --no-journal
// must write nothing at all.
func TestRunJournaling(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	cfg := runBaseCfg()
	slots := 2 // < the 4-item passing set, so this also proves the "≤ n_slots" bound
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

// TestRunLiveOpenBuyReservesFullQtyTotal: an open BUYING offer reserves its
// FULL qty_total * price, not qty_filled * price -- the GE takes the whole
// order's gold up front when the offer is placed, so a partially-filled buy
// still has the rest of its gold locked up. testdata/plugin/in_flight.json's
// Mind shield offer is qty_filled=0, qty_total=2, price=350 -> 700 committed
// (NOT 0, which is what a qty_filled-based reservation would wrongly show).
func TestRunLiveOpenBuyReservesFullQtyTotal(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, runBaseCfg())
	inflight, err := readFile("testdata/plugin/in_flight.json")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	w.WriteTrades(t, inflight)

	res := w.MustRun(t, fw.BaseURL(), runNow, "run", "--no-journal", "--live")
	// in_flight.json: BUYING Mind shield (price 350, qty_total 2) -> 700 gp
	// committed; SELLING Old school bond ties up a slot but 0 gold (see the
	// next test) -> total committed_gold printed is exactly 700, not 0 and
	// not (350*0=0 from qty_filled).
	if !contains(res.Stdout, "700 committed") {
		t.Errorf("expected '700 committed' (350 price * 2 qty_total, the full reservation), got:\n%s", res.Stdout)
	}
	if !contains(res.Stdout, "2 GE offer(s) open") {
		t.Errorf("expected 2 open offers (1 BUYING + 1 SELLING), got:\n%s", res.Stdout)
	}
}

// TestRunLiveOpenSellNoGoldReserved: an open SELLING offer occupies a slot
// but commits no gold (selling doesn't cost the operator anything up
// front) -- confirmed by the same in_flight.json fixture: 2 open offers but
// only 700 committed (from the BUYING one alone), and 8-2=6 slots free.
func TestRunLiveOpenSellNoGoldReserved(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, runBaseCfg())
	inflight, _ := readFile("testdata/plugin/in_flight.json")
	w.WriteTrades(t, inflight)

	res := w.MustRun(t, fw.BaseURL(), runNow, "run", "--no-journal", "--live")
	if !contains(res.Stdout, "6 slots free") {
		t.Errorf("expected 6 slots free (8 - 2 open offers, the SELLING one still costs a slot), got:\n%s", res.Stdout)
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
			res := w.MustRun(t, fw.BaseURL(), runNow, "run", "--no-journal", "--live")
			if !contains(res.Stdout, "0 GE offer(s) open") {
				t.Errorf("terminal-state-only fixture %s should show 0 open offers, got:\n%s", fixture, res.Stdout)
			}
			if !contains(res.Stdout, "8 slots free") {
				t.Errorf("terminal-state-only fixture %s should show all 8 slots free, got:\n%s", fixture, res.Stdout)
			}
		})
	}
}

// TestRunLiveStalePerSlotHistorySuperseded: a physical GE slot holds one
// offer at a time, but a missed EMPTY transition can leave an OLD uuid's row
// stuck at a non-terminal state forever in the offer history. cli.py's
// `_live_remaining` keeps only the LATEST row per slot number (offers sorted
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

	res := w.MustRun(t, fw.BaseURL(), runNow, "run", "--no-journal", "--live")
	if !contains(res.Stdout, "0 GE offer(s) open") {
		t.Errorf("the stale BUYING row in slot 0 should be superseded by the later terminal SOLD row in the same slot; got:\n%s", res.Stdout)
	}
	if !contains(res.Stdout, "8 slots free") {
		t.Errorf("expected all 8 slots free once the stale row is superseded, got:\n%s", res.Stdout)
	}
}

// TestRunLiveAllSlotsBusy: 8 open offers across all 8 physical slots must
// produce "No GE slots free" and exit 0 (an expected outcome, not an
// error) -- and critically, `run --live` must exit BEFORE spending time
// fetching/scoring the market at all once it knows no slot is free
// (cli.py's `run` command checks `remaining_slots == 0` right after
// `_live_remaining` and exits before `_run_pipeline`).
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
	if !contains(res.Stdout, "No GE slots free") {
		t.Errorf("expected 'No GE slots free', got:\n%s", res.Stdout)
	}
	if contains(res.Stdout, "Prefilter:") {
		t.Errorf("expected the pipeline to short-circuit before fetching/scoring once slots==0, but prefilter ran:\n%s", res.Stdout)
	}
}
