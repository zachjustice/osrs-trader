package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// TestWebBillingIncreaseJourney exercises the compiled HTTPS server, its
// Stripe SDK calls, and the shared fake's signed webhook and recovery paths.
// It also produces the preview and expired-quote responses consumed by the
// mounted form test.
func TestWebBillingIncreaseJourney(t *testing.T) {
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
	qaBin := build(".", "./tools/qa")
	stripeBin := build(root, "./cmd/fakestripe")
	baseURL, stripeURL, _, journalPath, _ := startQA(t, qaBin, root, flipBin, stripeBin)
	db := harness.OpenJournalDB(t, journalPath)
	const userID = "e3380000-0000-4000-8000-000000000001"
	const email = "increase-e2e@example.com"
	harness.SeedUsersRows(t, db, []harness.User{{UserID: userID, Email: email, DisplayName: "Increase", Status: "active", Role: "user", CreatedAtMs: 1700000000000, UpdatedAtMs: 1700000000000}})
	if _, err := db.Exec(`INSERT INTO password_credentials(user_id,password_hash,changed_at_ms) VALUES(?,?,1700000000000)`, userID, loginFixtureHash); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE users SET email_verified_at_ms=1700000000000 WHERE user_id=?`, userID); err != nil {
		t.Fatal(err)
	}
	db.Close()
	client := followingWebClient(t)
	login := e2eLoginClient(t, client, baseURL, email, loginFixturePassword)
	if raw := readAndClose(t, login); login.StatusCode != http.StatusOK {
		t.Fatalf("login: %d %s", login.StatusCode, raw)
	}
	post := func(path string, body string) (int, string) {
		t.Helper()
		resp := e2ePostJSON(t, client, baseURL, path, []byte(body))
		return resp.StatusCode, readAndClose(t, resp)
	}
	fakePost := func(path, body string) {
		t.Helper()
		resp, err := http.Post(stripeURL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		raw := readAndClose(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("fake %s: %d %s", path, resp.StatusCode, raw)
		}
	}
	state := func() struct {
		Sessions []struct {
			ID string `json:"id"`
		} `json:"sessions"`
		Subscriptions []struct {
			ID string `json:"id"`
		} `json:"subscriptions"`
	} {
		t.Helper()
		resp, err := http.Get(stripeURL + "/_fake/state")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var got struct {
			Sessions []struct {
				ID string `json:"id"`
			} `json:"sessions"`
			Subscriptions []struct {
				ID string `json:"id"`
			} `json:"subscriptions"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	status, raw := post("/api/billing/checkout", `{"characters":1,"interval":"monthly","mutation_key":"initial-e2e"}`)
	if status != http.StatusOK {
		t.Fatalf("checkout: %d %s", status, raw)
	}
	var checkout struct {
		PurchaseID string `json:"purchase_id"`
		Next       string `json:"next"`
		URL        string `json:"url"`
	}
	if err := json.Unmarshal([]byte(raw), &checkout); err != nil {
		t.Fatal(err)
	}
	if checkout.Next != "checkout" || checkout.URL == "" {
		t.Fatalf("initial Checkout response: %+v", checkout)
	}
	status, raw = post("/api/billing/checkout", `{"characters":1,"interval":"monthly","mutation_key":"initial-e2e"}`)
	var liveReplay struct {
		PurchaseID string `json:"purchase_id"`
		Next       string `json:"next"`
		URL        string `json:"url"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(raw), &liveReplay) != nil || liveReplay.PurchaseID != checkout.PurchaseID || liveReplay.Next != "checkout" || liveReplay.URL != checkout.URL {
		t.Fatalf("live Checkout replay: %d %s", status, raw)
	}
	fakePost("/_fake/checkout/"+state().Sessions[0].ID+"/pay", `{"outcome":"paid"}`)
	reconcile := func() {
		status, raw := post("/api/billing/purchases/"+checkout.PurchaseID+"/reconcile", "")
		if status != http.StatusOK {
			t.Fatalf("reconcile: %d %s", status, raw)
		}
	}
	reconcile()
	status, raw = post("/api/billing/checkout", `{"characters":1,"interval":"monthly","mutation_key":"initial-e2e"}`)
	var terminalReplay struct {
		PurchaseID string `json:"purchase_id"`
		Next       string `json:"next"`
		URL        string `json:"url"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(raw), &terminalReplay) != nil || terminalReplay.PurchaseID != checkout.PurchaseID || terminalReplay.Next != "status" || terminalReplay.URL != baseURL+"/billing?purchase="+checkout.PurchaseID {
		t.Fatalf("terminal Checkout replay: %d %s", status, raw)
	}
	billingState := func() struct {
		Capacity          int    `json:"capacity"`
		PendingIncreaseID string `json:"pending_increase_id"`
	} {
		t.Helper()
		resp, err := client.Get(baseURL + "/api/billing")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var got struct {
			Capacity          int    `json:"capacity"`
			PendingIncreaseID string `json:"pending_increase_id"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := billingState(); got.Capacity != 1 {
		t.Fatalf("initial capacity: %+v", got)
	}
	fixtures := newPageFixtures("billing-increase-responses.json", nil)
	preview := func(characters int, fixtureName string) (int64, int64) {
		t.Helper()
		status, raw := post("/api/billing/increases/preview", fmt.Sprintf(`{"characters":%d}`, characters))
		if status != http.StatusOK {
			t.Fatalf("preview: %d %s", status, raw)
		}
		var quote struct {
			AmountCents   int64 `json:"amount_cents"`
			ProrationDate int64 `json:"proration_date"`
		}
		if err := json.Unmarshal([]byte(raw), &quote); err != nil {
			t.Fatal(err)
		}
		if quote.AmountCents <= 0 || quote.ProrationDate <= 0 {
			t.Fatalf("invalid quote: %s", raw)
		}
		if fixtureName != "" {
			var body map[string]any
			if err := json.Unmarshal([]byte(raw), &body); err != nil {
				t.Fatal(err)
			}
			body["period_end_ms"] = float64(1790000000000)
			if fixtureName == "increase_preview_refreshed" {
				body["proration_date"] = float64(1790000601)
			} else {
				body["proration_date"] = float64(1790000000)
			}
			// Later quotes depend on the run date.
			if strings.HasSuffix(fixtureName, "_increase") {
				body["amount_cents"] = float64(297)
			}
			normalized, _ := json.Marshal(body)
			fixtures.record(t, fixtureName, status, string(normalized))
		}
		return quote.AmountCents, quote.ProrationDate
	}
	status, raw = post("/api/billing/preview", `{"characters":3,"interval":"monthly"}`)
	if status != http.StatusOK {
		t.Fatalf("recurring preview: %d %s", status, raw)
	}
	fixtures.record(t, "recurring_preview", status, raw)
	_, date := preview(3, "increase_preview")
	increase := func(characters int, key string, date int64) (int, string) {
		return post("/api/billing/increases", fmt.Sprintf(`{"characters":%d,"mutation_key":%q,"proration_date":%d}`, characters, key, date))
	}
	status, raw = increase(3, "increase-e2e-expired", date-601)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("expired increase: %d %s", status, raw)
	}
	fixtures.record(t, "increase_expired", status, raw)
	_, date = preview(3, "increase_preview_refreshed")
	status, raw = increase(3, "increase-e2e-one", date)
	if status != http.StatusOK {
		t.Fatalf("increase: %d %s", status, raw)
	}
	var intent struct {
		Status     string `json:"status"`
		IncreaseID string `json:"increase_id"`
	}
	if err := json.Unmarshal([]byte(raw), &intent); err != nil || intent.Status != "pending" || intent.IncreaseID == "" {
		t.Fatalf("pending response: %s, %v", raw, err)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatal(err)
	}
	body["increase_id"] = "12345678-1234-4234-8234-123456789abc"
	normalized, _ := json.Marshal(body)
	fixtures.record(t, "increase_pending", status, string(normalized))
	if got := billingState(); got.Capacity != 1 || got.PendingIncreaseID != intent.IncreaseID {
		t.Fatalf("pending capacity: %+v", got)
	}
	fakePost("/_fake/hold", `{"hold":true}`)
	fakePost("/_fake/subscriptions/"+state().Subscriptions[0].ID+"/settle-upgrade", `{"paid":true}`)
	fakePost("/_fake/drop", `{}`)
	reconcile()
	if got := billingState(); got.Capacity != 3 || got.PendingIncreaseID != "" {
		t.Fatalf("settled increase: %+v", got)
	}
	reductionStatus, reductionRaw := post("/api/billing/reductions/preview", `{"characters":1,"kept_character_ids":[]}`)
	if reductionStatus != http.StatusOK {
		t.Fatalf("reduction preview: %d %s", reductionStatus, reductionRaw)
	}
	var reductionBody map[string]any
	if err := json.Unmarshal([]byte(reductionRaw), &reductionBody); err != nil {
		t.Fatal(err)
	}
	reductionBody["effective_at_ms"] = float64(1790000000000)
	reductionNormalized, _ := json.Marshal(reductionBody)
	reductionFixtures := newPageFixtures("billing-reduction-responses.json", nil)
	reductionFixtures.record(t, "reduction_preview", reductionStatus, string(reductionNormalized))
	reductionFixtures.require(t)
	_, date = preview(5, "")
	status, raw = increase(5, "increase-e2e-failed", date)
	if status != http.StatusOK {
		t.Fatalf("second increase: %d %s", status, raw)
	}
	if got := billingState(); got.Capacity != 3 || got.PendingIncreaseID == "" {
		t.Fatalf("second pending: %+v", got)
	}
	fakePost("/_fake/subscriptions/"+state().Subscriptions[0].ID+"/settle-upgrade", `{"paid":false}`)
	fakePost("/_fake/drop", `{}`)
	reconcile()
	if got := billingState(); got.Capacity != 3 || got.PendingIncreaseID != "" {
		t.Fatalf("failed increase: %+v", got)
	}
	status, raw = increase(5, "increase-e2e-failed", date)
	if status != http.StatusOK || !strings.Contains(raw, `"status":"failed"`) {
		t.Fatalf("failed intent retry: %d %s", status, raw)
	}
	fixtures.record(t, "increase_failed", status, normalizedIncreaseIntent(t, raw))
	_, date = preview(5, "")
	status, raw = increase(5, "increase-e2e-recovery", date)
	if status != http.StatusOK {
		t.Fatalf("recovery increase: %d %s", status, raw)
	}
	fakePost("/_fake/subscriptions/"+state().Subscriptions[0].ID+"/settle-upgrade", `{"paid":true}`)
	fakePost("/_fake/drop", `{}`)
	reconcile()
	if got := billingState(); got.Capacity != 5 || got.PendingIncreaseID != "" {
		t.Fatalf("recovered capacity: %+v", got)
	}
	reconcile()
	if got := billingState(); got.Capacity != 5 {
		t.Fatalf("duplicate grant: %+v", got)
	}
	status, raw = increase(5, "increase-e2e-recovery", date)
	if status != http.StatusOK || !strings.Contains(raw, `"status":"completed"`) {
		t.Fatalf("completed intent retry: %d %s", status, raw)
	}
	fixtures.record(t, "increase_completed", status, normalizedIncreaseIntent(t, raw))
	// Capture the combined future through the public API for increase-dialog tests.
	for _, scenario := range []struct {
		name     string
		capacity int
		interval string
		renew    bool
	}{
		{"no_schedule", 5, "monthly", true},
		{"interval_change", 5, "annual", true},
		{"combined_change", 3, "annual", true},
		{"reduction", 3, "monthly", true},
		{"cancelled", 3, "monthly", false},
	} {
		if scenario.name != "no_schedule" {
			if scenario.capacity < 5 {
				status, raw = post("/api/billing/reductions/preview", fmt.Sprintf(`{"characters":%d,"kept_character_ids":[]}`, scenario.capacity))
				var reduction struct {
					Revision int64 `json:"revision"`
				}
				if status != http.StatusOK || json.Unmarshal([]byte(raw), &reduction) != nil {
					t.Fatalf("scenario reduction preview: %d %s", status, raw)
				}
				status, raw = post("/api/billing/reductions", fmt.Sprintf(`{"characters":%d,"kept_character_ids":[],"revision":%d,"mutation_key":"fixture-reduction-%s"}`, scenario.capacity, reduction.Revision, scenario.name))
				if status != http.StatusOK {
					t.Fatalf("scenario reduction: %d %s", status, raw)
				}
			}
			choice := fmt.Sprintf(`"interval":%q`, scenario.interval)
			if !scenario.renew {
				choice = `"renew":false`
			}
			status, raw = post("/api/billing/renewal/preview", "{"+choice+"}")
			var renewal struct {
				Revision int64 `json:"revision"`
			}
			if status != http.StatusOK || json.Unmarshal([]byte(raw), &renewal) != nil {
				t.Fatalf("scenario renewal preview: %d %s", status, raw)
			}
			status, raw = post("/api/billing/renewal", fmt.Sprintf(`{%s,"revision":%d,"mutation_key":"fixture-renewal-%s"}`, choice, renewal.Revision, scenario.name))
			if status != http.StatusOK {
				t.Fatalf("scenario renewal: %d %s", status, raw)
			}
		}
		resp, err := client.Get(baseURL + "/api/billing")
		if err != nil {
			t.Fatal(err)
		}
		accountRaw, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("scenario billing: %d %s %v", resp.StatusCode, accountRaw, err)
		}
		var account map[string]any
		if err := json.Unmarshal(accountRaw, &account); err != nil {
			t.Fatal(err)
		}
		account["period_end_ms"] = float64(1790000000000)
		if future, ok := account["future"].(map[string]any); ok {
			future["effective_at_ms"] = float64(1790000000000)
		}
		normalized, _ := json.Marshal(account)
		fixtures.record(t, scenario.name+"_account", resp.StatusCode, string(normalized))
		preview(7, scenario.name+"_increase")
		renewalCapacity := scenario.capacity
		if scenario.name == "no_schedule" {
			renewalCapacity = 7
		}
		status, raw = post("/api/billing/preview", fmt.Sprintf(`{"characters":%d,"interval":%q}`, renewalCapacity, scenario.interval))
		if status != http.StatusOK {
			t.Fatalf("scenario price: %d %s", status, raw)
		}
		fixtures.record(t, scenario.name+"_price", status, raw)
	}
	fixtures.require(t)
}

func normalizedIncreaseIntent(t *testing.T, raw string) string {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatal(err)
	}
	body["increase_id"] = "12345678-1234-4234-8234-123456789abc"
	normalized, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(normalized)
}
