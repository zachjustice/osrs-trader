package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

type backtestPersonalContext struct {
	Gold         int64 `json:"gold"`
	Slots        int   `json:"slots"`
	ActiveOffers []struct {
		ItemID int64 `json:"item_id"`
		IsBuy  bool  `json:"is_buy"`
	} `json:"active_offers"`
	Holdings []struct {
		ItemID int64 `json:"item_id"`
		Units  int64 `json:"units"`
	} `json:"holdings"`
	RecentBuys []struct {
		ItemID int64 `json:"item_id"`
		TS     int64 `json:"ts"`
		Units  int64 `json:"units"`
	} `json:"recent_buys"`
}

type backtestPersonalReport struct {
	Personal  *backtestPersonalContext `json:"personal_context"`
	Decisions []struct {
		TS        int64 `json:"ts"`
		Allocated int   `json:"allocated"`
		Items     []struct {
			ItemID           int64  `json:"item_id"`
			Evaluation       string `json:"evaluation"`
			Allocation       string `json:"allocation"`
			AllocationReason string `json:"allocation_reason"`
			Outcome          *struct {
				Qty int `json:"qty"`
			} `json:"outcome"`
		} `json:"items"`
	} `json:"decisions"`
	Trace []backtestJSONTrace `json:"Trace"`
}

// The clock fixture's first decision allocates Water rune, Fire rune and
// Mind rune, Mind rune's order at its whole 18,000 Buy limit. The context
// holds Water rune, has an Active Offer in Fire rune, and bought 8,000 Mind
// runes an hour before the first decision.
const (
	personalWaterRune = int64(555)
	personalFireRune  = int64(554)
	personalMindRune  = int64(558)
	personalContext   = `{"gold": 50000000, "slots": 7,
		"active_offers": [{"item_id": 554, "is_buy": false}],
		"holdings": [{"item_id": 555, "units": 100}],
		"recent_buys": [{"item_id": 558, "ts": 1787190300, "units": 8000}]}`
)

func writePersonalContext(t *testing.T, w *harness.Workdir, name, body string) string {
	t.Helper()
	path := w.Path(name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func decodePersonalReport(t *testing.T, stdout string) backtestPersonalReport {
	t.Helper()
	var got backtestPersonalReport
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("backtest --json: invalid JSON: %v\n%s", err, stdout)
	}
	return got
}

// TestBacktestPersonalContext: an initial Personal context is reported back
// in the JSON and text reports, its held item and Active Offer item get no
// Offer at any decision while the item is quoted, its recent buy shrinks
// the first order of that item to what the Buy limit still allows, and with
// no free Slot nothing is placed at all. Without one, the report states the
// configured gold and Slots it started from.
func TestBacktestPersonalContext(t *testing.T) {
	t.Parallel()
	w, fw := clockWorkdir(t)
	run := func(extra ...string) string {
		return w.MustRun(t, fw.BaseURL(), marketFixtureNow, append(append([]string{}, holdingsSchedule...), extra...)...).Stdout
	}
	firstOrder := func(r backtestPersonalReport, id int64) int {
		for _, row := range r.Decisions[0].Items {
			if row.ItemID == id && row.Allocation == "allocated" && row.Outcome != nil {
				return row.Outcome.Qty
			}
		}
		return 0
	}

	base := decodePersonalReport(t, run("--json", "--decisions"))
	if want := (backtestPersonalContext{Gold: 50_000_000, Slots: 8}); base.Personal == nil || base.Personal.Gold != want.Gold ||
		base.Personal.Slots != want.Slots || len(base.Personal.ActiveOffers)+len(base.Personal.Holdings)+len(base.Personal.RecentBuys) != 0 {
		t.Errorf("default personal_context = %+v, want the configured 50,000,000 gold and 8 Slots and nothing else", base.Personal)
	}
	for _, id := range []int64{personalWaterRune, personalFireRune} {
		if firstOrder(base, id) == 0 {
			t.Fatalf("item %d is not allocated at the first decision without a context, so the fixture proves nothing", id)
		}
	}
	if got := firstOrder(base, personalMindRune); got != 18_000 {
		t.Fatalf("Mind rune's first order is %d without a context, want its whole 18,000 limit", got)
	}

	path := writePersonalContext(t, w, "personal.json", personalContext)
	got := decodePersonalReport(t, run("--json", "--decisions", "--personal-context", path))
	var want backtestPersonalContext
	if err := json.Unmarshal([]byte(personalContext), &want); err != nil {
		t.Fatal(err)
	}
	if got.Personal == nil || !reflect.DeepEqual(*got.Personal, want) {
		t.Errorf("personal_context = %+v, want the file's %+v", got.Personal, want)
	}
	excluded := map[int64]string{personalWaterRune: "held_item", personalFireRune: "open_offer"}
	quoted := map[int64]int{}
	for _, d := range got.Decisions {
		for _, row := range d.Items {
			reason, ok := excluded[row.ItemID]
			if !ok || row.Evaluation != "quoted" {
				continue
			}
			quoted[row.ItemID]++
			if row.Allocation != "ineligible" || row.AllocationReason != reason {
				t.Errorf("decision %d item %d: allocation %q reason %q, want ineligible %s", d.TS, row.ItemID, row.Allocation, row.AllocationReason, reason)
			}
		}
	}
	if quoted[personalWaterRune] == 0 || quoted[personalFireRune] == 0 {
		t.Errorf("quoted decisions by item = %v, want both excluded items quoted at least once", quoted)
	}
	for _, tr := range got.Trace {
		if _, ok := excluded[tr.ItemID]; ok {
			t.Errorf("trace %+v: an Offer in an item the context excludes", tr)
		}
	}
	if got := firstOrder(got, personalMindRune); got != 18_000-8_000 {
		t.Errorf("Mind rune's first order is %d, want the 10,000 its Buy limit still allows", got)
	}

	full := writePersonalContext(t, w, "full.json", `{"gold": 50000000, "slots": 0,
		"active_offers": [{"item_id": 554, "is_buy": true}, {"item_id": 555, "is_buy": false}]}`)
	none := decodePersonalReport(t, run("--json", "--decisions", "--personal-context", full))
	if len(none.Trace) != 0 {
		t.Errorf("zero free Slots placed %d Offers", len(none.Trace))
	}
	for _, d := range none.Decisions {
		if d.Allocated != 0 {
			t.Errorf("decision %d allocated %d with zero free Slots", d.TS, d.Allocated)
		}
	}

	text := run("--decisions", "--personal-context", path)
	for _, want := range []string{
		"Personal context: gold 50,000,000   free slots: 7   active offers: 1   holdings: 1   recent buys: 1",
		"item=555 admission=admitted", "allocation=ineligible allocation_reason=held_item",
		"allocation=ineligible allocation_reason=open_offer",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text report lacks %q:\n%s", want, text)
		}
	}
}

