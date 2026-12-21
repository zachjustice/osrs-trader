package web

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/billing"
	"github.com/zachjustice/quality-flipping-algorithm/internal/billing/stripefake"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

const cancelSubscription = "DELETE /v1/subscriptions/{id}"

// paidUnrelatedAccount buys one slot for a second Account through the same
// Checkout path, so its Customer and Subscription live in the same fake.
func paidUnrelatedAccount(t *testing.T, s *Server, fake *stripefake.Fake) string {
	t.Helper()
	const other auth.UserID = "unrelated-owner"
	seedAccount(t, s.journalPath, other)
	j, err := openJournal(t, s.journalPath).ForUser(other)
	if err != nil {
		t.Fatal(err)
	}
	plan, _ := billing.ParsePlan(1, "monthly")
	p, err := j.Billing().StartPurchase(t.Context(), "unrelated-purchase", plan, "", "https://example.com", nowMS())
	if err != nil {
		t.Fatal(err)
	}
	checkout, err := s.ensureBillingCheckout(t.Context(), j, p)
	if err != nil {
		t.Fatal(err)
	}
	if err := fake.Pay(checkout.ID, stripefake.Paid); err != nil {
		t.Fatal(err)
	}
	if err := s.reconcileBilling(t.Context(), j, ""); err != nil {
		t.Fatal(err)
	}
	a, err := j.Billing().Snapshot(t.Context())
	if err != nil || a.Capacity != 1 || a.SubscriptionID == "" {
		t.Fatalf("unrelated purchase: %+v %v", a, err)
	}
	return a.SubscriptionID
}

func subscriptionStatus(t *testing.T, fake *stripefake.Fake, id string) string {
	t.Helper()
	for _, sub := range fake.Snapshot().Subscriptions {
		if sub.ID == id {
			return sub.Status
		}
	}
	t.Fatalf("no subscription %s", id)
	return ""
}

func cancelRequests(fake *stripefake.Fake) int {
	n := 0
	for _, r := range fake.Requests() {
		if r.Method == http.MethodDelete {
			n++
		}
	}
	return n
}

func retainedCancellation(t *testing.T, s *Server) []journal.BillingCancellation {
	t.Helper()
	raw, err := s.rawJournal()
	if err != nil {
		t.Fatal(err)
	}
	due, err := raw.BillingCancellationsDue(t.Context(), 1<<62)
	if err != nil {
		t.Fatal(err)
	}
	return due
}

func deliverEvent(t *testing.T, s *Server, event stripefake.Event) {
	t.Helper()
	req := secureRequest(http.MethodPost, "/api/billing/stripe-webhook")
	req.Body = io.NopCloser(bytes.NewReader(event.Payload))
	req.Header.Set("Stripe-Signature", stripefake.Sign("whsec_test_flip", event.Payload, time.Now()))
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("webhook %s = %d: %s", event.Type, rr.Code, rr.Body.String())
	}
}

func TestDeletionCancelsSubscriptionThroughFailureAndRestart(t *testing.T) {
	f := newGraceFixture(t)
	unrelated := paidUnrelatedAccount(t, f.s, f.fake)
	owner := ownerOf(t, f.s.journalPath)
	start := nowMS()
	f.at(t, start)

	f.fake.FailNext(cancelSubscription, 1)
	if err := f.s.endAccessForDeletion(t.Context(), owner); err != nil {
		t.Fatalf("deletion must not wait on Stripe: %v", err)
	}
	if rr := f.client.do(http.MethodGet, "/api/me", nil, nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("Browser kept access after deletion: %d", rr.Code)
	}
	if got := subscriptionStatus(t, f.fake, f.subscription); got != "active" {
		t.Fatalf("failed cancel left %s", got)
	}
	if retained := retainedCancellation(t, f.s); len(retained) != 1 || retained[0].SubscriptionID != f.subscription || retained[0].Attempts != 1 {
		t.Fatalf("obligation after failed cancel: %+v", retained)
	}

	// A new process over the same journal finds the obligation and retries
	// once its backoff has passed; it never touched the unrelated Account.
	restarted := NewServer(Config{JournalPath: f.s.journalPath, Billing: f.s.billing, Security: SecurityConfig{CSRFKey: testCSRFKey}})
	t.Cleanup(func() { _ = restarted.Close() })
	restarted.security = f.s.security
	f.at(t, start+journal.BillingCancellationRetryMs(1)-1)
	restarted.reconcileAllBilling(t.Context())
	if got := subscriptionStatus(t, f.fake, f.subscription); got != "active" {
		t.Fatalf("retried before backoff: %s", got)
	}
	f.at(t, start+journal.BillingCancellationRetryMs(1))
	restarted.reconcileAllBilling(t.Context())
	if got := subscriptionStatus(t, f.fake, f.subscription); got != "canceled" {
		t.Fatalf("retry left %s", got)
	}
	if retained := retainedCancellation(t, restarted); len(retained) != 0 {
		t.Fatalf("confirmed obligation retained: %+v", retained)
	}

	// A late signed event for the once-paid Subscription restores nothing.
	for _, event := range f.fake.Events() {
		if event.Type == "invoice.paid" {
			deliverEvent(t, restarted, event)
			break
		}
	}
	if n := openPaidAssignments(t, f.s.journalPath, testOwnerID); n != 0 {
		t.Fatalf("late event restored %d paid assignments", n)
	}

	// Repeating the boundary and the attempt changes nothing in Stripe.
	cancels := cancelRequests(f.fake)
	if err := restarted.endAccessForDeletion(t.Context(), ownerOf(t, f.s.journalPath)); err != nil {
		t.Fatal(err)
	}
	restarted.reconcileAllBilling(t.Context())
	if got := cancelRequests(f.fake); got != cancels {
		t.Fatalf("duplicate deletion sent %d more cancellations", got-cancels)
	}
	if got := subscriptionStatus(t, f.fake, unrelated); got != "active" {
		t.Fatalf("unrelated Subscription is %s", got)
	}
}

