package e2e

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// The shadow-audit market: 174 hours of five-minute rows, enough for the
// 168-hour admission window and a few decisions after it. Fire, Air and
// Chaos runes pass the Prefilter; with --top-n 2 one of them is truncated.
// Earth rune trades like them but is blacklisted, and Water rune trades one
// unit a side. Mind rune is Tax-exempt and asks about 15 over its bid on
// heavy volume: the Prefilter's approximate Tax, 2% of the ask, exceeds that
// spread, so only the approximation keeps it out.
const (
	shadowBase   int64 = 500_200 * 3600
	shadowFire         = 554
	shadowAir          = 556
	shadowChaos        = 562
	shadowEarth        = 557
	shadowWater        = 555
	shadowMind         = 558
	shadowNowHrs       = 175
)

func shadowMarket() []harness.FiveMinuteRow {
	var rows []harness.FiveMinuteRow
	add := func(ts int64, id int, low, spread, vol int64) {
		high := low + spread
		rows = append(rows, harness.FiveMinuteRow{TS: ts, ItemID: id, AvgHighPrice: &high, AvgLowPrice: &low,
			HighPriceVolume: vol, LowPriceVolume: vol})
	}
	for b := int64(0); b < 174*12; b++ {
		ts := shadowBase + b*300
		wave := func(amp float64, period int64) int64 {
			return int64(amp * math.Sin(2*math.Pi*float64(b)/float64(period)))
		}
		add(ts, shadowFire, 1000+wave(25, 5), 90, 300)
		add(ts, shadowAir, 2000+wave(25, 6), 90, 600)
		add(ts, shadowChaos, 3000+wave(25, 7), 90, 900)
		add(ts, shadowEarth, 1000+wave(25, 8), 90, 300)
		add(ts, shadowWater, 1000+wave(25, 9), 90, 1)
		add(ts, shadowMind, 1000+wave(2, 7), 15, 10000)
	}
	return rows
}

type shadowJSONGate struct {
	PassingHours int     `json:"passing_hours"`
	EdgeFlow     float64 `json:"edge_flow"`
	Passes       bool    `json:"passes"`
	Failed       string  `json:"failed"`
	Rank         int     `json:"rank"`
	Admitted     bool    `json:"admitted"`
}

type shadowJSONCandidate struct {
	ItemID           int64  `json:"item_id"`
	Fate             string `json:"fate"`
	Cause            string `json:"cause"`
	Check            string `json:"check"`
	Evaluation       string `json:"evaluation"`
	EvaluationReason string `json:"evaluation_reason"`
	Missed           bool   `json:"missed"`
	Persistence      struct {
		ObservedHours int `json:"observed_hours"`
		WindowHours   int `json:"window_hours"`
	} `json:"persistence"`
	Tax struct {
		SellGP   int            `json:"sell_gp"`
		ApproxGP float64        `json:"approx_gp"`
		ExactGP  *int           `json:"exact_gp"`
		Rule     string         `json:"rule"`
		Approx   shadowJSONGate `json:"approx"`
		Exact    shadowJSONGate `json:"exact"`
	} `json:"tax"`
	Floors struct {
		Edge *struct {
			FloorGP    float64 `json:"floor_gp"`
			BasisQty   float64 `json:"basis_qty"`
			BasisHours float64 `json:"basis_hours"`
		} `json:"min_hourly_edge"`
		Cycle *struct {
			FloorGP          int64   `json:"floor_gp"`
			BasisQty         float64 `json:"basis_qty"`
			BasisQtySource   string  `json:"basis_qty_source"`
			BuyLimit         int64   `json:"buy_limit"`
			FullFlow         float64 `json:"full_flow"`
			BuyWindowH       float64 `json:"buy_window_h"`
			SellWindowH      float64 `json:"sell_window_h"`
			ProfitGP         float64 `json:"profit_gp"`
			Passed           bool    `json:"passed"`
			SelectedQty      int     `json:"selected_qty"`
			SelectedProfitGP float64 `json:"selected_profit_gp"`
			PassesAtSelected bool    `json:"passes_at_selected"`
		} `json:"min_profit"`
	} `json:"profit_floors"`
}

type shadowJSONReport struct {
	Experiment *struct {
		Name string `json:"name"`
	} `json:"experiment"`
	ShadowAudit *struct {
		Population string         `json:"population"`
		Candidates int            `json:"candidates"`
		Missed     int            `json:"missed"`
		Fates      map[string]int `json:"fates"`
		Causes     map[string]int `json:"causes"`
		Decisions  []struct {
			TS         int64                  `json:"ts"`
			Epoch      int64                  `json:"epoch"`
			Candidates *[]shadowJSONCandidate `json:"candidates"`
		} `json:"decisions"`
	} `json:"shadow_audit"`
	Decisions []backtestJSONDecision `json:"decisions"`
}

