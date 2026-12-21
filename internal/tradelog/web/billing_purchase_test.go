package web

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/billing"
	"github.com/zachjustice/quality-flipping-algorithm/internal/billing/stripefake"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal/journaltest"
)

func TestBillingSweepRecoversEachPurchaseCreationGap(t *testing.T) {
	for _, gap := range []string{"before_customer", "before_customer_write", "before_checkout_write"} {
		t.Run(gap, func(t *testing.T) {
			fake := stripefake.New(stripefake.Options{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip"})
			provider := httptest.NewServer(fake.Handler())
			defer provider.Close()
			fake.SetPublicURL(provider.URL)
			s := mustNewServer(t, Config{JournalPath: journaltest.Fresh(t, createFreshJournal), Billing: billing.NewClient(billing.Config{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip", ProductID: "prod_test_flip", Prices: billing.Prices{Monthly: "price_test_monthly", Annual: "price_test_annual"}}, provider.URL)})
			s.security = SecurityConfig{Origin: "https://example.com", scheme: "https", host: "example.com"}
			owner := ownerOf(t, s.journalPath)
			repo := owner.Billing()
			plan, _ := billing.ParsePlan(1, "monthly")
			p, err := repo.StartPurchase(t.Context(), "purchase-key", plan, "", s.security.Origin, nowMS())
			if err != nil {
				t.Fatal(err)
			}
			if gap != "before_customer" {
				customer, err := s.billing.CreateCustomer(t.Context(), string(testOwnerID))
				if err != nil {
					t.Fatal(err)
				}
				if gap == "before_checkout_write" {
					if err := repo.SetCustomer(t.Context(), customer); err != nil {
						t.Fatal(err)
					}
					path := "/billing?purchase=" + p.ID
					if _, err := s.billing.CreateCheckout(t.Context(), billing.CheckoutRequest{AccountRef: string(testOwnerID), PurchaseID: p.ID, CustomerID: customer, Plan: plan, SuccessURL: s.security.Origin + path, CancelURL: s.security.Origin + path, ExpiresAt: time.UnixMilli(p.CheckoutExpiresAtMs)}); err != nil {
						t.Fatal(err)
					}
				}
			}
			s.reconcileAllBilling(t.Context())
			s.reconcileAllBilling(t.Context())
			got, err := repo.Snapshot(t.Context())
			state := fake.Snapshot()
			if err != nil || got.CustomerID == "" || len(got.Purchases) != 1 || got.Purchases[0].SessionID == "" || len(state.Customers) != 1 || len(state.Sessions) != 1 {
				t.Fatalf("unrecovered %s: %+v, %+v, %v", gap, got, state, err)
			}
			if err := fake.Pay(state.Sessions[0].ID, stripefake.Paid); err != nil {
				t.Fatal(err)
			}
			s.reconcileAllBilling(t.Context())
			got, err = repo.Snapshot(t.Context())
			if err != nil || got.Capacity != 1 || got.Purchases[0].Status != "completed" {
				t.Fatalf("payment after recovery: %+v, %v", got, err)
			}
		})
	}
}

func TestCheckoutRequestStaysIdenticalAcrossLostWriteAndConcurrentRetry(t *testing.T) {
	fake := stripefake.New(stripefake.Options{SecretKey: "sk_test_flip"})
	provider := httptest.NewServer(fake.Handler())
	defer provider.Close()
	fake.SetPublicURL(provider.URL)
	s := mustNewServer(t, Config{JournalPath: journaltest.Fresh(t, createFreshJournal), Billing: billing.NewClient(billing.Config{SecretKey: "sk_test_flip", ProductID: "prod_test_flip", Prices: billing.Prices{Monthly: "price_test_monthly", Annual: "price_test_annual"}}, provider.URL)})
	s.security = SecurityConfig{Origin: "https://example.com", scheme: "https", host: "example.com"}
	owner := ownerOf(t, s.journalPath)
	repo := owner.Billing()
	plan, _ := billing.ParsePlan(3, "annual")
	p, err := repo.StartPurchase(t.Context(), "purchase-key", plan, "", s.security.Origin, nowMS())
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.ensureBillingCheckout(t.Context(), owner, p)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate the lost journal write after Stripe returned the Session.
	if _, err := openJournalFile(t, s.journalPath).Exec(`UPDATE billing_purchases SET session_id=NULL,checkout_url=NULL WHERE purchase_id=?`, p.ID); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errCh := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); _, err := s.ensureBillingCheckout(t.Context(), owner, p); errCh <- err }()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatal(err)
		}
	}
	got, err := repo.Snapshot(t.Context())
	if err != nil || got.Purchases[0].SessionID != first.ID || len(fake.Snapshot().Sessions) != 1 {
		t.Fatalf("concurrent recovery: %+v, %v", got, err)
	}
	path := "/billing?purchase=" + p.ID
	request := billing.CheckoutRequest{AccountRef: string(testOwnerID), PurchaseID: p.ID, CustomerID: got.CustomerID, Plan: plan, SuccessURL: s.security.Origin + path, CancelURL: s.security.Origin + path, ExpiresAt: time.UnixMilli(p.CheckoutExpiresAtMs)}
	if _, err := s.billing.CreateCheckout(t.Context(), request); err != nil {
		t.Fatalf("same keyed parameters: %v", err)
	}
	request.ExpiresAt = request.ExpiresAt.Add(time.Second)
	if _, err := s.billing.CreateCheckout(t.Context(), request); err == nil {
		t.Fatal("fake accepted changed expires_at on the same idempotency key")
	}
	if p.CheckoutExpiresAtMs-nowMS() < 39*60*1000 {
		t.Fatalf("insufficient Checkout expiry buffer: %d", p.CheckoutExpiresAtMs-nowMS())
	}
}

func TestCheckoutCreationCrossingRecoveryCutoffKeepsPurchasePending(t *testing.T) {
	fake := stripefake.New(stripefake.Options{SecretKey: "sk_test_flip"})
	started := make(chan struct{})
	release := make(chan struct{})
	var pause sync.Once
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/checkout/sessions" {
			pause.Do(func() { close(started) })
			<-release
		}
		fake.Handler().ServeHTTP(w, r)
	}))
	defer provider.Close()
	fake.SetPublicURL(provider.URL)
	s := mustNewServer(t, Config{JournalPath: journaltest.Fresh(t, createFreshJournal), Billing: billing.NewClient(billing.Config{SecretKey: "sk_test_flip", ProductID: "prod_test_flip", Prices: billing.Prices{Monthly: "price_test_monthly", Annual: "price_test_annual"}}, provider.URL)})
	s.security = SecurityConfig{Origin: "https://example.com", scheme: "https", host: "example.com"}
	owner := ownerOf(t, s.journalPath)
	repo := owner.Billing()
	plan, _ := billing.ParsePlan(1, "monthly")
	createdAt := time.Now().Unix()
	p, err := repo.StartPurchase(t.Context(), "purchase-key", plan, "", s.security.Origin, createdAt*1000)
	if err != nil {
		t.Fatal(err)
	}
	customer, err := s.billing.CreateCustomer(t.Context(), string(testOwnerID))
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SetCustomer(t.Context(), customer); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLIP_NOW", strconv.FormatInt(createdAt+8*60, 10))
	type checkoutResult struct {
		checkout billing.Checkout
		err      error
	}
	result := make(chan checkoutResult, 1)
	go func() {
		checkout, err := s.ensureBillingCheckout(t.Context(), owner, p)
		result <- checkoutResult{checkout, err}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("Checkout creation did not reach Stripe")
	}
	// The first request is still at Stripe when the next sweep crosses the
	// creation cutoff, with no Session yet visible to FindCheckout.
	t.Setenv("FLIP_NOW", strconv.FormatInt(createdAt+10*60, 10))
	reconcileErr := s.reconcileBilling(t.Context(), owner, "")
	during, snapshotErr := repo.Snapshot(t.Context())
	_, secondErr := repo.StartPurchase(t.Context(), "another-purchase", plan, "", s.security.Origin, nowMS())
	close(release)
	first := <-result
	if reconcileErr != nil || snapshotErr != nil {
		t.Fatalf("reconcile while Checkout was paused: %v; snapshot: %v", reconcileErr, snapshotErr)
	}
	if len(during.Purchases) != 1 || during.Purchases[0].Status != "pending" {
		t.Fatalf("purchase while Checkout was paused: %+v", during.Purchases)
	}
	if secondErr != journal.ErrBillingPurchasePending {
		t.Fatalf("second purchase = %v, want pending purchase conflict", secondErr)
	}
	if first.err != nil || first.checkout.ID == "" {
		t.Fatalf("first Checkout creation = %+v", first)
	}
	after, err := repo.Snapshot(t.Context())
	if err != nil || after.Purchases[0].SessionID != first.checkout.ID || after.Purchases[0].Status != "pending" || len(fake.Snapshot().Sessions) != 1 {
		t.Fatalf("Session was not recoverable: %+v, %v", after, err)
	}
}

