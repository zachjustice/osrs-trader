package store

import "testing"

// TestDigestFiveMinuteIdentifiesTheRowsThroughItsBound: the digest covers
// exactly the rows at or before its bound. A row after the bound leaves it
// unchanged; changing any covered value, including a missing price for a
// zero one, changes it.
func TestDigestFiveMinuteIdentifiesTheRowsThroughItsBound(t *testing.T) {
	seed := func(t *testing.T, edit func(*Store)) Digest {
		t.Helper()
		s := newTestStore(t)
		for _, ts := range []int64{600, 900, 1500} {
			if _, err := s.InsertWindow(ts, map[int64]Row{
				2: {AvgHighPrice: p(100), AvgLowPrice: p(90), HighPriceVolume: 5, LowPriceVolume: 3},
				3: {AvgLowPrice: p(80), LowPriceVolume: 1},
			}); err != nil {
				t.Fatal(err)
			}
		}
		if edit != nil {
			edit(s)
		}
		d, err := s.DigestFiveMinute(1200)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	base := seed(t, nil)
	if base.Rows != 4 || base.FirstTS == nil || *base.FirstTS != 600 || *base.LastTS != 900 || base.Windows != 2 || base.ExpectedWindows != 2 {
		t.Errorf("digest = %+v, want 4 rows in 2 of 2 windows over 600..900", base)
	}
	if len(base.SHA256) != 64 {
		t.Errorf("sha256 = %q", base.SHA256)
	}
	later := seed(t, func(s *Store) {
		if _, err := s.InsertWindow(1800, map[int64]Row{4: {AvgHighPrice: p(1)}}); err != nil {
			t.Fatal(err)
		}
	})
	if later.SHA256 != base.SHA256 || later.Rows != base.Rows {
		t.Errorf("a row after the bound changed the digest: %+v vs %+v", later, base)
	}
	for name, edit := range map[string]func(*Store){
		"volume": func(s *Store) {
			_, _ = s.InsertWindow(900, map[int64]Row{2: {AvgHighPrice: p(100), AvgLowPrice: p(90), HighPriceVolume: 6, LowPriceVolume: 3}})
		},
		"missing price as zero": func(s *Store) {
			_, _ = s.InsertWindow(600, map[int64]Row{3: {AvgHighPrice: p(0), AvgLowPrice: p(80), LowPriceVolume: 1}})
		},
	} {
		if got := seed(t, edit); got.SHA256 == base.SHA256 {
			t.Errorf("changing the %s left the digest unchanged", name)
		}
	}
	empty, err := newTestStore(t).DigestFiveMinute(1200)
	if err != nil || empty.Rows != 0 || empty.FirstTS != nil || empty.SHA256 == "" {
		t.Errorf("empty digest = %+v, %v; want zero rows, no span and a hash", empty, err)
	}
}
