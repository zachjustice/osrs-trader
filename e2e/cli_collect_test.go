package e2e

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// statusJSON mirrors cmd/flip/collect.go's statusToJSON contract exactly
// (the plan's "### CLI" case table): {first_ts,last_ts,windows,
// windows_expected,coverage,rows,gaps_24h}.
type statusJSON struct {
	FirstTS         *int64  `json:"first_ts"`
	LastTS          *int64  `json:"last_ts"`
	Windows         int64   `json:"windows"`
	WindowsExpected int64   `json:"windows_expected"`
	Coverage        float64 `json:"coverage"`
	Rows            int64   `json:"rows"`
	Gaps24h         int64   `json:"gaps_24h"`
}

// TestCollectStatusEmptyDB: `collect --status --json` against a market.db
// that has never been written to must report windows:0 with first_ts/
// last_ts null, not error -- Store.DerivedCoverageSummary()'s
// documented empty-DB shape (internal/store). No network: --status never
// fetches.
func TestCollectStatusEmptyDB(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	res := w.MustRun(t, "", 0, "collect", "--status", "--json")

	var got statusJSON
	if err := json.Unmarshal([]byte(res.Stdout), &got); err != nil {
		t.Fatalf("parse --json output: %v\nstdout: %s", err, res.Stdout)
	}
	if got.FirstTS != nil || got.LastTS != nil {
		t.Errorf("empty DB: expected first_ts/last_ts null, got first=%v last=%v", got.FirstTS, got.LastTS)
	}
	if got.Windows != 0 {
		t.Errorf("empty DB: expected windows:0, got %d", got.Windows)
	}
}

// TestCollectStatusSeededDB: seeding testdata/market/five_minute.jsonl
// verbatim (73.8h of real captured 5m data, deliberately gap-y -- only
// buckets with an actual trade were captured) must produce the exact
// derived counts internal/store computes: window_count/expected_window_count/
// coverage/row_count/gaps_24h. These numbers were captured once against a
// known-good run (see the comment on ApproxEqual below) and are pinned
// here -- any change to DerivedCoverageSummary's arithmetic should
// show up as a diff here.
func TestCollectStatusSeededDB(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	rows := harness.LoadMarketJSONL(t, "testdata/market/five_minute.jsonl")
	w.SeedMarket(t, rows)

	// FLIP_NOW pinned to the fixture's capture instant (testdata/wiki/meta.json
	// captured_at) so gaps_24h (a fixed last-24h-from-now window) lands on the
	// same baselined numbers -- collect --status is otherwise
	// now-independent except for that window.
	res := w.MustRun(t, "", 1787273002, "collect", "--status", "--json")
	var got statusJSON
	if err := json.Unmarshal([]byte(res.Stdout), &got); err != nil {
		t.Fatalf("parse --json output: %v\nstdout: %s", err, res.Stdout)
	}
	if got.FirstTS == nil || *got.FirstTS != 1787006700 {
		t.Errorf("first_ts: got %v, want 1787006700 (fixture's earliest ts)", got.FirstTS)
	}
	if got.LastTS == nil || *got.LastTS != 1787272500 {
		t.Errorf("last_ts: got %v, want 1787272500 (fixture's latest ts)", got.LastTS)
	}
	if got.Rows != int64(len(rows)) {
		t.Errorf("rows: got %d, want %d (every seeded row, min_rows=1)", got.Rows, len(rows))
	}
	// window_count/coverage baselined at HEAD (see the comment atop this
	// file on re-baselining).
	if got.Windows != 730 {
		t.Errorf("windows: got %d, want 730 (baselined)", got.Windows)
	}
	if got.WindowsExpected != 887 {
		t.Errorf("windows_expected: got %d, want 887 ((last_ts-first_ts)/300 + 1)", got.WindowsExpected)
	}
	harness.ApproxEqual(t, got.Coverage, 730.0/887.0, 1e-6, "coverage")
	// gaps_24h: the fixture's last 24h (relative to FLIP_NOW=captured_at) is
	// fully collected in this dataset -- confirmed separately by the strict
	// test below returning exit 0.
	if got.Gaps24h != 0 {
		t.Errorf("gaps_24h: got %d, want 0 (last 24h fully covered in the fixture)", got.Gaps24h)
	}
}

