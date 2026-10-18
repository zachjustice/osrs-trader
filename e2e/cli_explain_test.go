package e2e

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// explainJSON mirrors the `explain --json` contract exactly (the plan's
// "### CLI" case table / explain.go's `evaluationToJSON`).
type explainCheck struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail"`
}

type explainJSON struct {
	Context struct {
		UserID      string `json:"user_id"`
		CharacterID string `json:"character_id"`
		Membership  string `json:"membership"`
		F2PWorld    bool   `json:"f2p_world"`
		UsableSlots int    `json:"usable_slots"`
		Saved       *struct {
			RecommendationID int64          `json:"recommendation_id"`
			Membership       string         `json:"membership"`
			F2PWorld         bool           `json:"f2p_world"`
			UsableSlots      int            `json:"usable_slots"`
			AccessDecision   map[string]any `json:"access_decision"`
		} `json:"saved_character_context"`
	} `json:"context"`
	Item struct {
		ID      int    `json:"id"`
		Name    string `json:"name"`
		Limit   int    `json:"limit"`
		Members bool   `json:"members"`
	} `json:"item"`
	Checks   []explainCheck  `json:"checks"`
	Rejected *string         `json:"rejected"`
	Best     json.RawMessage `json:"best"`
}

func defaultExplainArgs(t *testing.T, w *harness.Workdir, item string) []string {
	t.Helper()
	db := harness.OpenJournalDB(t, w.JournalPath())
	harness.SeedAccountRow(t, db, harness.DefaultOwnerID)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	w.SeedCharacter(t, harness.DefaultOwnerID)
	return []string{"explain", item, "--user", harness.DefaultOwnerID,
		"--gold", "50000000", "--slots", "8", "--members", "--f2p-world=false"}
}

func TestExplainSelectsCharacterAndShowsContext(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, harness.Config{})
	db := harness.OpenJournalDB(t, w.JournalPath())
	harness.SeedAccountRow(t, db, harness.DefaultOwnerID)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	missingUser := w.RunRaw(t, "", marketFixtureNow, "explain", "554", "--json", "--gold", "100000", "--slots", "3", "--no-members", "--f2p-world=false")
	if missingUser.ExitCode == 0 || !strings.Contains(missingUser.Stderr, "--user") {
		t.Fatalf("missing Account = %+v", missingUser)
	}
	zero := w.RunRaw(t, "", marketFixtureNow, "explain", "554", "--user", harness.DefaultOwnerID, "--gold", "100000", "--slots", "3", "--no-members", "--f2p-world=false")
	if zero.ExitCode == 0 || !strings.Contains(zero.Stderr, "Connect one through RuneLite") {
		t.Fatalf("zero Characters = %+v", zero)
	}
	main := w.SeedCharacter(t, harness.DefaultOwnerID)
	args := []string{"explain", "554", "--user", harness.DefaultOwnerID, "--json", "--gold", "100000", "--slots", "3", "--no-members", "--f2p-world=false"}
	one := w.MustRun(t, fw.BaseURL(), marketFixtureNow, args...)
	var out explainJSON
	if err := json.Unmarshal([]byte(one.Stdout), &out); err != nil {
		t.Fatal(err)
	}
	if out.Context.UserID != harness.DefaultOwnerID || out.Context.CharacterID != main {
		t.Fatalf("selected context = %+v", out.Context)
	}
	if out.Context.Membership != "f2p" || out.Context.UsableSlots != 3 || out.Context.F2PWorld {
		t.Fatalf("live Character context = %+v", out.Context)
	}
	w.SeedRecommendations(t, []harness.Recommendation{{RecommendationID: 42, CreatedAtMs: 1_700_000_000_000,
		ConfigJSON: map[string]any{"personal_context": map[string]any{"membership": "member", "f2p_world": true, "usable_slots": 8}, "access_decision": map[string]any{"state": "free"}}}})
	saved := w.MustRun(t, fw.BaseURL(), marketFixtureNow, append(args, "--recommendation-id", "42")...)
	if err := json.Unmarshal([]byte(saved.Stdout), &out); err != nil {
		t.Fatal(err)
	}
	if out.Context.Saved == nil || out.Context.Saved.Membership != "member" || !out.Context.Saved.F2PWorld || out.Context.Saved.UsableSlots != 8 {
		t.Fatalf("saved Recommendation context = %+v", out.Context.Saved)
	}
	if out.Context.Saved.AccessDecision["state"] != "free" {
		t.Fatalf("saved access decision = %+v, want free", out.Context.Saved.AccessDecision)
	}
	db = harness.OpenJournalDB(t, w.JournalPath())
	const alt = "11111111-1111-4111-8111-111111111111"
	if _, err := db.Exec(`INSERT INTO characters (character_id, user_id, account_hash, display_name, membership, linked_at_ms)
		VALUES (?, ?, 2, 'Alt Trader', 'unknown', 2)`, alt, harness.DefaultOwnerID); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	many := w.RunRaw(t, "", marketFixtureNow, args...)
	if many.ExitCode == 0 || !strings.Contains(many.Stderr, "--character") ||
		!strings.Contains(many.Stderr, main) || !strings.Contains(many.Stderr, alt) {
		t.Fatalf("several Characters = %+v", many)
	}
	selected := w.MustRun(t, fw.BaseURL(), marketFixtureNow, append(args, "--character", alt)...)
	if err := json.Unmarshal([]byte(selected.Stdout), &out); err != nil {
		t.Fatal(err)
	}
	if out.Context.UserID != harness.DefaultOwnerID || out.Context.CharacterID != alt {
		t.Fatalf("selected context = %+v", out.Context)
	}
	prose := w.MustRun(t, fw.BaseURL(), marketFixtureNow, "explain", "554", "--user", harness.DefaultOwnerID, "--character", alt,
		"--gold", "100000", "--slots", "3", "--no-members", "--f2p-world=false")
	if !strings.Contains(prose.Stdout, "Account: "+harness.DefaultOwnerID+"  Character: "+alt) {
		t.Fatalf("prose context missing: %s", prose.Stdout)
	}
}

