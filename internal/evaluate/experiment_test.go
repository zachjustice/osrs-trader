package evaluate

import (
	"math"
	"reflect"
	"strings"
	"testing"
)

// TestWideGridSelectsASpreadPlanTheQuantileGridMisses: on altFixture the
// quantile grid's best plan bids 1,052, while the spread-anchored plans
// include a 1,064 bid whose buy touches far more often and outscores it,
// so wide-grid's Quote moves to that price and records its source.
func TestWideGridSelectsASpreadPlanTheQuantileGridMisses(t *testing.T) {
	item, s5m, cfg := altFixture(0)
	control := Evaluate(item, s5m, s5m.To1h(), nil, cfg, altNow)
	if b := control.Best; b == nil || b.Buy != 1052 || b.Source != PlanQuantile {
		t.Fatalf("control best = %+v, want the quantile bid at 1,052", b)
	}
	exp, err := ParseExperiment("wide-grid")
	if err != nil {
		t.Fatal(err)
	}
	got := EvaluateExperiment(exp, item, s5m, s5m.To1h(), nil, cfg, altNow).Best
	if got == nil || got.Buy != 1064 || got.Source != PlanSpread {
		t.Fatalf("wide-grid best = %+v, want the spread bid at 1,064", got)
	}
	if got.Score() <= control.Best.Score() {
		t.Errorf("wide-grid's Score %v does not improve on the control's %v", got.Score(), control.Best.Score())
	}
}

// TestRelativeTouchAndRecencyMoveOnlyTheirOwnLeg: altFixture under 1h buy
// and sell windows misses some buys and some sales on its 1,052 -> 1,129
// plan, so each leg's recency weighting matters. With the prices and both
// deadlines fixed, relative-touch and the buy half-life move only the buy
// touch, and the sell half-life moves only the round trip, over the same
// eligible sell starts: a sale half-life past LongSellWindowH read as the
// deadline would refit the round trip on the hourly rollup.
func TestRelativeTouchAndRecencyMoveOnlyTheirOwnLeg(t *testing.T) {
	item, s5m, cfg := altFixture(0)
	cfg.HorizonHours, cfg.SellWindowHours = 1, 1
	control := Evaluate(item, s5m, s5m.To1h(), nil, cfg, altNow).Best
	if control == nil || control.PBuy.P >= 1 || control.RT.Est.P >= 1 {
		t.Fatalf("control best = %+v, want both missed buys and missed sales", control)
	}
	// Pin altMarket(1)'s buy and sell probabilities and the selected
	// 1,052 -> 1,129 quote's score for each requested half-life. Merely
	// moving a probability would not distinguish four hours from seven.
	for _, tc := range []struct {
		spec                         string
		movesBuy, movesRT            bool
		wantBuy, wantSell, wantScore float64
	}{
		{"relative-touch", true, false, 0.821432293611866, 0.893213507722093, 1681.95775060827},
		{"recency-half-life:buy_half_life_h=4,sell_half_life_h=1", true, false, 0.713788073606705, 0.893213507722093, 1258.57417888592},
		{"recency-half-life:buy_half_life_h=1,sell_half_life_h=4", false, true, 0.865386330301444, 0.938852461945414, 4061.77205881873},
		{"recency-half-life:buy_half_life_h=1,sell_half_life_h=48", false, true, 0.865386330301444, 0.938920821256996, 4177.91650041041},
	} {
		exp, err := ParseExperiment(tc.spec)
		if err != nil {
			t.Fatal(err)
		}
		got := EvaluateExperiment(exp, item, s5m, s5m.To1h(), nil, cfg, altNow).Best
		if got == nil || got.Buy != control.Buy || got.Sell != control.Sell {
			t.Fatalf("%s: best = %+v, want the control's %d -> %d", tc.spec, got, control.Buy, control.Sell)
		}
		if got.HorizonH != 1 || got.SellWindowH != 1 {
			t.Errorf("%s: priced at %v/%vh windows, want the 1/1h deadlines", tc.spec, got.HorizonH, got.SellWindowH)
		}
		if movedBuy := got.PBuy != control.PBuy; movedBuy != tc.movesBuy {
			t.Errorf("%s: buy touch %v (control %v), want moved=%t", tc.spec, got.PBuy, control.PBuy, tc.movesBuy)
		}
		if movedRT := !reflect.DeepEqual(got.RT, control.RT); movedRT != tc.movesRT {
			t.Errorf("%s: round trip %+v (control %+v), want moved=%t", tc.spec, got.RT, control.RT, tc.movesRT)
		}
		if math.Abs(got.PBuy.P-tc.wantBuy) > 1e-9 {
			t.Errorf("%s: buy probability %.12f, want %.12f", tc.spec, got.PBuy.P, tc.wantBuy)
		}
		if math.Abs(got.RT.Est.P-tc.wantSell) > 1e-9 {
			t.Errorf("%s: sell probability %.12f, want %.12f", tc.spec, got.RT.Est.P, tc.wantSell)
		}
		if math.Abs(got.Score()-tc.wantScore) > 1e-6 {
			t.Errorf("%s: score %.9f, want %.9f", tc.spec, got.Score(), tc.wantScore)
		}
		if got.RT.NConditioning != control.RT.NConditioning {
			t.Errorf("%s: round trip conditioned on %d starts, the control on %d", tc.spec, got.RT.NConditioning, control.RT.NConditioning)
		}
	}
}

