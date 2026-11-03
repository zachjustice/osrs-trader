package e2e

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

// backtestJSONEconomics is the replay's versioned economic result.
type backtestJSONEconomics struct {
	Version                    int      `json:"version"`
	PeriodStartTS              int64    `json:"period_start_ts"`
	PeriodEndTS                int64    `json:"period_end_ts"`
	Slots                      int      `json:"slots"`
	SoldProfitGP               float64  `json:"sold_profit_gp"`
	ValuationInclusiveProfitGP *float64 `json:"valuation_inclusive_profit_gp"`
	Mark                       string   `json:"mark"`
	Terminal                   struct {
		Units         int    `json:"units"`
		CostGP        int64  `json:"cost_gp"`
		MarkedUnits   int    `json:"marked_units"`
		MarkedValueGP int64  `json:"marked_value_gp"`
		UnvaluedUnits int    `json:"unvalued_units"`
		UnrealizedGP  *int64 `json:"unrealized_gp"`
	} `json:"terminal_inventory"`
	OccupiedSlotHours     float64  `json:"occupied_slot_hours"`
	AvailableSlotHours    float64  `json:"available_slot_hours"`
	IdleSlotHours         float64  `json:"idle_slot_hours"`
	UndepartedOffers      int      `json:"undeparted_offers"`
	UndepartedSlotHours   float64  `json:"undeparted_slot_hours"`
	RealizedGPPerSlotHour *float64 `json:"realized_gp_per_slot_hour"`
	CapitalGPHours        float64  `json:"capital_gp_hours"`
	Losses                struct {
		LosingTrades  int      `json:"losing_trades"`
		LossGP        float64  `json:"loss_gp"`
		WorstTradeGP  *float64 `json:"worst_trade_gp"`
		WorstCycleGP  *float64 `json:"worst_cycle_gp"`
		MaxDrawdownGP float64  `json:"max_drawdown_gp"`
	} `json:"losses"`
	Concentration struct {
		Items     int                         `json:"items"`
		SpentGP   *backtestConcentrationShare `json:"spent_gp"`
		SlotHours *backtestConcentrationShare `json:"slot_hours"`
	} `json:"concentration"`
	Evidence string `json:"evidence"`
}

type backtestConcentrationShare struct {
	TopItemID int64   `json:"top_item_id"`
	TopShare  float64 `json:"top_share"`
	HHI       float64 `json:"hhi"`
}

// backtestEconomicsTrace is a trace line's Offer timeline, from which each
// trade's slot time is recomputed independently of the report's total.
type backtestEconomicsTrace struct {
	CycleTS        int64   `json:"CycleTS"`
	ItemID         int64   `json:"ItemID"`
	Buy            int64   `json:"Buy"`
	Bought         int     `json:"Bought"`
	PnL            float64 `json:"PnL"`
	SellPlacedTS   int64   `json:"SellPlacedTS"`
	BuyDepartedTS  int64   `json:"BuyDepartedTS"`
	SellDepartedTS int64   `json:"SellDepartedTS"`
}

type backtestEconomicsReport struct {
	Clock       backtestJSONClock        `json:"clock"`
	Total       float64                  `json:"Total"`
	MaxDrawdown float64                  `json:"MaxDrawdown"`
	Economics   backtestJSONEconomics    `json:"economics"`
	Boundary    *backtestJSONBoundary    `json:"boundary"`
	Trace       []backtestEconomicsTrace `json:"Trace"`
}

func decodeEconomicsReport(t *testing.T, stdout string) (backtestEconomicsReport, map[string]any) {
	t.Helper()
	var got backtestEconomicsReport
	var raw map[string]any
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("backtest --json: invalid JSON: %v\n%s", err, stdout)
	}
	if err := json.Unmarshal([]byte(stdout), &raw); err != nil {
		t.Fatal(err)
	}
	return got, raw
}

func nearGP(a, b float64) bool { return math.Abs(a-b) <= 1e-6*math.Max(1, math.Abs(b)) }

