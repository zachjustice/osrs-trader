package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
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
	if err := j.Sessions().commitAtRequestTime(ctx, "token-hash", []byte("{}"), 1, 2, nil, ""); err != nil {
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

// SQLite's busy handler polls with growing sleeps, so a writer that commits
// and immediately begins again can keep the lock from one that has been
// waiting since before it. Two such writers once starved a third past the
// busy timeout. In-process writers instead take the lock in arrival order.
func TestWritersTakeTheWriteLockInArrivalOrder(t *testing.T) {
	j := newTestJournal(t)
	ctx := context.Background()
	if _, err := j.db.Exec("CREATE TABLE writes (n INTEGER)"); err != nil {
		t.Fatal(err)
	}
	insert := func(ctx context.Context, conn *sql.Conn) error {
		time.Sleep(5 * time.Millisecond)
		_, err := conn.ExecContext(ctx, "INSERT INTO writes VALUES (1)")
		return err
	}
	stop := make(chan struct{})
	var commits atomic.Int64
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if err := withImmediateTx(ctx, j.db, insert); err != nil {
					t.Errorf("back-to-back writer: %v", err)
					return
				}
				commits.Add(1)
			}
		})
	}
	defer func() { close(stop); wg.Wait() }()
	for commits.Load() < 10 {
		time.Sleep(time.Millisecond)
	}

	before := commits.Load()
	if err := withImmediateTx(ctx, j.db, insert); err != nil {
		t.Fatalf("waiting writer: %v", err)
	}
	// At most the holder's commit and that of the writer already queued
	// behind it, plus one counted late, precede this writer's.
	if ahead := commits.Load() - before; ahead > 3 {
		t.Errorf("%d commits by writers that began later went ahead of the waiting writer", ahead)
	}
}

func TestAWriterQueuedForTheWriteLockStopsWithItsContext(t *testing.T) {
	j := newTestJournal(t)
	holding, release := make(chan struct{}), make(chan struct{})
	holderErr := make(chan error, 1)
	go func() {
		holderErr <- withImmediateTx(context.Background(), j.db, func(context.Context, *sql.Conn) error {
			close(holding)
			<-release
			return nil
		})
	}()
	<-holding
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	called := false
	err := withImmediateTx(ctx, j.db, func(context.Context, *sql.Conn) error { called = true; return nil })
	close(release)
	if !errors.Is(err, context.DeadlineExceeded) || called {
		t.Fatalf("queued writer = %v, ran %v; want its deadline and no transaction", err, called)
	}
	if err := <-holderErr; err != nil {
		t.Fatalf("holder: %v", err)
	}
	if err := withImmediateTx(context.Background(), j.db, func(context.Context, *sql.Conn) error { return nil }); err != nil {
		t.Fatalf("writer after the cancelled one: %v", err)
	}
}

func TestANoWaitWriterDoesNotQueueBehindAHolder(t *testing.T) {
	j := newTestJournal(t)
	holding, release := make(chan struct{}), make(chan struct{})
	holderErr := make(chan error, 1)
	go func() {
		holderErr <- withImmediateTx(context.Background(), j.db, func(context.Context, *sql.Conn) error {
			close(holding)
			<-release
			return nil
		})
	}()
	<-holding
	started := time.Now()
	err := withImmediateTxNoWait(context.Background(), j.db, func(context.Context, *sql.Conn) error { return nil })
	close(release)
	if !busyError(err) {
		t.Fatalf("no-wait writer = %v, want busy", err)
	}
	if waited := time.Since(started); waited > time.Second {
		t.Errorf("no-wait writer waited %s", waited)
	}
	if err := <-holderErr; err != nil {
		t.Fatalf("holder: %v", err)
	}
}