// TestSmallerAffordableOrderWaitsLess: under live-rerank and
// feasible-alternatives, Evaluate keeps each plan's fill curves, so gold
// for half of altFixture's 100-unit order buys 50 units charged their own
// shorter buy and sell waits. The control's Quote has no curves, and the
// same cap keeps charging the whole order's waits.
func TestSmallerAffordableOrderWaitsLess(t *testing.T) {
	item, s5m, cfg := altFixture(0)
	c := PersonalContext{Gold: 1052 * 50, Slots: 1}
	control := Evaluate(item, s5m, s5m.To1h(), nil, cfg, altNow)
	if b := control.Best; b == nil || b.Buy != 1052 || b.Qty != 100 || b.FillH == nil || b.SellH == nil {
		t.Fatalf("control best = %+v, want 100 units at 1,052 with buy and sell waits", b)
	}
	capped := AllocatePersonal([]Evaluation{control}, GlobalAdmissionProfile(), c)
	if len(capped) != 1 || capped[0].Quote.Qty != 50 || *capped[0].Quote.FillH != *control.Best.FillH ||
		*capped[0].Quote.SellH != *control.Best.SellH {
		t.Fatalf("control's capped pick = %+v, want 50 units at the whole order's waits", capped)
	}
	for _, exp := range []Experiment{liveRerank, feasibleAlts} {
		ev := EvaluateExperiment(exp, item, s5m, s5m.To1h(), nil, cfg, altNow)
		got := AllocatePersonalExperiment(exp, []Evaluation{ev}, GlobalAdmissionProfile(), c)
		if len(got.Picks) != 1 {
			t.Fatalf("%s: picks %v, want the one item", exp, pickedIDs(got.Picks))
		}
		whole, q := ev.Best, got.Picks[0].Quote
		if q.Qty != 50 || q.FillH == nil || q.SellH == nil {
			t.Fatalf("%s: pick = %+v, want 50 units with buy and sell waits", exp, q)
		}
		if *q.FillH >= *whole.FillH || *q.SellH >= *whole.SellH {
			t.Errorf("%s: 50 units wait %vh to buy and %vh to sell, want less than the whole order's %vh and %vh",
				exp, *q.FillH, *q.SellH, *whole.FillH, *whole.SellH)
		}
	}
}

// withoutCurves is ev with its Quote's curves marked present or absent but
// not compared: they hold raw series, whose NaN gaps DeepEqual never finds
// equal. TestLiveRerankKeepsTheControlsProposal checks what they answer.
func withoutCurves(t *testing.T, ev Evaluation) Evaluation {
	t.Helper()
	ev = ev.Clone()
	mark := func(q *Quote) {
		if q.curves != nil {
			q.curves = &fillCurves{}
		}
	}
	if ev.Best != nil {
		mark(ev.Best)
	}
	if set := ev.Alternatives; set != nil {
		for i := range set.Priced {
			mark(&set.Priced[i])
		}
		for _, as := range [][]Alternative{set.Retained, set.Dominated, set.Infeasible} {
			for i := range as {
				mark(&as[i].Quote)
			}
		}
	}
	return ev
}

