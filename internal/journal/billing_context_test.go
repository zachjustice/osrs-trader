package journal

import (
	"errors"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/billing"
)

func seedBillingContexts(t *testing.T, j *Journal, count int, expires int64) {
	t.Helper()
	if _, err := j.db.Exec(`WITH RECURSIVE seq(i) AS (
		VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i < ?
	) INSERT INTO billing_contexts(handle_digest,characters,interval,expires_at_ms)
		SELECT CAST(printf('%032d',i) AS BLOB),1,'monthly',? FROM seq`, count, expires); err != nil {
		t.Fatal(err)
	}
}

func TestBillingContextLastSlotAcrossJournals(t *testing.T) {
	first := newTestJournal(t)
	second, err := Open(first.JournalPath)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	const now = 1_700_000_000_000
	seedBillingContexts(t, first, 9_999, now+1_500)
	choice := BillingContext{Plan: billing.Plan{Characters: 3, Interval: billing.Annual}}

	type attempt struct {
		handle string
		err    error
	}
	start := make(chan struct{})
	results := make(chan attempt, 2)
	for _, j := range []*Journal{first, second} {
		go func() {
			<-start
			handle, err := j.CreateBillingContext(t.Context(), choice, now)
			results <- attempt{handle, err}
		}()
	}
	close(start)
	winner, refused := <-results, <-results
	if winner.err != nil {
		winner, refused = refused, winner
	}
	if winner.err != nil || refused.err == nil || refused.handle != "" {
		t.Fatalf("expected exactly one admitted handle, got %+v and %+v", winner, refused)
	}
	var full *BillingContextLimit
	if !errors.As(refused.err, &full) || full.RetryAfter != 1500*time.Millisecond {
		t.Fatalf("retry when the first slot expires: %v", refused.err)
	}
	if rows := countWhere(t, first, "SELECT count(*) FROM billing_contexts"); rows != 10_000 {
		t.Fatalf("stored %d choices after racing for the last slot", rows)
	}
	if got, err := second.ReadBillingContext(t.Context(), winner.handle, now); err != nil || got != choice {
		t.Fatalf("lost the winning choice: %+v %v", got, err)
	}
}

func TestBillingContextCleanupDrainsAnOversizedJournalInBatches(t *testing.T) {
	j := newTestJournal(t)
	ctx := t.Context()
	choice := BillingContext{Plan: billing.Plan{Characters: 5, Interval: billing.Monthly}, TargetCharacterID: "alt"}
	const start = 1_700_000_000_000
	live, err := j.CreateBillingContext(ctx, choice, start)
	if err != nil {
		t.Fatal(err)
	}
	const expiry = start + 30*60*1000
	seedBillingContexts(t, j, 10_063, expiry-1)

	// One batch leaves the journal exactly full. The refusal must still
	// commit the cleanup or a previously oversized journal can never drain.
	if h, err := j.CreateBillingContext(ctx, choice, expiry-1); h != "" || err == nil {
		t.Fatalf("over-cap admission: %q, %v", h, err)
	}
	if rows := countWhere(t, j, "SELECT count(*) FROM billing_contexts"); rows != 10_000 {
		t.Fatalf("after first batch: %d choices, want 10000", rows)
	}
	if _, err := j.CreateBillingContext(ctx, choice, expiry-1); err != nil {
		t.Fatalf("second batch did not make room: %v", err)
	}
	if rows := countWhere(t, j, "SELECT count(*) FROM billing_contexts"); rows != 9_937 {
		t.Fatalf("after second batch and insert: %d choices, want 9937", rows)
	}
	if got, err := j.ReadBillingContext(ctx, live, expiry-1); err != nil || got != choice {
		t.Fatalf("cleanup changed a live choice: %+v, %v", got, err)
	}
	if _, err := j.ReadBillingContext(ctx, live, expiry); !errors.Is(err, ErrBillingPurchaseUnavailable) {
		t.Fatalf("read at original expiry before cleanup: %v", err)
	}
}
