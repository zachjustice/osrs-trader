package conformance

import (
	"database/sql"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/conformance/harness"
)

// waitForRunsRow polls journal.db until at least one `runs` row exists, or
// fails the test after a generous timeout. RunPipelineTick (internal/
// tradelog/web/shortlist.go) journals AFTER publishing the shortlist and
// with its own lock already released (see journalScoreRun's doc comment),
// so a caller that already observed a populated /api/live-shortlist can
// still race ahead of the journal write actually landing on disk -- this
// closes that window the same way TestShortlistAfterTick's own
// waitForLiveShortlistItems closes the scheduler's first-tick window.
func waitForRunsRow(t *testing.T, journalPath string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		db, err := sql.Open("sqlite", journalPath)
		if err == nil {
			var n int
			scanErr := db.QueryRow("SELECT COUNT(*) FROM runs").Scan(&n)
			_ = db.Close()
			if scanErr == nil && n > 0 {
				return
			}
			lastErr = scanErr
		} else {
			lastErr = err
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("journal.db never gained a runs row within 15s; last error: %v", lastErr)
}

// TestWebSchedulerJournalsLiveTick pins Change 5 (plans/
// recommendation-query-layer.md): the background scheduler in `flip web`
// (internal/tradelog/web's RunPipelineTick) must journal its own scored
// items to journal.db, not just the operator-typed `flip run` path -- this
// is what lets `flip grade` (and the /tune loop) see the advice the plugin
// actually trades from, per the root CLAUDE.md's "Improvement loop"
// section.
//
// A permissive config + a seeded market.db (mirrors TestShortlistAfterTick)
// so at least one fixture item clears every evaluate() gate and the tick
// journals a non-empty suggestion set, not just an empty runs row.
func TestWebSchedulerJournalsLiveTick(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteRawConfig(t, "min_profit_per_slot: 0\nmin_net_margin: 0\n")
	w.SeedMarket(t, harness.LoadMarketJSONL(t, "testdata/market/five_minute.jsonl"))
	srv := w.StartServer(t, fw.BaseURL(), 1787273002.0, "--plugin-file", w.Path("no-such-plugin.json"))

	items := waitForLiveShortlistItems(t, srv)
	if len(items) == 0 {
		t.Fatal("expected at least one shortlist item for this test's permissive config")
	}
	_, body, err := srv.GetJSON("/api/live-shortlist")
	if err != nil {
		t.Fatalf("GET /api/live-shortlist: %v", err)
	}
	shortlist := decodeJSON[map[string]any](t, body)
	publishedRunID, ok := shortlist["run_id"].(float64)
	if !ok {
		t.Fatalf("expected a populated run_id after the first tick, got %+v", shortlist)
	}

	waitForRunsRow(t, w.JournalPath())

	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()

	var runCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM runs").Scan(&runCount); err != nil {
		t.Fatalf("count runs: %v", err)
	}
	if runCount != 1 {
		t.Fatalf("expected exactly 1 runs row after the first tick, got %d", runCount)
	}

	var runID int64
	var gitSHA string
	var semantics int
	if err := db.QueryRow("SELECT run_id, git_sha, semantics FROM runs").Scan(&runID, &gitSHA, &semantics); err != nil {
		t.Fatalf("read runs row: %v", err)
	}
	if runID != int64(publishedRunID) {
		t.Errorf("runs.run_id = %d, want the published shortlist's run_id %v "+
			"(Change 5 requires the journaled run_id to match s.liveShortlist.RunID exactly)", runID, publishedRunID)
	}
	if gitSHA == "" {
		t.Error("expected a non-empty git_sha on the live-scheduler's runs row")
	}
	if semantics <= 0 {
		t.Errorf("expected a positive semantics version on the live-scheduler's runs row, got %d", semantics)
	}

	var sugCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM suggestions WHERE run_id = ?", runID).Scan(&sugCount); err != nil {
		t.Fatalf("count suggestions: %v", err)
	}
	if sugCount != len(items) {
		t.Errorf("suggestions count = %d, want %d (one row per item that cleared every evaluate() gate this tick)",
			sugCount, len(items))
	}
	if sugCount == 0 {
		t.Fatal("expected at least one journaled suggestion")
	}
}