// TestBacktestPersonalContextRejections: every malformed or misplaced
// context is a usage error that prints no report.
func TestBacktestPersonalContextRejections(t *testing.T) {
	t.Parallel()
	w, fw := clockWorkdir(t)
	schedule := []string{"--source", "db", "--decision-ts", "1787193900", "--cutoff-ts", clockCutoff}
	cases := []struct {
		name string
		body string
		args []string
		want string
	}{
		{"api source", `{"gold": 1, "slots": 1}`, nil, "--personal-context requires --source db"},
		{"no slots", `{"gold": 1}`, schedule, "gold and slots are required"},
		{"unknown field", `{"gold": 1, "slots": 1, "cash": 2}`, schedule, `unknown field "cash"`},
		{"too many slots", `{"gold": 1, "slots": 8, "active_offers": [{"item_id": 2, "is_buy": true}]}`, schedule,
			"must be between 0 and the Grand Exchange's 8 Slots"},
		{"recent buy after the first decision", `{"gold": 1, "slots": 1, "recent_buys": [{"item_id": 2, "ts": 1787193901, "units": 1}]}`,
			schedule, "recent buy of item 2 at 1787193901 is after the first decision 1787193900"},
	}
	for i, c := range cases {
		path := writePersonalContext(t, w, fmt.Sprintf("ctx%d.json", i), c.body)
		res := w.Run(t, fw.BaseURL(), marketFixtureNow, append(append([]string{"backtest"}, c.args...), "--personal-context", path)...)
		if res.ExitCode != 1 || !strings.Contains(res.Stderr, c.want) || backtestCyclesRe.MatchString(res.Stdout) {
			t.Errorf("%s: exit %d, want 1 with %q and no report\nstdout:%s\nstderr:%s", c.name, res.ExitCode, c.want, res.Stdout, res.Stderr)
		}
	}
	res := w.Run(t, fw.BaseURL(), marketFixtureNow, append(append([]string{"backtest"}, schedule...), "--personal-context", w.Path("missing.json"))...)
	if res.ExitCode != 1 || !strings.Contains(res.Stderr, "--personal-context:") {
		t.Errorf("missing file: exit %d, stderr %s", res.ExitCode, res.Stderr)
	}
}
