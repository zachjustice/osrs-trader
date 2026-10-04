package clock

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestNowHonorsFlipNow exercises the FLIP_NOW seam's three branches
// directly (there is no fixture to capture here -- the function reads a
// live clock):
//   - FLIP_NOW unset -> real clock.
//   - FLIP_NOW set to a valid float -> that exact value, verbatim.
//   - FLIP_NOW set to garbage -> falls back to the real clock, never panics
//     or errors: the seam must never be the reason a production run dies.
func TestNowHonorsFlipNow(t *testing.T) {
	t.Run("unset uses real clock", func(t *testing.T) {
		os.Unsetenv("FLIP_NOW")
		before := realNow()
		got := Now()
		after := realNow()
		if got < before || got > after {
			t.Errorf("Now() = %v, want within [%v, %v]", got, before, after)
		}
	})

	t.Run("valid override wins verbatim", func(t *testing.T) {
		t.Setenv("FLIP_NOW", "1700000000.5")
		got := Now()
		if got != 1700000000.5 {
			t.Errorf("Now() = %v, want 1700000000.5", got)
		}
	})

	t.Run("integer-looking override parses fine", func(t *testing.T) {
		t.Setenv("FLIP_NOW", "1700000000")
		got := Now()
		if got != 1700000000.0 {
			t.Errorf("Now() = %v, want 1700000000.0", got)
		}
	})

	t.Run("file override advances without restarting", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "now")
		if err := os.WriteFile(path, []byte("1700000000\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("FLIP_NOW", "@"+path)
		if got := Now(); got != 1700000000 {
			t.Errorf("initial file clock = %v", got)
		}
		if err := os.WriteFile(path, []byte("1700000601"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := Now(); got != 1700000601 {
			t.Errorf("advanced file clock = %v", got)
		}
	})

	t.Run("malformed override falls back to real clock", func(t *testing.T) {
		t.Setenv("FLIP_NOW", "not-a-number")
		before := realNow()
		got := Now()
		after := realNow()
		if got < before || got > after {
			t.Errorf("Now() with malformed FLIP_NOW = %v, want within [%v, %v] (real clock fallback)", got, before, after)
		}
	})

	t.Run("empty override treated as unset", func(t *testing.T) {
		t.Setenv("FLIP_NOW", "")
		before := realNow()
		got := Now()
		after := realNow()
		if got < before || got > after {
			t.Errorf("Now() with empty FLIP_NOW = %v, want within [%v, %v] (real clock fallback)", got, before, after)
		}
	})

	os.Unsetenv("FLIP_NOW")
}

// TestRealNowIsUnixSeconds sanity-checks realNow's scale (seconds, not
// milliseconds/nanoseconds) against time.Now(), since Now()'s whole
// contract downstream (5-minute bucket alignment, staleness gates) depends
// on the units matching flip.clock.now()'s float unix seconds.
func TestRealNowIsUnixSeconds(t *testing.T) {
	want := float64(time.Now().Unix())
	got := realNow()
	if diff := got - want; diff < -2 || diff > 2 {
		t.Errorf("realNow() = %v, want close to time.Now().Unix() = %v", got, want)
	}
}
