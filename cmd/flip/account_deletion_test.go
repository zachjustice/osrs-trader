package main

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"path/filepath"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/accounts"
	"github.com/zachjustice/quality-flipping-algorithm/internal/billing"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

func setNow(t *testing.T, ms int64) {
	t.Helper()
	t.Setenv("FLIP_NOW", fmt.Sprintf("%d.%03d", ms/1000, ms%1000))
}

// slowCanceler answers cleanly once the fake clock has moved to doneAtMs,
// as a Stripe call that straddles a cutoff would.
type slowCanceler struct {
	t        *testing.T
	doneAtMs int64
	calls    int
}

func (c *slowCanceler) CancelCustomer(context.Context, string, string) error {
	c.calls++
	setNow(c.t, c.doneAtMs)
	return nil
}

// A cancellation begun before the deleted Account's open Checkout expires
// keeps the obligation even when Stripe answers after the expiry; the next
// run, begun after it, settles the obligation.
func TestReportBillingSettlesOnlyFromAttemptBegunAfterCutoff(t *testing.T) {
	ctx := context.Background()
	const deletedAt = int64(1_700_000_000_000)
	setNow(t, deletedAt)
	path := filepath.Join(t.TempDir(), "journal.db")
	j, err := journal.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	valid, err := accounts.ValidateRegistration(accounts.RegistrationRequest{Email: "deleted@example.com", Password: "a deleted password of some length", DisplayName: "Deleted"})
	if err != nil {
		t.Fatal(err)
	}
	write, err := valid.Prepare(deletedAt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.Accounts().Register(ctx, write); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE users SET status='active',email_verified_at_ms=? WHERE user_id=?`, deletedAt, write.UserID); err != nil {
		t.Fatal(err)
	}
	u, err := j.ForUser(write.UserID)
	if err != nil {
		t.Fatal(err)
	}
	plan, _ := billing.ParsePlan(1, "monthly")
	p, err := u.Billing().StartPurchase(ctx, "open-purchase", plan, "", "https://example.com", deletedAt)
	if err != nil {
		t.Fatal(err)
	}
	if err := u.Billing().SetCustomer(ctx, "cus_deleted"); err != nil {
		t.Fatal(err)
	}
	if err := u.Billing().SetCheckout(ctx, p.ID, "cs_deleted", "https://checkout.example"); err != nil {
		t.Fatal(err)
	}
	if err := u.Billing().EndAccessForDeletion(ctx, deletedAt); err != nil {
		t.Fatal(err)
	}

	c := &slowCanceler{t: t, doneAtMs: p.CheckoutExpiresAtMs + 1}
	setNow(t, p.CheckoutExpiresAtMs-1)
	if err := reportBilling(ctx, io.Discard, j, c); err != nil {
		t.Fatal(err)
	}
	if pending, err := j.BillingCancellationsPending(ctx); err != nil || pending != 1 || c.calls != 1 {
		t.Fatalf("after a straddling attempt: pending=%d calls=%d %v", pending, c.calls, err)
	}
	if err := reportBilling(ctx, io.Discard, j, c); err != nil {
		t.Fatal(err)
	}
	if pending, err := j.BillingCancellationsPending(ctx); err != nil || pending != 0 || c.calls != 2 {
		t.Fatalf("after a check begun past the cutoff: pending=%d calls=%d %v", pending, c.calls, err)
	}
}
