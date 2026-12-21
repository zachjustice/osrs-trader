package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// TestCompiledRenewalGraceExpiryAndRecovery drives a failed renewal through
// the compiled server and fake Stripe's signed webhooks: seven days of paid
// access from the renewal invoice, unchanged by a retry, the Free tier on
// the Primary character at the exact deadline with no further event, and
// the paid assignments restored when the overdue invoice is paid. It records
// the billing summaries the website renders for each state.
func TestCompiledRenewalGraceExpiryAndRecovery(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	flipBin := os.Getenv("FLIP_BIN")
	if !filepath.IsAbs(flipBin) {
		t.Fatal("FLIP_BIN must be absolute")
	}
	build := func(dir, target string) string {
		t.Helper()
		out := filepath.Join(t.TempDir(), filepath.Base(target))
		cmd := exec.Command("go", "build", "-o", out, target)
		cmd.Dir = dir
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", target, err, output)
		}
		return out
	}
	qaBin, stripeBin := build(".", "./tools/qa"), build(root, "./cmd/fakestripe")
	clock := filepath.Join(t.TempDir(), "clock")
	start := time.Now().Unix()
	if err := os.WriteFile(clock, []byte(fmt.Sprint(start)), 0o600); err != nil {
		t.Fatal(err)
	}
	baseURL, stripeURL, _, journalPath, _ := startQA(t, qaBin, root, flipBin, stripeBin, clock)

	const (
		userID = "e3420000-0000-4000-8000-000000000001"
		email  = "grace-e2e@example.com"
		main   = "e3420000-0000-4000-8000-0000000000c1"
		alt    = "e3420000-0000-4000-8000-0000000000c2"
		spare  = "e3420000-0000-4000-8000-0000000000c3"
	)
	db := harness.OpenJournalDB(t, journalPath)
	harness.SeedUsersRows(t, db, []harness.User{{UserID: userID, Email: email, DisplayName: "Grace", Status: "active", Role: "user", CreatedAtMs: 1700000000000, UpdatedAtMs: 1700000000000}})
	for _, stmt := range []string{
		`INSERT INTO password_credentials(user_id,password_hash,changed_at_ms) VALUES(?1,'` + loginFixtureHash + `',1700000000000)`,
		`UPDATE users SET email_verified_at_ms=1700000000000 WHERE user_id=?1`,
		`INSERT INTO characters(character_id,user_id,account_hash,display_name,membership,linked_at_ms) VALUES('` + main + `',?1,34201,'Grace Main','unknown',1),('` + alt + `',?1,34202,'Grace Alt','unknown',2),('` + spare + `',?1,34203,'Grace Spare','unknown',3)`,
		`INSERT INTO primary_characters(user_id,character_id) VALUES(?1,'` + main + `')`,
		`INSERT INTO character_slots(slot_id,user_id,kind,created_at_ms) VALUES('e3420000-0000-4000-8000-0000000000f1',?1,'free',1)`,
		`INSERT INTO character_assignments(assignment_id,user_id,slot_id,character_id,assigned_at_ms) VALUES('e3420000-0000-4000-8000-0000000000a1',?1,'e3420000-0000-4000-8000-0000000000f1','` + main + `',1)`,
	} {
		if _, err := db.Exec(stmt, userID); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	db.Close()

	client := followingWebClient(t)
	if resp := e2eLoginClient(t, client, baseURL, email, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login: %d %s", resp.StatusCode, readAndClose(t, resp))
	} else {
		readAndClose(t, resp)
	}
	// Stripe's timeline runs a week behind the server's: the renewal failed
	// a week ago, so its deadline falls minutes ahead of the server's clock,
	// within the day a Browser session stays signed in.
	const day = 24 * 60 * 60
	stripeAt := func(unix int64) {
		t.Helper()
		resp, err := http.Post(stripeURL+"/_fake/clock", "application/json", strings.NewReader(fmt.Sprintf(`{"unix":%d}`, unix)))
		if err != nil {
			t.Fatal(err)
		}
		if raw := readAndClose(t, resp); resp.StatusCode != http.StatusOK {
			t.Fatalf("fake clock: %d %s", resp.StatusCode, raw)
		}
	}
	serverAt := func(unix int64) {
		t.Helper()
		if err := os.WriteFile(clock, []byte(fmt.Sprint(unix)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	post := func(path, body string) (int, string) {
		t.Helper()
		resp := e2ePostJSON(t, client, baseURL, path, []byte(body))
		return resp.StatusCode, readAndClose(t, resp)
	}
	fakePost := func(path string) {
		t.Helper()
		resp, err := http.Post(stripeURL+path, "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		if raw := readAndClose(t, resp); resp.StatusCode != http.StatusOK {
			t.Fatalf("fake %s: %d %s", path, resp.StatusCode, raw)
		}
	}
	type summary struct {
		Plan          string `json:"plan"`
		Capacity      int    `json:"capacity"`
		PeriodEndMs   int64  `json:"period_end_ms"`
		BillingNotice *struct {
			Kind       string `json:"kind"`
			DeadlineMs *int64 `json:"deadline_ms"`
		} `json:"billing_notice"`
		RenewalGrace *struct {
			DeadlineMs int64 `json:"deadline_ms"`
			Expired    bool  `json:"expired"`
		} `json:"renewal_grace"`
		Restored *struct {
			Characters []struct {
				CharacterID string `json:"character_id"`
			} `json:"characters"`
		} `json:"restored"`
	}
	billingNow := func() (summary, string) {
		t.Helper()
		resp, err := client.Get(baseURL + "/api/billing")
		if err != nil {
			t.Fatal(err)
		}
		raw := readAndClose(t, resp)
		var got summary
		if resp.StatusCode != http.StatusOK || json.Unmarshal([]byte(raw), &got) != nil {
			t.Fatalf("billing: %d %s", resp.StatusCode, raw)
		}
		return got, raw
	}
	until := func(what string, done func(summary) bool) (summary, string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			got, raw := billingNow()
			if done(got) {
				return got, raw
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: %s", what, raw)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	access := func() map[string]string {
		t.Helper()
		resp, err := client.Get(baseURL + "/api/characters")
		if err != nil {
			t.Fatal(err)
		}
		raw := readAndClose(t, resp)
		var got struct {
			Characters []struct {
				CharacterID    string  `json:"character_id"`
				SlotKind       *string `json:"slot_kind"`
				AccessDecision struct {
					State string `json:"state"`
				} `json:"access_decision"`
			} `json:"characters"`
		}
		if resp.StatusCode != http.StatusOK || json.Unmarshal([]byte(raw), &got) != nil {
			t.Fatalf("characters: %d %s", resp.StatusCode, raw)
		}
		out := map[string]string{}
		for _, c := range got.Characters {
			out[c.CharacterID] = c.AccessDecision.State
			if c.SlotKind != nil {
				out[c.CharacterID] += "/" + *c.SlotKind
			}
		}
		return out
	}
	fixtures := newPageFixtures("billing-grace-responses.json", nil)
	// The page reads these times as numbers, so they are fixed in place; the
	// restored Characters follow slot order, which ties on random slot ids.
	record := func(name, raw string) {
		t.Helper()
		var body map[string]any
		if err := json.Unmarshal([]byte(raw), &body); err != nil {
			t.Fatal(err)
		}
		body["period_end_ms"] = float64(1790000000000)
		if notice, ok := body["billing_notice"].(map[string]any); ok && notice["deadline_ms"] != nil {
			notice["deadline_ms"] = float64(1790604800000)
		}
		if grace, ok := body["renewal_grace"].(map[string]any); ok {
			grace["deadline_ms"] = float64(1790604800000)
		}
		if restored, ok := body["restored"].(map[string]any); ok {
			restored["restored_at_ms"] = float64(1790700000000)
			characters, _ := restored["characters"].([]any)
			slices.SortFunc(characters, func(a, b any) int {
				return strings.Compare(fmt.Sprint(a.(map[string]any)["character_id"]), fmt.Sprint(b.(map[string]any)["character_id"]))
			})
		}
		normalized, _ := json.Marshal(body)
		fixtures.record(t, name, http.StatusOK, string(normalized))
	}

	status, raw := post("/api/billing/checkout", `{"characters":3,"interval":"monthly","mutation_key":"grace-initial","target_character_id":"`+alt+`"}`)
	var checkout struct {
		PurchaseID string `json:"purchase_id"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(raw), &checkout) != nil {
		t.Fatalf("checkout: %d %s", status, raw)
	}
	var state struct {
		Sessions []struct {
			ID string `json:"id"`
		} `json:"sessions"`
		Subscriptions []struct {
			ID string `json:"id"`
		} `json:"subscriptions"`
	}
	readState := func() {
		t.Helper()
		resp, err := http.Get(stripeURL + "/_fake/state")
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(readAndClose(t, resp)), &state); err != nil {
			t.Fatal(err)
		}
	}
	readState()
	stripeAt(start - 8*day)
	fakePost("/_fake/checkout/" + state.Sessions[0].ID + "/pay")
	until("paid purchase", func(s summary) bool { return s.Plan == "paid" })
	readState()
	sub := state.Subscriptions[0].ID
	failedAt := start - 7*day + 60
	wantDeadline := (failedAt + 7*day) * 1000

	stripeAt(failedAt)
	fakePost("/_fake/subscriptions/" + sub + "/fail-renewal")
	grace, raw := until("renewal grace", func(s summary) bool { return s.RenewalGrace != nil })
	if grace.Plan != "paid" || grace.Capacity != 3 || grace.RenewalGrace.DeadlineMs != wantDeadline || grace.RenewalGrace.Expired ||
		grace.BillingNotice == nil || grace.BillingNotice.Kind != "renewal_grace" || grace.BillingNotice.DeadlineMs == nil || *grace.BillingNotice.DeadlineMs != wantDeadline {
		t.Fatalf("grace: %s", raw)
	}
	record("grace", raw)

	stripeAt(failedAt + 3*day)
	fakePost("/_fake/subscriptions/" + sub + "/retry-invoice")
	time.Sleep(200 * time.Millisecond)
	if retried, raw := billingNow(); retried.RenewalGrace == nil || retried.RenewalGrace.DeadlineMs != wantDeadline {
		t.Fatalf("retry moved the deadline: %s", raw)
	}

	serverAt(wantDeadline/1000 - 1)
	if got := access(); got[alt] != "paid/purchased" || got[main] != "paid/purchased" {
		t.Fatalf("access one second before the deadline: %+v", got)
	}
	serverAt(wantDeadline / 1000)
	if got := access(); got[main] != "free/free" || got[alt] != "inactive" || got[spare] != "inactive" {
		t.Fatalf("access at the deadline: %+v", got)
	}
	overdue, raw := billingNow()
	if overdue.Plan != "free" || overdue.RenewalGrace == nil || !overdue.RenewalGrace.Expired || overdue.BillingNotice == nil || overdue.BillingNotice.Kind != "payment_failed" {
		t.Fatalf("overdue: %s", raw)
	}
	record("overdue", raw)

	// The user plays Spare on the free slot meanwhile, which releases Main.
	if resp := e2ePutJSON(t, client, baseURL, "/api/characters/"+spare+"/assignment", []byte(`{"choice":"free_replace","replaces":"`+main+`"}`)); resp.StatusCode != http.StatusOK {
		t.Fatalf("free replacement: %d %s", resp.StatusCode, readAndClose(t, resp))
	} else {
		readAndClose(t, resp)
	}

	stripeAt(start)
	serverAt(wantDeadline/1000 + 60)
	fakePost("/_fake/subscriptions/" + sub + "/pay-invoice")
	restored, raw := until("restored plan", func(s summary) bool { return s.Plan == "paid" })
	var covered []string
	if restored.Restored != nil {
		for _, c := range restored.Restored.Characters {
			covered = append(covered, c.CharacterID)
		}
	}
	slices.Sort(covered)
	if restored.Capacity != 3 || restored.BillingNotice != nil || restored.RenewalGrace != nil || !slices.Equal(covered, []string{alt, spare}) {
		t.Fatalf("restored: %s", raw)
	}
	if got := access(); got[alt] != "paid/purchased" || got[spare] != "paid/purchased" || got[main] != "inactive" {
		t.Fatalf("access after recovery: %+v", got)
	}
	record("restored", raw)
	fixtures.require(t)
}
