package e2e

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

type backtestConservationPoint struct {
	TS                      int64  `json:"ts"`
	Kind                    string `json:"kind"`
	StartGP                 int64  `json:"start_gp"`
	SpentGP                 int64  `json:"spent_gp"`
	SoldGrossGP             int64  `json:"sold_gross_gp"`
	TaxGP                   int64  `json:"tax_gp"`
	SpendableGP             int64  `json:"spendable_gp"`
	ReservedGP              int64  `json:"reserved_gp"`
	UncollectedProceedsGP   int64  `json:"uncollected_proceeds_gp"`
	UncollectedRefundsGP    int64  `json:"uncollected_refunds_gp"`
	UnitsBought             int    `json:"units_bought"`
	UnitsSold               int    `json:"units_sold"`
	UnitsHeld               int    `json:"units_held"`
	UnitsInActiveOffers     int    `json:"units_in_active_offers"`
	UnitsAwaitingCollection int    `json:"units_awaiting_collection"`
	HoldingsCostGP          int64  `json:"holdings_cost_gp"`
	Slots                   int    `json:"slots"`
	SlotsActive             int    `json:"slots_active"`
	SlotsAwaitingCollection int    `json:"slots_awaiting_collection"`
}

type backtestLiquidationRecord struct {
	ItemID     int64   `json:"item_id"`
	AtTS       int64   `json:"at_ts"`
	Units      int     `json:"units"`
	UnitCostGP int64   `json:"unit_cost_gp"`
	PriceGP    int64   `json:"price_gp"`
	PriceTS    int64   `json:"price_ts"`
	UnitTaxGP  int64   `json:"unit_tax_gp"`
	Sold       int     `json:"sold"`
	GrossGP    int64   `json:"gross_gp"`
	TaxGP      int64   `json:"tax_gp"`
	PnL        float64 `json:"pnl"`
	Status     string  `json:"status"`
}

type backtestHoldingsReport struct {
	Clock        backtestJSONClock           `json:"clock"`
	Total        float64                     `json:"Total"`
	Boundary     *backtestJSONBoundary       `json:"boundary"`
	Conservation []backtestConservationPoint `json:"conservation"`
	Liquidations []backtestLiquidationRecord `json:"liquidations"`
	Trace        []backtestJSONTrace         `json:"Trace"`
}

func decodeHoldingsReport(t *testing.T, stdout string) backtestHoldingsReport {
	t.Helper()
	var got backtestHoldingsReport
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("backtest --json: invalid JSON: %v\n%s", err, stdout)
	}
	return got
}

// holdingsSchedule is the clock fixture's controlled schedule, on the
// 120-minute tier: its sells leave units unsold, so Holdings exist.
var holdingsSchedule = []string{"backtest", "--source", "db", "--horizon", "120", "--trace",
	"--decision-start-ts", clockStartTS, "--decision-step", clockStep, "--decision-count", clockCount, "--cutoff-ts", clockCutoff}

var holdingsManual = []string{"--revisit-policy", "manual", "--revisit-every", "2h", "--revisit-offset", "30m"}

// checkConservation asserts the reconciliation every exported point must
// satisfy, from the JSON alone.
func checkConservation(t *testing.T, label string, c backtestConservationPoint) {
	t.Helper()
	if flow, held := c.StartGP-c.SpentGP+c.SoldGrossGP-c.TaxGP,
		c.SpendableGP+c.ReservedGP+c.UncollectedProceedsGP+c.UncollectedRefundsGP; flow != held {
		t.Errorf("%s at %d: start - spent + sold - tax = %d, but spendable + reserved + uncollected = %d: %+v", label, c.TS, flow, held, c)
	}
	if placed := c.UnitsSold + c.UnitsHeld + c.UnitsInActiveOffers + c.UnitsAwaitingCollection; placed != c.UnitsBought {
		t.Errorf("%s at %d: %d units bought, %d accounted for: %+v", label, c.TS, c.UnitsBought, placed, c)
	}
	if c.SlotsActive+c.SlotsAwaitingCollection > c.Slots {
		t.Errorf("%s at %d: %d+%d slots occupied of %d", label, c.TS, c.SlotsActive, c.SlotsAwaitingCollection, c.Slots)
	}
}

