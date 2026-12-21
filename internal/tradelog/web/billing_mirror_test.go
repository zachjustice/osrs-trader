package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/billing"
	"github.com/zachjustice/quality-flipping-algorithm/internal/billing/stripefake"
)

// failFutureSync schedules an annual renewal, so the sync has a future to
// keep, then makes its first Stripe read fail. Observe lists Subscriptions
// instead, so the mirror's read still succeeds.
func failFutureSync(t *testing.T, f *graceFixture) {
	t.Helper()
	preview := f.post("/api/billing/renewal/preview", `{"interval":"annual"}`)
	var quote renewalPreview
	if preview.Code != http.StatusOK || json.Unmarshal(preview.Body.Bytes(), &quote) != nil {
		t.Fatalf("preview: %d %s", preview.Code, preview.Body.String())
	}
	if set := f.post("/api/billing/renewal", fmt.Sprintf(`{"interval":"annual","revision":%d,"mutation_key":"annual-before-failure"}`, quote.Revision)); set.Code != http.StatusOK {
		t.Fatalf("schedule: %d %s", set.Code, set.Body.String())
	}
	f.fake.FailNext("GET /v1/subscriptions/{id}", 1)
}

func deliverEventStatus(t *testing.T, s *Server, event stripefake.Event) *httptest.ResponseRecorder {
	t.Helper()
	req := secureRequest(http.MethodPost, "/api/billing/stripe-webhook")
	req.Body = io.NopCloser(bytes.NewReader(event.Payload))
	req.Header.Set("Stripe-Signature", stripefake.Sign("whsec_test_flip", event.Payload, time.Now()))
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, req)
	return rr
}

func TestFailedFutureSyncStillAppliesCancellation(t *testing.T) {
	for _, via := range []string{"direct", "sweep", "webhook"} {
		t.Run(via, func(t *testing.T) {
			f := newGraceFixture(t)
			failFutureSync(t, f)
			var logs bytes.Buffer
			f.s.logger = log.New(&logs, "", 0)
			if err := f.fake.Cancel(f.subscription); err != nil {
				t.Fatal(err)
			}
			switch via {
			case "direct":
				if err := f.s.reconcileBilling(t.Context(), ownerOf(t, f.s.journalPath), ""); err == nil || !strings.Contains(err.Error(), "read future") {
					t.Fatalf("reconcile = %v, want the future sync failure", err)
				}
			case "sweep":
				f.s.reconcileAllBilling(t.Context())
				if !strings.Contains(logs.String(), "billing sweep reconcile") || !strings.Contains(logs.String(), "read future") {
					t.Fatalf("sweep log = %q, want the future sync failure", logs.String())
				}
			case "webhook":
				events := f.fake.Events()
				if rr := deliverEventStatus(t, f.s, events[len(events)-1]); rr.Code != http.StatusServiceUnavailable {
					t.Fatalf("webhook = %d %s, want a retryable failure", rr.Code, rr.Body.String())
				}
				if !strings.Contains(logs.String(), "read future") {
					t.Fatalf("webhook log = %q, want the future sync failure", logs.String())
				}
			}
			if got := billingOfRaw(t, f.s); got.Plan != "free" || got.Capacity != 0 {
				t.Fatalf("plan after cancellation: %+v", got)
			}
			if c := f.characters(t)[f.main]; slotKindOf(c) != "free" {
				t.Fatalf("Primary after cancellation: %+v", c)
			}
		})
	}
}

