package conformance

import (
	"encoding/json"
	"testing"

	"github.com/zachjustice/osrs-trader/conformance/harness"
)

// explainJSON mirrors the `explain --json` contract exactly (the plan's
// "### CLI" case table / explain.go's `evaluationToJSON`).
type explainCheck struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail"`
}

type explainJSON struct {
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
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, harness.Config{})

	byID := w.MustRun(t, fw.BaseURL(), runNow, "explain", "554", "--json")
	byName := w.MustRun(t, fw.BaseURL(), runNow, "explain", "fire rune", "--json") // lowercase, case-insensitive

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
// Fire rune (id 554) at the default config fails both `min_profit` (its
// cycle profit doesn't clear the 50,000 default floor) and `divergence`
// (the fixture's canned /latest sits right at its Q95 band edge) --
// verified once by hand and pinned here, so this item exercises the full
// check list AND proves `rejected` picks the first failure (min_profit),
// not the last (divergence).
func TestExplainCheckOrder(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, harness.Config{})

	res := w.MustRun(t, fw.BaseURL(), runNow, "explain", "554", "--json")
	var ev explainJSON
	if err := json.Unmarshal([]byte(res.Stdout), &ev); err != nil {
		t.Fatalf("parse explain --json: %v\nstdout: %s", err, res.Stdout)
	}

	wantOrder := []string{
		"coverage", "staleness", "volume_concentration",
		"mean_reversion", "half_life",
		"positive_net", "liquidity", "min_qty", "min_profit", "drift_guard", "divergence",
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
	// min_profit must come first among the failing checks in this item's
	// case (it fails both min_profit and divergence) -- `rejected` names the
	// FIRST failure in check order, not any failure.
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
// minutes against a 36h sell window, nowhere near that boundary). For those
// three this test pins the exact detail string instead -- still falsifiable
// against a reimplementation that computes max_frac, qty, or the OU half-life
// wrong, just not against a moved threshold constant specifically. Item 554
// (Fire rune) is the same item TestExplainCheckOrder already pins, at the
// same default config.
func TestExplainThresholds(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, harness.Config{})

	res := w.MustRun(t, fw.BaseURL(), runNow, "explain", "554", "--json")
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
		"min_qty":              "qty=5319",
		"half_life":            "0.21h vs sell window 36.0h",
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
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, harness.Config{})

	res := w.Run(t, fw.BaseURL(), runNow, "explain", "NoSuchItemAtAll12345", "--json")
	if res.ExitCode != 1 {
		t.Errorf("expected exit 1 for an unknown item, got %d", res.ExitCode)
	}
	if res.Stdout != "" {
		t.Errorf("expected NO stdout at all for an unknown item in --json mode, got: %q", res.Stdout)
	}

	resProse := w.Run(t, fw.BaseURL(), runNow, "explain", "NoSuchItemAtAll12345")
	if resProse.ExitCode != 1 {
		t.Errorf("expected exit 1 (prose mode) for an unknown item, got %d", resProse.ExitCode)
	}
}
