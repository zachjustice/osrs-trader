package web

import (
	"encoding/json"
	"fmt"
	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/billing"
	"github.com/zachjustice/quality-flipping-algorithm/internal/billing/stripefake"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal/journaltest"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestReductionSchedulesNamedSelectionAndAppliesAtPaidBoundary(t *testing.T) {
	fake := stripefake.New(stripefake.Options{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip"})
	var failFutureUpdate atomic.Bool
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failFutureUpdate.Load() && r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/subscription_schedules/") {
			http.Error(w, "future update unavailable", http.StatusBadRequest)
			return
		}
		fake.Handler().ServeHTTP(w, r)
	}))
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
	kept := seedAlternateCharacter(t, s.journalPath, testOwnerID)
	client := loginAs(t, s, string(testOwnerID)+"@example.com")
	post := func(path, body string) *httptest.ResponseRecorder {
		return client.do(http.MethodPost, path, []byte(body), map[string]string{"Content-Type": "application/json", "X-CSRF-Token": client.csrfToken()})
	}
	checkout := post("/api/billing/checkout", fmt.Sprintf(`{"characters":3,"interval":"monthly","mutation_key":"first-purchase","target_character_id":%q}`, kept))
	if checkout.Code != 200 {
		t.Fatalf("checkout: %d %s", checkout.Code, checkout.Body.String())
	}
	if err = fake.Pay(fake.Snapshot().Sessions[0].ID, stripefake.Paid); err != nil {
		t.Fatal(err)
	}
	s.reconcileAllBilling(t.Context())
	preview := post("/api/billing/reductions/preview", fmt.Sprintf(`{"characters":1,"kept_character_ids":[%q]}`, kept))
	var quote reductionPreview
	if preview.Code != 200 || json.Unmarshal(preview.Body.Bytes(), &quote) != nil || quote.CurrentCapacity != 3 || quote.FutureCapacity != 1 || quote.FutureAmountCents != 100 || len(quote.KeptCharacters) != 1 || quote.KeptCharacters[0].CharacterID != kept {
		t.Fatalf("preview: %d %s", preview.Code, preview.Body.String())
	}
	foreign := post("/api/billing/reductions", `{"characters":1,"kept_character_ids":["foreign"],"revision":0,"mutation_key":"foreign-selection"}`)
	if foreign.Code != 404 {
		t.Fatalf("foreign: %d %s", foreign.Code, foreign.Body.String())
	}
	other := "e3380000-0000-4000-8000-000000000340"
	if _, err := db.Exec(`INSERT INTO characters(character_id,user_id,account_hash,display_name,membership,linked_at_ms) VALUES(?,?,340340,'Concurrent Character','unknown',1)`, other, testOwnerID); err != nil {
		t.Fatal(err)
	}
	oversized := post("/api/billing/reductions/preview", fmt.Sprintf(`{"characters":1,"kept_character_ids":[%q,%q]}`, kept, other))
	if oversized.Code != 422 {
		t.Fatalf("oversized: %d %s", oversized.Code, oversized.Body.String())
	}
	previewGone := post("/api/billing/reductions/preview", fmt.Sprintf(`{"characters":1,"kept_character_ids":[%q]}`, other))
	if previewGone.Code != 200 {
		t.Fatalf("preview concurrent Character: %d %s", previewGone.Code, previewGone.Body.String())
	}
	if _, err := db.Exec(`DELETE FROM characters WHERE user_id=? AND character_id=?`, testOwnerID, other); err != nil {
		t.Fatal(err)
	}
	gone := post("/api/billing/reductions", fmt.Sprintf(`{"characters":1,"kept_character_ids":[%q],"revision":0,"mutation_key":"gone-character"}`, other))
	if gone.Code != 404 {
		t.Fatalf("removed Character: %d %s", gone.Code, gone.Body.String())
	}
	request := fmt.Sprintf(`{"characters":1,"kept_character_ids":[%q],"revision":0,"mutation_key":"reduce-first"}`, kept)
	failFutureUpdate.Store(true)
	failed := post("/api/billing/reductions", request)
	if failed.Code != http.StatusServiceUnavailable {
		t.Fatalf("provider failure: %d %s", failed.Code, failed.Body.String())
	}
	failFutureUpdate.Store(false)
	set := post("/api/billing/reductions", request)
	if set.Code != 200 {
		t.Fatalf("same-key retry: %d %s", set.Code, set.Body.String())
	}
	var futureUpdates int
	for _, req := range fake.Requests() {
		if req.Method == http.MethodPost && strings.HasPrefix(req.Path, "/v1/subscription_schedules/") {
			futureUpdates++
		}
	}
	if futureUpdates != 1 {
		t.Fatalf("same-key retry did not update provider future: %d updates", futureUpdates)
	}
	if got := billingOf(t, client); got.Capacity != 3 || got.Future == nil || got.Future.Capacity != 1 {
		t.Fatalf("scheduled summary: %+v", got)
	}
	if retry := post("/api/billing/reductions", fmt.Sprintf(`{"characters":1,"kept_character_ids":[%q],"revision":0,"mutation_key":"reduce-first"}`, kept)); retry.Code != 200 {
		t.Fatalf("retry: %d %s", retry.Code, retry.Body.String())
	}
	if changed := post("/api/billing/reductions", `{"characters":1,"revision":0,"mutation_key":"reduce-first"}`); changed.Code != 409 || !strings.Contains(changed.Body.String(), "mutation_conflict") {
		t.Fatalf("changed key: %d %s", changed.Code, changed.Body.String())
	}
	if stale := post("/api/billing/reductions", `{"characters":1,"revision":0,"mutation_key":"reduce-stale"}`); stale.Code != 409 || !strings.Contains(stale.Body.String(), "stale_preview") {
		t.Fatalf("stale: %d %s", stale.Code, stale.Body.String())
	}
	sub := fake.Snapshot().Subscriptions[0].ID
	if err = fake.OpenInvoice(sub); err != nil {
		t.Fatal(err)
	}
	s.reconcileAllBilling(t.Context())
	if got := billingOf(t, client); got.Capacity != 3 {
		t.Fatalf("unsettled: %+v", got)
	}
	if err = fake.PayInvoice(sub); err != nil {
		t.Fatal(err)
	}
	s.reconcileAllBilling(t.Context())
	got := billingOf(t, client)
	if got.Capacity != 1 {
		t.Fatalf("paid reduction: %+v", got)
	}
	retryBody := fmt.Sprintf(`{"characters":1,"kept_character_ids":[%q],"revision":0,"mutation_key":"reduce-first"}`, kept)
	if retry := post("/api/billing/reductions", retryBody); retry.Code != 200 || retry.Body.String() != set.Body.String() {
		t.Fatalf("boundary retry: %d %s, want %s", retry.Code, retry.Body.String(), set.Body.String())
	}
	edit := post("/api/billing/renewal", fmt.Sprintf(`{"renew":false,"revision":%d,"mutation_key":"later-renewal-edit"}`, got.FutureRevision))
	if edit.Code != 200 {
		t.Fatalf("later edit: %d %s", edit.Code, edit.Body.String())
	}
	if retry := post("/api/billing/reductions", retryBody); retry.Code != 200 || retry.Body.String() != set.Body.String() {
		t.Fatalf("retry after edit: %d %s, want %s", retry.Code, retry.Body.String(), set.Body.String())
	}
	if later := billingOf(t, client); later.Future == nil || later.Future.Renew {
		t.Fatalf("retry changed later edit: %+v", later)
	}
	if changed := post("/api/billing/reductions", `{"characters":1,"revision":0,"mutation_key":"reduce-first"}`); changed.Code != 409 || !strings.Contains(changed.Body.String(), "mutation_conflict") {
		t.Fatalf("changed key after boundary: %d %s", changed.Code, changed.Body.String())
	}
}
