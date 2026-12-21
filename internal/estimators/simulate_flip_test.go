package estimators

import (
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
)

type simulateFlipCase struct {
	Name  string `json:"name"`
	Input struct {
		Series        seriesFixture `json:"series"`
		Buy           int           `json:"buy"`
		Sell          int           `json:"sell"`
		T0            float64       `json:"t0"`
		BuyWindowH    float64       `json:"buy_window_h"`
		SellWindowH   float64       `json:"sell_window_h"`
		Qty           *int          `json:"qty"`
		Participation float64       `json:"participation"`
	} `json:"input"`
	Output struct {
		BuyTouchTS  *int64   `json:"buy_touch_ts"`
		SellTouchTS *int64   `json:"sell_touch_ts"`
		HoldH       *float64 `json:"hold_h"`
		Censored    bool     `json:"censored"`
		NPresent    int      `json:"n_present"`
		NExpected   int      `json:"n_expected"`
		Bought      int      `json:"bought"`
		Sold        int      `json:"sold"`
		ExitBid     *float64 `json:"exit_bid"`
	} `json:"output"`
}

func assertOptInt64(t *testing.T, label string, got, want *int64) {
	t.Helper()
	if (got == nil) != (want == nil) {
		t.Errorf("%s: nil-ness mismatch: got %v want %v", label, got, want)
		return
	}
	if got != nil && *got != *want {
		t.Errorf("%s: got %d want %d", label, *got, *want)
	}
}

func TestSimulateFlip(t *testing.T) {
	var cases []simulateFlipCase
	loadFixture(t, "simulate_flip.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			s := c.Input.Series.toSeries()
			got := SimulateFlip(s, c.Input.Buy, c.Input.Sell, c.Input.T0, c.Input.BuyWindowH, c.Input.SellWindowH,
				c.Input.Qty, c.Input.Participation)

			assertOptInt64(t, c.Name+".buy_touch_ts", got.BuyTouchTS, c.Output.BuyTouchTS)
			assertOptInt64(t, c.Name+".sell_touch_ts", got.SellTouchTS, c.Output.SellTouchTS)
			assertOptFloat(t, c.Name+".hold_h", got.HoldH, c.Output.HoldH, epsArith)
			assertOptFloat(t, c.Name+".exit_bid", got.ExitBid, c.Output.ExitBid, epsArith)
			if got.Censored != c.Output.Censored {
				t.Errorf("%s.censored: got %v want %v", c.Name, got.Censored, c.Output.Censored)
			}
			if got.NPresent != c.Output.NPresent {
				t.Errorf("%s.n_present: got %d want %d", c.Name, got.NPresent, c.Output.NPresent)
			}
			if got.NExpected != c.Output.NExpected {
				t.Errorf("%s.n_expected: got %d want %d", c.Name, got.NExpected, c.Output.NExpected)
			}
			if got.Bought != c.Output.Bought {
				t.Errorf("%s.bought: got %d want %d", c.Name, got.Bought, c.Output.Bought)
			}
			if got.Sold != c.Output.Sold {
				t.Errorf("%s.sold: got %d want %d", c.Name, got.Sold, c.Output.Sold)
			}
		})
	}
}

