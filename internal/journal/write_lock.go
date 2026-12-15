package journal

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// journalDB is a journal's connection pool and the queue its write
// transactions join before BEGIN IMMEDIATE.
type journalDB struct {
	*sql.DB
	writes writeQueue
}

func newJournalDB(db *sql.DB) *journalDB {
	return &journalDB{DB: db, writes: make(writeQueue, 1)}
}

// writeQueue admits one of this process's write transactions at a time to
// SQLite's write lock, in arrival order. SQLite's busy handler is not a
// queue: a waiter sleeps up to 100ms between attempts, and a writer that
// commits and begins again at once usually takes the lock in between. Under
// the race detector two such writers kept a third waiting through 300
// commits until its busy timeout expired, although no hold lasted a second.
// A Go channel's blocked senders are served first in, first out.
type writeQueue chan struct{}

// errWriteQueueBusy is what a writer that will not wait gets while another
// writer in this process is queued for or holding the lock.
var errWriteQueueBusy = errors.New("journal: write lock busy")

// join waits for this writer's turn, or until ctx ends.
func (q writeQueue) join(ctx context.Context) error {
	select {
	case q <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// tryJoin takes the turn only when no other writer holds or awaits it.
func (q writeQueue) tryJoin() bool {
	select {
	case q <- struct{}{}:
		return true
	default:
		return false
	}
}

// leave hands the turn to the next writer. The holder calls it after COMMIT
// or ROLLBACK has returned.
func (q writeQueue) leave() { <-q }

// A write that cannot get the lock fails with SQLITE_BUSY after the DSN's
// five-second busy timeout, and only the waiter logs that failure. The holder
// is the one worth naming, so every transaction that takes the write lock
// reports itself when it keeps the lock past slowWriteLock. The report splits
// the hold into the transaction's own statements and its COMMIT, because a
// slow COMMIT points at the disk flush or a WAL checkpoint rather than at the
// transaction's SQL.
//
// slowWriteLock and writeLockLog are test seams. The threshold sits well under
// the busy timeout so that a hold long enough to starve a waiter is always
// reported, without logging ordinary contention.
var (
	slowWriteLock = time.Second
	writeLockLog  = log.Printf
)

// writeLockHold times one transaction's hold on the write lock, from the
// moment it was acquired until COMMIT or ROLLBACK returns.
type writeLockHold struct {
	waited     time.Duration
	acquired   time.Time
	committing time.Time
}

// holdWriteLock starts timing a hold. requested is when the caller asked for
// the lock, so the report can say how long the holder itself waited.
func holdWriteLock(requested time.Time) *writeLockHold {
	now := time.Now()
	return &writeLockHold{waited: now.Sub(requested), acquired: now}
}

// commit marks the start of COMMIT.
func (h *writeLockHold) commit() { h.committing = time.Now() }

// release ends the hold and reports it when it was slow. The holder must call
// it after its COMMIT or ROLLBACK has returned, and from the function that
// owns the transaction or one of its closures: the report names that function
// by walking the stack.
func (h *writeLockHold) release(committed bool) {
	released := time.Now()
	held := released.Sub(h.acquired)
	if held < slowWriteLock {
		return
	}
	body, commitTime := held, time.Duration(0)
	if !h.committing.IsZero() {
		body, commitTime = h.committing.Sub(h.acquired), released.Sub(h.committing)
	}
	outcome := "committed"
	if !committed {
		outcome = "rolled back"
	}
	writeLockLog("journal: write lock held %s by %s (statements %s, commit %s, %s; waited %s to acquire)",
		held.Round(time.Millisecond), writeLockHolder(),
		body.Round(time.Millisecond), commitTime.Round(time.Millisecond), outcome,
		h.waited.Round(time.Millisecond))
}

// closureSuffix matches what the compiler appends to a function's name for
// its closures and deferred calls, so a hold released from a closure is
// attributed to the function that wrote it.
var closureSuffix = regexp.MustCompile(`\.(func|deferwrap|gowrap)\d+.*$`)

// writeLockHelpers are the frames between release and the transaction's
// owner: this file's own functions and the shared transaction runners.
var writeLockHelpers = map[string]bool{
	"journal.(*writeLockHold).release":     true,
	"journal.writeLockHolder":              true,
	"journal.withImmediateTx":              true,
	"journal.withImmediateTxNoWait":        true,
	"journal.immediateTxOn":                true,
	"journal.(*Portfolio).withImmediateTx": true,
}

// writeLockHolder names the function that owns the current transaction, such
// as "journal.(*Offers).MergeParents".
func writeLockHolder() string {
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(1, pcs)])
	for {
		frame, more := frames.Next()
		name := frame.Function
		if i := strings.LastIndex(name, "/"); i >= 0 {
			name = name[i+1:]
		}
		name = closureSuffix.ReplaceAllString(name, "")
		if name != "" && !writeLockHelpers[name] && !strings.HasPrefix(name, "runtime.") {
			return name
		}
		if !more {
			return "unknown"
		}
	}
}