func TestCheckoutAtExpiryRechecksStripeBeforeAbandoning(t *testing.T) {
	fake := stripefake.New(stripefake.Options{SecretKey: "sk_test_flip"})
	var hideNextLookup atomic.Bool
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/checkout/sessions" && hideNextLookup.CompareAndSwap(true, false) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"object":"list","data":[],"has_more":false,"url":"/v1/checkout/sessions"}`)
			return
		}
		fake.Handler().ServeHTTP(w, r)
	}))
	defer provider.Close()
	fake.SetPublicURL(provider.URL)
	s := mustNewServer(t, Config{JournalPath: journaltest.Fresh(t, createFreshJournal), Billing: billing.NewClient(billing.Config{SecretKey: "sk_test_flip", ProductID: "prod_test_flip", Prices: billing.Prices{Monthly: "price_test_monthly", Annual: "price_test_annual"}}, provider.URL)})
	s.security = SecurityConfig{Origin: "https://example.com", scheme: "https", host: "example.com"}
	owner := ownerOf(t, s.journalPath)
	repo := owner.Billing()
	plan, _ := billing.ParsePlan(1, "monthly")
	createdAt := time.Now().Unix()
	p, err := repo.StartPurchase(t.Context(), "purchase-key", plan, "", s.security.Origin, createdAt*1000)
	if err != nil {
		t.Fatal(err)
	}
	customer, err := s.billing.CreateCustomer(t.Context(), string(testOwnerID))
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SetCustomer(t.Context(), customer); err != nil {
		t.Fatal(err)
	}
	path := "/billing?purchase=" + p.ID
	created, err := s.billing.CreateCheckout(t.Context(), billing.CheckoutRequest{AccountRef: string(testOwnerID), PurchaseID: p.ID, CustomerID: customer, Plan: plan, SuccessURL: s.security.Origin + path, CancelURL: s.security.Origin + path, ExpiresAt: time.UnixMilli(p.CheckoutExpiresAtMs)})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLIP_NOW", strconv.FormatInt(createdAt+40*60, 10))
	hideNextLookup.Store(true)
	recovered, err := s.ensureBillingCheckout(t.Context(), owner, p)
	if err != nil || recovered.ID != created.ID {
		t.Fatalf("Checkout at expiry = %+v, %v; want recovered Session %s", recovered, err, created.ID)
	}
	if hideNextLookup.Load() {
		t.Fatal("first Stripe lookup was not exercised")
	}
	after, err := repo.Snapshot(t.Context())
	if err != nil || len(after.Purchases) != 1 || after.Purchases[0].Status != "pending" || after.Purchases[0].SessionID != created.ID {
		t.Fatalf("recovered purchase at expiry: %+v, %v", after, err)
	}
}

