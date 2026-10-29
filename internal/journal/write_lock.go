package journal

import (
	"log"
	"regexp"
	"runtime"
	"strings"
	"time"
)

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
