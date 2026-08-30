package estimators

import "testing"

type roundTripCase struct {
	Name  string `json:"name"`
	Input struct {
		Series      seriesFixture `json:"series"`
		Buy         int           `json:"buy"`
		Sell        int           `json:"sell"`
		BuyWindowH  float64       `json:"buy_window_h"`
		SellWindowH float64       `json:"sell_window_h"`
		Now         float64       `json:"now"`
	} `json:"input"`
	Output struct {
		P             float64  `json:"p"`
		NEff          float64  `json:"n_eff"`
		HoldH         *float64 `json:"hold_h"`
		NConditioning int      `json:"n_conditioning"`
	} `json:"output"`
}

func TestRoundTrip(t *testing.T) {
	var cases []roundTripCase
	loadFixture(t, "round_trip.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			s := c.Input.Series.toSeries()
			got := RoundTrip(s, c.Input.Buy, c.Input.Sell, NewWindow(c.Input.BuyWindowH), NewWindow(c.Input.SellWindowH), c.Input.Now)
			assertAlmostEqual(t, c.Name+".p", got.Est.P, c.Output.P, epsSlope)
			assertAlmostEqual(t, c.Name+".n_eff", got.Est.NEff, c.Output.NEff, epsSlope)
			assertOptFloat(t, c.Name+".hold_h", got.HoldH, c.Output.HoldH, epsSlope)
			if got.NConditioning != c.Output.NConditioning {
				t.Errorf("%s.n_conditioning: got %d want %d", c.Name, got.NConditioning, c.Output.NConditioning)
			}
		})
	}
}