func TestExplainRequiresExplicitLiveInputs(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	for _, args := range [][]string{
		{"explain", "554", "--user", harness.DefaultOwnerID, "--slots", "3", "--no-members", "--f2p-world=false"},
		{"explain", "554", "--user", harness.DefaultOwnerID, "--gold", "100000", "--no-members", "--f2p-world=false"},
		{"explain", "554", "--user", harness.DefaultOwnerID, "--gold", "100000", "--slots", "3", "--f2p-world=false"},
		{"explain", "554", "--user", harness.DefaultOwnerID, "--gold", "100000", "--slots", "3", "--no-members"},
	} {
		result := w.RunRaw(t, "", marketFixtureNow, args...)
		if result.ExitCode == 0 || !strings.Contains(result.Stderr, "live trading inputs require") {
			t.Fatalf("%v = %+v, want missing live inputs refusal", args, result)
		}
	}
}

// TestExplainByIDAndByNameAgree: `explain` looks an item up by exact id or
// by case-insensitive name (pipeline.go's `evaluateItem`:
// `strconv.FormatInt(m.ID, 10) == itemKey || strings.EqualFold(m.Name,
// itemKey)`) and both paths run
// the SAME evaluate() call -- so the two lookups on the same item must
// produce byte-identical JSON, not just "close" values, since they're
// literally the same computation reached two ways. Both sides of the
// comparison get lower()'d before comparing, so a lowercase input already
// exercises that path in full; a mixed-case input would take the identical
// code path and isn't asserted separately.
func TestExplainByIDAndByNameAgree(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, harness.Config{})

	byID := w.MustRun(t, fw.BaseURL(), marketFixtureNow, append(defaultExplainArgs(t, w, "554"), "--json")...)
	byName := w.MustRun(t, fw.BaseURL(), marketFixtureNow, append(defaultExplainArgs(t, w, "fire rune"), "--json")...) // lowercase, case-insensitive

	if byID.Stdout != byName.Stdout {
		t.Errorf("explain by id vs by lowercase name disagree:\nby id:   %s\nby name: %s", byID.Stdout, byName.Stdout)
	}
}