// TestBacktestHoldingsAndValuation: units a sell leaves unsold are carried
// as Holdings, through later decisions, to the boundary, where each is
// listed with its cost and mark. Changing only --holding-mark changes the
// valuations and equity and nothing else in the report; with no mark,
// equity is null rather than a number.
func TestBacktestHoldingsAndValuation(t *testing.T) {
	t.Parallel()
	w, fw := clockWorkdir(t)
	run := func(extra ...string) string {
		return w.MustRun(t, fw.BaseURL(), marketFixtureNow, append(append([]string{}, holdingsSchedule...), extra...)...).Stdout
	}
	bidJSON := run("--json")
	if explicit := run("--json", "--holding-mark", "bid"); explicit != bidJSON {
		t.Errorf("--holding-mark bid changed the default report")
	}
	bid := decodeHoldingsReport(t, bidJSON)
	b := bid.Boundary
	if b == nil || len(b.Holdings) == 0 {
		t.Fatalf("boundary = %+v, want Holdings: the fixture's sells leave units unsold", b)
	}
	lastDecision := clockDecisions[len(clockDecisions)-1]
	survived, units, cost := false, 0, int64(0)
	for _, h := range b.Holdings {
		if h.Units <= 0 || h.CostGP != int64(h.Units)*h.UnitCostGP || h.SinceTS <= h.CycleTS || h.SinceTS > b.TS {
			t.Errorf("holding %+v: want positive units at cost, held after its decision and by the boundary", h)
		}
		survived = survived || h.SinceTS < lastDecision
		units += h.Units
		cost += h.CostGP
		v := h.Valuation
		if v.Mark != "bid" || v.Status != "marked" || v.UnitGP == nil || v.ValueGP == nil ||
			*v.ValueGP != int64(h.Units)*(*v.UnitGP-v.TaxUnitGP) || v.TaxUnitGP < 0 || v.TaxUnitGP > *v.UnitGP*2/100 ||
			v.MarkTS <= h.CycleTS || v.MarkTS > b.TS || v.Window == nil || v.Window.FromTS != h.CycleTS || v.Window.ToTS != b.TS {
			t.Errorf("holding %+v valuation %+v (unit %v value %v): want its units at the last bid less Tax, from its own window",
				h, v, deref(v.UnitGP), deref(v.ValueGP))
		}
	}
	if !survived {
		t.Errorf("no Holding predates the last decision %d, so none is shown to survive a later decision", lastDecision)
	}
	// Zero-delay collects every Offer as it ends, so the inventory is the
	// Holdings alone, and every held unit is one some trace line holds.
	traceHeld := 0
	for _, tr := range bid.Trace {
		if tr.Sold+tr.Liquidated+tr.Held+tr.Unresolved != tr.Bought {
			t.Errorf("trace %+v: sold + liquidated + held + unresolved != bought", tr)
		}
		if tr.Held > 0 && tr.Status != "held" {
			t.Errorf("trace %+v holds units with status %q", tr, tr.Status)
		}
		traceHeld += tr.Held
	}
	if len(b.Offers) != 0 || b.InventoryUnits != units || b.InventoryCostGP != cost || traceHeld != units {
		t.Errorf("boundary inventory %d units at %d gp with %d offers, trace holds %d; want the Holdings' %d units at %d gp",
			b.InventoryUnits, b.InventoryCostGP, len(b.Offers), traceHeld, units, cost)
	}
	e := b.Equity
	if e.Mark != "bid" || e.CashGP != b.FreeCashGP+b.ReservedGP+b.UncollectedGP || e.MarkedUnits != units || e.UnvaluedUnits != 0 ||
		e.EquityGP == nil || *e.EquityGP != e.CashGP+e.InventoryValueGP {
		t.Errorf("equity %+v (equity_gp %v): want every gp the account holds plus the marked Holdings", e, deref(e.EquityGP))
	}

	// Only the valuations, equity and the economics' valuation-inclusive
	// figures may move with the mark.
	strip := func(raw string) map[string]any {
		var m map[string]any
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatal(err)
		}
		economics := m["economics"].(map[string]any)
		delete(economics, "mark")
		delete(economics, "valuation_inclusive_profit_gp")
		terminal := economics["terminal_inventory"].(map[string]any)
		for _, field := range []string{"marked_units", "marked_value_gp", "unvalued_units", "unrealized_gp"} {
			delete(terminal, field)
		}
		boundary := m["boundary"].(map[string]any)
		delete(boundary, "equity")
		for _, h := range boundary["holdings"].([]any) {
			delete(h.(map[string]any), "valuation")
		}
		return m
	}
	askJSON := run("--json", "--holding-mark", "ask")
	noneJSON := run("--json", "--holding-mark", "none")
	for name, raw := range map[string]string{"ask": askJSON, "none": noneJSON} {
		if !reflect.DeepEqual(strip(raw), strip(bidJSON)) {
			t.Errorf("--holding-mark %s changed more than valuations and equity", name)
		}
	}
	ask := decodeHoldingsReport(t, askJSON).Boundary.Equity
	if ask.Mark != "ask" || ask.EquityGP == nil || *ask.EquityGP == *e.EquityGP || ask.CashGP != e.CashGP {
		t.Errorf("ask equity %+v (equity_gp %v) vs bid %v: want the same gold at a different mark", ask, deref(ask.EquityGP), deref(e.EquityGP))
	}
	none := decodeHoldingsReport(t, noneJSON).Boundary
	if none.Equity.EquityGP != nil || none.Equity.UnvaluedUnits != units || none.Equity.InventoryValueGP != 0 {
		t.Errorf("none equity %+v: want null equity with all %d units unvalued", none.Equity, units)
	}
	for _, h := range none.Holdings {
		if h.Valuation.Status != "not-valued" || h.Valuation.ValueGP != nil || h.Valuation.UnitGP != nil {
			t.Errorf("none holding valuation %+v: want not-valued with null values", h.Valuation)
		}
	}
	if !strings.Contains(noneJSON, `"equity_gp":null`) || !strings.Contains(noneJSON, `"value_gp":null`) {
		t.Errorf("an absent valuation must be explicit null in the JSON")
	}

	text := run("--holding-mark", "none")
	if !strings.Contains(text, "boundary holding item=") || !strings.Contains(text, "value=unknown mark=none:not-valued") ||
		!strings.Contains(text, "Equity (valuation-inclusive, mark none): unknown,") {
		t.Errorf("text report does not list the Holdings with unknown values:\n%s", text)
	}
}