// TestControlExperimentIsEvaluate pins the zero Experiment to Evaluate, and
// the coupled recency half-lives to the control's numbers.
func TestControlExperimentIsEvaluate(t *testing.T) {
	var cases []evaluateFixtureCase
	loadFixture(t, "evaluate_cases.json", &cases)
	for _, c := range cases {
		item := ItemMeta{ID: c.Input.Item.ID, Name: c.Input.Item.Name, Limit: c.Input.Item.Limit, Members: c.Input.Item.Members}
		s5m, s1h, lat, cfg := c.Input.S5m.toSeries(), c.Input.S1h.toSeries(), c.toLatest(), c.toConfig()
		want := Evaluate(item, s5m, s1h, lat, cfg, c.Input.Now)
		if got := EvaluateExperiment(Experiment{}, item, s5m, s1h, lat, cfg, c.Input.Now); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: zero Experiment differs from Evaluate", c.Name)
		}
		coupled, err := NewExperiment("recency-half-life", map[string]float64{
			"buy_half_life_h": cfg.HorizonHours, "sell_half_life_h": cfg.SellWindowHours})
		if err != nil {
			t.Fatal(err)
		}
		if got := EvaluateExperiment(coupled, item, s5m, s1h, lat, cfg, c.Input.Now); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: recency half-lives equal to the windows differ from Evaluate", c.Name)
		}
	}
}

func TestParseExperiment(t *testing.T) {
	for _, tc := range []struct {
		spec, want string
		control    bool
		identity   *ExperimentIdentity
	}{
		{spec: "", want: "control", control: true},
		{spec: "wide-grid", want: "wide-grid", identity: &ExperimentIdentity{"wide-grid", map[string]float64{}}},
		{spec: " recency-half-life: sell_half_life_h = 4 , buy_half_life_h=1.5 ",
			want:     "recency-half-life:buy_half_life_h=1.5,sell_half_life_h=4",
			identity: &ExperimentIdentity{"recency-half-life", map[string]float64{"buy_half_life_h": 1.5, "sell_half_life_h": 4}}},
		{spec: "recency-half-life:buy_half_life_h=-1,sell_half_life_h=0",
			want:     "recency-half-life:buy_half_life_h=-1,sell_half_life_h=0",
			identity: &ExperimentIdentity{"recency-half-life", map[string]float64{"buy_half_life_h": -1, "sell_half_life_h": 0}}},
	} {
		exp, err := ParseExperiment(tc.spec)
		if err != nil {
			t.Fatalf("ParseExperiment(%q): %v", tc.spec, err)
		}
		if exp.String() != tc.want || exp.IsControl() != tc.control || !reflect.DeepEqual(exp.Identity(), tc.identity) {
			t.Errorf("ParseExperiment(%q) = %s control=%t identity=%+v", tc.spec, exp, exp.IsControl(), exp.Identity())
		}
		again, err := ParseExperiment(exp.String())
		if !exp.IsControl() && (err != nil || !reflect.DeepEqual(again, exp)) {
			t.Errorf("%s does not round-trip: %v %v", exp, again, err)
		}
	}
}

// TestParseExperimentRejectsListingValidExperiments: each spec is invalid
// for one reason, and the refusal lists every registered experiment. The
// duplicate starts from a valid pair, so only the repeated key rejects it.
func TestParseExperimentRejectsListingValidExperiments(t *testing.T) {
	const pair = "recency-half-life:buy_half_life_h=1,sell_half_life_h=2"
	if _, err := ParseExperiment(pair); err != nil {
		t.Fatalf("ParseExperiment(%q): %v", pair, err)
	}
	for _, spec := range []string{
		pair + ",buy_half_life_h=3",
		"bogus",
		":buy_half_life_h=1",
		"wide-grid:alpha=1",
		"recency-half-life",
		"recency-half-life:buy_half_life_h=1",
		"recency-half-life:buy_half_life_h=x,sell_half_life_h=1",
		"recency-half-life:buy_half_life_h=NaN,sell_half_life_h=1",
		"recency-half-life:buy_half_life_h=Inf,sell_half_life_h=1",
		"recency-half-life:buy_half_life_h,sell_half_life_h=1",
	} {
		_, err := ParseExperiment(spec)
		if err == nil {
			t.Errorf("ParseExperiment(%q) succeeded", spec)
			continue
		}
		for _, name := range ExperimentNames() {
			if !strings.Contains(err.Error(), name) {
				t.Errorf("ParseExperiment(%q) error does not list %s:\n%s", spec, name, err)
			}
		}
	}
	if _, err := NewExperiment("", map[string]float64{"buy_half_life_h": 1}); err == nil {
		t.Error("parameters without a name were accepted")
	}
}