// TestExplainCheckOrder: the check names and their ORDER must match
// Evaluate()'s own declarative check table (internal/evaluate's `Evaluate`
// function in quote.go, the sequence of `checks = append(checks, Check{...})`
// calls) -- `flip explain`'s whole
// value is showing the operator the audit trail in the order the checks
// actually ran, and `rejected` is defined as the FIRST failing check in
// that sequence, so a reordering here would silently change what
// "rejected at X" means for items that fail more than one check.
//
// `expected_fill` sits between `min_qty` and `min_profit`: an order the
// market will not supply is a thinner-market failure than an unprofitable
// one, and naming it first is what tells the operator which problem they
// actually have (plans/done/2026_08_26-order-size-time.md, phase 3).
//
// Fire rune (id 554) at the default config fails `min_profit` because its
// cycle profit does not clear the 50,000 default floor. The fixture still
// supplies /latest data, but those prices are informational and do not add
// another rejection check.
func TestExplainCheckOrder(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, harness.Config{})

	res := w.MustRun(t, fw.BaseURL(), marketFixtureNow, append(defaultExplainArgs(t, w, "554"), "--json")...)
	var ev explainJSON
	if err := json.Unmarshal([]byte(res.Stdout), &ev); err != nil {
		t.Fatalf("parse explain --json: %v\nstdout: %s", err, res.Stdout)
	}

	wantOrder := []string{
		"coverage", "staleness", "volume_concentration",
		"mean_reversion", "half_life",
		"positive_net", "liquidity", "min_qty", "expected_fill", "min_profit", "drift_guard",
	}
	if len(ev.Checks) != len(wantOrder) {
		t.Fatalf("expected %d checks, got %d: %+v", len(wantOrder), len(ev.Checks), ev.Checks)
	}
	for i, name := range wantOrder {
		if ev.Checks[i].Name != name {
			t.Errorf("check %d: got %q, want %q (full order: %v)", i, ev.Checks[i].Name, name, checkNames(ev.Checks))
		}
	}

	if ev.Rejected == nil {
		t.Fatal("expected Fire rune to be rejected at the default config")
	}
	if *ev.Rejected != "min_profit" {
		t.Errorf("rejected: got %q, want %q (the first failing check in evaluate()'s order)", *ev.Rejected, "min_profit")
	}
}

// TestExplainThresholds pins the evaluate() constants that TestExplainCheckOrder
// leaves totally unpinned (review Change 2). Six of evaluate()'s eleven checks
// -- coverage, staleness, volume_concentration, liquidity, min_qty, half_life
// -- fail on ZERO items across the whole 52-item fixture, so nothing in this
// suite currently notices if their thresholds move: MinCoverage could go
// 0.10 -> 0.5, MaxStalenessMin 60 -> 30, MaxBucketVolumeFrac 0.30 -> 0.05
// (internal/evaluate's constants.go, whose doc comments flag these as
// "frozen at a value that differs from what config.Default() would
// suggest" -- see evaluate.go's package doc -- the ones a reimplementer is
// most likely to copy wrong from the obvious config default) and the whole
// suite would still pass.
//
// `explain --json`'s `detail` strings literally embed three of these six
// thresholds verbatim: coverage's "(min 0.1)" is MIN_COVERAGE, staleness's
// "(max 60m)" is MAX_STALENESS_MIN, liquidity's "(min 1.0)" is
// MIN_FILLABLE_FLOW. Those three are asserted as threshold substrings below,
// which directly falsifies a wrong constant. The other three -- volume_
// concentration, min_qty, half_life -- do NOT embed a threshold constant in
// their detail text at all (volume_concentration and min_qty show only the
// measured value, not MAX_BUCKET_VOLUME_FRAC or the implicit qty>=1 floor;
// half_life compares against cfg.sell_window_hours, an operator config value
// rather than a code constant, and the fixture's runes have half-lives of
// minutes against the suite tier's 4h sell window, nowhere near that
// boundary). For those
// three this test pins the exact detail string instead -- still falsifiable
// against a reimplementation that computes max_frac, qty, or the OU half-life
// wrong, just not against a moved threshold constant specifically. Item 554
// (Fire rune) is the same item TestExplainCheckOrder already pins, at the
// same default config.
func TestExplainThresholds(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, harness.Config{})

	res := w.MustRun(t, fw.BaseURL(), marketFixtureNow, append(defaultExplainArgs(t, w, "554"), "--json")...)
	var ev explainJSON
	if err := json.Unmarshal([]byte(res.Stdout), &ev); err != nil {
		t.Fatalf("parse explain --json: %v\nstdout: %s", err, res.Stdout)
	}
	byName := map[string]explainCheck{}
	for _, c := range ev.Checks {
		byName[c.Name] = c
	}

	// Threshold substrings verbatim in the detail text -- directly falsifies
	// the underlying code constant.
	wantSubstr := map[string]string{
		"coverage":  "(min 0.1)",
		"staleness": "(max 60m)",
		"liquidity": "(min 1.0)",
	}
	for name, substr := range wantSubstr {
		c, ok := byName[name]
		if !ok {
			t.Fatalf("check %q missing from explain output: %+v", name, ev.Checks)
		}
		if !contains(c.Detail, substr) {
			t.Errorf("check %q detail %q: expected to contain threshold substring %q", name, c.Detail, substr)
		}
	}

	// Exact detail strings for the three checks with no threshold text at
	// all -- still pins the measured value against a wrong computation.
	wantExact := map[string]string{
		"volume_concentration": "max bucket = 2% of window volume",
		"min_qty":              "qty=49355",
		"half_life":            "0.21h vs sell window 4.0h",
	}
	for name, want := range wantExact {
		c, ok := byName[name]
		if !ok {
			t.Fatalf("check %q missing from explain output: %+v", name, ev.Checks)
		}
		if c.Detail != want {
			t.Errorf("check %q detail: got %q, want %q", name, c.Detail, want)
		}
	}

	// All six are asserted `passed: true` above via TestExplainCheckOrder's
	// wantOrder + this test's presence checks; explicitly re-assert here too
	// so a future reordering of wantSubstr/wantExact can't silently drop the
	// passed-ness signal.
	for _, name := range []string{"coverage", "staleness", "volume_concentration", "liquidity", "min_qty", "half_life"} {
		if !byName[name].Passed {
			t.Errorf("check %q: expected passed=true at item 554/default config, got false (detail: %q)", name, byName[name].Detail)
		}
	}
}

