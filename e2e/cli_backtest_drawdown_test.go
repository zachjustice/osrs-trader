package e2e

import (
	"encoding/json"
	"reflect"
	"strconv"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// TestBacktestFirstCycleLossDrawdown pins the CLI result when the first and
// only realized-P&L cycle loses gold. Starting equity is the initial peak, so
// the drawdown is the full loss; initializing the peak from the first cycle
// would incorrectly report zero. The rest of the JSON is pinned to ensure
// this drawdown fix does not change replay selection or accounting.
func TestBacktestFirstCycleLossDrawdown(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	minProfit := int64(100)
	minMargin := 0.0
	w.WriteConfig(t, harness.Config{MinProfitPerSlot: &minProfit, MinNetMargin: &minMargin})
	var rows []harness.FiveMinuteRow
	for _, row := range harness.LoadMarketJSONL(t, "testdata/market/five_minute.jsonl") {
		if row.ItemID == 9731 { // Mind shield, the only item in this replay.
			rows = append(rows, row)
		}
	}
	// The last covered low bid before the mark-out is a fixture input, not a
	// value read from the result under test.
	const exitBidTS int64 = 1787170800
	const exitBid int64 = 32545
	foundExitBid := false
	for _, row := range rows {
		if row.TS == exitBidTS {
			if row.AvgLowPrice == nil || *row.AvgLowPrice != exitBid {
				t.Fatalf("Mind shield fixture bid at %d changed: %+v", exitBidTS, row)
			}
			foundExitBid = true
		}
	}
	if !foundExitBid {
		t.Fatalf("Mind shield fixture lacks bid at %d", exitBidTS)
	}
	w.SeedMarket(t, rows)

	args := []string{"backtest", "--source", "db", "--item-ids", "9731",
		"--start-ts", "1787150700", "--last-decision-ts", "1787150700", "--trace"}
	jsonRes := w.MustRun(t, fw.BaseURL(), marketFixtureNow, append(args, "--json")...)
	var got map[string]any
	if err := json.Unmarshal([]byte(jsonRes.Stdout), &got); err != nil {
		t.Fatalf("backtest JSON is invalid: %v\n%s", err, jsonRes.Stdout)
	}
	// Two units bought at 35,740 and marked at the 32,545 fixture bid.
	// Selling that bid incurs the GE's 2% tax, rounded down to 650 gp per
	// unit. There is no earlier profit to offset this first realized loss.
	const buyPrice int64 = 35740
	const bought int64 = 2
	wantDrawdown := float64(bought * (buyPrice - (exitBid - exitBid*2/100)))
	if got["MaxDrawdown"] != wantDrawdown {
		t.Errorf("JSON MaxDrawdown = %v, want %.0f from fixture prices and tax", got["MaxDrawdown"], wantDrawdown)
	}
	delete(got, "MaxDrawdown")
	// Only Mind shield is seeded, so a timestamp where it did not trade has
	// no row for any item and reads as uncollected: the outcome is bounded.
	// The replay runs the zero-delay revisit policy, so each Offer is
	// collected at the instant it ends: the buy at its completion, the sell
	// at its deadline's cancellation.
	const wantOtherJSON = `{
		"start_ts":1787150700,"end_ts":1787150700,"step_hours":4,
		"last_decision_ts":1787150700,"clock":{"mode":"legacy-grid"},
		"revisit":{"mode":"zero-delay","sensitivity":true},
		"universe_size":1,"Cycles":1,
		"GPPerCycle":-7690,"GPPerHour":-1922.5,"ProfitableFrac":0,"Total":-7690,
		"slot_hours":5.916666666666667,"gp_per_slot_h":-1299.718309859155,
		"HasBuyTouch":true,"PredBuyTouch":1,"RealBuyTouch":1,"HasBuyFrac":true,
		"MeanBuyFrac":1,"HasSellTouch":true,"PredSellTouch":0.8044351466549233,
		"RealSellTouch":1,"HasSellFrac":true,"MeanSellFrac":0,
		"marked_out_units":2,"marked_out_pnl":-7690,"MaxWindowTS":1787171700,
		"Note":"Note: 5m-bucket replay from collected data (no staleness check); 1h series synthesized from the same 5m data. Calibration check, not a P&L forecast.",
		"Trace":[{"CycleTS":1787150700,"ItemID":9731,"ItemName":"Mind shield",
			"Buy":35740,"Sell":44155,"Bought":2,"Sold":0,"PnL":-7690,
			"NetUnit":7532,"FullFlow":3.8636929393836072,"Score":389.5926399835394,
			"SellPlacedTS":1787157600,"TerminalTS":1787172000,
			"BuyCompletedTS":1787157600,"BuyDepartedTS":1787157600,
			"SellCancelledTS":1787172000,"SellDepartedTS":1787172000,"MarkedOut":2,
			"Status":"marked-out","Evidence":"bounded"}],
		"outcomes":{"basis":"market.db keeps no collection log: a five-minute timestamp counts as collected when any item has a row there, and an item with no row at a collected timestamp is read as inactive. A timestamp with no rows at all is missing coverage; the cache cannot tell a collector outage there from a market where nothing traded.",
			"selected":1,"complete":0,"bounded":1,"no_fill":0,"unknown":0},
		"Items":[{"item_id":9731,"item_name":"Mind shield","selections":1,
			"ordered":2,"bought":2,"sold":0,"pnl":-7690}]
	}`
	var want map[string]any
	if err := json.Unmarshal([]byte(wantOtherJSON), &want); err != nil {
		t.Fatalf("invalid pinned JSON: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("other backtest JSON fields changed\ngot: %#v\nwant: %#v", got, want)
	}

	textRes := w.MustRun(t, fw.BaseURL(), marketFixtureNow, args...)
	totals := totalsRe.FindStringSubmatch(textRes.Stdout)
	if totals == nil {
		t.Fatalf("text report lacks totals/drawdown line:\n%s", textRes.Stdout)
	}
	if totals[1] != "0" || parseGP(totals[2]) != -int64(wantDrawdown) ||
		parseGP(totals[3]) != int64(wantDrawdown) {
		t.Errorf("text totals = %q, want 0%% profit, -7,690 total, 7,690 max drawdown", totals[0])
	}
	cycles := cyclesRe.FindStringSubmatch(textRes.Stdout)
	if cycles == nil || cycles[1] != strconv.Itoa(1) {
		t.Errorf("text report must show one cycle:\n%s", textRes.Stdout)
	}
}
