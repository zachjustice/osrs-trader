package e2e

import (
	"fmt"
	"strconv"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// defaultHorizonQuery is the `horizon` query string every /api/quote call in
// this suite carries. The parameter is REQUIRED there -- a quote priced
// under a window the caller did not ask for is indistinguishable from a
// correct one at the call site -- so an absent value is a 422, not a
// default (plans/done/2026_08_29-trade-horizon-tiers.md, section 5). It names the same tier
// harness.SuiteTradeHorizonMinutes writes into every test's config.yaml.
var defaultHorizonQuery = "?horizon=" + strconv.Itoa(harness.SuiteTradeHorizonMinutes)

// tierConfigYAML is a permissive two-tier config: a short tier and a long
// one, far enough apart that the two shortlists cannot coincide by accident.
const tierConfigYAML = "min_profit_per_slot: 0\nmin_net_margin: 0\nn_slots: 100\n" +
	"trade_horizon_minutes:\n  - 60\n  - 480\ndefault_trade_horizon_minutes: 480\n"

// startTierServer boots a `flip web` over the two-tier config above with a
// seeded market.db, and waits for the scheduler's first tick to publish.
func startTierServer(t *testing.T) *harness.Server {
	t.Helper()
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteRawConfig(t, tierConfigYAML)
	w.SeedMarket(t, harness.LoadMarketJSONL(t, "testdata/market/five_minute.jsonl"))
	srv := w.StartServer(t, fw.BaseURL(), 1787273002.0, "--plugin-file", w.Path("no-such-plugin.json"))
	waitForRecommendationItems(t, srv, 100_000_000, 1)
	return srv
}

// recsFor fetches /api/recommendations with an optional raw horizon query
// fragment (pass "" for the absent case) and returns status + decoded body.
func recsFor(t *testing.T, srv *harness.Server, horizon string) (int, map[string]any) {
	t.Helper()
	q := fmt.Sprintf("/api/recommendations?gold=%d", 100_000_000)
	if horizon != "" {
		q += "&horizon=" + horizon
	}
	status, body, err := srv.GetJSON(q)
	if err != nil {
		t.Fatalf("GET %s: %v", q, err)
	}
	if status != 200 {
		return status, nil
	}
	return status, decodeJSON[map[string]any](t, body)
}

func itemIDsOf(t *testing.T, resp map[string]any) []int64 {
	t.Helper()
	raw, _ := resp["items"].([]any)
	out := make([]int64, 0, len(raw))
	for _, it := range raw {
		m := it.(map[string]any)
		id, _ := m["item_id"].(float64)
		out = append(out, int64(id))
	}
	return out
}

// TestRecommendationsHorizonSelectsATier is the core tier assertion on the
// read path: one scheduler tick scores every configured tier off one market
// fetch, and `?horizon=` picks WHICH of those scored sets the caller gets.
// A 1h round trip and an 8h round trip are different trades, so their
// shortlists must differ -- if they came back identical the parameter would
// be decorative and every caller would be silently served one window.
func TestRecommendationsHorizonSelectsATier(t *testing.T) {
	srv := startTierServer(t)

	statusShort, short := recsFor(t, srv, "60")
	if statusShort != 200 {
		t.Fatalf("horizon=60: status %d", statusShort)
	}
	statusLong, long := recsFor(t, srv, "480")
	if statusLong != 200 {
		t.Fatalf("horizon=480: status %d", statusLong)
	}

	shortIDs, longIDs := itemIDsOf(t, short), itemIDsOf(t, long)
	if len(longIDs) == 0 {
		t.Fatal("expected the 480-minute tier to recommend something")
	}
	if fmt.Sprint(shortIDs) == fmt.Sprint(longIDs) {
		t.Errorf("the 60- and 480-minute tiers returned the SAME shortlist (%v); "+
			"a tier that changes both windows by 8x must change what is worth trading", shortIDs)
	}

	// Each tier is journaled under its own run_id, so the two responses must
	// also name different scored runs.
	if short["run_id"] == long["run_id"] {
		t.Errorf("both tiers reported run_id %v; each tier's scored set gets its own runs row",
			short["run_id"])
	}
}

// TestRecommendationsHorizonAbsentServesDefaultTier: the parameter is
// OPTIONAL here (unlike /api/quote) because the plugin's no-param case is a
// legitimate "whatever you normally recommend", and the default tier is a
// deliberate operator choice rather than a guess.
func TestRecommendationsHorizonAbsentServesDefaultTier(t *testing.T) {
	srv := startTierServer(t)

	statusAbsent, absent := recsFor(t, srv, "")
	if statusAbsent != 200 {
		t.Fatalf("no horizon: status %d", statusAbsent)
	}
	_, explicit := recsFor(t, srv, "480") // the config's default_trade_horizon_minutes

	if got, want := fmt.Sprint(itemIDsOf(t, absent)), fmt.Sprint(itemIDsOf(t, explicit)); got != want {
		t.Errorf("absent horizon served %v, want the default tier's %v", got, want)
	}
	if absent["run_id"] != explicit["run_id"] {
		t.Errorf("absent horizon reported run_id %v, want the default tier's %v",
			absent["run_id"], explicit["run_id"])
	}
}

// TestHorizonUnconfiguredValueIs422 pins the never-guess rule on BOTH
// endpoints. 90 minutes is a perfectly sensible-looking value that this
// config does not list; the server must say so rather than snap to the
// nearest tier, because a caller cannot tell a silently re-priced answer
// from a correct one.
func TestHorizonUnconfiguredValueIs422(t *testing.T) {
	srv := startTierServer(t)

	if status, _ := recsFor(t, srv, "90"); status != 422 {
		t.Errorf("/api/recommendations?horizon=90: status = %d, want 422", status)
	}
	status, body, err := srv.GetJSON("/api/quote/561?horizon=90")
	if err != nil {
		t.Fatalf("GET /api/quote/561?horizon=90: %v", err)
	}
	if status != 422 {
		t.Errorf("/api/quote?horizon=90: status = %d, want 422 (body %s)", status, body)
	}
	detail := decodeJSON[map[string]any](t, body)["detail"]
	for _, tier := range []string{"60", "480"} {
		if !contains(fmt.Sprint(detail), tier) {
			t.Errorf("the 422 detail must list the CONFIGURED tiers so drift is visible; got %q", detail)
		}
	}

	// A non-numeric value is the same failure, not a 500.
	if status, _ := recsFor(t, srv, "soon"); status != 422 {
		t.Errorf("/api/recommendations?horizon=soon: status = %d, want 422", status)
	}
}

// TestQuoteHorizonRequired: absent is a 422 on /api/quote, where a
// mispriced quote is invisible to the caller.
func TestQuoteHorizonRequired(t *testing.T) {
	srv := startTierServer(t)

	status, body, err := srv.GetJSON("/api/quote/561")
	if err != nil {
		t.Fatalf("GET /api/quote/561: %v", err)
	}
	if status != 422 {
		t.Fatalf("/api/quote with no horizon: status = %d, want 422 (body %s)", status, body)
	}

	// ...and a configured tier is served normally.
	status, body, err = srv.GetJSON("/api/quote/561?horizon=60")
	if err != nil {
		t.Fatalf("GET /api/quote/561?horizon=60: %v", err)
	}
	if status != 200 {
		t.Fatalf("/api/quote?horizon=60: status = %d, want 200 (body %s)", status, body)
	}
	got := decodeJSON[map[string]any](t, body)
	if got["item_id"] != float64(561) {
		t.Errorf("item_id = %v, want 561", got["item_id"])
	}
}