// TestSimulateFlipSellIsCausal pins the fix: a sell bucket may only clear
// units whose BuyFill is dated at or before that bucket's own timestamp,
// not the eventual full position.
//
// Timeline (bucket_s = 300, qty = 2, participation = 1.0):
//
//	i=0  idle, outside both windows
//	i=1  buyLo/buyTouch: bid touches, bidVol=1 -> BuyFill 1 unit here
//	i=2  sellLo: ask touches with capacity for 2 units, but only 1 unit
//	     has been bought so far -> only 1 clears; the other unit of
//	     capacity is discarded, not banked for the next buy fill
//	i=3  bid touches again, bidVol=1 -> BuyFill the 2nd unit (Bought=2)
//	i=4  sellHi: no further ask volume, so the 2nd unit is never sold
//
// The pre-fix walker credited the sell bucket against the eventual total
// (Bought=2) rather than what existed at i=2 (1 unit), and returned Sold=2
// -- selling a unit before its BuyFill existed. This test fails against
// that implementation and passes against the causal one.
func TestSimulateFlipSellIsCausal(t *testing.T) {
	const start int64 = 1_700_000_000
	const bucketS int64 = 300

	bid := []float64{100, 100, 100, 100, 100}
	bidVol := []float64{0, 1, 0, 1, 0}
	ask := []float64{100, 100, 100, 100, 100}
	askVol := []float64{0, 0, 2, 0, 0}

	s := series.New(start, bucketS, bid, ask, bidVol, askVol)

	qty := 2
	buyWindowH := 1200.0 / 3600.0 // 4 buckets: covers i=1..4
	sellWindowH := 900.0 / 3600.0 // 3 buckets: sellLo=2 .. sellHi=4

	got := SimulateFlip(s, 100, 100, float64(start), buyWindowH, sellWindowH, &qty, 1.0)

	if got.Bought != 2 {
		t.Fatalf("Bought: got %d want 2", got.Bought)
	}
	if got.Sold != 1 {
		t.Fatalf("Sold: got %d want 1 (pre-fix walker sells the not-yet-bought 2nd unit)", got.Sold)
	}

	wantBuyTouch := start + bucketS
	if got.BuyTouchTS == nil || *got.BuyTouchTS != wantBuyTouch {
		t.Fatalf("BuyTouchTS: got %v want %d", got.BuyTouchTS, wantBuyTouch)
	}
	wantSellTouch := start + 2*bucketS
	if got.SellTouchTS == nil || *got.SellTouchTS != wantSellTouch {
		t.Fatalf("SellTouchTS: got %v want %d", got.SellTouchTS, wantSellTouch)
	}

	wantFills := []BuyFill{
		{Timestamp: start + bucketS, Quantity: 1},
		{Timestamp: start + 3*bucketS, Quantity: 1},
	}
	if len(got.BuyFills) != len(wantFills) {
		t.Fatalf("BuyFills: got %+v want %+v", got.BuyFills, wantFills)
	}
	for i, f := range wantFills {
		if got.BuyFills[i] != f {
			t.Fatalf("BuyFills[%d]: got %+v want %+v", i, got.BuyFills[i], f)
		}
	}

	// The order's 2nd (final) unit is bought at i=3, so BuyCompleteTS lands
	// there, one bucket after BuyTouchTS (i=1) -- a completion event is not
	// the same moment as the first touch for a multi-bucket fill.
	wantBuyComplete := start + 3*bucketS
	if got.BuyCompleteTS == nil || *got.BuyCompleteTS != wantBuyComplete {
		t.Fatalf("BuyCompleteTS: got %v want %d", got.BuyCompleteTS, wantBuyComplete)
	}
	// Only 1 of the 2 bought units ever sells, so the sell leg never
	// completes.
	if got.SellCompleteTS != nil {
		t.Fatalf("SellCompleteTS: got %v want nil (only 1 of 2 units sold)", got.SellCompleteTS)
	}
	wantSellFills := []SellFill{
		{Timestamp: start + 2*bucketS, Quantity: 1},
	}
	if len(got.SellFills) != len(wantSellFills) {
		t.Fatalf("SellFills: got %+v want %+v", got.SellFills, wantSellFills)
	}
	for i, f := range wantSellFills {
		if got.SellFills[i] != f {
			t.Fatalf("SellFills[%d]: got %+v want %+v", i, got.SellFills[i], f)
		}
	}
}

// TestSimulateFlipCompletionTimestamps pins BuyCompleteTS/SellCompleteTS for
// the case where both legs fully fill inside their windows, each in a
// single bucket that also carries the leg's first touch -- the simplest
// case where a completion timestamp coincides with its touch timestamp.
//
// Timeline (bucket_s = 300, qty = 1, participation = 1.0):
//
//	i=0  idle, outside both windows
//	i=1  buyLo/buyHi/buyTouch: bid touches with vol=2, enough to fill the
//	     whole 1-unit order in this bucket -> BuyCompleteTS == BuyTouchTS
//	i=2  sellLo/sellHi/sellTouch: ask touches with vol=2, enough to sell
//	     the whole acquired unit -> SellCompleteTS == SellTouchTS
func TestSimulateFlipCompletionTimestamps(t *testing.T) {
	const start int64 = 1_700_000_000
	const bucketS int64 = 300

	bid := []float64{100, 100, 100}
	bidVol := []float64{0, 2, 0}
	ask := []float64{100, 100, 100}
	askVol := []float64{0, 0, 2}

	s := series.New(start, bucketS, bid, ask, bidVol, askVol)

	qty := 1
	buyWindowH := float64(bucketS) / 3600.0  // 1 bucket: covers i=1
	sellWindowH := float64(bucketS) / 3600.0 // 1 bucket: covers i=2

	got := SimulateFlip(s, 100, 100, float64(start), buyWindowH, sellWindowH, &qty, 1.0)

	if got.Bought != 1 {
		t.Fatalf("Bought: got %d want 1", got.Bought)
	}
	if got.Sold != 1 {
		t.Fatalf("Sold: got %d want 1", got.Sold)
	}

	wantTouch := start + bucketS
	if got.BuyCompleteTS == nil || *got.BuyCompleteTS != wantTouch {
		t.Fatalf("BuyCompleteTS: got %v want %d", got.BuyCompleteTS, wantTouch)
	}
	if got.BuyTouchTS == nil || *got.BuyTouchTS != wantTouch {
		t.Fatalf("BuyTouchTS: got %v want %d", got.BuyTouchTS, wantTouch)
	}

	wantSellTs := start + 2*bucketS
	if got.SellCompleteTS == nil || *got.SellCompleteTS != wantSellTs {
		t.Fatalf("SellCompleteTS: got %v want %d", got.SellCompleteTS, wantSellTs)
	}
	if got.SellTouchTS == nil || *got.SellTouchTS != wantSellTs {
		t.Fatalf("SellTouchTS: got %v want %d", got.SellTouchTS, wantSellTs)
	}

	wantSellFills := []SellFill{{Timestamp: wantSellTs, Quantity: 1}}
	if len(got.SellFills) != len(wantSellFills) || got.SellFills[0] != wantSellFills[0] {
		t.Fatalf("SellFills: got %+v want %+v", got.SellFills, wantSellFills)
	}
}