// TestCollectStatusStrict: --strict turns "gaps in the last 24h" into a
// nonzero exit so a cron/CI caller can gate on freshness without parsing
// prose. The seeded fixture's last 24h (relative to its own capture instant)
// has no gaps -> exit 0; a DB truncated to only the OLDEST portion of the
// fixture has a gap right up to "now" -> exit 1.
func TestCollectStatusStrict(t *testing.T) {
	t.Parallel()
	rows := harness.LoadMarketJSONL(t, "testdata/market/five_minute.jsonl")

	t.Run("no_gap_exit_0", func(t *testing.T) {
		w := harness.NewWorkdir(t)
		w.WriteConfig(t, harness.Config{})
		w.SeedMarket(t, rows)
		res := w.Run(t, "", 1787273002, "collect", "--status", "--strict")
		if res.ExitCode != 0 {
			t.Errorf("expected exit 0 (no 24h gap), got %d\nstdout:%s\nstderr:%s", res.ExitCode, res.Stdout, res.Stderr)
		}
	})

	t.Run("gap_exit_1", func(t *testing.T) {
		w := harness.NewWorkdir(t)
		w.WriteConfig(t, harness.Config{})
		// Only the oldest 100 rows -- nowhere near "now" (FLIP_NOW=captured_at,
		// which is at the very END of the fixture's span) -- so the last 24h
		// before "now" is entirely missing.
		w.SeedMarket(t, rows[:100])
		res := w.Run(t, "", 1787273002, "collect", "--status", "--strict")
		if res.ExitCode != 1 {
			t.Errorf("expected exit 1 (24h gap present), got %d\nstdout:%s\nstderr:%s", res.ExitCode, res.Stdout, res.Stderr)
		}
	})
}

// TestCollectStrictWithoutStatus: --strict is documented to only mean
// anything alongside --status (cmd/flip/collect.go's `collect` command
// checks `if strict && summary.Gaps24h > 0` INSIDE the status branch --
// bare --strict never reaches that check at all). Passing it without
// --status must be silently ignored, not an error and not a gate -- assert
// this by using a fresh (gap-full) empty DB and a live collect, which would
// exit 1 if --strict were somehow wired to the non-status path.
func TestCollectStrictWithoutStatus(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	res := w.Run(t, fw.BaseURL(), 1787273002, "collect", "--strict")
	if res.ExitCode != 0 {
		t.Errorf("--strict without --status must be silently ignored (a real collect ran); "+
			"got exit %d\nstdout:%s\nstderr:%s", res.ExitCode, res.Stdout, res.Stderr)
	}
}

// TestCollectInsertsLatestWindow: a live `collect` (no --status) against the
// fake wiki inserts the bucket at now//300*300 - 300 (cmd/flip/collect.go's
// latestCompletedWindow -- ALWAYS the bucket before "now"'s own, since the
// wiki may not have finalized the current one yet), and is idempotent: a
// second run with the same FLIP_NOW must not duplicate rows (insert_window
// upserts by (ts,item_id) PK).
func TestCollectInsertsLatestWindow(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	now := 1787273002.0
	wantLatestTS := int64(1787273002)/300*300 - 300

	w.MustRun(t, fw.BaseURL(), now, "collect")
	db := harness.OpenMarketDB(t, w.DBPath())
	defer db.Close()
	var count1 int
	if err := db.QueryRow("SELECT COUNT(*) FROM five_minute WHERE ts = ?", wantLatestTS).Scan(&count1); err != nil {
		t.Fatalf("query inserted window: %v", err)
	}
	if count1 == 0 {
		t.Fatalf("expected rows inserted at ts=%d (now//300*300-300), found none", wantLatestTS)
	}

	// Re-running must not change the row count at that ts (idempotent upsert).
	w.MustRun(t, fw.BaseURL(), now, "collect")
	var count2 int
	if err := db.QueryRow("SELECT COUNT(*) FROM five_minute WHERE ts = ?", wantLatestTS).Scan(&count2); err != nil {
		t.Fatalf("query inserted window after re-run: %v", err)
	}
	if count2 != count1 {
		t.Errorf("collect should be idempotent at a fixed FLIP_NOW: got %d rows after first run, %d after second", count1, count2)
	}
}

// TestCollectBackfillsGaps: seeding a DB missing several windows just before
// "now" and then running a live `collect` must fill those gaps -- the
// DerivedMissingWindows scan cmd/flip/collect.go's `runCollect` runs before
// fetching the latest window.
func TestCollectBackfillsGaps(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	now := 1787273002.0
	rows := harness.LoadMarketJSONL(t, "testdata/market/five_minute.jsonl")
	// Seed everything EXCEPT a deliberate gap window a few buckets before
	// "now" (the fixture's own 5m/ directory has a canned response for every
	// aligned ts the fake wiki was asked about during capture, so a gap here
	// is fillable).
	gapTS := int64(1787273002)/300*300 - 300 - 300 // one bucket before "latest"
	var filtered []harness.FiveMinuteRow
	for _, r := range rows {
		if r.TS == gapTS {
			continue
		}
		filtered = append(filtered, r)
	}
	w.SeedMarket(t, filtered)

	db := harness.OpenMarketDB(t, w.DBPath())
	var before int
	if err := db.QueryRow("SELECT COUNT(*) FROM five_minute WHERE ts = ?", gapTS).Scan(&before); err != nil {
		t.Fatalf("query gap before collect: %v", err)
	}
	if before != 0 {
		t.Fatalf("test setup: expected gapTS=%d to be empty before collect, found %d rows", gapTS, before)
	}
	db.Close()

	w.MustRun(t, fw.BaseURL(), now, "collect")

	db = harness.OpenMarketDB(t, w.DBPath())
	defer db.Close()
	var after int
	if err := db.QueryRow("SELECT COUNT(*) FROM five_minute WHERE ts = ?", gapTS).Scan(&after); err != nil {
		t.Fatalf("query gap after collect: %v", err)
	}
	if after == 0 {
		t.Errorf("expected collect to backfill the gap at ts=%d, still empty", gapTS)
	}
}

