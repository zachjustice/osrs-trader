package evaluate

import (
	"math"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/estimators"
	"github.com/zachjustice/osrs-trader/internal/series"
)

// sizeQtyFixture is a shared per-item cleaned-series map (avoids repeating
// the same series JSON per case) plus a list of cases referencing it by
// item_id.
type sizeQtyFixture struct {
	Series map[string]seriesFixture `json:"series"`
	Cases  []struct {
		Name  string `json:"name"`
		Input struct {
			ItemID  string   `json:"item_id"`
			Buy     int      `json:"buy"`
			Sell    int      `json:"sell"`
			WindowH float64  `json:"window_h"`
			Limit   *float64 `json:"limit"`
			Now     float64  `json:"now"`
		} `json:"input"`
		Output struct {
			Qty      int     `json:"qty"`
			FullFlow float64 `json:"full_flow"`
		} `json:"output"`
	} `json:"cases"`
}

// TestSizeQty exercises SizeQty (the ONLY producer of Quote.Qty) on real
// market series at several boundaries: unlimited, limit=1 (the cap binds
// below anything the search would choose), a large limit that never binds,
// and an extreme price level with zero capturable flow (qty must be
// exactly 0, not a small positive residue).
//
// FullFlow is the market MEASUREMENT and is unchanged by the sizing
// rewrite — its fixture values are the same ones the queue-share formula
// was measured against, which is the point of keeping them here: the
// change is to how a size is CHOSEN, not to how the flow is measured.
//
// Qty is now an argmax of Quote.Score() over a grid of candidate sizes, so
// the test has to supply the rest of the objective. It uses a
// deliberately neutral base quote: near-certain fills on both legs and a
// positive margin. The argmax is invariant to that constant — Score(qty)
// is (a positive constant) x Bought(qty) / SlotHours(qty) — so the pinned
// sizes are a property of the SERIES and the search, not of the
// probabilities chosen here.
func TestSizeQty(t *testing.T) {
	var fx sizeQtyFixture
	loadFixture(t, "size_qty.json", &fx)
	if len(fx.Cases) == 0 {
		t.Fatal("no cases loaded")
	}

	for _, c := range fx.Cases {
		t.Run(c.Name, func(t *testing.T) {
			sf, ok := fx.Series[c.Input.ItemID]
			if !ok {
				t.Fatalf("no series fixture for item_id %q", c.Input.ItemID)
			}
			s := sf.toSeries()

			var limit *int64
			if c.Input.Limit != nil {
				l := int64(*c.Input.Limit)
				limit = &l
			}

			curve, err := estimators.NewFillCurve(s, series.Bid, float64(c.Input.Buy),
				estimators.NewWindow(c.Input.WindowH), c.Input.Now, estimators.BuyQueueShare)
			if err != nil {
				t.Fatal(err)
			}
			sellCurve := estimators.NewSellFillCurve(s, c.Input.Buy, c.Input.Sell,
				estimators.NewWindow(c.Input.WindowH), c.Input.Now, estimators.SellQueueShare)
			base := Quote{
				Buy: c.Input.Buy, Sell: c.Input.Sell,
				NetUnit: float64(c.Input.Sell - c.Input.Buy),
				PBuy:    nearCertain, RT: estimators.RoundTripResult{Est: nearCertain},
				HorizonH: c.Input.WindowH, SellWindowH: c.Input.WindowH,
				Fill: curve.Ladder(), SellFill: sellCurve.Ladder(),
			}

			got := SizeQty(s, curve, sellCurve, base, c.Input.WindowH, c.Input.Now, limit)
			if got.Qty != c.Output.Qty {
				t.Errorf("Qty: got %d want %d", got.Qty, c.Output.Qty)
			}
			assertAlmostEqual(t, "FullFlow", got.FullFlow, c.Output.FullFlow, epsArith)
		})
	}
}

