package series

import "testing"

type indexOfCase struct {
	Ts    float64 `json:"ts"`
	Index int     `json:"index"`
}

type derivedCase struct {
	Name  string        `json:"name"`
	Input seriesFixture `json:"input"`

	Output struct {
		Len         int             `json:"len"`
		End         *int64          `json:"end"`
		Mid         []nf            `json:"mid"`
		CoverageBid float64         `json:"coverage_bid"`
		CoverageAsk float64         `json:"coverage_ask"`
		IndexOf     []indexOfCase   `json:"index_of"`
		RecencyW    map[string][]nf `json:"recency_weights"`
		Ts          []nf            `json:"ts"`
	} `json:"output"`
}

func TestDerivedParity(t *testing.T) {
	var cases []derivedCase
	loadFixture(t, "derived.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			s := c.Input.toSeries()

			if got := s.Len(); got != c.Output.Len {
				t.Errorf("Len: got %d want %d", got, c.Output.Len)
			}

			if c.Output.End != nil {
				if got := s.End(); got != *c.Output.End {
					t.Errorf("End: got %d want %d", got, *c.Output.End)
				}
			}

			if c.Output.Mid != nil {
				assertSliceAlmostEqual(t, "Mid", s.Mid(), toF64Slice(c.Output.Mid), epsilon)
			}

			if cov, err := s.Coverage(Bid); err != nil {
				t.Errorf("Coverage(Bid) error: %v", err)
			} else if !almostEqual(cov, c.Output.CoverageBid, epsilon) {
				t.Errorf("Coverage(Bid): got %v want %v", cov, c.Output.CoverageBid)
			}
			if cov, err := s.Coverage(Ask); err != nil {
				t.Errorf("Coverage(Ask) error: %v", err)
			} else if !almostEqual(cov, c.Output.CoverageAsk, epsilon) {
				t.Errorf("Coverage(Ask): got %v want %v", cov, c.Output.CoverageAsk)
			}

			for _, io := range c.Output.IndexOf {
				if got := s.IndexOf(io.Ts); got != io.Index {
					t.Errorf("IndexOf(%v): got %d want %d", io.Ts, got, io.Index)
				}
			}

			for name, want := range c.Output.RecencyW {
				// Fixture names encode (half_life, now) — parse back out via
				// the same params used by gen_fixtures.py's derived case.
				var halfLife, now float64
				switch name {
				case "half_life_24_now_end":
					halfLife, now = 24.0, float64(s.End())
				case "half_life_zero_uniform":
					halfLife, now = 0.0, float64(s.End())
				case "half_life_neg_uniform":
					halfLife, now = -5.0, float64(s.End())
				case "half_life_1_now_plus_10h":
					halfLife, now = 1.0, float64(s.End())+36000.0
				default:
					t.Fatalf("unknown recency_weights case %q", name)
				}
				got := s.RecencyWeights(halfLife, now)
				assertSliceAlmostEqual(t, "RecencyWeights."+name, got, toF64Slice(want), epsilon)
			}

			if c.Output.Ts != nil {
				got := s.Ts()
				if len(got) != len(c.Output.Ts) {
					t.Fatalf("Ts: length mismatch got %d want %d", len(got), len(c.Output.Ts))
				}
				for i := range got {
					want := int64(c.Output.Ts[i])
					if got[i] != want {
						t.Errorf("Ts[%d]: got %d want %d", i, got[i], want)
					}
				}
			}
		})
	}
}

func TestSideValidity(t *testing.T) {
	s := New(0, 300, []float64{1}, []float64{2}, []float64{1}, []float64{1})
	if _, err := s.Coverage(Side("bogus")); err == nil {
		t.Fatal("expected error for unknown side, got nil")
	}
	if _, err := s.Coverage(Bid); err != nil {
		t.Fatalf("Coverage(Bid): unexpected error %v", err)
	}
	if _, err := s.Coverage(Ask); err != nil {
		t.Fatalf("Coverage(Ask): unexpected error %v", err)
	}
}
