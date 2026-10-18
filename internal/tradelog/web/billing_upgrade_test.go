package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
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
			prorationDates := map[string]int64{}
			increasePost := func(characters int, key string, target ...string) *httptest.ResponseRecorder {
				if prorationDates[key] == 0 {
					preview := post("/api/billing/increases/preview", fmt.Sprintf(`{"characters":%d}`, characters))
					if preview.Code != http.StatusOK {
						t.Fatalf("preview: %d %s", preview.Code, preview.Body.String())
					}
					var quote struct {
						ProrationDate int64 `json:"proration_date"`
					}
					if err := json.Unmarshal(preview.Body.Bytes(), &quote); err != nil {
						t.Fatal(err)
					}
					prorationDates[key] = quote.ProrationDate
				}
				targetField := ""
				if len(target) != 0 {
					targetField = fmt.Sprintf(`,"target_character_id":%q`, target[0])
				}
				return post("/api/billing/increases", fmt.Sprintf(`{"characters":%d,"mutation_key":%q,"proration_date":%d%s}`, characters, key, prorationDates[key], targetField))
			}
			checkout := post("/api/billing/checkout", `{"characters":1,"interval":"`+interval+`","mutation_key":"initial-plan"}`)
			if checkout.Code != http.StatusOK {
				t.Fatalf("checkout: %d %s", checkout.Code, checkout.Body.String())
			}
			if err = fake.Pay(fake.Snapshot().Sessions[0].ID, stripefake.Paid); err != nil {
				t.Fatal(err)
			}
			s.reconcileAllBilling(t.Context())
			if err := fake.SetCredit(fake.Snapshot().Customers[0].ID, 30); err != nil {
				t.Fatal(err)
			}
			var activeTarget string
			if err := db.QueryRow(`SELECT character_id FROM character_assignments WHERE user_id=? AND ended_at_ms IS NULL LIMIT 1`, testOwnerID).Scan(&activeTarget); err != nil {
				t.Fatal(err)
			}
			preview := post("/api/billing/increases/preview", `{"characters":3}`)
			if preview.Code != http.StatusOK {
				t.Fatalf("preview: %d %s", preview.Code, preview.Body.String())
			}
			var quote struct {
				AmountCents       int64 `json:"amount_cents"`
				CurrentCapacity   int   `json:"current_capacity"`
				ResultingCapacity int   `json:"resulting_capacity"`
				ProrationDate     int64 `json:"proration_date"`
			}
			if err = json.Unmarshal(preview.Body.Bytes(), &quote); err != nil || quote.AmountCents <= 0 || quote.CurrentCapacity != 1 || quote.ResultingCapacity != 3 || quote.ProrationDate <= 0 {
				t.Fatalf("quote: %+v %v", quote, err)
			}
			wantAmount := int64(70)
			if interval == "annual" {
				wantAmount = 970
			}
			if quote.AmountCents != wantAmount {
				t.Fatalf("quote includes renewal or misses credit: %+v", quote)
			}
			active := post("/api/billing/increases", fmt.Sprintf(`{"characters":3,"mutation_key":"active-target-key","target_character_id":%q,"proration_date":%d}`, activeTarget, quote.ProrationDate))
			if active.Code != http.StatusConflict || !strings.Contains(active.Body.String(), "target_assigned") {
				t.Fatalf("active target: %d %s", active.Code, active.Body.String())
			}
			lateTarget := "e3380000-0000-4000-8000-000000000002"
			if _, err := db.Exec(`INSERT INTO characters(character_id,user_id,account_hash,membership,linked_at_ms) VALUES(?,?,?,'unknown',1)`, lateTarget, testOwnerID, "increase-target-"+interval); err != nil {
				t.Fatal(err)
			}
			increase := increasePost(3, "add-pack-one", lateTarget)
			if increase.Code != http.StatusOK {
				t.Fatalf("increase: %d %s", increase.Code, increase.Body.String())
			}
			var freeSlot string
			if err := db.QueryRow(`SELECT s.slot_id FROM character_slots s WHERE s.user_id=? AND s.kind='free' AND NOT EXISTS(SELECT 1 FROM character_assignments a WHERE a.slot_id=s.slot_id AND a.ended_at_ms IS NULL)`, testOwnerID).Scan(&freeSlot); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`INSERT INTO character_assignments(assignment_id,user_id,slot_id,character_id,assigned_at_ms) VALUES(?,?,?,?,?)`, "late-increase-target-"+interval, testOwnerID, freeSlot, lateTarget, nowMS()); err != nil {
				t.Fatal(err)
			}
			wantDate := fmt.Sprint(prorationDates["add-pack-one"])
			var previewDate, updateDate bool
			for _, request := range fake.Requests() {
				if request.Path == "/v1/invoices/create_preview" && len(request.Form["subscription_details[proration_date]"]) > 0 && request.Form["subscription_details[proration_date]"][0] == wantDate {
					previewDate = true
				}
				if strings.HasPrefix(request.Path, "/v1/subscriptions/") && request.Method == http.MethodPost && len(request.Form["proration_date"]) > 0 && request.Form["proration_date"][0] == wantDate {
					updateDate = true
				}
			}
			if !previewDate || !updateDate {
				t.Fatalf("preview/update proration dates differ: %+v", fake.Requests())
			}
			if got := billingOf(t, client); got.Capacity != 1 {
				t.Fatalf("pending capacity: %+v", got)
			}
			if err = fake.SettleUpgrade(fake.Snapshot().Subscriptions[0].ID, true); err != nil {
				t.Fatal(err)
			}
			if err = fake.OpenInvoice(fake.Snapshot().Subscriptions[0].ID); err != nil {
				t.Fatal(err)
			}
			s.reconcileAllBilling(t.Context())
			if got := billingOf(t, client); got.Capacity != 3 || got.PendingIncreaseID != "" {
				t.Fatalf("settled capacity: %+v", got)
			}
			var targetAssignments int
			if err := db.QueryRow(`SELECT count(*) FROM character_assignments WHERE user_id=? AND character_id=? AND ended_at_ms IS NULL`, testOwnerID, lateTarget).Scan(&targetAssignments); err != nil || targetAssignments != 1 {
				t.Fatalf("late target assignments = %d, %v", targetAssignments, err)
			}
			if duplicate := increasePost(3, "add-pack-one", lateTarget); duplicate.Code != http.StatusOK {
				t.Fatalf("duplicate increase: %d %s", duplicate.Code, duplicate.Body.String())
			}
			if changed := increasePost(5, "add-pack-one", lateTarget); changed.Code != http.StatusConflict {
				t.Fatalf("changed mutation key: %d %s", changed.Code, changed.Body.String())
			}
			failed := increasePost(5, "second-pack-failed")
			if failed.Code != http.StatusOK {
				t.Fatalf("second increase: %d %s", failed.Code, failed.Body.String())
			}
			if err := fake.SettleUpgrade(fake.Snapshot().Subscriptions[0].ID, false); err != nil {
				t.Fatal(err)
			}
			if err := fake.OpenInvoice(fake.Snapshot().Subscriptions[0].ID); err != nil {
				t.Fatal(err)
			}
			s.reconcileAllBilling(t.Context())
			if got := billingOf(t, client); got.Capacity != 3 || got.PendingIncreaseID != "" {
				t.Fatalf("failed invoice changed capacity: %+v", got)
			}
			if retry := increasePost(5, "second-pack-failed"); retry.Code != http.StatusOK {
				t.Fatalf("retry failed intent: %d %s", retry.Code, retry.Body.String())
			}
			if err := fake.NearPeriodEnd(fake.Snapshot().Subscriptions[0].ID); err != nil {
				t.Fatal(err)
			}
			near := post("/api/billing/increases/preview", `{"characters":5}`)
			var nearQuote struct {
				AmountCents int64 `json:"amount_cents"`
			}
			if near.Code != http.StatusOK || json.Unmarshal(near.Body.Bytes(), &nearQuote) != nil || nearQuote.AmountCents < 1 || nearQuote.AmountCents >= 50 {
				t.Fatalf("near-period quote: %d %s", near.Code, near.Body.String())
			}
			balance := increasePost(5, "balance-settlement")
			if balance.Code != http.StatusOK {
				t.Fatalf("balance increase: %d %s", balance.Code, balance.Body.String())
			}
			if got := billingOf(t, client); got.Capacity != 5 {
				t.Fatalf("balance settlement: %+v", got)
			}
			state := fake.Snapshot()
			var carried bool
			for _, invoice := range state.Invoices {
				if invoice.Amount == nearQuote.AmountCents && invoice.AmountDue == 0 && invoice.Status == "paid" {
					carried = true
				}
			}
			if state.Customers[0].Balance != nearQuote.AmountCents || !carried {
				t.Fatalf("balance settlement: %+v", state)
			}
			s.reconcileAllBilling(t.Context())
			if got := billingOf(t, client); got.Capacity != 5 {
				t.Fatalf("duplicate reconcile: %+v", got)
			}
			previousInvoices := make(map[string]bool, len(state.Invoices))
			for _, invoice := range state.Invoices {
				previousInvoices[invoice.ID] = true
			}
			later := post("/api/billing/increases/preview", `{"characters":7}`)
			var laterQuote struct {
				AmountCents int64 `json:"amount_cents"`
			}
			if later.Code != http.StatusOK || json.Unmarshal(later.Body.Bytes(), &laterQuote) != nil {
				t.Fatalf("later quote: %d %s", later.Code, later.Body.String())
			}
			laterIncrease := increasePost(7, "after-balance-settlement")
			if laterIncrease.Code != http.StatusOK {
				t.Fatalf("later increase: %d %s", laterIncrease.Code, laterIncrease.Body.String())
			}
			state = fake.Snapshot()
			var latestAmount int64
			for _, invoice := range state.Invoices {
				if !previousInvoices[invoice.ID] {
					latestAmount = invoice.Amount
				}
			}
			if laterQuote.AmountCents != latestAmount+nearQuote.AmountCents {
				t.Fatalf("later quote %d excludes balance %d from proration %d", laterQuote.AmountCents, nearQuote.AmountCents, latestAmount)
			}
		})
	}
}
