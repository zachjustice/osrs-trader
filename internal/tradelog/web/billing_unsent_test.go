package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/billing"
	"github.com/zachjustice/quality-flipping-algorithm/internal/billing/stripefake"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal/journaltest"
)

func paidIncreaseFixture(t *testing.T, wrap func(http.Handler) http.Handler) (*Server, *stripefake.Fake, *authClient) {
	t.Helper()
	fake := stripefake.New(stripefake.Options{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip"})
	handler := fake.Handler()
	if wrap != nil {
		handler = wrap(handler)
	}
	provider := httptest.NewServer(handler)
	t.Cleanup(provider.Close)
	fake.SetPublicURL(provider.URL)
	s := mustNewServer(t, Config{JournalPath: journaltest.Fresh(t, createFreshJournal), Billing: billing.NewClient(billing.Config{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip", ProductID: "prod_test_flip", Prices: billing.Prices{Monthly: "price_test_monthly", Annual: "price_test_annual"}}, provider.URL)})
	s.security = SecurityConfig{Origin: "https://example.com", scheme: "https", host: "example.com"}
	db := openJournalFile(t, s.journalPath)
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
	checkout := client.do(http.MethodPost, "/api/billing/checkout", []byte(`{"characters":1,"interval":"monthly","mutation_key":"initial-plan"}`), map[string]string{"Content-Type": "application/json", "X-CSRF-Token": client.csrfToken()})
	if checkout.Code != http.StatusOK {
		t.Fatalf("checkout: %d %s", checkout.Code, checkout.Body.String())
	}
	if err := fake.Pay(fake.Snapshot().Sessions[0].ID, stripefake.Paid); err != nil {
		t.Fatal(err)
	}
	s.reconcileAllBilling(t.Context())
	return s, fake, client
}

func seedUnsentIncrease(t *testing.T, s *Server, id string, characters int, createdAtMs, prorationDate int64) {
	t.Helper()
	db := openJournalFile(t, s.journalPath)
	subID := ""
	if err := db.QueryRow(`SELECT subscription_id FROM billing_accounts WHERE user_id=?`, testOwnerID).Scan(&subID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE billing_purchases SET created_at_ms=? WHERE user_id=?`, createdAtMs-1, testOwnerID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO billing_increases(increase_id,user_id,mutation_key,characters,subscription_id,status,created_at_ms,proration_date) VALUES(?,?,?, ?,?,'pending',?,?)`, id, testOwnerID, id, characters, subID, createdAtMs, prorationDate); err != nil {
		t.Fatal(err)
	}
}

func countIncreaseUpdates(fake *stripefake.Fake) int {
	n := 0
	for _, r := range fake.Requests() {
		if r.Method == http.MethodPost && strings.HasPrefix(r.Path, "/v1/subscriptions/") && len(r.Form["proration_date"]) != 0 {
			n++
		}
	}
	return n
}

func increaseStatus(t *testing.T, s *Server, id string) string {
	t.Helper()
	db := openJournalFile(t, s.journalPath)
	var status string
	if err := db.QueryRow(`SELECT status FROM billing_increases WHERE increase_id=?`, id).Scan(&status); err != nil {
		t.Fatal(err)
	}
	return status
}

func TestOldUnsentIncreaseFailsWithoutReplayAndAllowsNewIncrease(t *testing.T) {
	s, fake, client := paidIncreaseFixture(t, nil)
	seedUnsentIncrease(t, s, "old-unsent", 3, nowMS()-6*int64(time.Minute/time.Millisecond), time.Now().Unix())
	before := countIncreaseUpdates(fake)
	s.reconcileAllBilling(t.Context())
	if got := countIncreaseUpdates(fake); got != before {
		t.Fatalf("replay updates = %d, want %d", got, before)
	}
	account := billingOf(t, client)
	if account.PendingIncreaseID != "" || account.BillingNotice == nil || account.BillingNotice.Kind != "payment_failed" {
		t.Fatalf("plan after exit: %+v", account)
	}
	quote := client.do(http.MethodPost, "/api/billing/increases/preview", []byte(`{"characters":3}`), map[string]string{"Content-Type": "application/json", "X-CSRF-Token": client.csrfToken()})
	if quote.Code != http.StatusOK {
		t.Fatalf("new quote: %d %s", quote.Code, quote.Body.String())
	}
	date := time.Now().Unix()
	newIncrease := client.do(http.MethodPost, "/api/billing/increases", []byte(fmt.Sprintf(`{"characters":3,"proration_date":%d,"mutation_key":"next-increase"}`, date)), map[string]string{"Content-Type": "application/json", "X-CSRF-Token": client.csrfToken()})
	if newIncrease.Code != http.StatusOK {
		t.Fatalf("new increase: %d %s", newIncrease.Code, newIncrease.Body.String())
	}
}

func TestUnsentIncreaseDistinguishesPermanentAndTransientStripeErrors(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		status     int
		want       string
	}{
		{"permanent", "invalid_request_error", http.StatusBadRequest, "failed_unsent"},
		{"transient", "api_error", http.StatusInternalServerError, "pending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			intercept := false
			updates := 0
			s, _, _ := paidIncreaseFixture(t, func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if intercept && r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/subscriptions/") {
						updates++
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(tc.status)
						if tc.name == "permanent" {
							_, _ = w.Write([]byte(`{"error":{"type":"invalid_request_error","param":"proration_date","message":"invalid date"}}`))
						} else {
							_, _ = w.Write([]byte(`{"error":{"type":"api_error","message":"try again"}}`))
						}
						return
					}
					next.ServeHTTP(w, r)
				})
			})
			seedUnsentIncrease(t, s, tc.name+"-increase", 3, nowMS(), time.Now().Unix())
			intercept = true
			s.reconcileAllBilling(t.Context())
			if got := increaseStatus(t, s, tc.name+"-increase"); got != tc.want {
				t.Fatalf("status = %s, want %s", got, tc.want)
			}
			if updates != 1 {
				t.Fatalf("updates = %d, want 1", updates)
			}
		})
	}
}

