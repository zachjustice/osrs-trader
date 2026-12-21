package e2e

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// A deployment without a config.yaml, like production, advises every Account
// at internal/config's shipped defaults: the 480-minute tier, a 5,000 gp
// profit floor, a 1% margin floor and the 1-gp-queue blacklist. The fixture's
// Water and Earth runes are offered under the suite's empty blacklist, so the
// default one must keep them out.
func TestWebWithoutConfigServesTheShippedDefaults(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	if err := os.Remove(w.Path("config.yaml")); err != nil {
		t.Fatal(err)
	}
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := startRecommendationsWeb(t, w, fw.BaseURL())
	a := loginFollowing(t, proc, recEmailA)

	got := waitForSnapshot(t, a, proc.BaseURL, `{"active_offers":[],"gold":1000000000,"slots":8}`)
	if got.HorizonMinutes != 480 {
		t.Errorf("horizon_minutes = %d, want the default 480", got.HorizonMinutes)
	}
	if ids := got.ids(); len(ids) == 0 || slices.Contains(ids, recWater) || slices.Contains(ids, recEarth) {
		t.Errorf("items = %v, want advice without the blacklisted Water and Earth runes", ids)
	}

	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	var raw string
	if err := db.QueryRow(`SELECT config_json FROM recommendations WHERE recommendation_id = ?`, got.RecommendationID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var applied struct {
		DefaultTier      int     `json:"default_trade_horizon_minutes"`
		HorizonHours     float64 `json:"horizon_hours"`
		SellWindowHours  float64 `json:"sell_window_hours"`
		MinProfitPerSlot int64   `json:"min_profit_per_slot"`
		MinNetMargin     float64 `json:"min_net_margin"`
		BlacklistIDs     []int64 `json:"blacklist_ids"`
	}
	if err := json.Unmarshal([]byte(raw), &applied); err != nil {
		t.Fatal(err)
	}
	if applied.DefaultTier != 480 || applied.HorizonHours != 4 || applied.SellWindowHours != 4 ||
		applied.MinProfitPerSlot != 5_000 || applied.MinNetMargin != 0.01 {
		t.Errorf("applied config = %+v, want tier 480 (4h/4h), floor 5,000, margin 0.01", applied)
	}
	if want := []int64{314, 554, 555, 556, 557, 558, 13190, 27616}; !slices.Equal(applied.BlacklistIDs, want) {
		t.Errorf("applied blacklist = %v, want %v", applied.BlacklistIDs, want)
	}
}
