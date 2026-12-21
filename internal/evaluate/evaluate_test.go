package evaluate

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
)

type checkFixture struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
}

type quoteFixture struct {
	Q                float64  `json:"q"`
	Buy              int      `json:"buy"`
	Sell             int      `json:"sell"`
	NetUnit          float64  `json:"net_unit"`
	Qty              int      `json:"qty"`
	FullFlow         float64  `json:"full_flow"`
	SlotHours        float64  `json:"slot_hours"`
	BuyWaitH         *float64 `json:"buy_wait_h"`
	PBuyP            float64  `json:"p_buy_p"`
	PBuyNEff         float64  `json:"p_buy_n_eff"`
	RTP              float64  `json:"rt_p"`
	RTNEff           float64  `json:"rt_n_eff"`
	RTHoldH          *float64 `json:"rt_hold_h"`
	RTNConditioning  int      `json:"rt_n_conditioning"`
	EProfit          float64  `json:"e_profit"`
	Score            float64  `json:"score"`
	CycleProfitAt100 float64  `json:"cycle_profit_at_100"`
	// EBought/FillH/FillComplete are the order-size-aware fill model.
	// EBought is Units() — the units the sized
	// order is expected to ACQUIRE, which is <= Qty and is what EProfit is
	// paid for. Pinned here because the gap between them is the whole
	// point of that work: a fixture that only pinned Qty would go on
	// passing while the tool silently returned to paying for units the
	// market never supplies.
	EBought      float64  `json:"e_bought"`
	FillH        *float64 `json:"fill_h"`
	FillComplete float64  `json:"fill_complete"`
}

type evalOutputFixture struct {
	HalfLifeH       *float64       `json:"half_life_h"`
	OUSource        string         `json:"ou_source"`
	DriftPerHorizon *float64       `json:"drift_per_horizon"`
	CoverageBid     float64        `json:"coverage_bid"`
	CoverageAsk     float64        `json:"coverage_ask"`
	Best            *quoteFixture  `json:"best"`
	Checks          []checkFixture `json:"checks"`
	Rejected        *string        `json:"rejected"`
	LatestHigh      *int64         `json:"latest_high"`
	LatestLow       *int64         `json:"latest_low"`
}

type evaluateFixtureCase struct {
	Name  string `json:"name"`
	Input struct {
		Item struct {
			ID      int64  `json:"id"`
			Name    string `json:"name"`
			Limit   int64  `json:"limit"`
			Members bool   `json:"members"`
		} `json:"item"`
		S5m    seriesFixture `json:"s5m"`
		S1h    seriesFixture `json:"s1h"`
		Latest struct {
			Kind   string `json:"kind"` // "none" | "missing" | "value"
			High   *int64 `json:"high"`
			Low    *int64 `json:"low"`
			HighTS *int64 `json:"high_ts"`
			LowTS  *int64 `json:"low_ts"`
		} `json:"latest"`
		Now float64 `json:"now"`
		Cfg struct {
			AvailableGold    int64   `json:"available_gold"`
			NSlots           int     `json:"n_slots"`
			Members          bool    `json:"members"`
			HorizonHours     float64 `json:"horizon_hours"`
			SellWindowHours  float64 `json:"sell_window_hours"`
			MinProfitPerSlot int64   `json:"min_profit_per_slot"`
			MinNetMargin     float64 `json:"min_net_margin"`
			ShortlistSize    int     `json:"shortlist_size"`
			BlacklistIDs     []int64 `json:"blacklist_ids"`
		} `json:"cfg"`
	} `json:"input"`
	Output evalOutputFixture `json:"output"`
}

func (c evaluateFixtureCase) toLatest() *Latest {
	switch c.Input.Latest.Kind {
	case "none":
		return nil
	case "missing":
		l := LatestMissing()
		return &l
	default:
		return &Latest{
			High: c.Input.Latest.High, Low: c.Input.Latest.Low,
			HighTS: c.Input.Latest.HighTS, LowTS: c.Input.Latest.LowTS,
		}
	}
}

func (c evaluateFixtureCase) toConfig() *config.Config {
	return &config.Config{
		AvailableGold:    c.Input.Cfg.AvailableGold,
		NSlots:           c.Input.Cfg.NSlots,
		Members:          c.Input.Cfg.Members,
		HorizonHours:     c.Input.Cfg.HorizonHours,
		SellWindowHours:  c.Input.Cfg.SellWindowHours,
		MinProfitPerSlot: c.Input.Cfg.MinProfitPerSlot,
		MinNetMargin:     c.Input.Cfg.MinNetMargin,
		ShortlistSize:    c.Input.Cfg.ShortlistSize,
		BlacklistIDs:     c.Input.Cfg.BlacklistIDs,
	}
}