// TestBacktestBoundaryOffersUnderManualRevisits: on the manual policy the
// cutoff falls between an Offer's end and its collection, so the boundary
// lists Offers still holding slots -- active ones and ones awaiting
// collection -- each with its window's collection evidence, and the gold
// and units they hold reconcile to the boundary's totals.
func TestBacktestBoundaryOffersUnderManualRevisits(t *testing.T) {
	t.Parallel()
	w, fw := clockWorkdir(t)
	got := decodeHoldingsReport(t, w.MustRun(t, fw.BaseURL(), marketFixtureNow,
		append(append(append([]string{}, holdingsSchedule...), holdingsManual...), "--json")...).Stdout)
	b := got.Boundary
	if b == nil || len(b.Offers) == 0 {
		t.Fatalf("boundary = %+v, want Offers still in their slots at the cutoff", b)
	}
	states := map[string]int{}
	units, reserved, uncollected := 0, int64(0), int64(0)
	for _, o := range b.Offers {
		states[o.State]++
		units += o.Units
		reserved += o.ReservedGP
		uncollected += o.UncollectedGP
		if o.Window == nil || o.Window.Coverage == "" || o.Window.Collected > o.Window.Expected {
			t.Errorf("offer %+v: want its window's collection evidence", o)
		}
		if (o.Units > 0) != (o.Valuation != nil) {
			t.Errorf("offer %+v: an Offer holding units is valued, and only one", o)
		}
	}
	if states["active"] == 0 || states["awaiting-collection"] == 0 {
		t.Errorf("offer states = %v, want both active and awaiting-collection Offers", states)
	}
	for _, h := range b.Holdings {
		units += h.Units
	}
	if units != b.InventoryUnits || reserved != b.ReservedGP || uncollected != b.UncollectedGP || states["awaiting-collection"] != b.TerminalOffers {
		t.Errorf("offers and holdings hold %d units, %d reserved, %d uncollected, %d awaiting; boundary says %d, %d, %d, %d",
			units, reserved, uncollected, states["awaiting-collection"], b.InventoryUnits, b.ReservedGP, b.UncollectedGP, b.TerminalOffers)
	}
}