func TestDelayedPaymentAfterDeletionIsCanceledNotGranted(t *testing.T) {
	f := newGraceFixture(t)
	owner := ownerOf(t, f.s.journalPath)
	if err := f.s.endAccessForDeletion(t.Context(), owner); err != nil {
		t.Fatal(err)
	}
	if got := subscriptionStatus(t, f.fake, f.subscription); got != "canceled" {
		t.Fatalf("paid Subscription is %s after deletion", got)
	}

	// A second Account starts a Checkout whose payment is still processing
	// when it is deleted, and Stripe is down for the first attempt.
	const delayed auth.UserID = "delayed-owner"
	seedAccount(t, f.s.journalPath, delayed)
	j, err := openJournal(t, f.s.journalPath).ForUser(delayed)
	if err != nil {
		t.Fatal(err)
	}
	plan, _ := billing.ParsePlan(1, "monthly")
	p, err := j.Billing().StartPurchase(t.Context(), "delayed-purchase", plan, "", "https://example.com", nowMS())
	if err != nil {
		t.Fatal(err)
	}
	checkout, err := f.s.ensureBillingCheckout(t.Context(), j, p)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.fake.Pay(checkout.ID, stripefake.Processing); err != nil {
		t.Fatal(err)
	}
	var sub string
	for _, s := range f.fake.Snapshot().Subscriptions {
		if s.Status == "incomplete" {
			sub = s.ID
		}
	}
	f.fake.FailNext(cancelSubscription, 1)
	if err := f.s.endAccessForDeletion(t.Context(), j); err != nil {
		t.Fatal(err)
	}

	// The payment settles after deletion. Its signed event brings the
	// cancellation forward instead of waiting for the backoff.
	if err := f.fake.Settle(sub, true); err != nil {
		t.Fatal(err)
	}
	events := f.fake.Events()
	deliverEvent(t, f.s, events[len(events)-1])
	if got := subscriptionStatus(t, f.fake, sub); got != "canceled" {
		t.Fatalf("delayed payment left the Subscription %s", got)
	}
	if n := openPaidAssignments(t, f.s.journalPath, delayed); n != 0 {
		t.Fatalf("delayed payment granted %d paid assignments", n)
	}
	// Until the deleted Account's Checkout would have expired, the
	// obligation stays in case another payment lands.
	if retained := retainedCancellation(t, f.s); len(retained) != 1 {
		t.Fatalf("obligation settled before the checkout expired: %+v", retained)
	}
	f.at(t, p.CheckoutExpiresAtMs)
	f.s.reconcileAllBilling(t.Context())
	if retained := retainedCancellation(t, f.s); len(retained) != 0 {
		t.Fatalf("obligation outlived the checkout: %+v", retained)
	}
}