func TestUnstartedCheckoutAbandonsAfterFixedExpiry(t *testing.T) {
	fake := stripefake.New(stripefake.Options{SecretKey: "sk_test_flip"})
	provider := httptest.NewServer(fake.Handler())
	defer provider.Close()
	s := mustNewServer(t, Config{JournalPath: journaltest.Fresh(t, createFreshJournal), Billing: billing.NewClient(billing.Config{SecretKey: "sk_test_flip", ProductID: "prod_test_flip", Prices: billing.Prices{Monthly: "price_test_monthly", Annual: "price_test_annual"}}, provider.URL)})
	owner := ownerOf(t, s.journalPath)
	repo := owner.Billing()
	plan, _ := billing.ParsePlan(1, "monthly")
	createdAt := time.Now().Unix()
	p, err := repo.StartPurchase(t.Context(), "purchase-key", plan, "", "https://example.com", createdAt*1000)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLIP_NOW", strconv.FormatInt(createdAt+40*60, 10))
	if _, err := s.ensureBillingCheckout(t.Context(), owner, p); err != journal.ErrBillingPurchaseUnavailable {
		t.Fatalf("expired Checkout = %v, want purchase unavailable", err)
	}
	after, err := repo.Snapshot(t.Context())
	if err != nil || len(after.Purchases) != 1 || after.Purchases[0].Status != "abandoned" {
		t.Fatalf("unstarted purchase after expiry: %+v, %v", after, err)
	}
	if _, err := repo.StartPurchase(t.Context(), "replacement-key", plan, "", "https://example.com", nowMS()); err != nil {
		t.Fatalf("replacement purchase after expiry: %v", err)
	}
}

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
			req := secureRequest(http.MethodPost, "/api/billing/preview")
			req.Body = io.NopCloser(bytes.NewBufferString(`{"characters":` + strconv.Itoa(tc.capacity) + `,"interval":"` + tc.interval + `"}`))
			req.Header.Set("Content-Type", "application/json")
			s.handleBillingPreview(rr, req)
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