// TestSizeQtySearchFindsTheTopOfTheCurve pins the invariant the ascending
// walk actually maintains, on whatever shape the fixture's market gives it.
//
// The shape is not fixed across items, so the test does not assert one.
// Since the sell leg started depending on the position size
// (plans/done/2026_08_26-sell-leg-fill.md) the objective has a real maximum inside the GE
// buy limit for any item whose sell side is thinner than its buy side —
// Law rune peaks around 7,200 units and scores MINUS 249 gp/slot-hr at its
// full 18,000 limit — while an item with a deeper sell side still rises and
// goes flat. Above the buy limit every curve is flat, because both legs are
// censored at operator deadlines.
//
// What holds either way, and what is asserted here, is the walk's contract:
// nothing on the grid beats the chosen size by more than the gain band, and
// nothing SMALLER is inside it. On a peaked curve that lands at or just
// before the peak; on a flat one it lands at the smallest size that reaches
// the top. Asserting a peak instead would make this test a statement about
// the fixture's liquidity rather than about the search.
func TestSizeQtySearchFindsTheTopOfTheCurve(t *testing.T) {
	var fx sizeQtyFixture
	loadFixture(t, "size_qty.json", &fx)
	sf, ok := fx.Series["563"]
	if !ok {
		t.Skip("no 563 series fixture")
	}
	s := sf.toSeries()
	const (
		buy, sell = 123, 127
		windowH   = 4.0
	)
	now := float64(s.End())
	curve, err := estimators.NewFillCurve(s, series.Bid, buy, estimators.NewWindow(windowH), now, estimators.BuyQueueShare)
	if err != nil {
		t.Fatal(err)
	}
	sellCurve := estimators.NewSellFillCurve(s, buy, sell, estimators.NewWindow(windowH), now, estimators.SellQueueShare)
	base := Quote{
		Buy: buy, Sell: sell, NetUnit: sell - buy,
		PBuy: nearCertain, RT: estimators.RoundTripResult{Est: nearCertain},
		HorizonH: windowH, SellWindowH: windowH,
		Fill: curve.Ladder(), SellFill: sellCurve.Ladder(),
	}
	// No buy limit, so only the market bounds the search.
	got := SizeQty(s, curve, sellCurve, base, windowH, now, nil)
	if got.Considered < 5 {
		t.Fatalf("search priced only %d candidate sizes — that is a formula, not a search", got.Considered)
	}
	ceiling := sizeCeiling(base.Fill.Capacity(), got.FullFlow, nil)

	// Priced exactly the way chooseQty prices a candidate, including the
	// sell leg at the units the size is expected to acquire. A helper that
	// scored a different objective than the search would be testing nothing.
	scoreAt := func(q int) float64 {
		c := base
		c.Qty = q
		f := curve.At(q)
		c.FillH, c.FillComplete = f.FillH, f.Complete
		sf := sellCurve.At(int(math.Ceil(c.Units())))
		c.SellH, c.SellComplete = sf.FillH, sf.Complete
		return c.Score()
	}

	// The numerator really is saturating — without that the search has
	// nothing to stop at and this test would pass vacuously.
	if capAt := base.Fill.Capacity(); base.Fill.Bought(float64(ceiling)) > 0.999*float64(ceiling) {
		t.Fatalf("expected units bought (%v at the ceiling %d, capacity %v) is not saturating on this fixture",
			base.Fill.Bought(float64(ceiling)), ceiling, capAt)
	}

	// Nothing on the grid beats the chosen size by more than the gain band.
	chosen := scoreAt(got.Qty)
	for q := 1; q <= ceiling; q = nextSize(q) {
		if sc := scoreAt(q); sc > chosen*(1+SizeSearchMinGain)+1e-9 {
			t.Errorf("size %d scores %v, more than %.0f%% above the chosen %d's %v",
				q, sc, SizeSearchMinGain*100, got.Qty, chosen)
		}
	}

	// And it is the SMALLEST such size: every smaller grid point is
	// meaningfully worse, or the search should have stopped there.
	for q := 1; q < got.Qty; q = nextSize(q) {
		if sc := scoreAt(q); sc >= chosen/(1+SizeSearchMinGain) {
			t.Errorf("size %d scores %v, within the gain band of the chosen %d's %v — "+
				"the search should have stopped at the smaller size", q, sc, got.Qty, chosen)
		}
	}
}

