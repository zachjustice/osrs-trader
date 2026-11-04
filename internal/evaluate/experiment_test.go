package evaluate

import (
	"reflect"
	"strings"
	"testing"
)

// TestExperimentIdentityMatchesFormerEntryPoint pins that each variant's
// experiment identity produces exactly the Evaluation its former dedicated
// entry point did, over every evaluate_cases.json case. Each "former" arm
// is the option set that entry point built, written out here so the
// registry cannot drift from it unnoticed. distinct marks the arms these
// cases can tell apart from the control; the wide grid's extra plans never
// win on them, so for it the equality is the whole claim.
func TestExperimentIdentityMatchesFormerEntryPoint(t *testing.T) {
	var cases []evaluateFixtureCase
	loadFixture(t, "evaluate_cases.json", &cases)
	arms := []struct {
		spec     string
		distinct bool
		former   func(o *evalOpts)
	}{
		{"wide-grid", false, func(o *evalOpts) { o.wideGrid = true }},
		{"relative-touch", true, func(o *evalOpts) { o.relativeTouch = true }},
		{"recency-half-life:buy_half_life_h=1.5,sell_half_life_h=1.5", true, func(o *evalOpts) {
			o.buyWin.HalfLifeH, o.sellWin.HalfLifeH = 1.5, 1.5
		}},
		{"recency-half-life:buy_half_life_h=0,sell_half_life_h=24", true, func(o *evalOpts) {
			o.buyWin.HalfLifeH, o.sellWin.HalfLifeH = 0, 24
		}},
		{"joint-paths", true, func(o *evalOpts) { o.jointPaths = true }},
		{"live-rerank", true, func(o *evalOpts) { o.liveCurves = true }},
		{"feasible-alternatives", true, func(o *evalOpts) { o.liveCurves, o.alternatives = true, true }},
	}
	for _, arm := range arms {
		exp, err := ParseExperiment(arm.spec)
		if err != nil {
			t.Fatalf("ParseExperiment(%q): %v", arm.spec, err)
		}
		moved := false
		for _, c := range cases {
			item := ItemMeta{ID: c.Input.Item.ID, Name: c.Input.Item.Name, Limit: c.Input.Item.Limit, Members: c.Input.Item.Members}
			s5m, s1h, lat, cfg := c.Input.S5m.toSeries(), c.Input.S1h.toSeries(), c.toLatest(), c.toConfig()
			o := defaultOpts(cfg)
			arm.former(&o)
			want := withoutCurves(t, evaluate(item, s5m, s1h, lat, cfg, c.Input.Now, o))
			got := withoutCurves(t, EvaluateExperiment(exp, item, s5m, s1h, lat, cfg, c.Input.Now))
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s on %s: experiment identity differs from the former entry point", arm.spec, c.Name)
			}
			moved = moved || !reflect.DeepEqual(got, Evaluate(item, s5m, s1h, lat, cfg, c.Input.Now))
		}
		if arm.distinct && !moved {
			t.Errorf("%s matches the control on every case; the fixture no longer distinguishes it", arm.spec)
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

func TestParseExperimentRejectsListingValidExperiments(t *testing.T) {
	for spec, reason := range map[string]string{
		"bogus":                               `unknown experiment "bogus"`,
		":buy_half_life_h=1":                  "has no name",
		"wide-grid:alpha=1":                   `unknown parameter "alpha"`,
		"recency-half-life":                   "missing parameter buy_half_life_h",
		"recency-half-life:buy_half_life_h=1": "missing parameter sell_half_life_h",
		"recency-half-life:buy_half_life_h=x,sell_half_life_h=1":   `buy_half_life_h="x" is not a number`,
		"recency-half-life:buy_half_life_h=NaN,sell_half_life_h=1": "is not finite",
		"recency-half-life:buy_half_life_h=Inf,sell_half_life_h=1": "is not finite",
		"recency-half-life:buy_half_life_h=1,buy_half_life_h=2":    "given twice",
		"recency-half-life:buy_half_life_h":                        "is not key=value",
	} {
		_, err := ParseExperiment(spec)
		if err == nil {
			t.Errorf("ParseExperiment(%q) succeeded", spec)
			continue
		}
		msg := err.Error()
		if !strings.Contains(msg, reason) {
			t.Errorf("ParseExperiment(%q) = %q, want it to say %q", spec, msg, reason)
		}
		for _, name := range []string{"recency-half-life:buy_half_life_h=", "relative-touch", "wide-grid"} {
			if !strings.Contains(msg, "valid experiments:") || !strings.Contains(msg, name) {
				t.Errorf("ParseExperiment(%q) error does not list %s:\n%s", spec, name, msg)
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
		_, err := ParseExperiment(spec)
		if err == nil || !strings.Contains(err.Error(), "must be positive") {
			t.Errorf("ParseExperiment(%q) = %v, want a refusal of the non-positive window", spec, err)
		}
	}
}
