package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

func TestCompiledBillingIntervalAtRenewal(t *testing.T) {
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
	for _, pair := range []struct {
		from, to string
		amount   int64
	}{{"monthly", "annual", 2000}, {"annual", "monthly", 200}} {
		t.Run(pair.from+"_to_"+pair.to, func(t *testing.T) {
			clock := filepath.Join(t.TempDir(), "clock")
			if err := os.WriteFile(clock, []byte(fmt.Sprint(time.Now().Unix())), 0o600); err != nil {
				t.Fatal(err)
			}
			baseURL, stripeURL, _, journalPath, _ := startQA(t, qaBin, root, flipBin, stripeBin, clock)
			db := harness.OpenJournalDB(t, journalPath)
			userID := "e3380000-0000-4000-8000-000000000002"
			email := "interval-e2e@example.com"
			harness.SeedUsersRows(t, db, []harness.User{{UserID: userID, Email: email, DisplayName: "Interval", Status: "active", Role: "user", CreatedAtMs: 1700000000000, UpdatedAtMs: 1700000000000}})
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
			post := func(path, body string) (int, string) {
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
				if raw := readAndClose(t, resp); resp.StatusCode != http.StatusOK {
					t.Fatalf("fake %s: %d %s", path, resp.StatusCode, raw)
				}
			}
			state := func() struct {
				Sessions []struct {
					ID string `json:"id"`
				} `json:"sessions"`
				Subscriptions []struct {
					ID       string `json:"id"`
					PriceID  string `json:"price_id"`
					Quantity int64  `json:"quantity"`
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
						ID       string `json:"id"`
						PriceID  string `json:"price_id"`
						Quantity int64  `json:"quantity"`
					} `json:"subscriptions"`
				}
				if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
					t.Fatal(err)
				}
				return got
			}
			status, raw := post("/api/billing/checkout", fmt.Sprintf(`{"characters":3,"interval":%q,"mutation_key":"initial-interval"}`, pair.from))
			if status != http.StatusOK {
				t.Fatalf("checkout: %d %s", status, raw)
			}
			var checkout struct {
				PurchaseID string `json:"purchase_id"`
			}
			if err := json.Unmarshal([]byte(raw), &checkout); err != nil {
				t.Fatal(err)
			}
			fakePost("/_fake/checkout/"+state().Sessions[0].ID+"/pay", `{"outcome":"paid"}`)
			status, raw = post("/api/billing/purchases/"+checkout.PurchaseID+"/reconcile", "")
			if status != http.StatusOK {
				t.Fatalf("reconcile purchase: %d %s", status, raw)
			}
			status, raw = post("/api/billing/renewal/preview", fmt.Sprintf(`{"interval":%q}`, pair.to))
			var preview struct {
				Revision          int64 `json:"revision"`
				EffectiveAtMs     int64 `json:"effective_at_ms"`
				FutureAmountCents int64 `json:"future_amount_cents"`
				FutureCapacity    int   `json:"future_capacity"`
			}
			if status != http.StatusOK || json.Unmarshal([]byte(raw), &preview) != nil || preview.FutureAmountCents != pair.amount || preview.FutureCapacity != 3 {
				t.Fatalf("preview: %d %s", status, raw)
			}
			status, raw = post("/api/billing/renewal", fmt.Sprintf(`{"interval":%q,"revision":%d,"mutation_key":"scheduled-interval"}`, pair.to, preview.Revision))
			if status != http.StatusOK {
				t.Fatalf("schedule: %d %s", status, raw)
			}
			if current := state().Subscriptions[0]; current.PriceID != "price_test_"+pair.from || current.Quantity != 2 {
				t.Fatalf("current changed immediately: %+v", current)
			}
			boundary := preview.EffectiveAtMs / 1000
			if err := os.WriteFile(clock, []byte(fmt.Sprint(boundary)), 0o600); err != nil {
				t.Fatal(err)
			}
			fakePost("/_fake/clock", fmt.Sprintf(`{"unix":%d}`, boundary))
			if current := state().Subscriptions[0]; current.PriceID != "price_test_"+pair.to || current.Quantity != 2 {
				t.Fatalf("boundary price: %+v", current)
			}
			fakePost("/_fake/subscriptions/"+state().Subscriptions[0].ID+"/pay-invoice", `{}`)
			deadline := time.Now().Add(5 * time.Second)
			for {
				resp, err := client.Get(baseURL + "/api/billing")
				if err != nil {
					t.Fatal(err)
				}
				var got struct {
					Capacity int    `json:"capacity"`
					Interval string `json:"interval"`
				}
				if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
				if got.Capacity == 3 && got.Interval == pair.to {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("renewed result: %+v", got)
				}
				time.Sleep(50 * time.Millisecond)
			}
		})
	}
}