// TestBacktestEconomics: on both revisit policies the economic result
// agrees with the rest of the report. Occupied Slot-hours recompute from
// the trace's own placements and Departures (through the cutoff for an Offer
// still in its slot), a trade that bought nothing charges no sell, sold
// profit is Total, valuation-inclusive profit is the boundary's equity less
// the starting gold, and a mark changes only the valuation-inclusive
// figures. The text report labels each figure.
func TestBacktestEconomics(t *testing.T) {
	t.Parallel()
	w, fw := clockWorkdir(t)
	run := func(extra ...string) string {
		return w.MustRun(t, fw.BaseURL(), marketFixtureNow, append(append([]string{}, holdingsSchedule...), extra...)...).Stdout
	}
	const startGold, slots = 50_000_000, 8
	noBuy := 0
	for name, policy := range map[string][]string{"zero-delay": nil, "manual": holdingsManual} {
		got, raw := decodeEconomicsReport(t, run(append(append([]string{}, policy...), "--json")...))
		e, cutoff := got.Economics, got.Clock.CutoffTS
		_, rate := raw["gp_per_slot_h"]
		if _, hours := raw["slot_hours"]; rate || hours {
			t.Errorf("%s: the report still carries the replaced slot_hours / gp_per_slot_h", name)
		}
		if e.Version != 1 || e.PeriodStartTS != clockDecisions[0] || e.PeriodEndTS != cutoff || e.Slots != slots {
			t.Errorf("%s: economics v%d over %d..%d with %d slots, want v1 over %d..%d with %d",
				name, e.Version, e.PeriodStartTS, e.PeriodEndTS, e.Slots, clockDecisions[0], cutoff, slots)
		}

		occupied, spent := 0.0, 0.0
		upTo := func(ts int64) int64 {
			if ts == 0 {
				return cutoff
			}
			return ts
		}
		for _, tr := range got.Trace {
			occupied += float64(upTo(tr.BuyDepartedTS) - tr.CycleTS)
			if tr.Bought == 0 {
				noBuy++
				if tr.SellPlacedTS != 0 {
					t.Errorf("%s: trade %+v bought nothing and placed a sell", name, tr)
				}
			} else if tr.SellPlacedTS != 0 {
				occupied += float64(upTo(tr.SellDepartedTS) - tr.SellPlacedTS)
			}
			spent += float64(tr.Bought) * float64(tr.Buy)
		}
		occupied /= 3600
		available := float64(slots*(cutoff-clockDecisions[0])) / 3600
		if !nearGP(e.OccupiedSlotHours, occupied) || !nearGP(e.AvailableSlotHours, available) ||
			!nearGP(e.IdleSlotHours, available-occupied) {
			t.Errorf("%s: occupied %v of %v Slot-hours (idle %v), want %v of %v from the trace",
				name, e.OccupiedSlotHours, e.AvailableSlotHours, e.IdleSlotHours, occupied, available)
		}
		if e.RealizedGPPerSlotHour == nil || !nearGP(*e.RealizedGPPerSlotHour, e.SoldProfitGP/occupied) {
			t.Errorf("%s: realized gp/slot-hr %v, want sold %v over %v Slot-hours", name, e.RealizedGPPerSlotHour, e.SoldProfitGP, occupied)
		}

		b := got.Boundary
		if b == nil || b.Equity.EquityGP == nil {
			t.Fatalf("%s: boundary %+v, want marked Holdings", name, b)
		}
		if e.SoldProfitGP != got.Total || e.Losses.MaxDrawdownGP != got.MaxDrawdown {
			t.Errorf("%s: sold profit %v drawdown %v, Total %v MaxDrawdown %v", name, e.SoldProfitGP, e.Losses.MaxDrawdownGP, got.Total, got.MaxDrawdown)
		}
		if v := e.ValuationInclusiveProfitGP; v == nil || *v != float64(*b.Equity.EquityGP-startGold) ||
			e.Terminal.Units != b.InventoryUnits || e.Terminal.CostGP != b.InventoryCostGP ||
			e.Terminal.UnrealizedGP == nil || *v != e.SoldProfitGP+float64(*e.Terminal.UnrealizedGP) {
			t.Errorf("%s: valuation-inclusive %v, terminal %+v; want equity %d less %d, over the boundary's %d units at %d",
				name, v, e.Terminal, *b.Equity.EquityGP, startGold, b.InventoryUnits, b.InventoryCostGP)
		}
		if e.UndepartedOffers != len(b.Offers) {
			t.Errorf("%s: %d undeparted Offers, boundary lists %d", name, e.UndepartedOffers, len(b.Offers))
		}
		if name == "manual" && e.UndepartedSlotHours <= 0 {
			t.Errorf("manual: Offers still in a slot at the cutoff hold no Slot-hours")
		}

		losing, loss := 0, 0.0
		for _, tr := range got.Trace {
			if tr.PnL < 0 {
				losing++
				loss += tr.PnL
			}
		}
		if e.Losses.LosingTrades != losing || !nearGP(e.Losses.LossGP, loss) || e.Losses.WorstTradeGP == nil || e.Losses.WorstCycleGP == nil {
			t.Errorf("%s: losses %+v, want %d losing trades for %v", name, e.Losses, losing, loss)
		}
		if c := e.Concentration; c.SpentGP == nil || c.SlotHours == nil || c.Items == 0 ||
			c.SpentGP.TopShare <= 0 || c.SpentGP.TopShare > 1 || c.SpentGP.HHI < c.SpentGP.TopShare*c.SpentGP.TopShare ||
			spent <= 0 {
			t.Errorf("%s: concentration %+v over %v gp spent", name, c, spent)
		}
		if e.CapitalGPHours <= 0 || e.Evidence == "" {
			t.Errorf("%s: capital-time %v evidence %q, want positive capital-time and a labelled evidence basis", name, e.CapitalGPHours, e.Evidence)
		}

		// A mark moves only the valuation-inclusive figures.
		noneJSON := run(append(append([]string{}, policy...), "--json", "--holding-mark", "none")...)
		none, _ := decodeEconomicsReport(t, noneJSON)
		n := none.Economics
		if n.ValuationInclusiveProfitGP != nil || n.Terminal.UnrealizedGP != nil || n.Terminal.UnvaluedUnits != e.Terminal.Units ||
			n.SoldProfitGP != e.SoldProfitGP || *n.RealizedGPPerSlotHour != *e.RealizedGPPerSlotHour || n.CapitalGPHours != e.CapitalGPHours {
			t.Errorf("%s: with no mark, economics %+v; want unknown valuation-inclusive profit and unchanged realized figures", name, n)
		}
		if !strings.Contains(noneJSON, `"valuation_inclusive_profit_gp":null`) {
			t.Errorf("%s: an unknown valuation-inclusive profit must be null in the JSON", name)
		}
	}

	if noBuy == 0 {
		t.Errorf("no trade bought nothing, so a no-buy path is untested")
	}

	text := run()
	for _, label := range []string{
		"Economics v1: period 1787193900..1787237100   slots: 8",
		"Sold profit (realized, after Tax): ",
		"Valuation-inclusive profit (mark bid, NOT realized): ",
		"Terminal inventory: ",
		"Occupied Slot-hours: ",
		"Realized gp/slot-hr: ",
		"Capital-time: ",
		"Losses: ",
		"Concentration: ",
	} {
		if !strings.Contains(text, label) {
			t.Errorf("text report lacks %q:\n%s", label, text)
		}
	}
	if strings.Contains(text, "gp/slot-hr: 0\n") || strings.Contains(text, "   gp/slot-hr: ") {
		t.Errorf("text report still prints the old gp/slot-hr on the Cycles line:\n%s", text)
	}
	if none := run("--holding-mark", "none"); !strings.Contains(none, "Valuation-inclusive profit (mark none, NOT realized): unknown, ") {
		t.Errorf("text report does not call an unmarked valuation-inclusive profit unknown:\n%s", none)
	}
}

