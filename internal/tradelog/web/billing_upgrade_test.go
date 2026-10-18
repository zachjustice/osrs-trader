package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/billing"
	"github.com/zachjustice/osrs-trader/internal/billing/stripefake"
	"github.com/zachjustice/osrs-trader/internal/journal/journaltest"
)

func TestPaidAccountPreviewsAndConfirmsPackIncrease(t *testing.T) {
	for _, interval := range []string{"monthly", "annual"} {
		t.Run(interval, func(t *testing.T) {
			fake := stripefake.New(stripefake.Options{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip"})
			provider := httptest.NewServer(fake.Handler())
			defer provider.Close()
			fake.SetPublicURL(provider.URL)
			s := mustNewServer(t, Config{JournalPath: journaltest.Fresh(t, createFreshJournal), Billing: billing.NewClient(billing.Config{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip", ProductID: "prod_test_flip", Prices: billing.Prices{Monthly: "price_test_monthly", Annual: "price_test_annual"}}, provider.URL)})
			s.security = SecurityConfig{Origin: "https://example.com", scheme: "https", host: "example.com"}
			db := openJournalFile(t, s.journalPath)
			hash, err := auth.HashPassword([]byte(authTestPassword))
			if err != nil {
				t.Fatal(err)
			}
			if _, err = db.Exec(`UPDATE users SET email_verified_at_ms=1 WHERE user_id=?`, testOwnerID); err != nil {
				t.Fatal(err)
			}
			if _, err = db.Exec(`INSERT INTO password_credentials(user_id,password_hash,changed_at_ms) VALUES(?,?,1)`, testOwnerID, string(hash)); err != nil {
				t.Fatal(err)
			}
			client := loginAs(t, s, string(testOwnerID)+"@example.com")
			post := func(path, body string) *httptest.ResponseRecorder {
				return client.do(http.MethodPost, path, []byte(body), map[string]string{"Content-Type": "application/json", "X-CSRF-Token": client.csrfToken()})
			}
			checkout := post("/api/billing/checkout", `{"characters":1,"interval":"`+interval+`","mutation_key":"initial-plan"}`)
			if checkout.Code != http.StatusOK {
				t.Fatalf("checkout: %d %s", checkout.Code, checkout.Body.String())
			}
			if err = fake.Pay(fake.Snapshot().Sessions[0].ID, stripefake.Paid); err != nil {
				t.Fatal(err)
			}
			s.reconcileAllBilling(t.Context())
			preview := post("/api/billing/increases/preview", `{"characters":3}`)
			if preview.Code != http.StatusOK {
				t.Fatalf("preview: %d %s", preview.Code, preview.Body.String())
			}
			var quote struct {
				AmountCents       int64 `json:"amount_cents"`
				CurrentCapacity   int   `json:"current_capacity"`
				ResultingCapacity int   `json:"resulting_capacity"`
			}
			if err = json.Unmarshal(preview.Body.Bytes(), &quote); err != nil || quote.AmountCents <= 0 || quote.CurrentCapacity != 1 || quote.ResultingCapacity != 3 {
				t.Fatalf("quote: %+v %v", quote, err)
			}
			increase := post("/api/billing/increases", `{"characters":3,"mutation_key":"add-pack-one"}`)
			if increase.Code != http.StatusOK {
				t.Fatalf("increase: %d %s", increase.Code, increase.Body.String())
			}
			if got := billingOf(t, client); got.Capacity != 1 {
				t.Fatalf("pending capacity: %+v", got)
			}
			if err = fake.SettleUpgrade(fake.Snapshot().Subscriptions[0].ID, true); err != nil {
				t.Fatal(err)
			}
			s.reconcileAllBilling(t.Context())
			if got := billingOf(t, client); got.Capacity != 3 {
				t.Fatalf("settled capacity: %+v", got)
			}
			if duplicate := post("/api/billing/increases", `{"characters":3,"mutation_key":"add-pack-one"}`); duplicate.Code != http.StatusOK {
				t.Fatalf("duplicate increase: %d %s", duplicate.Code, duplicate.Body.String())
			}
			if changed := post("/api/billing/increases", `{"characters":5,"mutation_key":"add-pack-one"}`); changed.Code != http.StatusConflict {
				t.Fatalf("changed mutation key: %d %s", changed.Code, changed.Body.String())
			}
			failed := post("/api/billing/increases", `{"characters":5,"mutation_key":"second-pack-failed"}`)
			if failed.Code != http.StatusOK {
				t.Fatalf("second increase: %d %s", failed.Code, failed.Body.String())
			}
			if err := fake.SettleUpgrade(fake.Snapshot().Subscriptions[0].ID, false); err != nil {
				t.Fatal(err)
			}
			s.reconcileAllBilling(t.Context())
			if got := billingOf(t, client); got.Capacity != 3 || got.PendingIncreaseID != "" {
				t.Fatalf("failed invoice changed capacity: %+v", got)
			}
			if retry := post("/api/billing/increases", `{"characters":5,"mutation_key":"second-pack-failed"}`); retry.Code != http.StatusOK {
				t.Fatalf("retry failed intent: %d %s", retry.Code, retry.Body.String())
			}
			if err := fake.NearPeriodEnd(fake.Snapshot().Subscriptions[0].ID); err != nil {
				t.Fatal(err)
			}
			balance := post("/api/billing/increases", `{"characters":5,"mutation_key":"balance-settlement"}`)
			if balance.Code != http.StatusOK {
				t.Fatalf("balance increase: %d %s", balance.Code, balance.Body.String())
			}
			if got := billingOf(t, client); got.Capacity != 5 {
				t.Fatalf("balance settlement: %+v", got)
			}
			s.reconcileAllBilling(t.Context())
			if got := billingOf(t, client); got.Capacity != 5 {
				t.Fatalf("duplicate reconcile: %+v", got)
			}
		})
	}
}