func openPaidAssignments(t *testing.T, journalPath string, userID auth.UserID) int {
	t.Helper()
	var n int
	if err := openJournalFile(t, journalPath).QueryRow(`SELECT count(*) FROM character_assignments a JOIN character_slots s ON s.user_id=a.user_id AND s.slot_id=a.slot_id WHERE a.user_id=? AND s.kind='purchased' AND a.ended_at_ms IS NULL`, userID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Operator erasure (flip accounts delete) goes through the same obligation:
// a Checkout still processing when its Account is erased is canceled when
// its payment lands, and the signed event recreates neither the Account nor
// its access.
func TestDelayedPaymentAfterErasureIsCanceledNotGranted(t *testing.T) {
	f := newGraceFixture(t)
	const erased auth.UserID = "erased-owner"
	seedAccount(t, f.s.journalPath, erased)
	j, err := openJournal(t, f.s.journalPath).ForUser(erased)
	if err != nil {
		t.Fatal(err)
	}
	plan, _ := billing.ParsePlan(1, "monthly")
	p, err := j.Billing().StartPurchase(t.Context(), "erased-purchase", plan, "", "https://example.com", nowMS())
	if err != nil {
		t.Fatal(err)
	}
	checkout, err := f.s.ensureBillingCheckout(t.Context(), j, p)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.fake.Pay(checkout.ID, stripefake.Processing); err != nil {
		t.Fatal(err)
	}
	var sub string
	for _, s := range f.fake.Snapshot().Subscriptions {
		if s.Status == "incomplete" {
			sub = s.ID
		}
	}
	raw, err := f.s.rawJournal()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := raw.EraseAccount(t.Context(), erased, nowMS()); err != nil || !got.Erased || !got.BillingRetained {
		t.Fatalf("erase = %+v %v", got, err)
	}
	f.fake.FailNext(cancelSubscription, 1)
	f.s.cancelRetainedBilling(t.Context())

	if err := f.fake.Settle(sub, true); err != nil {
		t.Fatal(err)
	}
	events := f.fake.Events()
	deliverEvent(t, f.s, events[len(events)-1])
	if got := subscriptionStatus(t, f.fake, sub); got != "canceled" {
		t.Fatalf("delayed payment left the Subscription %s", got)
	}
	if u, err := raw.Accounts().LookupUser(erased); err != nil || u != nil {
		t.Fatalf("signed event recreated the Account: %+v %v", u, err)
	}
	if n := openPaidAssignments(t, f.s.journalPath, erased); n != 0 {
		t.Fatalf("delayed payment granted %d paid assignments", n)
	}
	if retained := retainedCancellation(t, f.s); len(retained) != 1 {
		t.Fatalf("obligation settled before the checkout expired: %+v", retained)
	}
	f.at(t, p.CheckoutExpiresAtMs)
	f.s.reconcileAllBilling(t.Context())
	if retained := retainedCancellation(t, f.s); len(retained) != 0 {
		t.Fatalf("obligation outlived the checkout: %+v", retained)
	}
}

// deletedDuringCheckout deletes a second Account whose Checkout is still
// open, so its obligation is kept until that Checkout expires, and returns
// the expiry.
func deletedDuringCheckout(t *testing.T, f *graceFixture) int64 {
	t.Helper()
	const deleted auth.UserID = "checkout-open-owner"
	seedAccount(t, f.s.journalPath, deleted)
	j, err := openJournal(t, f.s.journalPath).ForUser(deleted)
	if err != nil {
		t.Fatal(err)
	}
	plan, _ := billing.ParsePlan(1, "monthly")
	p, err := j.Billing().StartPurchase(t.Context(), "open-purchase", plan, "", "https://example.com", nowMS())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.ensureBillingCheckout(t.Context(), j, p); err != nil {
		t.Fatal(err)
	}
	if err := f.s.endAccessForDeletion(t.Context(), j); err != nil {
		t.Fatal(err)
	}
	return p.CheckoutExpiresAtMs
}

// Stripe's clean answer describes when the attempt began. One that began
// before the open Checkout expired keeps the obligation, even when it
// finishes after, until a check begun after the expiry.
func TestCancellationStraddlingCheckoutExpiryRetainsObligation(t *testing.T) {
	f := newGraceFixture(t)
	expiry := deletedDuringCheckout(t, f)

	// A signed event brings an attempt forward to just before the expiry,
	// and Stripe answers it after.
	f.at(t, expiry-1)
	f.intercept = func(*http.Request) { f.at(t, expiry+1) }
	f.s.cancelRetainedForEvent(t.Context(), mustRawJournal(t, f.s), retainedCancellation(t, f.s)[0])
	f.intercept = nil
	if retained := retainedCancellation(t, f.s); len(retained) != 1 {
		t.Fatalf("attempt begun before expiry settled the obligation: %+v", retained)
	}

	f.s.reconcileAllBilling(t.Context())
	if retained := retainedCancellation(t, f.s); len(retained) != 0 {
		t.Fatalf("check begun after expiry left the obligation: %+v", retained)
	}
}

// Two sweeps can list the same due row before either claims it. The second
// snapshot must neither call Stripe nor move the first attempt's retry.
func TestStaleDueCancellationSnapshotLeavesRetryIntact(t *testing.T) {
	f := newGraceFixture(t)
	start := nowMS()
	f.at(t, start)
	f.fake.FailNext(cancelSubscription, 2)
	if err := f.s.endAccessForDeletion(t.Context(), ownerOf(t, f.s.journalPath)); err != nil {
		t.Fatal(err)
	}
	raw := mustRawJournal(t, f.s)
	dueAt := start + journal.BillingCancellationRetryMs(1)
	f.at(t, dueAt)
	first, err := raw.BillingCancellationsDue(t.Context(), dueAt)
	if err != nil || len(first) != 1 {
		t.Fatalf("first due snapshot: %+v %v", first, err)
	}
	second, err := raw.BillingCancellationsDue(t.Context(), dueAt)
	if err != nil || len(second) != 1 {
		t.Fatalf("second due snapshot: %+v %v", second, err)
	}
	before := cancelRequests(f.fake)
	f.s.cancelRetainedDue(t.Context(), raw, first[0])
	if got := cancelRequests(f.fake); got != before+1 {
		t.Fatalf("first snapshot sent %d cancellations, want one", got-before)
	}
	f.s.cancelRetainedDue(t.Context(), raw, second[0])
	if got := cancelRequests(f.fake); got != before+1 {
		t.Fatalf("stale snapshot sent %d cancellations, want one", got-before)
	}
	retryAt := dueAt + journal.BillingCancellationRetryMs(2)
	if due, _ := raw.BillingCancellationsDue(t.Context(), retryAt-1); len(due) != 0 {
		t.Fatalf("stale snapshot moved retry earlier: %+v", due)
	}
	if due, _ := raw.BillingCancellationsDue(t.Context(), retryAt); len(due) != 1 || due[0].Attempts != 2 {
		t.Fatalf("first retry was replaced: %+v", due)
	}
}

// Overlapping attempts share one obligation row: the older attempt's late
// failure cannot replace the newer attempt's retry schedule.
func TestOlderCancellationResultKeepsNewerRetrySchedule(t *testing.T) {
	f := newGraceFixture(t)
	start := nowMS()
	f.at(t, start)
	f.fake.FailNext(cancelSubscription, 1)
	if err := f.s.endAccessForDeletion(t.Context(), ownerOf(t, f.s.journalPath)); err != nil {
		t.Fatal(err)
	}

	raw := mustRawJournal(t, f.s)
	obligation := retainedCancellation(t, f.s)[0]
	retryAt := start + journal.BillingCancellationRetryMs(obligation.Attempts)
	newerAt := retryAt + 10
	// The retry is in flight when the signed-event path begins a newer
	// attempt that fails; then Stripe fails the older attempt, later.
	f.intercept = func(r *http.Request) {
		if r.Method != http.MethodDelete {
			return
		}
		f.intercept = nil
		f.at(t, newerAt)
		f.fake.FailNext(cancelSubscription, 2)
		current, retained, err := raw.BillingCancellationFor(t.Context(), obligation.CustomerID)
		if err != nil || !retained {
			t.Fatalf("current obligation: retained=%v err=%v", retained, err)
		}
		f.s.cancelRetainedForEvent(t.Context(), raw, current)
		f.at(t, newerAt+journal.BillingCancellationRetryMs(10))
	}
	f.at(t, retryAt)
	f.s.cancelRetainedBilling(t.Context())

	retained := retainedCancellation(t, f.s)
	if len(retained) != 1 || retained[0].Attempts != obligation.Attempts+2 {
		t.Fatalf("obligation after two overlapping failed attempts: %+v", retained)
	}
	next := newerAt + journal.BillingCancellationRetryMs(retained[0].Attempts)
	if due, _ := raw.BillingCancellationsDue(t.Context(), next-1); len(due) != 0 {
		t.Fatalf("older attempt's failure replaced the newer retry schedule: %+v", due)
	}
	if due, _ := raw.BillingCancellationsDue(t.Context(), next); len(due) != 1 {
		t.Fatal("not due at the newer attempt's retry")
	}
	if got := subscriptionStatus(t, f.fake, f.subscription); got != "active" {
		t.Fatalf("failed attempts left %s", got)
	}
}

func mustRawJournal(t *testing.T, s *Server) *journal.Journal {
	t.Helper()
	raw, err := s.rawJournal()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
