package conformance

import (
	"encoding/json"
	"testing"

	"github.com/zachjustice/osrs-trader/conformance/harness"
)

// explainJSON mirrors the `explain --json` contract exactly (the plan's
// "### CLI" case table / cli.py's `_evaluation_to_json`).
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
// by case-insensitive name (cli.py's `_evaluate_item`: `str(m["id"]) ==
// item_key or m["name"].lower() == item_key.lower()`) and both paths run
// the SAME evaluate() call -- so the two lookups on the same item must
// produce byte-identical JSON, not just "close" values, since they're
// literally the same computation reached two ways.
func TestExplainByIDAndByNameAgree(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, harness.Config{})

	byID := w.MustRun(t, fw.BaseURL(), runNow, "explain", "554", "--json")
	byName := w.MustRun(t, fw.BaseURL(), runNow, "explain", "fire rune", "--json") // lowercase, case-insensitive
	byNameMixed := w.MustRun(t, fw.BaseURL(), runNow, "explain", "FIRE RUNE", "--json")

	if byID.Stdout != byName.Stdout {
		t.Errorf("explain by id vs by lowercase name disagree:\nby id:   %s\nby name: %s", byID.Stdout, byName.Stdout)
	}
	if byID.Stdout != byNameMixed.Stdout {
		t.Errorf("explain by id vs by mixed-case name disagree:\nby id:    %s\nby name:  %s", byID.Stdout, byNameMixed.Stdout)
	}
}

// TestExplainCheckOrder: the check names and their ORDER must match
// evaluate()'s own declarative check table (flip/evaluate.py's `evaluate`
// function, the sequence of `add(...)` calls) -- `flip explain`'s whole
// value is showing the operator the audit trail in the order the checks
// actually ran, and `rejected` is defined as the FIRST failing check in
// that sequence, so a reordering here would silently change what
// "rejected at X" means for items that fail more than one check.
//
// Fire rune (id 554) at the default config fails both `min_profit` (its
// cycle profit doesn't clear the 50,000 default floor) and `divergence`
// (the fixture's canned /latest sits right at its Q95 band edge) --
// verified once against the real Python implementation and pinned here, so
// this item exercises the full check list AND proves `rejected` picks the
// first failure (min_profit), not the last (divergence).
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

func checkNames(cs []explainCheck) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.Name
	}
	return out
}

// TestExplainRejectedItemExitsZero: a rejected item is a normal, informative
// result -- not a CLI failure -- so `explain` must still exit 0 even though
// the item never clears every filter.
func TestExplainRejectedItemExitsZero(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, harness.Config{}) // default min_profit_per_slot rejects 554

	res := w.Run(t, fw.BaseURL(), runNow, "explain", "554", "--json")
	if res.ExitCode != 0 {
		t.Fatalf("expected exit 0 for a rejected-but-found item, got %d\nstderr:%s", res.ExitCode, res.Stderr)
	}
	var ev explainJSON
	if err := json.Unmarshal([]byte(res.Stdout), &ev); err != nil {
		t.Fatalf("parse explain --json: %v", err)
	}
	if ev.Rejected == nil {
		t.Fatal("test setup: expected this item to be rejected at the default config")
	}
}

// TestExplainUnknownItemExitsOne: an item that isn't in /mapping (by id or
// name) must exit 1, with NOTHING on stdout in --json mode -- cli.py's
// `explain` deliberately prints no JSON at all on a not-found (a caller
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