// TestSizeQtyPrefersTheBuyLimitForALiquidItem pins the practical
// consequence, which is the one an operator sees: for an item whose GE buy
// limit is reached before the score flattens — most of them, since limits
// sit well below a liquid item's flow — the answer is simply the limit.
// The gain rule never fires there.
func TestSizeQtyPrefersTheBuyLimitForALiquidItem(t *testing.T) {
	var fx sizeQtyFixture
	loadFixture(t, "size_qty.json", &fx)
	sf, ok := fx.Series["563"]
	if !ok {
		t.Skip("no 563 series fixture")
	}
	s := sf.toSeries()
	const (
		buy, sell = 123, 127
		windowH   = 4.0
	)
	now := float64(s.End())
	curve, err := estimators.NewFillCurve(s, series.Bid, buy, estimators.NewWindow(windowH), now, estimators.BuyQueueShare)
	if err != nil {
		t.Fatal(err)
	}
	sellCurve := estimators.NewSellFillCurve(s, buy, sell, estimators.NewWindow(windowH), now, estimators.SellQueueShare)
	base := Quote{
		Buy: buy, Sell: sell, NetUnit: sell - buy,
		PBuy: nearCertain, RT: estimators.RoundTripResult{Est: nearCertain},
		HorizonH: windowH, SellWindowH: windowH,
		Fill: curve.Ladder(), SellFill: sellCurve.Ladder(),
	}
	// A limit far below where the curve flattens.
	limit := int64(5_000)
	got := SizeQty(s, curve, sellCurve, base, windowH, now, &limit)
	if int64(got.Qty) != limit {
		t.Errorf("qty = %d, want the full buy limit %d — the score is still climbing at the limit, "+
			"so there is no reason to order less than the GE will allow", got.Qty, limit)
	}
}

// TestSizeQtySearchPrefersAFillableSize pins the feasibility rule inside
// the search: a size that does not expect one WHOLE unit is not an order,
// so the walk does not settle on one while a fillable size is on the grid.
//
// This is the check table's own expected_fill rule, applied where the size
// is chosen. It has to be applied there because the objective is no longer
// monotone in the size — since the sell leg started charging for it, the
// walk will happily prefer a 1-unit order on a thin item, and the check
// table then discards the whole item for a size the search picked. On the
// experiment panel that was 12,597 candidates, 3,988 of which had the
// buy-side capacity to fill something larger.
func TestSizeQtySearchPrefersAFillableSize(t *testing.T) {
	var fx sizeQtyFixture
	loadFixture(t, "size_qty.json", &fx)
	sf, ok := fx.Series["21003"]
	if !ok {
		t.Skip("no 21003 series fixture")
	}
	s := sf.toSeries()
	// The fixture's own median levels — a thin, expensive item (Twisted
	// bow) whose 1-unit order really does expect less than a whole unit.
	const (
		buy, sell = 92_480_000, 94_467_402
		windowH   = 4.0
	)
	now := 1787273002.0
	curve, err := estimators.NewFillCurve(s, series.Bid, buy, estimators.NewWindow(windowH), now, estimators.BuyQueueShare)
	if err != nil {
		t.Fatal(err)
	}
	sellCurve := estimators.NewSellFillCurve(s, buy, sell, estimators.NewWindow(windowH), now, estimators.SellQueueShare)
	base := Quote{
		Buy: buy, Sell: sell, NetUnit: sell - buy,
		PBuy: nearCertain, RT: estimators.RoundTripResult{Est: nearCertain},
		HorizonH: windowH, SellWindowH: windowH,
		Fill: curve.Ladder(), SellFill: sellCurve.Ladder(),
	}
	// The premise: a 1-unit order on this item does NOT expect a whole
	// unit, so an unconstrained search could settle on one.
	one := base
	one.Qty = 1
	if one.Units() >= 1 {
		t.Skip("a 1-unit order already expects a whole unit on this fixture")
	}
	got := SizeQty(s, curve, sellCurve, base, windowH, now, nil)

	chosen := base
	chosen.Qty = got.Qty
	// The fixture must actually offer a fillable size, or this proves
	// nothing.
	ceiling := sizeCeiling(base.Fill.Capacity(), got.FullFlow, nil)
	anyFillable := false
	for q := 1; q <= ceiling; q = nextSize(q) {
		c := base
		c.Qty = q
		if c.Units() >= 1 {
			anyFillable = true
			break
		}
	}
	if !anyFillable {
		t.Skip("no size on this fixture's grid expects a whole unit")
	}
	if chosen.Units() < 1 {
		t.Errorf("search chose qty %d, which expects %.2f units — a fillable size was available",
			got.Qty, chosen.Units())
	}
}
