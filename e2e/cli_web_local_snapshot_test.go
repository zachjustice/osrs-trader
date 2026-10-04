package e2e

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// The compiled local scheduler may score a Market Snapshot but cannot create
// personal history until the Plugin asks for a Recommendation.
func TestLocalSchedulerLeavesJournalUntouchedUntilRequested(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, marketFixtureConfig())
	w.SeedDefaultOwner(t)
	seedLocalFixturePreferences(t, w)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := w.StartLocalWeb(t, fw.BaseURL(), marketFixtureNow, harness.DefaultOwnerID)

	deadline := time.Now().Add(10 * time.Second)
	lastCount, stableSince := -1, time.Now()
	for {
		count := fw.Requests()
		if count != lastCount {
			lastCount, stableSince = count, time.Now()
		}
		if count >= 5 && time.Since(stableSince) >= 300*time.Millisecond {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("scheduler did not complete a market fetch; wiki requests=%d", count)
		}
		time.Sleep(25 * time.Millisecond)
	}
	db := harness.OpenJournalDBAsIs(t, w.JournalPath())
	defer db.Close()
	var recommendations, suggestions int
	if err := db.QueryRow(`SELECT count(*) FROM recommendations`).Scan(&recommendations); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM suggestions`).Scan(&suggestions); err != nil {
		t.Fatal(err)
	}
	if recommendations != 0 || suggestions != 0 {
		t.Fatalf("unrequested snapshot wrote %d Recommendations and %d Suggestions", recommendations, suggestions)
	}

	waitForLocalShortlist(t, proc)
	readRun := func(p *harness.WebProcess) int64 {
		t.Helper()
		status, body := localGet(t, p, "/api/recommendations?gold=1000000&horizon=480")
		if status != 200 {
			t.Fatalf("local Recommendation = %d: %s", status, body)
		}
		var reply struct {
			RunID int64 `json:"run_id"`
		}
		if err := json.Unmarshal([]byte(body), &reply); err != nil {
			t.Fatal(err)
		}
		return reply.RunID
	}
	first := readRun(proc)
	if first == 0 || readRun(proc) != first {
		t.Fatalf("same snapshot returned unstable run_id %d", first)
	}
	if err := db.QueryRow(`SELECT count(*) FROM recommendations`).Scan(&recommendations); err != nil {
		t.Fatal(err)
	}
	if recommendations != 1 {
		t.Fatalf("two requests wrote %d Recommendations, want one", recommendations)
	}
	var source string
	var scoredAt int64
	var semantics int
	if err := db.QueryRow(`SELECT source, score_generated_at_ms, semantics FROM recommendations WHERE recommendation_id = ?`, first).Scan(&source, &scoredAt, &semantics); err != nil {
		t.Fatal(err)
	}
	if source != "recommendation" || scoredAt != int64(marketFixtureNow*1000) || semantics != 14 {
		t.Fatalf("saved Recommendation: source=%q scored_at=%d semantics=%d", source, scoredAt, semantics)
	}
	var fullQty int
	if err := db.QueryRow(`SELECT qty FROM suggestions WHERE recommendation_id = ? AND item_id = 12934`, first).Scan(&fullQty); err != nil {
		t.Fatal(err)
	}
	if fullQty != 30000 {
		t.Fatalf("Suggestion qty=%d, want uncapped 30000", fullQty)
	}
	status, body := localPostJSON(t, proc, "/api/decisions", fmt.Sprintf(`{"run_id":%d,"item_id":555,"action":"accept","buy":5,"sell":6,"qty":49355,"net_unit":1,"decision_id":"lazy-run"}`, first))
	if status != 200 || body != "{\"recorded\":true}\n" {
		t.Fatalf("Plugin decision = %d: %s", status, body)
	}
	proc.Stop()
	proc = w.StartLocalWeb(t, fw.BaseURL(), marketFixtureNow, harness.DefaultOwnerID)
	waitForLocalShortlist(t, proc)
	second := readRun(proc)
	if second == first {
		t.Fatalf("new tick reused run_id %d", first)
	}
}