func TestFailedIncreaseReplayStillAppliesPaidRenewal(t *testing.T) {
	for _, via := range []string{"direct", "sweep", "webhook"} {
		t.Run(via, func(t *testing.T) {
			f := newGraceFixture(t)
			f.failRenewal(t)
			if got := billingOfRaw(t, f.s); got.RenewalGrace == nil {
				t.Fatalf("no grace before payment: %+v", got)
			}
			var logs bytes.Buffer
			f.s.logger = log.New(&logs, "", 0)
			seedUnsentIncrease(t, f.s, "replay-fails", 5, nowMS(), nowMS()/1000)
			if err := f.fake.PayInvoice(f.subscription); err != nil {
				t.Fatal(err)
			}
			f.fake.FailNext("POST /v1/subscriptions/{id}", 1)
			switch via {
			case "direct":
				if err := f.s.reconcileBilling(t.Context(), ownerOf(t, f.s.journalPath), ""); err == nil {
					t.Fatal("reconcile hid the replay failure")
				}
			case "sweep":
				f.s.reconcileAllBilling(t.Context())
				if !strings.Contains(logs.String(), "billing sweep reconcile") {
					t.Fatalf("sweep log = %q, want the replay failure", logs.String())
				}
			case "webhook":
				events := f.fake.Events()
				if rr := deliverEventStatus(t, f.s, events[len(events)-1]); rr.Code != http.StatusServiceUnavailable {
					t.Fatalf("webhook = %d %s, want a retryable failure", rr.Code, rr.Body.String())
				}
			}
			if countIncreaseUpdates(f.fake) != 1 {
				t.Fatalf("replay attempts = %d, want the one that failed", countIncreaseUpdates(f.fake))
			}
			if got := increaseStatus(t, f.s, "replay-fails"); got != "pending" {
				t.Fatalf("increase after transient failure: %s", got)
			}
			// The still-pending increase keeps its own payment_pending notice.
			plan := billingOfRaw(t, f.s)
			if plan.Plan != "paid" || plan.Capacity != 3 || plan.RenewalGrace != nil || plan.BillingNotice != nil && plan.BillingNotice.Kind != "payment_pending" {
				t.Fatalf("plan after paid renewal: %+v", plan)
			}
		})
	}
}

func TestMirrorMakesNoStripeWrites(t *testing.T) {
	f := newGraceFixture(t)
	f.failRenewal(t)
	seedUnsentIncrease(t, f.s, "unsent-during-mirror", 5, nowMS(), nowMS()/1000)
	if err := f.fake.PayInvoice(f.subscription); err != nil {
		t.Fatal(err)
	}
	before := len(f.fake.Requests())
	if err := f.s.mirrorBilling(t.Context(), ownerOf(t, f.s.journalPath), ""); err != nil {
		t.Fatal(err)
	}
	for _, r := range f.fake.Requests()[before:] {
		if r.Method != http.MethodGet {
			t.Fatalf("mirror wrote to Stripe: %s %s", r.Method, r.Path)
		}
	}
	if plan := billingOfRaw(t, f.s); plan.Plan != "paid" || plan.RenewalGrace != nil {
		t.Fatalf("mirror did not apply the payment: %+v", plan)
	}
	// The same state does call for a write, which only the pre-steps send.
	if err := f.s.reconcileBilling(t.Context(), ownerOf(t, f.s.journalPath), ""); err != nil {
		t.Fatal(err)
	}
	if got := countIncreaseUpdates(f.fake); got != 1 {
		t.Fatalf("pre-step increase updates = %d, want 1", got)
	}
}

func TestDuplicateSubscriptionStillAppliesEarliest(t *testing.T) {
	f := newGraceFixture(t)
	f.failRenewal(t)
	customer := f.fake.Snapshot().Subscriptions[0].Customer
	// A second Subscription that flip's one-open-Checkout rule never made.
	second, err := f.s.billing.CreateCheckout(t.Context(), billing.CheckoutRequest{AccountRef: string(testOwnerID), PurchaseID: "outside-flip", CustomerID: customer,
		Plan: billing.Plan{Characters: 1, Interval: billing.Monthly}, SuccessURL: "https://example.com/billing", CancelURL: "https://example.com/billing", ExpiresAt: time.UnixMilli(nowMS()).Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.fake.Pay(second.ID, stripefake.Paid); err != nil {
		t.Fatal(err)
	}
	if err := f.fake.PayInvoice(f.subscription); err != nil {
		t.Fatal(err)
	}
	if err := f.s.reconcileBilling(t.Context(), ownerOf(t, f.s.journalPath), ""); err == nil || !strings.Contains(err.Error(), "multiple current subscriptions") {
		t.Fatalf("reconcile = %v, want the duplicate reported", err)
	}
	if plan := billingOfRaw(t, f.s); plan.Plan != "paid" || plan.Capacity != 3 || plan.RenewalGrace != nil {
		t.Fatalf("earliest Subscription's payment was not applied: %+v", plan)
	}
}