func TestPriorPeriodProrationDateExitsWithoutUpdate(t *testing.T) {
	s, fake, _ := paidIncreaseFixture(t, nil)
	seedUnsentIncrease(t, s, "prior-period", 3, nowMS(), 1)
	before := countIncreaseUpdates(fake)
	s.reconcileAllBilling(t.Context())
	if got := increaseStatus(t, s, "prior-period"); got != "failed_unsent" {
		t.Fatalf("status = %s", got)
	}
	if got := countIncreaseUpdates(fake); got != before {
		t.Fatalf("updates = %d, want %d", got, before)
	}
}

func TestConcurrentIncreaseReplayKeepsIntentPendingWhileStripeUpdateRuns(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var pause sync.Once
	var releaseOnce sync.Once
	releaseUpdate := func() { releaseOnce.Do(func() { close(release) }) }
	s, fake, _ := paidIncreaseFixture(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/subscriptions/") {
				pause.Do(func() { close(started) })
				<-release
			}
			next.ServeHTTP(w, r)
		})
	})
	t.Cleanup(releaseUpdate)
	created := time.Now().Unix()
	seedUnsentIncrease(t, s, "concurrent-increase", 3, created*1000, created)
	owner := ownerOf(t, s.journalPath)
	first := make(chan error, 1)
	go func() { first <- s.reconcileBilling(t.Context(), owner, "") }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("first increase did not reach Stripe update")
	}
	t.Setenv("FLIP_NOW", strconv.FormatInt(created+6*60, 10))
	second := make(chan error, 1)
	go func() { second <- s.reconcileBilling(t.Context(), owner, "") }()
	select {
	case err := <-second:
		t.Fatalf("second replay exited while Stripe update was running: %v; status = %s", err, increaseStatus(t, s, "concurrent-increase"))
	case <-time.After(200 * time.Millisecond):
	}
	if got := increaseStatus(t, s, "concurrent-increase"); got != "pending" {
		t.Fatalf("status during Stripe update = %s", got)
	}
	releaseUpdate()
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	if got := increaseStatus(t, s, "concurrent-increase"); got != "pending" {
		t.Fatalf("status after Stripe update = %s", got)
	}
	if got := countIncreaseUpdates(fake); got != 1 {
		t.Fatalf("Stripe updates = %d, want 1", got)
	}
}

