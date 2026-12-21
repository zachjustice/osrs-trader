package e2e

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// TestBacktestFirstCycleLossDrawdown pins the CLI result when the first and
// only realized-P&L cycle loses gold. Starting equity is the initial peak, so
// the drawdown is the full loss; initializing the peak from the first cycle
// would incorrectly report zero. The rest of the JSON is pinned to ensure
// this drawdown fix does not change replay selection or accounting.
//
// A deadline no longer realizes anything, so the loss is an explicit
// liquidation: the sell window ends with both units unsold, they become a
// Holding, and a liquidation declared at that instant offers them at the
// last bid. That sale consumes the fixture's own ask volume over time and
// pays Tax, which is also the optional-liquidation contract.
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
	// The sell window closes at liquidateAt with both units unsold. The last
	// covered low bid before it is the liquidation's price: a fixture input,
	// not a value read from the result under test.
	const liquidateAt int64 = 1787172000
	const window int64 = 7200
	const exitBidTS int64 = 1787170800
	const exitBid int64 = 32545
	foundExitBid := false
	for _, row := range rows {
		if row.TS > exitBidTS && row.TS <= liquidateAt && row.AvgLowPrice != nil {
			t.Fatalf("Mind shield fixture has a later bid at %d than the pinned %d", row.TS, exitBidTS)
		}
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
	// The liquidation's two units fill against a tenth of each later
	// bucket's ask volume at or above the price; it completes in the bucket
	// where that reaches 2.
	// The first unit sells where that reaches 1.
	var firstSoldTS, completedTS int64
	eligible := 0.0
	for _, row := range rows {
		if row.TS <= liquidateAt || row.TS > liquidateAt+window || row.AvgHighPrice == nil || *row.AvgHighPrice < exitBid {
			continue
		}
		eligible += 0.1 * float64(row.HighPriceVolume)
		if eligible >= 1 && firstSoldTS == 0 {
			firstSoldTS = row.TS
		}
		if eligible >= 2 {
			completedTS = row.TS
			break
		}
	}
	if completedTS == 0 {
		t.Fatalf("Mind shield fixture has too little ask volume to liquidate 2 units within %ds", window)
	}
	w.SeedMarket(t, rows)

	args := []string{"backtest", "--source", "db", "--item-ids", "9731", "--trace",
		"--decision-ts", "1787150700", "--cutoff-ts", "1787179500",
		"--liquidate-at", strconv.FormatInt(liquidateAt, 10), "--liquidate-window", "2h"}
	jsonRes := w.MustRun(t, fw.BaseURL(), marketFixtureNow, append(args, "--json")...)
	var got map[string]any
	if err := json.Unmarshal([]byte(jsonRes.Stdout), &got); err != nil {
		t.Fatalf("backtest JSON is invalid: %v\n%s", err, jsonRes.Stdout)
	}
	// Two units bought at 35,740 and liquidated at the 32,545 fixture bid.
	// Selling there incurs the GE's 2% tax, rounded down to 650 gp per
	// unit. There is no earlier profit to offset this first realized loss.
	const buyPrice int64 = 35740
	const bought int64 = 2
	const tax = exitBid * 2 / 100
	wantDrawdown := float64(bought * (buyPrice - (exitBid - tax)))
	if got["MaxDrawdown"] != wantDrawdown {
		t.Errorf("JSON MaxDrawdown = %v, want %.0f from fixture prices and tax", got["MaxDrawdown"], wantDrawdown)
	}
	delete(got, "MaxDrawdown")
	// The economic result, by hand from the fixture's timeline. The period is
	// the decision to the cutoff, 8h of 8 slots. The buy holds its slot from
	// the decision to its completion, the sell from there to its deadline,
	// and the liquidation from there to its completion. The 2 units' 71,480
	// gp is committed, reserved and then owned, from the decision until the
	// liquidation sells the first unit; the second's 35,740 stays committed
	// until it sells.
	var econ backtestJSONEconomics
	if raw, err := json.Marshal(got["economics"]); err != nil || json.Unmarshal(raw, &econ) != nil {
		t.Fatalf("economics = %v, want the result contract", got["economics"])
	}
	delete(got, "economics")
	const decisionTS, cutoffTS, buyDone, sellDeadline int64 = 1787150700, 1787179500, 1787157600, 1787172000
	occupied := float64((buyDone-decisionTS)+(sellDeadline-buyDone)+(completedTS-liquidateAt)) / 3600
	available := float64(8*(cutoffTS-decisionTS)) / 3600
	capital := float64(bought*buyPrice*(firstSoldTS-decisionTS)+buyPrice*(completedTS-firstSoldTS)) / 3600
	if econ.Version != 1 || econ.PeriodStartTS != decisionTS || econ.PeriodEndTS != cutoffTS || econ.Slots != 8 ||
		econ.SoldProfitGP != -wantDrawdown || econ.ValuationInclusiveProfitGP == nil || *econ.ValuationInclusiveProfitGP != -wantDrawdown ||
		econ.Mark != "bid" || econ.Terminal.Units != 0 || econ.Terminal.UnrealizedGP == nil || *econ.Terminal.UnrealizedGP != 0 ||
		!nearGP(econ.OccupiedSlotHours, occupied) || !nearGP(econ.AvailableSlotHours, available) ||
		!nearGP(econ.IdleSlotHours, available-occupied) || econ.UndepartedOffers != 0 ||
		econ.RealizedGPPerSlotHour == nil || !nearGP(*econ.RealizedGPPerSlotHour, -wantDrawdown/occupied) ||
		!nearGP(econ.CapitalGPHours, capital) ||
		econ.Losses.LosingTrades != 1 || econ.Losses.LossGP != -wantDrawdown || econ.Losses.WorstTradeGP == nil ||
		*econ.Losses.WorstTradeGP != -wantDrawdown || econ.Losses.WorstCycleGP == nil || *econ.Losses.WorstCycleGP != -wantDrawdown ||
		econ.Losses.MaxDrawdownGP != wantDrawdown ||
		econ.Concentration.Items != 1 || econ.Concentration.SpentGP == nil || *econ.Concentration.SpentGP != (backtestConcentrationShare{9731, 1, 1}) ||
		econ.Concentration.SlotHours == nil || *econ.Concentration.SlotHours != (backtestConcentrationShare{9731, 1, 1}) ||
		econ.Evidence != "bounded" {
		t.Errorf("economics = %+v, want %.4f of %.0f Slot-hours occupied, %.4f gp-hours of capital and a %.0f gp loss", econ, occupied, available, capital, wantDrawdown)
	}
	liquidations, _ := got["liquidations"].([]any)
	if len(liquidations) != 1 {
		t.Fatalf("liquidations = %v, want one record", got["liquidations"])
	}
	rec := liquidations[0].(map[string]any)
	for field, want := range map[string]float64{
		"price_gp": float64(exitBid), "price_ts": float64(exitBidTS), "unit_tax_gp": float64(tax),
		"sold": float64(bought), "gross_gp": float64(bought * exitBid), "tax_gp": float64(bought * tax),
		"pnl": -wantDrawdown, "completed_ts": float64(completedTS),
	} {
		if rec[field] != want {
			t.Errorf("liquidation %s = %v, want %.0f from the fixture", field, rec[field], want)
		}
	}
	// Only Mind shield is seeded, so a timestamp where it did not trade has
	// no row for any item and reads as uncollected: the outcome is bounded.
	// The replay runs the zero-delay revisit policy, so each Offer is
	// collected at the instant it ends: the buy at its completion, the sell
	// at its deadline's cancellation, and the liquidation at its completion.
	const wantOtherJSON = `{
		"start_ts":1787150700,"end_ts":1787150700,
		"last_decision_ts":1787150700,
		"clock":{"mode":"schedule","decisions":[1787150700],"cutoff_ts":1787179500,
			"sha256":"92e12235e7e9e5fa5e9ccb256fae7f6e4def9ed4f8bffc7e642ab5cd4c48fd32"},
		"revisit":{"mode":"zero-delay","sensitivity":true},
		"personal_context":{"gold":50000000,"slots":8,"active_offers":[],"holdings":[],"recent_buys":[]},
		"universe_size":1,"Cycles":1,
		"GPPerCycle":-7690,"GPPerHour":-1922.5,"ProfitableFrac":0,"Total":-7690,
		"HasBuyTouch":true,"PredBuyTouch":1,"RealBuyTouch":1,"HasBuyFrac":true,
		"MeanBuyFrac":1,"HasSellTouch":true,"PredSellTouch":0.8044351466549233,
		"RealSellTouch":1,"HasSellFrac":true,"MeanSellFrac":0,
		"liquidation":{"at_ts":1787172000,"window_seconds":7200,"price":"last-bid"},
		"liquidations":[{"item_id":9731,"item_name":"Mind shield","cycle_ts":1787150700,
			"at_ts":1787172000,"units":2,"unit_cost_gp":35740,"price_gp":32545,"price_ts":1787170800,
			"unit_tax_gp":650,"deadline_ts":1787179200,"sold":2,"gross_gp":65090,"tax_gp":1300,
			"pnl":-7690,"completed_ts":1787178000,"departed_ts":1787178000,"status":"sold",
			"window":{"from_ts":1787172000,"to_ts":1787178000,"expected":20,"collected":11,
				"item_rows":11,"coverage":"partial"}}],
		"MaxWindowTS":1787179200,
		"Note":"Note: 5m-bucket replay from collected data (no staleness check); 1h series synthesized from the same 5m data. Calibration check, not a P&L forecast.",
		"Trace":[{"CycleTS":1787150700,"ItemID":9731,"ItemName":"Mind shield",
			"Buy":35740,"Sell":44155,"Bought":2,"Sold":0,"PnL":-7690,
			"NetUnit":7532,"FullFlow":3.8636929393836072,"Score":389.5926399835394,
			"SellPlacedTS":1787157600,"TerminalTS":1787172000,
			"BuyCompletedTS":1787157600,"BuyDepartedTS":1787157600,
			"SellCancelledTS":1787172000,"SellDepartedTS":1787172000,"Liquidated":2,
			"Status":"liquidated","Evidence":"bounded"}],
		"outcomes":{"basis":"market.db keeps no collection log: a five-minute timestamp counts as collected when any item has a row there, and an item with no row at a collected timestamp is read as inactive. A timestamp with no rows at all is missing coverage; the cache cannot tell a collector outage there from a market where nothing traded.",
			"selected":1,"complete":0,"bounded":1,"no_fill":0,"unknown":0},
		"Items":[{"item_id":9731,"item_name":"Mind shield","selections":1,
			"ordered":2,"bought":2,"sold":0,"liquidated":2,"pnl":-7690}]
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
	if !strings.Contains(textRes.Stdout, "liquidation item=9731:Mind shield cycle=1787150700 units=2 price=32545 tax=650 sold=2 gross=65,090 tax_paid=1,300 pnl=-7,690 status=sold") {
		t.Errorf("text report does not describe the liquidation:\n%s", textRes.Stdout)
	}
}