// TestBacktestShadowAudit: `flip backtest --shadow-audit --json` reports,
// at every decision, every candidate the decision export lists with the
// control's fate and one attributed cause, exact Tax beside the
// approximation, and each profit floor's quantity and time basis. The audit
// is identical whether or not journal.db records a selection, and asking for
// it leaves the rest of the report unchanged.
func TestBacktestShadowAudit(t *testing.T) {
	t.Parallel()
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	minProfit, minMargin := int64(100), 0.0
	now := float64(shadowBase + shadowNowHrs*3600)
	args := []string{"backtest", "--source", "db", "--universe", "prefilter", "--top-n", "2", "--decisions"}
	workdir := func() *harness.Workdir {
		w := harness.NewWorkdir(t)
		w.WriteConfig(t, harness.Config{MinProfitPerSlot: &minProfit, MinNetMargin: &minMargin,
			TradeHorizonMinutes: []int{120}, BlacklistIDs: []int{shadowEarth}})
		w.SeedMarket(t, shadowMarket())
		return w
	}
	decode := func(res harness.Result) (shadowJSONReport, map[string]json.RawMessage) {
		var got shadowJSONReport
		var raw map[string]json.RawMessage
		if err := json.Unmarshal([]byte(res.Stdout), &got); err != nil {
			t.Fatalf("backtest --shadow-audit --json: invalid JSON: %v\n%s", err, res.Stdout)
		}
		if err := json.Unmarshal([]byte(res.Stdout), &raw); err != nil {
			t.Fatal(err)
		}
		return got, raw
	}

	w := workdir()
	res := w.MustRun(t, fw.BaseURL(), now, append(args, "--shadow-audit", "--json")...)
	got, raw := decode(res)
	audit := got.ShadowAudit
	if audit == nil || !strings.Contains(audit.Population, "journal.db") {
		t.Fatalf("no shadow audit, or its population basis does not rule out the journal:\n%s", res.Stdout)
	}
	if len(audit.Decisions) == 0 || len(audit.Decisions) != len(got.Decisions) {
		t.Fatalf("shadow audit has %d decisions, the export %d", len(audit.Decisions), len(got.Decisions))
	}
	causes := map[string]bool{"quoted": true, "prefilter": true, "tax-approximation": true, "truncation": true,
		"data-quality": true, "quote-feasibility": true, "cycle-profit": true, "drift": true, "half-life": true}
	seen := map[string]bool{}
	rows, fates, byCause := 0, map[string]int{}, map[string]int{}
	for i, d := range audit.Decisions {
		exported := got.Decisions[i]
		if d.Candidates == nil || exported.Items == nil || len(*d.Candidates) != len(*exported.Items) || d.TS != exported.TS {
			t.Fatalf("decision %d: shadow and export disagree on the population", d.TS)
		}
		for j, c := range *d.Candidates {
			row := (*exported.Items)[j]
			if c.ItemID != row.ItemID || c.Fate != row.Admission || !causes[c.Cause] || c.Evaluation == "" {
				t.Errorf("decision %d: candidate %+v against export row %+v", d.TS, c, row)
			}
			if c.Tax.ExactGP == nil || c.Floors.Edge == nil || c.Floors.Edge.BasisHours != 1 || c.Floors.Edge.FloorGP != 25_000 ||
				c.Persistence.WindowHours != 168 || c.Persistence.ObservedHours != 168 {
				t.Errorf("decision %d: candidate %d lacks its Tax, edge-floor or persistence basis: %+v", d.TS, c.ItemID, c)
			}
			if f := c.Floors.Cycle; f != nil && (f.FloorGP != minProfit || f.BuyWindowH != 1 || f.SellWindowH != 1 ||
				f.BasisQty != math.Min(float64(f.BuyLimit), f.FullFlow) || f.SelectedQty <= 0 ||
				(f.BasisQtySource != "buy_limit" && f.BasisQtySource != "full_flow")) {
				t.Errorf("decision %d: candidate %d min_profit basis = %+v", d.TS, c.ItemID, *f)
			}
			rows++
			fates[c.Fate]++
			byCause[c.Cause]++
			seen[c.Fate+"/"+c.Cause+"/"+c.Check] = true
			switch c.ItemID {
			case shadowMind:
				if c.Cause != "tax-approximation" || c.Tax.Rule != "exempt" || *c.Tax.ExactGP != 0 || c.Tax.ApproxGP <= 0 ||
					c.Tax.Approx.Passes || !c.Tax.Exact.Passes || !c.Tax.Exact.Admitted {
					t.Errorf("decision %d: Mind rune = %+v, want rejected for the Tax approximation", d.TS, c)
				}
			case shadowFire, shadowAir, shadowChaos:
				if c.Fate == "admitted" && c.Evaluation == "quoted" && c.Floors.Cycle == nil {
					t.Errorf("decision %d: quoted item %d reports no min_profit basis", d.TS, c.ItemID)
				}
			}
		}
	}
	if audit.Candidates != rows || audit.Fates["admitted"] != fates["admitted"] || audit.Causes["tax-approximation"] != byCause["tax-approximation"] {
		t.Errorf("summary %d %v %v disagrees with %d rows %v %v", audit.Candidates, audit.Fates, audit.Causes, rows, fates, byCause)
	}
	for _, want := range []string{
		"rejected/tax-approximation/persistence",
		"rejected/prefilter/blacklist",
		"rejected/prefilter/persistence",
		"truncated/truncation/top-n",
	} {
		if !seen[want] {
			t.Errorf("no candidate is %s: %v\n%s", want, seen, res.Stdout)
		}
	}
	if fates["admitted"] == 0 {
		t.Error("no candidate was admitted")
	}

	// A journal that recorded selecting Fire rune and Water rune changes
	// nothing in the audit.
	journaled := workdir()
	created := int64(shadowBase+169*3600) * 1000
	journaled.SeedRecommendations(t, []harness.Recommendation{{RecommendationID: 1, CreatedAtMs: created, Semantics: 1,
		ConfigJSON: map[string]any{"horizon_hours": 1}}})
	journaled.SeedSuggestions(t, []harness.Suggestion{
		{RecommendationID: 1, ItemID: shadowFire, Name: "Fire rune", BuyPrice: 1000, SellPrice: 1090, Qty: 100, NetUnit: 68, Q: 0.3, HorizonHours: 1},
		{RecommendationID: 1, ItemID: shadowWater, Name: "Water rune", BuyPrice: 1000, SellPrice: 1090, Qty: 100, NetUnit: 68, Q: 0.3, HorizonHours: 1},
	})
	_, journaledRaw := decode(journaled.MustRun(t, fw.BaseURL(), now, append(args, "--shadow-audit", "--json")...))
	if !bytes.Equal(journaledRaw["shadow_audit"], raw["shadow_audit"]) {
		t.Error("the shadow audit changed once journal.db recorded a selection")
	}

	// Without the flag the report is what it was, field for field.
	_, plainRaw := decode(w.MustRun(t, fw.BaseURL(), now, append(args, "--json")...))
	if _, ok := plainRaw["shadow_audit"]; ok {
		t.Error("a report without --shadow-audit carries one")
	}
	delete(raw, "shadow_audit")
	for key, value := range plainRaw {
		if !bytes.Equal(value, raw[key]) {
			t.Errorf("asking for the shadow audit changed %q", key)
		}
	}
	if len(raw) != len(plainRaw) {
		t.Errorf("the audited report has %d fields, the plain one %d", len(raw), len(plainRaw))
	}

	text := w.MustRun(t, fw.BaseURL(), now, append(args, "--shadow-audit")...).Stdout
	for _, want := range []string{
		"Shadow audit: " + strconv.Itoa(len(audit.Decisions)) + " decisions   " + strconv.Itoa(audit.Candidates) + " candidates",
		"Shadow population: every /mapping item",
		"item=558 fate=rejected cause=tax-approximation check=persistence",
		"tax_rule=exempt",
		"cause=prefilter check=blacklist",
		"cause=truncation check=top-n",
		"min_profit=",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text report lacks %q:\n%s", want, text)
		}
	}

	// Separately pinned buy and sell windows are an explicit experiment
	// input, and the min_profit basis reports the windows it was priced at.
	pinned, _ := decode(w.MustRun(t, fw.BaseURL(), now, append(args, "--shadow-audit", "--json",
		"--experiment", "pinned-windows:buy_window_h=1,sell_window_h=2")...))
	if pinned.Experiment == nil || pinned.Experiment.Name != "pinned-windows" || pinned.ShadowAudit == nil {
		t.Fatalf("pinned-windows replay reported no identity or audit: %+v", pinned)
	}
	floors := 0
	for _, d := range pinned.ShadowAudit.Decisions {
		for _, c := range *d.Candidates {
			if f := c.Floors.Cycle; f != nil {
				floors++
				if f.BuyWindowH != 1 || f.SellWindowH != 2 {
					t.Errorf("pinned min_profit basis priced at %vh/%vh, want 1h/2h", f.BuyWindowH, f.SellWindowH)
				}
			}
		}
	}
	if floors == 0 {
		t.Error("no pinned-windows candidate priced a Quote")
	}

	refused := w.Run(t, fw.BaseURL(), now, "backtest", "--source", "db", "--shadow-audit")
	if refused.ExitCode != 1 || !strings.Contains(refused.Stderr, "--shadow-audit requires --source db --universe prefilter") {
		t.Errorf("--shadow-audit on the top-volume universe: exit %d stderr %q, want a usage refusal", refused.ExitCode, refused.Stderr)
	}
}