// TestPinnedWindowsPriceAtThePinnedWindows: pinning the tier's own windows
// is the control, and pinning others is Evaluate under a configuration
// whose buy and sell windows are those -- every window reader, including
// the half_life check and drift's per-horizon scale, reads the pin. The
// caller's configuration is not changed.
func TestPinnedWindowsPriceAtThePinnedWindows(t *testing.T) {
	var cases []evaluateFixtureCase
	loadFixture(t, "evaluate_cases.json", &cases)
	moved := false
	for _, c := range cases {
		item := ItemMeta{ID: c.Input.Item.ID, Name: c.Input.Item.Name, Limit: c.Input.Item.Limit, Members: c.Input.Item.Members}
		s5m, s1h, lat, cfg := c.Input.S5m.toSeries(), c.Input.S1h.toSeries(), c.toLatest(), c.toConfig()
		buyH, sellH := cfg.HorizonHours, cfg.SellWindowHours

		same, err := NewExperiment("pinned-windows", map[string]float64{"buy_window_h": buyH, "sell_window_h": sellH})
		if err != nil {
			t.Fatal(err)
		}
		if got, want := EvaluateExperiment(same, item, s5m, s1h, lat, cfg, c.Input.Now), Evaluate(item, s5m, s1h, lat, cfg, c.Input.Now); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: pinning the tier's own windows differs from Evaluate", c.Name)
		}

		apart, err := NewExperiment("pinned-windows", map[string]float64{"buy_window_h": buyH / 2, "sell_window_h": sellH * 3})
		if err != nil {
			t.Fatal(err)
		}
		pinned := apart.PinWindows(cfg)
		if pinned == cfg || cfg.HorizonHours != buyH || cfg.SellWindowHours != sellH {
			t.Fatalf("%s: PinWindows changed or returned the caller's configuration", c.Name)
		}
		if pinned.HorizonHours != buyH/2 || pinned.SellWindowHours != sellH*3 {
			t.Fatalf("%s: PinWindows = %v/%v, want %v/%v", c.Name, pinned.HorizonHours, pinned.SellWindowHours, buyH/2, sellH*3)
		}
		got := EvaluateExperiment(apart, item, s5m, s1h, lat, cfg, c.Input.Now)
		if want := Evaluate(item, s5m, s1h, lat, pinned, c.Input.Now); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: pinned windows differ from Evaluate at those windows", c.Name)
		}
		if got.Best != nil && (got.Best.HorizonH != buyH/2 || got.Best.SellWindowH != sellH*3) {
			t.Errorf("%s: Quote priced at %v/%v, want the pinned %v/%v", c.Name, got.Best.HorizonH, got.Best.SellWindowH, buyH/2, sellH*3)
		}
		moved = moved || !reflect.DeepEqual(got, Evaluate(item, s5m, s1h, lat, cfg, c.Input.Now))
	}
	if !moved {
		t.Error("pinned windows match the control on every case; the fixture does not distinguish them")
	}
	if cfg := (&evaluateFixtureCase{}).toConfig(); (Experiment{}).PinWindows(cfg) != cfg {
		t.Error("the control must leave the configuration as it is")
	}
}

func TestPinnedWindowsRejectNonPositiveWindows(t *testing.T) {
	for _, spec := range []string{
		"pinned-windows:buy_window_h=0,sell_window_h=1",
		"pinned-windows:buy_window_h=1,sell_window_h=-2",
	} {
		if _, err := ParseExperiment(spec); err == nil {
			t.Errorf("ParseExperiment(%q) accepted a non-positive window", spec)
		}
	}
}