// TestBacktestConservationExport: --conservation exports one reconciled
// point after every decision and one at the boundary, on both revisit
// policies; the boundary point agrees with the boundary report and the
// trace; and leaving the flag off leaves the report without it.
func TestBacktestConservationExport(t *testing.T) {
	t.Parallel()
	w, fw := clockWorkdir(t)
	run := func(extra ...string) string {
		return w.MustRun(t, fw.BaseURL(), marketFixtureNow, append(append([]string{}, holdingsSchedule...), extra...)...).Stdout
	}
	if plain := run("--json"); strings.Contains(plain, `"conservation"`) {
		t.Errorf("the report carries a conservation trace nobody asked for")
	}
	for name, policy := range map[string][]string{"zero-delay": nil, "manual": holdingsManual} {
		got := decodeHoldingsReport(t, run(append(append([]string{}, policy...), "--json", "--conservation")...))
		if len(got.Conservation) != len(clockDecisions)+1 {
			t.Fatalf("%s: %d points, want one per decision plus the boundary", name, len(got.Conservation))
		}
		pending := false
		for i, c := range got.Conservation {
			want, kind := got.Clock.CutoffTS, "boundary"
			if i < len(clockDecisions) {
				want, kind = clockDecisions[i], "decision"
			}
			if c.TS != want || c.Kind != kind || c.StartGP != 50_000_000 || c.Slots != 8 {
				t.Errorf("%s point %d = %+v, want a %s point at %d", name, i, c, kind, want)
			}
			checkConservation(t, name, c)
			pending = pending || c.UnitsAwaitingCollection > 0 || c.UncollectedProceedsGP > 0 || c.UncollectedRefundsGP > 0
		}
		if name == "manual" && !pending {
			t.Errorf("manual: no point holds uncollected gold or units, so collection is untested")
		}

		end, b := got.Conservation[len(got.Conservation)-1], got.Boundary
		held, heldCost, offerUnits := 0, int64(0), 0
		for _, h := range b.Holdings {
			held += h.Units
			heldCost += h.CostGP
		}
		for _, o := range b.Offers {
			offerUnits += o.Units
		}
		if end.SpendableGP != b.FreeCashGP || end.ReservedGP != b.ReservedGP ||
			end.UncollectedProceedsGP+end.UncollectedRefundsGP != b.UncollectedGP ||
			end.UnitsHeld != held || end.HoldingsCostGP != heldCost ||
			end.UnitsInActiveOffers+end.UnitsAwaitingCollection != offerUnits ||
			end.SlotsActive+end.SlotsAwaitingCollection != len(b.Offers) {
			t.Errorf("%s: boundary point %+v disagrees with the boundary %+v", name, end, b)
		}
		bought, sold := 0, 0
		for _, tr := range got.Trace {
			bought += tr.Bought
			sold += tr.Sold + tr.Liquidated
		}
		if end.UnitsBought != bought || end.UnitsSold != sold {
			t.Errorf("%s: boundary point bought %d sold %d, trace bought %d sold %d", name, end.UnitsBought, end.UnitsSold, bought, sold)
		}
	}
	text := run("--conservation")
	if n := strings.Count(text, "conservation ts="); n != len(clockDecisions)+1 {
		t.Errorf("text report prints %d conservation lines, want %d:\n%s", n, len(clockDecisions)+1, text)
	}
}

