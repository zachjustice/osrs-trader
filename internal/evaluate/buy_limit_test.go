package evaluate

import "testing"

func TestRemainingBuyLimitAtSafeIntegerBoundary(t *testing.T) {
	const safe = int64(9_007_199_254_740_991)
	for _, tc := range []struct {
		limit, bought, want int64
	}{
		{safe, 0, safe},
		{safe, safe - 1, 1},
		{safe, safe, 0},
		{safe, safe + 1, 0},
		{5, safe, 0},
		{5, -1, 5},
		{0, 0, 0},
		{-1, 0, 0},
	} {
		if got := RemainingBuyLimit(tc.limit, tc.bought); got != tc.want {
			t.Errorf("RemainingBuyLimit(%d, %d) = %d, want %d", tc.limit, tc.bought, got, tc.want)
		}
	}
}