func checkNames(cs []explainCheck) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.Name
	}
	return out
}

// TestExplainCheckOrder above already covers "a rejected item exits 0":
// same item (554), same default config, `MustRun` asserts exit 0, and it
// separately asserts `Rejected != nil`.

// TestExplainUnknownItemExitsOne: an item that isn't in /mapping (by id or
// name) must exit 1, with NOTHING on stdout in --json mode -- explain.go's
// `newExplainCmd` deliberately prints no JSON at all on a not-found (a caller
// parsing JSON must never have to distinguish "empty object" from "not
// found" by content; only the exit code signals it).
func TestExplainUnknownItemExitsOne(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, harness.Config{})

	res := w.Run(t, fw.BaseURL(), marketFixtureNow, append(defaultExplainArgs(t, w, "NoSuchItemAtAll12345"), "--json")...)
	if res.ExitCode != 1 {
		t.Errorf("expected exit 1 for an unknown item, got %d", res.ExitCode)
	}
	if res.Stdout != "" {
		t.Errorf("expected NO stdout at all for an unknown item in --json mode, got: %q", res.Stdout)
	}

	resProse := w.Run(t, fw.BaseURL(), marketFixtureNow, defaultExplainArgs(t, w, "NoSuchItemAtAll12345")...)
	if resProse.ExitCode != 1 {
		t.Errorf("expected exit 1 (prose mode) for an unknown item, got %d", resProse.ExitCode)
	}
}

// withinEps is the local float comparison this file's slot-cost
// reproduction uses; harness.ApproxEqual reports, this one branches.
func withinEps(a, b, eps float64) bool { return math.Abs(a-b) <= eps }

// explainBest mirrors `explain --json`'s "best" object, the per-item slot
// arithmetic in particular.
type explainBest struct {
	SlotHours float64  `json:"slot_hours"`
	BuyWaitH  *float64 `json:"buy_wait_h"`
	FillH     *float64 `json:"fill_h"`
	HoldH     *float64 `json:"hold_h"`
	SellH     *float64 `json:"sell_h"`
	PBuy      struct {
		LCB float64 `json:"lcb"`
	} `json:"p_buy"`
	PSell struct {
		LCB float64 `json:"lcb"`
	} `json:"p_sell"`
}