// TestBacktestLiquidation: a declared liquidation offers the Holdings at
// their last bid, each sale pays Tax on its own price, and everything it
// sold is accounted for in the trace and the conservation trace.
func TestBacktestLiquidation(t *testing.T) {
	t.Parallel()
	w, fw := clockWorkdir(t)
	const at = int64(1787222700)
	got := decodeHoldingsReport(t, w.MustRun(t, fw.BaseURL(), marketFixtureNow,
		append(append([]string{}, holdingsSchedule...), "--json", "--conservation",
			"--liquidate-at", "1787222700", "--liquidate-window", "2h")...).Stdout)
	if len(got.Liquidations) == 0 {
		t.Fatal("no liquidation record: the fixture holds units before the liquidation")
	}
	sold := 0
	for _, l := range got.Liquidations {
		if l.AtTS != at || l.Units <= 0 {
			t.Errorf("record %+v: want a lot liquidated at %d", l, at)
		}
		if l.Status == "no-price" || l.Status == "no-slot" {
			continue
		}
		if l.PriceTS > at || l.Sold > l.Units || l.GrossGP != int64(l.Sold)*l.PriceGP || l.TaxGP != int64(l.Sold)*l.UnitTaxGP ||
			l.UnitTaxGP > l.PriceGP*2/100 || l.PnL != float64(int64(l.Sold)*(l.PriceGP-l.UnitTaxGP-l.UnitCostGP)) {
			t.Errorf("record %+v: want a sale at a causal price, its units' Tax, and its P&L against cost", l)
		}
		sold += l.Sold
	}
	if sold == 0 {
		t.Error("the liquidation sold nothing, so its fills are untested")
	}
	traced := 0
	for _, tr := range got.Trace {
		traced += tr.Liquidated
	}
	if traced != sold {
		t.Errorf("trace lines liquidated %d units, records %d", traced, sold)
	}
	for _, c := range got.Conservation {
		checkConservation(t, "liquidation", c)
	}
}

// TestBacktestHoldingsRejections: every malformed Holdings, liquidation or
// conservation request is a usage error that prints no report.
func TestBacktestHoldingsRejections(t *testing.T) {
	t.Parallel()
	w, fw := clockWorkdir(t)
	schedule := []string{"--decision-ts", "1787193900", "--cutoff-ts", clockCutoff}
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"unknown mark", []string{"--source", "db", "--holding-mark", "mid"}, "--holding-mark must be 'bid', 'ask' or 'none'"},
		{"mark on the api source", []string{"--holding-mark", "ask"}, "--holding-mark requires --source db"},
		{"conservation on the api source", []string{"--conservation"}, "--conservation requires --source db"},
		{"liquidation on the legacy grid", []string{"--source", "db", "--liquidate-at", "1787222700", "--liquidate-window", "1h"}, "--liquidate-at needs a decision schedule"},
		{"liquidation without a window", append([]string{"--source", "db", "--liquidate-at", "1787222700"}, schedule...), "--liquidate-at and --liquidate-window go together"},
		{"liquidation at the cutoff", append([]string{"--source", "db", "--liquidate-at", clockCutoff, "--liquidate-window", "1h"}, schedule...), "liquidation: 1787237100 is outside the replay"},
		{"liquidation off a revisit", append(append([]string{"--source", "db", "--liquidate-at", "1787222700", "--liquidate-window", "1h"}, schedule...),
			"--revisit-policy", "manual", "--revisit-every", "2h", "--revisit-offset", "30m"), "liquidation: 1787222700 is not a revisit"},
	}
	for _, c := range cases {
		res := w.Run(t, fw.BaseURL(), marketFixtureNow, append([]string{"backtest"}, c.args...)...)
		if res.ExitCode != 1 {
			t.Errorf("%s: exit %d, want 1\nstdout:%s\nstderr:%s", c.name, res.ExitCode, res.Stdout, res.Stderr)
			continue
		}
		if !strings.Contains(res.Stderr, c.want) {
			t.Errorf("%s: want a message containing %q, got:\nstderr:%s", c.name, c.want, res.Stderr)
		}
		if backtestCyclesRe.MatchString(res.Stdout) {
			t.Errorf("%s: a refused request must print no report, got:\n%s", c.name, res.Stdout)
		}
	}
}

func deref(p *int64) any {
	if p == nil {
		return "null"
	}
	return *p
}