// TestCollectDegradedWindowNotInserted: an empty/degraded /5m response (rows
// below MinWindowRows) must NOT be inserted -- internal/store's coverage,
// derived from five_minute (see store.go's package doc), leaves it for
// re-collection rather than freezing a phantom empty window. We degrade the
// LATEST window (the one `runCollect` always fetches explicitly) since that's
// the simplest single-window path to exercise.
func TestCollectDegradedWindowNotInserted(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	now := 1787273002.0
	latestTS := int64(1787273002)/300*300 - 300
	fw.SetDegraded5m(itoa64(latestTS), []byte(`{"timestamp":`+itoa64(latestTS)+`,"data":{}}`))

	w.MustRun(t, fw.BaseURL(), now, "collect")

	db := harness.OpenMarketDB(t, w.DBPath())
	defer db.Close()
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM five_minute WHERE ts = ?", latestTS).Scan(&count); err != nil {
		t.Fatalf("query degraded window: %v", err)
	}
	if count != 0 {
		t.Errorf("degraded/empty window must not be inserted (left for re-collection); found %d rows at ts=%d", count, latestTS)
	}
}

// TestCollectLatestFetchFails: a hard failure fetching the LATEST window
// (after the 3x retry) must exit 1 -- cmd/flip/collect.go's `runCollect`
// returns errExitOne on that specific fetch, unlike a GAP fetch failure
// (which is logged with a warning and the collect continues). This costs
// ~4.5s of real wall-clock time (3 retries at 1.5s/3s) so it gets its own
// test rather than sharing a fixture with the fast-path cases above.
func TestCollectLatestFetchFails(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	now := 1787273002.0
	latestTS := int64(1787273002)/300*300 - 300
	fw.Fail5m(itoa64(latestTS))

	res, elapsed := w.RunTimed(t, fw.BaseURL(), now, "collect")
	if res.ExitCode != 1 {
		t.Errorf("expected exit 1 when the latest window fetch fails after retries, got %d\nstdout:%s\nstderr:%s",
			res.ExitCode, res.Stdout, res.Stderr)
	}
	// Loosened to a regex over the load-bearing parts (mentions the latest
	// window AND a fetch failure) rather than an exact contiguous substring
	// -- no --json seam exists over this path, so a differently-worded but
	// correct message must still pass.
	msg := strings.ToLower(res.Stdout)
	if !(strings.Contains(msg, "latest") && strings.Contains(msg, "window") && strings.Contains(msg, "fail")) {
		t.Errorf("expected a 'latest window fetch failed' style message on stdout, got:\n%s", res.Stdout)
	}
	// Sanity: the retry cost actually happened (internal/wiki retries 3x at
	// 1.5s/3s -- roughly 4.5s minimum). A near-instant failure here would mean
	// the fake wiki's fault injection isn't being hit the way the real API's
	// transient 500s are.
	if elapsed.Seconds() < 3 {
		t.Errorf("expected the ~4.5s retry cost before giving up, took only %.2fs", elapsed.Seconds())
	}
}

func itoa64(n int64) string {
	return strconv.FormatInt(n, 10)
}

func TestCollectKeepsPreviousWindowOnOversizedRefresh(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	const now = 1787273002.0
	const latest = int64(now)/300*300 - 300
	args := []string{"collect", "--backfill-hours", "0"}
	w.MustRun(t, fw.BaseURL(), now-300, args...)
	check := func(want int64) {
		t.Helper()
		res := w.MustRun(t, "", now, "collect", "--status", "--json")
		var got statusJSON
		if err := json.Unmarshal([]byte(res.Stdout), &got); err != nil || got.LastTS == nil || *got.LastTS != want {
			t.Fatalf("want latest timestamp %d: %v, %s", want, err, res.Stdout)
		}
	}
	check(latest - 300)
	payload := `{"timestamp":` + itoa64(latest) + `,"data":{"1079":{"avgHighPrice":38159,"avgLowPrice":37863,"highPriceVolume":19,"lowPriceVolume":322}}}`
	payload += strings.Repeat(" ", (2<<20)-len(payload))
	fw.SetDegraded5m(itoa64(latest), []byte(payload+" "))
	if r := w.Run(t, fw.BaseURL(), now, args...); r.ExitCode != 1 || !strings.Contains(r.Stdout, "size limit") {
		t.Fatalf("oversized collect exited %d: %s %s", r.ExitCode, r.Stdout, r.Stderr)
	}
	check(latest - 300)
	fw.SetDegraded5m(itoa64(latest), []byte(payload))
	w.MustRun(t, fw.BaseURL(), now, args...)
	check(latest)
}