func TestBillingPreviewRequiresVerifiedBrowserAndCSRF(t *testing.T) {
	fake := stripefake.New(stripefake.Options{SecretKey: "sk_test_flip"})
	provider := httptest.NewServer(fake.Handler())
	defer provider.Close()
	s := mustNewServer(t, Config{JournalPath: journaltest.Fresh(t, createFreshJournal), Billing: billing.NewClient(billing.Config{SecretKey: "sk_test_flip", ProductID: "prod_test_flip", Prices: billing.Prices{Monthly: "price_test_monthly", Annual: "price_test_annual"}}, provider.URL)})
	s.security = SecurityConfig{Origin: "https://example.com", scheme: "https", host: "example.com"}
	seedCredential(t, s.journalPath, auth.UserID("preview-verified"), "preview-verified@example.com", authTestPassword, "active", true)
	seedCredential(t, s.journalPath, auth.UserID("preview-pending"), "preview-pending@example.com", authTestPassword, "pending", false)
	body := []byte(`{"characters":3,"interval":"monthly"}`)
	headers := map[string]string{"Content-Type": "application/json"}
	if rr := newAuthClient(t, s).do(http.MethodPost, "/api/billing/preview", body, headers); rr.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous preview = %d", rr.Code)
	}
	if rr := loginAs(t, s, "preview-pending@example.com").do(http.MethodPost, "/api/billing/preview", body, headers); rr.Code != http.StatusForbidden {
		t.Fatalf("unverified preview = %d", rr.Code)
	}
	verified := loginAs(t, s, "preview-verified@example.com")
	if rr := verified.do(http.MethodPost, "/api/billing/preview", body, headers); rr.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF = %d", rr.Code)
	}
	headers["X-CSRF-Token"] = verified.csrfToken()
	if rr := verified.do(http.MethodPost, "/api/billing/preview", body, headers); rr.Code != http.StatusOK {
		t.Fatalf("verified preview = %d: %s", rr.Code, rr.Body.String())
	}
	if rr := verified.do(http.MethodGet, "/api/billing/preview?characters=3&interval=monthly", nil, nil); rr.Code == http.StatusOK {
		t.Fatal("public GET preview remained available")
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

func TestCheckoutReplayResumesOnlyLivePurchases(t *testing.T) {
	fake := stripefake.New(stripefake.Options{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip"})
	var priceUnavailable atomic.Bool
	var advanceClockOnLookup atomic.Int64
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/checkout/sessions/") {
			if deadline := advanceClockOnLookup.Swap(0); deadline != 0 {
				if err := os.Setenv("FLIP_NOW", strconv.FormatInt(deadline, 10)); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
			}
		}
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/prices/") && priceUnavailable.Load() {
			http.Error(w, "price unavailable", http.StatusServiceUnavailable)
			return
		}
		fake.Handler().ServeHTTP(w, r)
	}))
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
	checkout := func(key string) checkoutResponse {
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
		return out
	}
	reconcile := func(id, want string) {
		t.Helper()
		rr := client.postCSRF("/api/billing/purchases/"+id+"/reconcile", nil)
		var p purchaseResponse
		if rr.Code != http.StatusOK || json.Unmarshal(rr.Body.Bytes(), &p) != nil || p.Status != want {
			t.Fatalf("reconcile = %d: %s, want %s", rr.Code, rr.Body.String(), want)
		}
	}
	replayEnded := func(key string, first checkoutResponse) {
		t.Helper()
		sessions := len(fake.Snapshot().Sessions)
		got := checkout(key)
		want := checkoutResponse{PurchaseID: first.PurchaseID, Next: "status", URL: "https://example.com/billing?purchase=" + first.PurchaseID}
		if got != want {
			t.Fatalf("replay %s = %+v, want %+v", key, got, want)
		}
		if after := len(fake.Snapshot().Sessions); after != sessions {
			t.Fatalf("replay %s created a Checkout: %d sessions, had %d", key, after, sessions)
		}
	}

	live := checkout("live-purchase")
	if live.Next != "checkout" || live.URL == "" {
		t.Fatalf("live checkout = %+v", live)
	}
	if again := checkout("live-purchase"); again != live {
		t.Fatalf("live replay = %+v, want %+v", again, live)
	}
	if err := fake.Expire(fake.Snapshot().Sessions[0].ID); err != nil {
		t.Fatal(err)
	}
	replayEnded("live-purchase", live) // Stripe expired before the journal reconciled.
	reconcile(live.PurchaseID, "abandoned")
	replayEnded("live-purchase", live)

	failed := checkout("failed-purchase")
	if err := fake.Pay(fake.Snapshot().Sessions[1].ID, stripefake.Processing); err != nil {
		t.Fatal(err)
	}
	replayEnded("failed-purchase", failed) // Completed Checkout, payment still processing.
	if err := fake.Settle(fake.Snapshot().Subscriptions[0].ID, false); err != nil {
		t.Fatal(err)
	}
	reconcile(failed.PurchaseID, "failed")
	replayEnded("failed-purchase", failed)

	// Stripe has a Session, but the journal lost its identity. The recovered
	// URL must not be presented after Stripe closes that Session.
	recovered := checkout("recovered-purchase")
	recoveredSession := fake.Snapshot().Sessions[len(fake.Snapshot().Sessions)-1].ID
	if _, err := db.Exec("UPDATE billing_purchases SET session_id=NULL,checkout_url=NULL WHERE purchase_id=?", recovered.PurchaseID); err != nil {
		t.Fatal(err)
	}
	if err := fake.Expire(recoveredSession); err != nil {
		t.Fatal(err)
	}
	replayEnded("recovered-purchase", recovered)
	stored, err := ownerOf(t, s.journalPath).Billing().PurchaseByMutationKey(t.Context(), "recovered-purchase")
	if err != nil || stored.SessionID != recoveredSession {
		t.Fatalf("recovered closed Session was not saved: %+v, %v", stored, err)
	}
	reconcile(recovered.PurchaseID, "abandoned")

	// No Session was created before the fixed deadline. Recovery checks
	// Stripe, abandons the intent, and directs the replay to status.
	plan, _ := billing.ParsePlan(3, "monthly")
	createdAt := time.Now().Unix()
	unstarted, err := ownerOf(t, s.journalPath).Billing().StartPurchase(t.Context(), "unstarted-purchase", plan, "", s.security.Origin, createdAt*1000)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLIP_NOW", strconv.FormatInt(createdAt+41*60, 10))
	replayEnded("unstarted-purchase", checkoutResponse{PurchaseID: unstarted.ID})
	stored, err = ownerOf(t, s.journalPath).Billing().PurchaseByMutationKey(t.Context(), "unstarted-purchase")
	if err != nil || stored.Status != "abandoned" || stored.SessionID != "" {
		t.Fatalf("expired unstarted purchase: %+v, %v", stored, err)
	}
	t.Setenv("FLIP_NOW", "")

	// A pending purchase whose Checkout has passed its fixed expiry is not
	// live, even before reconciliation records the outcome.
	createdAt = time.Now().Unix()
	t.Setenv("FLIP_NOW", strconv.FormatInt(createdAt, 10))
	stale := checkout("stale-purchase")
	if stale.Next != "checkout" {
		t.Fatalf("stale checkout = %+v", stale)
	}
	// Stripe still reports an open Session, but the deadline passes during
	// the lookup. A replay must use the status destination even then.
	stored, err = ownerOf(t, s.journalPath).Billing().PurchaseByMutationKey(t.Context(), "stale-purchase")
	if err != nil {
		t.Fatal(err)
	}
	deadline := stored.CheckoutExpiresAtMs / 1000
	t.Setenv("FLIP_NOW", strconv.FormatInt(deadline-1, 10))
	advanceClockOnLookup.Store(deadline)
	replayEnded("stale-purchase", stale)
	if advanceClockOnLookup.Load() != 0 {
		t.Fatal("saved Checkout was not looked up before expiry")
	}
	replayEnded("stale-purchase", stale)
	t.Setenv("FLIP_NOW", "")
	if err := fake.Pay(fake.Snapshot().Sessions[len(fake.Snapshot().Sessions)-1].ID, stripefake.Paid); err != nil {
		t.Fatal(err)
	}
	reconcile(stale.PurchaseID, "completed")
	replayEnded("stale-purchase", stale)

	// Terminal keys keep their durable destination when Price reads fail.
	priceUnavailable.Store(true)
	replayEnded("live-purchase", live)
	replayEnded("failed-purchase", failed)
	replayEnded("stale-purchase", stale)
	replayEnded("unstarted-purchase", checkoutResponse{PurchaseID: unstarted.ID})
	mismatch := []byte(`{"characters":1,"interval":"annual","mutation_key":"stale-purchase"}`)
	rr := client.do(http.MethodPost, "/api/billing/checkout", mismatch, map[string]string{"Content-Type": "application/json", "X-CSRF-Token": client.csrfToken()})
	if rr.Code != http.StatusConflict {
		t.Fatalf("mismatched terminal replay with unavailable Price = %d: %s", rr.Code, rr.Body.String())
	}
}