// TestEvaluateFullCheckTable runs Evaluate() over a spread of real-item and
// synthetic-boundary scenarios (the fixture cases cover: a real item that
// clears EVERY check, one that fails min_profit at the real default floor,
// extreme /latest prices that remain informational, the
// no-snapshot/missing-snapshot/far-future staleness states, a fully empty
// series, and a lenient-cfg flip of exactly one check) and asserts the FULL
// check table -- every Check's name and pass/fail, IN ORDER -- plus the
// underlying facts (half-life, drift, coverage, and every field of the
// chosen Quote). Every filter decision must stay auditable through
// `flip explain`, so this test does not stop at Rejected().
func TestEvaluateFullCheckTable(t *testing.T) {
	var cases []evaluateFixtureCase
	loadFixture(t, "evaluate_cases.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}

	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			item := ItemMeta{
				ID: c.Input.Item.ID, Name: c.Input.Item.Name,
				Limit: c.Input.Item.Limit, Members: c.Input.Item.Members,
			}
			s5m := c.Input.S5m.toSeries()
			s1h := c.Input.S1h.toSeries()
			lat := c.toLatest()
			cfg := c.toConfig()

			got := Evaluate(item, s5m, s1h, lat, cfg, c.Input.Now)

			// -- full check table: name + pass/fail, in order --
			if len(got.Checks) != len(c.Output.Checks) {
				t.Fatalf("check count: got %d want %d\ngot=%v\nwant=%v",
					len(got.Checks), len(c.Output.Checks), checkNames(got.Checks), c.Output.Checks)
			}
			for i, ch := range got.Checks {
				want := c.Output.Checks[i]
				if ch.Name != want.Name {
					t.Errorf("checks[%d].Name: got %q want %q (check order must match the fixture exactly)", i, ch.Name, want.Name)
				}
				if ch.Passed != want.Passed {
					t.Errorf("checks[%d] (%s).Passed: got %v want %v", i, ch.Name, ch.Passed, want.Passed)
				}
			}

			gotRejected := got.Rejected()
			if (gotRejected == nil) != (c.Output.Rejected == nil) {
				t.Errorf("Rejected: got %v want %v", derefStr(gotRejected), derefStr(c.Output.Rejected))
			} else if gotRejected != nil && *gotRejected != *c.Output.Rejected {
				t.Errorf("Rejected: got %q want %q", *gotRejected, *c.Output.Rejected)
			}

			// -- underlying facts --
			assertOptFloat(t, "HalfLifeH", got.HalfLifeH, c.Output.HalfLifeH, epsSlope)
			if got.OUSource != c.Output.OUSource {
				t.Errorf("OUSource: got %q want %q", got.OUSource, c.Output.OUSource)
			}
			assertOptFloat(t, "DriftPerHorizon", got.DriftPerHorizon, c.Output.DriftPerHorizon, epsSlope)
			assertAlmostEqual(t, "CoverageBid", got.CoverageBid, c.Output.CoverageBid, epsArith)
			assertAlmostEqual(t, "CoverageAsk", got.CoverageAsk, c.Output.CoverageAsk, epsArith)

			assertOptInt(t, "LatestHigh", got.LatestHigh, c.Output.LatestHigh)
			assertOptInt(t, "LatestLow", got.LatestLow, c.Output.LatestLow)

			// -- the chosen Quote, field by field --
			if (got.Best == nil) != (c.Output.Best == nil) {
				t.Fatalf("Best nil-ness: got %v want %v", got.Best, c.Output.Best)
			}
			if got.Best == nil {
				return
			}
			wantQ := c.Output.Best
			b := got.Best
			assertAlmostEqual(t, "Best.Q", b.Q, wantQ.Q, epsArith)
			if b.Buy != wantQ.Buy {
				t.Errorf("Best.Buy: got %d want %d", b.Buy, wantQ.Buy)
			}
			if b.Sell != wantQ.Sell {
				t.Errorf("Best.Sell: got %d want %d", b.Sell, wantQ.Sell)
			}
			assertAlmostEqual(t, "Best.NetUnit", b.NetUnit, wantQ.NetUnit, epsArith)
			if b.Qty != wantQ.Qty {
				t.Errorf("Best.Qty: got %d want %d", b.Qty, wantQ.Qty)
			}
			assertAlmostEqual(t, "Best.FullFlow", b.FullFlow, wantQ.FullFlow, epsSlope)
			assertAlmostEqual(t, "Best.SlotHours", b.SlotHours(), wantQ.SlotHours, epsSlope)
			assertOptFloat(t, "Best.BuyWaitH", b.BuyWaitH, wantQ.BuyWaitH, epsSlope)
			assertAlmostEqual(t, "Best.PBuy.P", b.PBuy.P, wantQ.PBuyP, epsSlope)
			assertAlmostEqual(t, "Best.PBuy.NEff", b.PBuy.NEff, wantQ.PBuyNEff, epsSlope)
			assertAlmostEqual(t, "Best.RT.Est.P", b.RT.Est.P, wantQ.RTP, epsSlope)
			assertAlmostEqual(t, "Best.RT.Est.NEff", b.RT.Est.NEff, wantQ.RTNEff, epsSlope)
			assertOptFloat(t, "Best.RT.HoldH", b.RT.HoldH, wantQ.RTHoldH, epsSlope)
			if b.RT.NConditioning != wantQ.RTNConditioning {
				t.Errorf("Best.RT.NConditioning: got %d want %d", b.RT.NConditioning, wantQ.RTNConditioning)
			}
			assertAlmostEqual(t, "Best.EProfit", b.EProfit(), wantQ.EProfit, epsSlope)
			assertAlmostEqual(t, "Best.Score", b.Score(), wantQ.Score, epsSlope)
			assertAlmostEqual(t, "Best.CycleProfit(100)", b.CycleProfit(100), wantQ.CycleProfitAt100, epsSlope)
			assertAlmostEqual(t, "Best.Units", b.Units(), wantQ.EBought, epsSlope)
			assertOptFloat(t, "Best.FillH", b.FillH, wantQ.FillH, epsSlope)
			assertAlmostEqual(t, "Best.FillComplete", b.FillComplete, wantQ.FillComplete, epsSlope)
		})
	}
}