func TestIncreaseWebhookSkipsBusyReplay(t *testing.T) {
	s, fake, _ := paidIncreaseFixture(t, nil)
	seedUnsentIncrease(t, s, "busy-webhook", 3, nowMS(), time.Now().Unix())
	unlock := s.increaseLocks.lock("busy-webhook")
	defer unlock()
	owner := ownerOf(t, s.journalPath)
	result := make(chan error, 1)
	go func() { result <- s.reconcileBilling(t.Context(), owner, "evt_busy_increase") }()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("webhook reconciliation: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("webhook waited for a busy increase replay")
	}
	if got := countIncreaseUpdates(fake); got != 0 {
		t.Fatalf("webhook replayed busy increase %d times", got)
	}
}

func TestReplayUsesStoredProrationDate(t *testing.T) {
	s, fake, _ := paidIncreaseFixture(t, nil)
	date := time.Now().Unix() + 40
	seedUnsentIncrease(t, s, "retry-same-date", 3, nowMS(), date)
	fake.FailNext("POST /v1/subscriptions/{id}", 1)
	s.reconcileAllBilling(t.Context())
	if got := increaseStatus(t, s, "retry-same-date"); got != "pending" {
		t.Fatalf("after transient failure: %s", got)
	}
	s.reconcileAllBilling(t.Context())
	var dates []string
	for _, r := range fake.Requests() {
		if r.Method == http.MethodPost && strings.HasPrefix(r.Path, "/v1/subscriptions/") && len(r.Form["proration_date"]) > 0 {
			dates = append(dates, r.Form["proration_date"][0])
		}
	}
	if len(dates) != 2 || dates[0] != fmt.Sprint(date) || dates[1] != fmt.Sprint(date) {
		t.Fatalf("replay dates = %v, want %d twice", dates, date)
	}
}

