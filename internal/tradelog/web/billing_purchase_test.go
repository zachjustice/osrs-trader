package web

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/billing"
	"github.com/zachjustice/osrs-trader/internal/billing/stripefake"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/journal/journaltest"
)

func TestBillingPreviewUsesCharacterCapacityPrices(t *testing.T) {
	fake := stripefake.New(stripefake.Options{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip"})
	provider := httptest.NewServer(fake.Handler())
	defer provider.Close()
	s := mustNewServer(t, Config{JournalPath: journaltest.Fresh(t, createFreshJournal), Billing: billing.NewClient(billing.Config{
		SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip", ProductID: "prod_test_flip", Prices: billing.Prices{Monthly: "price_test_monthly", Annual: "price_test_annual"},
	}, provider.URL)})
	s.security = SecurityConfig{Origin: "https://example.com", scheme: "https", host: "example.com"}
	for _, tc := range []struct {
		capacity int
		interval string
		cents    int64
	}{
		{1, "monthly", 100}, {3, "monthly", 200}, {5, "monthly", 300}, {7, "monthly", 400},
		{1, "annual", 1000}, {3, "annual", 2000}, {5, "annual", 3000}, {7, "annual", 4000},
	} {
		t.Run(tc.interval+"-"+strconv.Itoa(tc.capacity), func(t *testing.T) {
			rr := httptest.NewRecorder()
			s.Handler().ServeHTTP(rr, asPrincipal(secureRequest(http.MethodGet, "/api/billing/preview?characters="+strconv.Itoa(tc.capacity)+"&interval="+tc.interval), testOwnerID))
			if rr.Code != http.StatusOK {
				t.Fatalf("preview = %d: %s", rr.Code, rr.Body.String())
			}
			var preview billingPreview
			if err := json.Unmarshal(rr.Body.Bytes(), &preview); err != nil {
				t.Fatal(err)
			}
			if preview.Characters != tc.capacity || preview.AmountCents != tc.cents || string(preview.Interval) != tc.interval || preview.Currency != "usd" {
				t.Errorf("preview = %+v", preview)
			}
		})
	}
}

func TestSignedStripeEventsReconcileCurrentPaymentState(t *testing.T) {
	fake := stripefake.New(stripefake.Options{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip"})
	provider := httptest.NewServer(fake.Handler())
	defer provider.Close()
	fake.SetPublicURL(provider.URL)
	s := mustNewServer(t, Config{JournalPath: journaltest.Fresh(t, createFreshJournal), Billing: billing.NewClient(billing.Config{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip", ProductID: "prod_test_flip", Prices: billing.Prices{Monthly: "price_test_monthly", Annual: "price_test_annual"}}, provider.URL)})
	s.security = SecurityConfig{Origin: "https://example.com", scheme: "https", host: "example.com"}
	alt := seedAlternateCharacter(t, s.journalPath, testOwnerID)
	hash, err := auth.HashPassword([]byte(authTestPassword))
	if err != nil {
		t.Fatal(err)
	}
	db := openJournalFile(t, s.journalPath)
	if _, err := db.Exec(`UPDATE users SET email_verified_at_ms=1 WHERE user_id=?`, testOwnerID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO password_credentials(user_id,password_hash,changed_at_ms) VALUES(?,?,1)`, testOwnerID, string(hash)); err != nil {
		t.Fatal(err)
	}
	client := loginAs(t, s, string(testOwnerID)+"@example.com")
	request := []byte(`{"characters":3,"interval":"monthly","mutation_key":"purchase-key","target_character_id":"` + alt + `"}`)
	rr := client.do(http.MethodPost, "/api/billing/checkout", request, map[string]string{"Content-Type": "application/json", "X-CSRF-Token": client.csrfToken()})
	if rr.Code != http.StatusOK {
		t.Fatalf("checkout = %d: %s", rr.Code, rr.Body.String())
	}
	state := fake.Snapshot()
	if len(state.Sessions) != 1 {
		t.Fatalf("sessions = %+v", state.Sessions)
	}
	if err := fake.Pay(state.Sessions[0].ID, stripefake.Processing); err != nil {
		t.Fatal(err)
	}
	events := fake.Events()
	if len(events) == 0 {
		t.Fatal("no events")
	}
	deliver := func(payload []byte, signature string) int {
		req := secureRequest(http.MethodPost, "/api/billing/stripe-webhook")
		req.Body = io.NopCloser(bytes.NewReader(payload))
		req.Header.Set("Stripe-Signature", signature)
		rr := httptest.NewRecorder()
		s.SecureHandler().ServeHTTP(rr, req)
		return rr.Code
	}
	if status := deliver(events[0].Payload, ""); status != http.StatusBadRequest {
		t.Fatalf("missing signature = %d", status)
	}
	if status := deliver([]byte(`{"id":"forged"}`), stripefake.Sign("whsec_test_flip", events[0].Payload, time.Now())); status != http.StatusBadRequest {
		t.Fatalf("forged body = %d", status)
	}
	if status := deliver(events[0].Payload, stripefake.Sign("whsec_test_flip", events[0].Payload, time.Now())); status != http.StatusOK {
		t.Fatalf("processing webhook = %d", status)
	}
	if got := billingOfRaw(t, s); got.Plan != "free" {
		t.Fatalf("processing grants access: %+v", got)
	}
	if err := fake.Settle(fake.Snapshot().Subscriptions[0].ID, true); err != nil {
		t.Fatal(err)
	}
	paidEvents := fake.Events()
	paidEvent := paidEvents[len(paidEvents)-1]
	if status := deliver(paidEvent.Payload, stripefake.Sign("whsec_test_flip", paidEvent.Payload, time.Now())); status != http.StatusOK {
		t.Fatalf("paid webhook = %d", status)
	}
	// Deliver the oldest event again after payment. Reconciliation reads the
	// current subscription and cannot roll the paid decision backward.
	if status := deliver(events[0].Payload, stripefake.Sign("whsec_test_flip", events[0].Payload, time.Now())); status != http.StatusOK {
		t.Fatalf("reordered webhook = %d", status)
	}
	if got := billingOfRaw(t, s); got.Plan != "paid" || got.Capacity != 3 {
		t.Fatalf("paid summary = %+v", got)
	}
	characters, err := ownerOf(t, s.journalPath).Characters().List(t.Context(), nowMS())
	if err != nil || characters.SlotCapacity != 3 || characters.SlotsAssigned != 2 {
		t.Fatalf("assignments = %+v: %v", characters, err)
	}
}

func billingOfRaw(t *testing.T, s *Server) billingResponse {
	t.Helper()
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, asPrincipal(httptest.NewRequest(http.MethodGet, "/api/billing", nil), testOwnerID))
	if rr.Code != http.StatusOK {
		t.Fatalf("billing = %d: %s", rr.Code, rr.Body.String())
	}
	return decode[billingResponse](t, rr.Body.Bytes())
}

func TestCheckoutOnlyGrantsCapacityAfterStripeConfirmsPayment(t *testing.T) {
	fake := stripefake.New(stripefake.Options{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip"})
	provider := httptest.NewServer(fake.Handler())
	defer provider.Close()
	fake.SetPublicURL(provider.URL)
	s := mustNewServer(t, Config{
		JournalPath: journaltest.Fresh(t, createFreshJournal),
		Billing: billing.NewClient(billing.Config{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip", ProductID: "prod_test_flip",
			Prices: billing.Prices{Monthly: "price_test_monthly", Annual: "price_test_annual"}}, provider.URL),
	})
	s.security = SecurityConfig{Origin: "https://example.com", scheme: "https", host: "example.com"}
	hash, err := auth.HashPassword([]byte(authTestPassword))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := openJournalFile(t, s.journalPath).Exec(`UPDATE users SET email_verified_at_ms=1 WHERE user_id=?`, testOwnerID); err != nil {
		t.Fatal(err)
	}
	if _, err := openJournalFile(t, s.journalPath).Exec(`INSERT INTO password_credentials(user_id,password_hash,changed_at_ms) VALUES(?,?,1)`, testOwnerID, string(hash)); err != nil {
		t.Fatal(err)
	}
	client := loginAs(t, s, string(testOwnerID)+"@example.com")
	postJSON := func(path string, body []byte) *httptest.ResponseRecorder {
		return client.do(http.MethodPost, path, body, map[string]string{"X-CSRF-Token": client.csrfToken(), "Content-Type": "application/json"})
	}
	other := auth.UserID("another-buyer")
	seedAccount(t, s.journalPath, other)
	seedCharacter(t, s.journalPath, other)
	foreign := postJSON("/api/billing/checkout", []byte(`{"characters":3,"interval":"monthly","mutation_key":"foreign-character","target_character_id":"`+characterOf(other)+`"}`))
	unknown := postJSON("/api/billing/checkout", []byte(`{"characters":3,"interval":"monthly","mutation_key":"unknown-character","target_character_id":"00000000-0000-0000-0000-000000000000"}`))
	if foreign.Code != http.StatusNotFound || unknown.Code != foreign.Code || unknown.Body.String() != foreign.Body.String() {
		t.Fatalf("foreign = %d %s; unknown = %d %s", foreign.Code, foreign.Body.String(), unknown.Code, unknown.Body.String())
	}
	request := []byte(`{"characters":3,"interval":"monthly","mutation_key":"buy-three"}`)
	if noCSRF := client.do(http.MethodPost, "/api/billing/checkout", request, map[string]string{"Content-Type": "application/json"}); noCSRF.Code != http.StatusForbidden {
		t.Fatalf("checkout without CSRF = %d: %s", noCSRF.Code, noCSRF.Body.String())
	}
	response := postJSON("/api/billing/checkout", request)
	if response.Code != http.StatusOK {
		t.Fatalf("checkout = %d: %s", response.Code, response.Body.String())
	}
	var checkout struct {
		PurchaseID string `json:"purchase_id"`
		URL        string `json:"url"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &checkout); err != nil || checkout.PurchaseID == "" || checkout.URL == "" {
		t.Fatalf("checkout response = %s: %v", response.Body.String(), err)
	}
	if retry := postJSON("/api/billing/checkout", request); retry.Code != http.StatusOK || retry.Body.String() != response.Body.String() {
		t.Fatalf("retry = %d: %s", retry.Code, retry.Body.String())
	}
	if changed := postJSON("/api/billing/checkout", []byte(`{"characters":5,"interval":"monthly","mutation_key":"buy-three"}`)); changed.Code != http.StatusConflict {
		t.Fatalf("changed key = %d: %s", changed.Code, changed.Body.String())
	}
	if concurrent := postJSON("/api/billing/checkout", []byte(`{"characters":5,"interval":"annual","mutation_key":"another-purchase"}`)); concurrent.Code != http.StatusConflict {
		t.Fatalf("concurrent purchase = %d: %s", concurrent.Code, concurrent.Body.String())
	}
	if got := billingOf(t, client); got.Plan != "free" || got.BillingNotice == nil || got.BillingNotice.Kind != "payment_pending" || got.PendingPurchaseID != checkout.PurchaseID {
		t.Fatalf("pending plan = %+v", got)
	}
	state := fake.Snapshot()
	if len(state.Sessions) != 1 || state.Sessions[0].Quantity != 2 || len(state.Customers) != 1 {
		t.Fatalf("Stripe state = %+v", state)
	}
	if err := fake.Pay(state.Sessions[0].ID, stripefake.Paid); err != nil {
		t.Fatal(err)
	}
	if got := billingOf(t, client); got.Plan != "free" {
		t.Fatalf("unreconciled plan = %+v", got)
	}
	if err := fake.OpenInvoice(fake.Snapshot().Subscriptions[0].ID); err != nil {
		t.Fatal(err)
	}
	if rr := client.postCSRF("/api/billing/purchases/"+checkout.PurchaseID+"/reconcile", nil); rr.Code != http.StatusOK {
		t.Fatalf("open invoice reconcile = %d: %s", rr.Code, rr.Body.String())
	}
	if got := billingOf(t, client); got.Plan != "free" {
		t.Fatalf("open invoice grants access: %+v", got)
	}
	if err := fake.PayInvoice(fake.Snapshot().Subscriptions[0].ID); err != nil {
		t.Fatal(err)
	}
	// The periodic sweep must recover payment even when no event or browser
	// request arrives after settlement.
	s.reconcileAllBilling(t.Context())
	if got := billingOf(t, client); got.Plan != "paid" {
		t.Fatalf("paid plan = %+v", got)
	}
	characters, err := ownerOf(t, s.journalPath).Characters().List(t.Context(), nowMS())
	if err != nil || characters.SlotCapacity != 3 || characters.SlotsAssigned != 1 || characters.Characters[0].SlotKind != journal.SlotPurchased {
		t.Fatalf("paid characters = %+v: %v", characters, err)
	}
	portal := client.postCSRF("/api/billing/portal", nil)
	if portal.Code != http.StatusOK {
		t.Fatalf("portal = %d: %s", portal.Code, portal.Body.String())
	}
	portals := fake.Snapshot().Portals
	if len(portals) != 1 || !portals[0].Features["payment_method_update"] || !portals[0].Features["invoice_history"] || portals[0].Features["subscription_update"] || portals[0].Features["subscription_cancel"] || portals[0].Features["customer_update"] {
		t.Fatalf("portal features = %+v", portals)
	}
}

func TestAbandonedAndFailedInitialPaymentsLeaveFreeAccess(t *testing.T) {
	fake := stripefake.New(stripefake.Options{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip"})
	provider := httptest.NewServer(fake.Handler())
	defer provider.Close()
	fake.SetPublicURL(provider.URL)
	s := mustNewServer(t, Config{JournalPath: journaltest.Fresh(t, createFreshJournal), Billing: billing.NewClient(billing.Config{
		SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip", ProductID: "prod_test_flip",
		Prices: billing.Prices{Monthly: "price_test_monthly", Annual: "price_test_annual"},
	}, provider.URL)})
	s.security = SecurityConfig{Origin: "https://example.com", scheme: "https", host: "example.com"}
	hash, err := auth.HashPassword([]byte(authTestPassword))
	if err != nil {
		t.Fatal(err)
	}
	db := openJournalFile(t, s.journalPath)
	if _, err := db.Exec(`UPDATE users SET email_verified_at_ms=1 WHERE user_id=?`, testOwnerID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO password_credentials(user_id,password_hash,changed_at_ms) VALUES(?,?,1)`, testOwnerID, string(hash)); err != nil {
		t.Fatal(err)
	}
	client := loginAs(t, s, string(testOwnerID)+"@example.com")
	checkout := func(key string) string {
		t.Helper()
		request := []byte(`{"characters":3,"interval":"monthly","mutation_key":"` + key + `"}`)
		rr := client.do(http.MethodPost, "/api/billing/checkout", request, map[string]string{"Content-Type": "application/json", "X-CSRF-Token": client.csrfToken()})
		if rr.Code != http.StatusOK {
			t.Fatalf("checkout %s = %d: %s", key, rr.Code, rr.Body.String())
		}
		var out checkoutResponse
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.PurchaseID
	}
	reconcile := func(id, want string) {
		t.Helper()
		rr := client.postCSRF("/api/billing/purchases/"+id+"/reconcile", nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("reconcile = %d: %s", rr.Code, rr.Body.String())
		}
		var p purchaseResponse
		if err := json.Unmarshal(rr.Body.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		if p.Status != want {
			t.Fatalf("purchase status = %q, want %q", p.Status, want)
		}
		if got := billingOf(t, client); got.Plan != "free" || got.Capacity != 0 {
			t.Fatalf("unpaid purchase grants access: %+v", got)
		}
	}
	abandoned := checkout("abandoned-purchase")
	first := fake.Snapshot().Sessions[0].ID
	if err := fake.Expire(first); err != nil {
		t.Fatal(err)
	}
	reconcile(abandoned, "abandoned")
	failed := checkout("failed-purchase")
	second := fake.Snapshot().Sessions[1].ID
	if err := fake.Pay(second, stripefake.Processing); err != nil {
		t.Fatal(err)
	}
	sub := fake.Snapshot().Subscriptions[0].ID
	if err := fake.Settle(sub, false); err != nil {
		t.Fatal(err)
	}
	reconcile(failed, "failed")
}