// TestExplainSlotHoursIsPerItem pins the slot-cost contract from OUTSIDE
// the binary: `slot_hours` must be reproducible from the same JSON's own
// published fields, one term per leg --
//
//	p_buy.lcb*fill_h  + (1-p_buy.lcb)*horizon_hours +
//	p_sell.lcb*hold_h + (1-p_sell.lcb)*sell_window_hours
//
// with a null fill_h/hold_h meaning "that leg is charged its full window".
// This is the check that would have failed under the old model, where the
// buy term was the constant horizon/2 for every item regardless of how
// fast it actually fills -- so it also asserts that two items with very
// different speeds (Water rune, a 5-minute commodity; Dragon claws, a
// multi-hour big-ticket item) do NOT get charged the same buy-leg time.
//
// The buy term reads `fill_h`, the time to fill the WHOLE order, not
// `buy_wait_h`, the time to its first unit. Both are published and the
// distinction is the point: an order sized against a window of flow holds
// its slot long after the first trade at its price, and charging the first
// touch understated the realized buy leg by 1.6x overall and 3.0x on large
// orders (plans/done/2026_08_26-order-size-time.md). The assertion below that fill_h is at
// least buy_wait_h is what keeps the two from being quietly swapped back.
func TestExplainSlotHoursIsPerItem(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	// harness.SuiteTradeHorizonMinutes (480) = 4h buy / 4h sell -- a tier
	// covers BOTH legs and splits 50/50, so the suite's windows are equal
	// now (plans/done/2026_08_29-trade-horizon-tiers.md).
	w.WriteConfig(t, harness.Config{})
	const horizonH, sellWindowH = 4.0, 4.0

	buyLegOf := func(t *testing.T, item string) (float64, explainBest) {
		t.Helper()
		res := w.MustRun(t, fw.BaseURL(), marketFixtureNow, append(defaultExplainArgs(t, w, item), "--json")...)
		var out struct {
			Best *explainBest `json:"best"`
		}
		if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
			t.Fatalf("%s: parse explain json: %v\n%s", item, err, res.Stdout)
		}
		if out.Best == nil {
			t.Fatalf("%s: expected a priced best quote, got null", item)
		}
		b := *out.Best
		if b.BuyWaitH == nil {
			t.Fatalf("%s: expected a per-item buy_wait_h, got null", item)
		}
		if *b.BuyWaitH <= 0 || *b.BuyWaitH > horizonH {
			t.Errorf("%s: buy_wait_h %v outside (0, %v] -- a wait is measured inside the buy window",
				item, *b.BuyWaitH, horizonH)
		}
		if b.FillH == nil {
			t.Fatalf("%s: expected a per-item fill_h, got null", item)
		}
		if *b.FillH <= 0 || *b.FillH > horizonH {
			t.Errorf("%s: fill_h %v outside (0, %v] -- a fill is measured inside the buy window",
				item, *b.FillH, horizonH)
		}
		if *b.FillH < *b.BuyWaitH {
			t.Errorf("%s: fill_h %v is below buy_wait_h %v -- the whole order cannot finish before its first unit trades",
				item, *b.FillH, *b.BuyWaitH)
		}
		if b.SellH != nil && b.HoldH != nil && *b.SellH < *b.HoldH {
			t.Errorf("%s: sell_h %v is below hold_h %v -- the whole position cannot clear before its first unit sells",
				item, *b.SellH, *b.HoldH)
		}
		buyLeg := b.PBuy.LCB*(*b.FillH) + (1-b.PBuy.LCB)*horizonH
		// The BUY leg is built from fill_h, the time to fill the whole
		// order. The SELL leg is deliberately built from hold_h, the time to
		// the first sell trade, and NOT from the published sell_h -- the
		// whole-position sell time is measured and reported but not charged
		// (evaluate.Quote.sellLegHours, plans/done/2026_08_26-sell-leg-fill-log.md). If that
		// decision is ever revisited this line is one of the places that has
		// to change, which is why the asymmetry is spelled out rather than
		// left to look like an oversight.
		hold := sellWindowH
		if b.HoldH != nil {
			hold = *b.HoldH
		}
		sellLeg := b.PSell.LCB*hold + (1-b.PSell.LCB)*sellWindowH
		if got, want := b.SlotHours, buyLeg+sellLeg; !withinEps(got, want, 1e-6) {
			t.Errorf("%s: slot_hours %v does not reproduce from its own published legs (%v buy + %v sell = %v)",
				item, got, buyLeg, sellLeg, want)
		}
		return buyLeg, b
	}

	fastLeg, fast := buyLegOf(t, "555")   // Water rune
	slowLeg, slow := buyLegOf(t, "13652") // Dragon claws
	if withinEps(fastLeg, slowLeg, 1e-9) {
		t.Errorf("Water rune and Dragon claws were charged the same buy-leg slot time (%v) -- "+
			"slot cost must be per item, not a flat horizon/2", fastLeg)
	}
	if fastLeg >= slowLeg {
		t.Errorf("expected the fast commodity to be charged less buy-leg slot time than the big-ticket item: "+
			"Water rune %v (fill %v, p_buy_lcb %v) vs Dragon claws %v (fill %v, p_buy_lcb %v)",
			fastLeg, *fast.FillH, fast.PBuy.LCB, slowLeg, *slow.FillH, slow.PBuy.LCB)
	}
}