func TestCheckoutRecoveryReturnsStatusWhenReconciliationFinishesPurchase(t *testing.T) {
	for _, terminal := range []string{"completed", "failed"} {
		t.Run(terminal, func(t *testing.T) {
			fake := stripefake.New(stripefake.Options{SecretKey: "sk_test_flip"})
			var transition atomic.Bool
			var dbTransitionErr error
			var dbTransitionMu sync.Mutex
			var purchaseID string
			var db *sql.DB
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/v1/checkout/sessions" && transition.CompareAndSwap(true, false) {
					_, err := db.Exec(`UPDATE billing_purchases SET status=? WHERE purchase_id=?`, terminal, purchaseID)
					dbTransitionMu.Lock()
					dbTransitionErr = err
					dbTransitionMu.Unlock()
				}
				fake.Handler().ServeHTTP(w, r)
			}))
			defer provider.Close()
			fake.SetPublicURL(provider.URL)
			s := mustNewServer(t, Config{JournalPath: journaltest.Fresh(t, createFreshJournal), Billing: billing.NewClient(billing.Config{SecretKey: "sk_test_flip", ProductID: "prod_test_flip", Prices: billing.Prices{Monthly: "price_test_monthly", Annual: "price_test_annual"}}, provider.URL)})
			s.security = SecurityConfig{Origin: "https://example.com", scheme: "https", host: "example.com"}
			db = openJournalFile(t, s.journalPath)
			hash, err := auth.HashPassword([]byte(authTestPassword))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`UPDATE users SET email_verified_at_ms=1 WHERE user_id=?`, testOwnerID); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`INSERT INTO password_credentials(user_id,password_hash,changed_at_ms) VALUES(?,?,1)`, testOwnerID, string(hash)); err != nil {
				t.Fatal(err)
			}
			client := loginAs(t, s, string(testOwnerID)+"@example.com")
			repo := ownerOf(t, s.journalPath).Billing()
			plan, _ := billing.ParsePlan(1, "monthly")
			p, err := repo.StartPurchase(t.Context(), "recovery-key", plan, "", s.security.Origin, nowMS())
			if err != nil {
				t.Fatal(err)
			}
			purchaseID = p.ID
			customer, err := s.billing.CreateCustomer(t.Context(), string(testOwnerID))
			if err != nil {
				t.Fatal(err)
			}
			if err := repo.SetCustomer(t.Context(), customer); err != nil {
				t.Fatal(err)
			}
			path := "/billing?purchase=" + p.ID
			if _, err := s.billing.CreateCheckout(t.Context(), billing.CheckoutRequest{AccountRef: string(testOwnerID), PurchaseID: p.ID, CustomerID: customer, Plan: plan, SuccessURL: s.security.Origin + path, CancelURL: s.security.Origin + path, ExpiresAt: time.UnixMilli(p.CheckoutExpiresAtMs)}); err != nil {
				t.Fatal(err)
			}
			transition.Store(true)
			request := []byte(`{"characters":1,"interval":"monthly","mutation_key":"recovery-key"}`)
			rr := client.do(http.MethodPost, "/api/billing/checkout", request, map[string]string{"Content-Type": "application/json", "X-CSRF-Token": client.csrfToken()})
			dbTransitionMu.Lock()
			transitionErr := dbTransitionErr
			dbTransitionMu.Unlock()
			if transitionErr != nil || transition.Load() {
				t.Fatalf("transition = %v, called %v", transitionErr, !transition.Load())
			}
			var out checkoutResponse
			if rr.Code != http.StatusOK || json.Unmarshal(rr.Body.Bytes(), &out) != nil || out.Next != "status" || out.PurchaseID != p.ID || out.URL != s.security.Origin+path {
				t.Fatalf("checkout after %s = %d %s, %+v", terminal, rr.Code, rr.Body.String(), out)
			}
			stored, err := repo.PurchaseByMutationKey(t.Context(), "recovery-key")
			if err != nil || stored.Status != terminal || stored.SessionID != "" || len(fake.Snapshot().Sessions) != 1 {
				t.Fatalf("purchase after transition = %+v, %v", stored, err)
			}
		})
	}
}
