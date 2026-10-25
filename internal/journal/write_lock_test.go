package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func captureWriteLockReports(t *testing.T, threshold time.Duration) func() []string {
	t.Helper()
	var mu sync.Mutex
	var lines []string
	prevThreshold, prevLog := slowWriteLock, writeLockLog
	slowWriteLock = threshold
	writeLockLog = func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, fmt.Sprintf(format, args...))
	}
	t.Cleanup(func() { slowWriteLock, writeLockLog = prevThreshold, prevLog })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), lines...)
	}
}

// holdLockWhileWaiterQueues keeps the write lock until a second writer has
// had time to queue behind it.
func holdLockWhileWaiterQueues(j *Journal, holding chan<- struct{}, hold time.Duration) error {
	return withImmediateTx(context.Background(), j.db, func(context.Context, *sql.Conn) error {
		close(holding)
		time.Sleep(hold)
		return nil
	})
}

func writeAfterQueueing(j *Journal) error {
	return withImmediateTx(context.Background(), j.db, func(context.Context, *sql.Conn) error { return nil })
}

func TestSlowWriteLockReportNamesTheHolderNotTheWaiter(t *testing.T) {
	j := newTestJournal(t)
	reports := captureWriteLockReports(t, 200*time.Millisecond)

	holding := make(chan struct{})
	holderErr := make(chan error, 1)
	go func() { holderErr <- holdLockWhileWaiterQueues(j, holding, 300*time.Millisecond) }()
	<-holding
	if err := writeAfterQueueing(j); err != nil {
		t.Fatalf("waiter: %v", err)
	}
	if err := <-holderErr; err != nil {
		t.Fatalf("holder: %v", err)
	}

	got := reports()
	if len(got) != 1 {
		t.Fatalf("reports = %q, want exactly the holder's", got)
	}
	if !strings.Contains(got[0], "by journal.holdLockWhileWaiterQueues (") || !strings.Contains(got[0], "committed") {
		t.Fatalf("report = %q, want the holder named and committed", got[0])
	}
}

func TestWriteLockReportAttributesWrappersClosuresAndOutcome(t *testing.T) {
	j := newTestJournal(t)
	reports := captureWriteLockReports(t, 0)
	ctx := context.Background()
	failed := errors.New("statement failed")

	if err := withImmediateTx(ctx, j.db, func(context.Context, *sql.Conn) error { return failed }); !errors.Is(err, failed) {
		t.Fatalf("direct: err = %v", err)
	}
	if err := (&Portfolio{j: j}).withImmediateTx(ctx, func(context.Context, *sql.Conn) error { return nil }); err != nil {
		t.Fatalf("portfolio: %v", err)
	}
	t.Run("closure", func(t *testing.T) {
		if err := withImmediateTx(ctx, j.db, func(context.Context, *sql.Conn) error { return nil }); err != nil {
			t.Fatalf("closure: %v", err)
		}
	})
	if err := j.Sessions().Commit(ctx, "token-hash", []byte("{}"), 1, 2, nil, ""); err != nil {
		t.Fatalf("session commit: %v", err)
	}

	want := []struct{ holder, outcome string }{
		{"journal.TestWriteLockReportAttributesWrappersClosuresAndOutcome", "rolled back"},
		{"journal.TestWriteLockReportAttributesWrappersClosuresAndOutcome", "committed"},
		{"journal.TestWriteLockReportAttributesWrappersClosuresAndOutcome", "committed"},
		{"journal.(*Sessions).Commit", "committed"},
	}
	got := reports()
	if len(got) != len(want) {
		t.Fatalf("reports = %q, want %d", got, len(want))
	}
	for i, w := range want {
		if !strings.Contains(got[i], "by "+w.holder+" (") || !strings.Contains(got[i], ", "+w.outcome+";") {
			t.Errorf("report %d = %q, want holder %s and outcome %q", i, got[i], w.holder, w.outcome)
		}
	}
}