// TestLatestPricesDoNotAffectQuoteOrRejection pins the separation between
// robust historical level estimation and /latest. A single last trade can be
// an outlier, so changing only those prices must not change the modeled quote
// or the check table. The values are still carried through for display, while
// their unchanged timestamps continue to drive staleness.
func TestLatestPricesDoNotAffectQuoteOrRejection(t *testing.T) {
	var cases []evaluateFixtureCase
	loadFixture(t, "evaluate_cases.json", &cases)
	var c *evaluateFixtureCase
	for i := range cases {
		if cases[i].Name == "lenient_min_profit_floor_passes" {
			c = &cases[i]
			break
		}
	}
	if c == nil {
		t.Fatal("lenient_min_profit_floor_passes fixture not found")
	}

	normalLatest := c.toLatest()
	outlierHigh, outlierLow := int64(1_000_000_000), int64(1)
	outlierLatest := &Latest{
		High: &outlierHigh, Low: &outlierLow,
		HighTS: normalLatest.HighTS, LowTS: normalLatest.LowTS,
	}
	item := ItemMeta{ID: c.Input.Item.ID, Name: c.Input.Item.Name, Limit: c.Input.Item.Limit, Members: c.Input.Item.Members}
	normal := Evaluate(item, c.Input.S5m.toSeries(), c.Input.S1h.toSeries(), normalLatest, c.toConfig(), c.Input.Now)
	outlier := Evaluate(item, c.Input.S5m.toSeries(), c.Input.S1h.toSeries(), outlierLatest, c.toConfig(), c.Input.Now)

	if !reflect.DeepEqual(outlier.Best, normal.Best) {
		t.Errorf("modeled quote changed with /latest prices:\nnormal=%+v\noutlier=%+v", normal.Best, outlier.Best)
	}
	if !reflect.DeepEqual(outlier.Checks, normal.Checks) {
		t.Errorf("check table changed with /latest prices:\nnormal=%+v\noutlier=%+v", normal.Checks, outlier.Checks)
	}
	if !reflect.DeepEqual(outlier.Rejected(), normal.Rejected()) {
		t.Errorf("rejection changed with /latest prices: normal=%v outlier=%v", normal.Rejected(), outlier.Rejected())
	}
	if outlier.LatestHigh == nil || *outlier.LatestHigh != outlierHigh || outlier.LatestLow == nil || *outlier.LatestLow != outlierLow {
		t.Errorf("informational /latest prices not preserved: high=%v low=%v", outlier.LatestHigh, outlier.LatestLow)
	}
}

// assertOptInt compares an optional price against a fixture's nullable one.
// An absent price must stay nil: zero is a price, not absence.
func assertOptInt(t *testing.T, label string, got, want *int64) {
	t.Helper()
	switch {
	case (got == nil) != (want == nil):
		t.Errorf("%s nil-ness: got %s want %s", label, optInt(got), optInt(want))
	case got != nil && *got != *want:
		t.Errorf("%s: got %d want %d", label, *got, *want)
	}
}

func optInt(v *int64) string {
	if v == nil {
		return "<nil>"
	}
	return fmt.Sprint(*v)
}

func checkNames(cs []Check) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.Name
	}
	return out
}

func derefStr(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}