func TestAppliedUnrecordedIncreaseGrantsPaidCapacity(t *testing.T) {
	s, fake, client := paidIncreaseFixture(t, nil)
	subID := fake.Snapshot().Subscriptions[0].ID
	seedUnsentIncrease(t, s, "applied-increase", 3, nowMS()-6*int64(time.Minute/time.Millisecond), time.Now().Unix())
	if _, err := s.billing.Increase(t.Context(), subID, "applied-increase", 2, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	if err := fake.SettleUpgrade(subID, true); err != nil {
		t.Fatal(err)
	}
	before := countIncreaseUpdates(fake)
	s.reconcileAllBilling(t.Context())
	if got := countIncreaseUpdates(fake); got != before {
		t.Fatalf("replayed applied update: %d -> %d", before, got)
	}
	if got := increaseStatus(t, s, "applied-increase"); got != "completed" {
		t.Fatalf("status = %s", got)
	}
	if plan := billingOf(t, client); plan.Capacity != 3 {
		t.Fatalf("paid capacity lost: %+v", plan)
	}
}

func TestPendingStripeUpdateRecoversUnrecordedInvoice(t *testing.T) {
	s, fake, client := paidIncreaseFixture(t, nil)
	subID := fake.Snapshot().Subscriptions[0].ID
	date := time.Now().Unix()
	seedUnsentIncrease(t, s, "pending-in-stripe", 3, nowMS()-6*int64(time.Minute/time.Millisecond), date)
	invoiceID, err := s.billing.Increase(t.Context(), subID, "pending-in-stripe", 2, date)
	if err != nil {
		t.Fatal(err)
	}
	before := countIncreaseUpdates(fake)
	s.reconcileAllBilling(t.Context())
	if got := countIncreaseUpdates(fake); got != before {
		t.Fatalf("replayed pending update: %d -> %d", before, got)
	}
	db := openJournalFile(t, s.journalPath)
	var recorded string
	if err := db.QueryRow(`SELECT invoice_id FROM billing_increases WHERE increase_id='pending-in-stripe'`).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded != invoiceID {
		t.Fatalf("invoice = %q, want %q", recorded, invoiceID)
	}
	if err := fake.SettleUpgrade(subID, true); err != nil {
		t.Fatal(err)
	}
	s.reconcileAllBilling(t.Context())
	if got := increaseStatus(t, s, "pending-in-stripe"); got != "completed" {
		t.Fatalf("status = %s", got)
	}
	if plan := billingOf(t, client); plan.Capacity != 3 {
		t.Fatalf("paid capacity lost: %+v", plan)
	}
}

func TestPermanentReplayExitStillReconcilesOtherBillingState(t *testing.T) {
	s, fake, client := paidIncreaseFixture(t, nil)
	subID := fake.Snapshot().Subscriptions[0].ID
	seedUnsentIncrease(t, s, "stuck-before-cancel", 3, nowMS()-6*int64(time.Minute/time.Millisecond), time.Now().Unix())
	if err := fake.Cancel(subID); err != nil {
		t.Fatal(err)
	}
	s.reconcileAllBilling(t.Context())
	if got := increaseStatus(t, s, "stuck-before-cancel"); got != "failed_unsent" {
		t.Fatalf("status = %s", got)
	}
	if plan := billingOf(t, client); plan.Capacity != 0 {
		t.Fatalf("other billing state was not reconciled: %+v", plan)
	}
}

// failSubscriptionReads answers every Subscription retrieve with a transient
// Stripe error while it is on; listings still reach the fake.
func failSubscriptionReads(on *bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if *on && r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/subscriptions/") {
				writeTransientStripeError(w)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func writeTransientStripeError(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusInternalServerError)
	_, _ = w.Write([]byte(`{"error":{"type":"api_error","message":"try again"}}`))
}

func TestEndedSubscriptionSettlesUnsentIncreaseWithoutCharge(t *testing.T) {
	failing := false
	s, fake, client := paidIncreaseFixture(t, failSubscriptionReads(&failing))
	subID := fake.Snapshot().Subscriptions[0].ID
	seedUnsentIncrease(t, s, "ended-before-replay", 3, nowMS(), time.Now().Unix())
	if err := fake.Cancel(subID); err != nil {
		t.Fatal(err)
	}
	// The first sweep cannot read the Subscription, but its listing still ends
	// the Account's plan, leaving only the pending increase to sweep for.
	failing = true
	s.reconcileAllBilling(t.Context())
	if got := increaseStatus(t, s, "ended-before-replay"); got != "pending" {
		t.Fatalf("status after unreadable Subscription = %s", got)
	}
	if plan := billingOf(t, client); plan.Capacity != 0 {
		t.Fatalf("ended plan still grants capacity: %+v", plan)
	}
	failing = false
	before := countIncreaseUpdates(fake)
	s.reconcileAllBilling(t.Context())
	if got := increaseStatus(t, s, "ended-before-replay"); got != "failed_unsent" {
		t.Fatalf("status = %s, want failed_unsent", got)
	}
	if got := countIncreaseUpdates(fake); got != before {
		t.Fatalf("charged ended Subscription: updates %d -> %d", before, got)
	}
	if plan := billingOf(t, client); plan.PendingIncreaseID != "" {
		t.Fatalf("ended increase still pending: %+v", plan)
	}
}

func TestTransientSubscriptionReadKeepsLiveIncreaseRecoverable(t *testing.T) {
	failing := false
	s, fake, client := paidIncreaseFixture(t, failSubscriptionReads(&failing))
	seedUnsentIncrease(t, s, "live-unreadable", 3, nowMS(), time.Now().Unix())
	failing = true
	s.reconcileAllBilling(t.Context())
	if got := increaseStatus(t, s, "live-unreadable"); got != "pending" {
		t.Fatalf("status after transient read failure = %s", got)
	}
	if got := countIncreaseUpdates(fake); got != 0 {
		t.Fatalf("updates during read failure = %d", got)
	}
	failing = false
	s.reconcileAllBilling(t.Context())
	if got := countIncreaseUpdates(fake); got != 1 {
		t.Fatalf("recovered replay updates = %d, want 1", got)
	}
	db := openJournalFile(t, s.journalPath)
	var invoiceID string
	if err := db.QueryRow(`SELECT invoice_id FROM billing_increases WHERE increase_id='live-unreadable'`).Scan(&invoiceID); err != nil {
		t.Fatal(err)
	}
	if invoiceID == "" {
		t.Fatal("recovered replay recorded no invoice")
	}
	if plan := billingOf(t, client); plan.PendingIncreaseID != "live-unreadable" {
		t.Fatalf("pending increase after recovery: %+v", plan)
	}
}