// TestBacktestEconomicsUnavailableRate: a replay with no spendable gold
// places nothing, so no slot is ever occupied. Its realized gp/slot-hr is
// unavailable -- null, and "unavailable" in the text -- not zero, while the
// period's available Slot-hours are all idle.
func TestBacktestEconomicsUnavailableRate(t *testing.T) {
	t.Parallel()
	w, fw := clockWorkdir(t)
	path := writePersonalContext(t, w, "broke.json", `{"gold": 0, "slots": 8}`)
	args := append(append([]string{}, holdingsSchedule...), "--personal-context", path)
	stdout := w.MustRun(t, fw.BaseURL(), marketFixtureNow, append(args, "--json")...).Stdout
	got, _ := decodeEconomicsReport(t, stdout)
	e := got.Economics
	available := float64(8*(got.Clock.CutoffTS-clockDecisions[0])) / 3600
	if len(got.Trace) != 0 || e.OccupiedSlotHours != 0 || e.RealizedGPPerSlotHour != nil ||
		!nearGP(e.AvailableSlotHours, available) || !nearGP(e.IdleSlotHours, available) {
		t.Errorf("economics %+v with %d trades, want nothing occupied of %v available Slot-hours and no rate", e, len(got.Trace), available)
	}
	if !strings.Contains(stdout, `"realized_gp_per_slot_hour":null`) {
		t.Errorf("an unavailable rate must be null in the JSON:\n%s", stdout)
	}
	text := w.MustRun(t, fw.BaseURL(), marketFixtureNow, args...).Stdout
	if !strings.Contains(text, "Realized gp/slot-hr: unavailable (no occupied Slot-hours)") {
		t.Errorf("text report does not call the rate unavailable:\n%s", text)
	}
}
