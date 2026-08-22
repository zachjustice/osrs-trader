package estimators

import "testing"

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

func TestSimulateFlipParity(t *testing.T) {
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
