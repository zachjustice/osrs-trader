package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/internal/journal"
)

// countingOpen is a Server.openJournal that always fails with err and counts
// how many times it was tried.
func countingOpen(err error) (func(string) (*journal.Journal, error), *int) {
	calls := 0
	return func(string) (*journal.Journal, error) { calls++; return nil, err }, &calls
}

func newOpenTestServer(t *testing.T) *Server {
	t.Helper()
	s := NewServer(Config{JournalPath: filepath.Join(t.TempDir(), "journal.db")})
	t.Cleanup(func() { s.Close() })
	return s
}

func upgradeFailure() error {
	return &journal.UpgradeError{JournalPath: "j.db", BackupPath: "j.db.bak", Err: errors.New("step failed")}
}

// letNextOpenThrough ends the remembered failure's cooldown.
func letNextOpenThrough(s *Server) {
	s.journalMu.Lock()
	s.openFailure.until = time.Now().Add(-time.Second)
	s.journalMu.Unlock()
}

// An open that already read the journal to copy it must not be repeated by every
// request: each repeat copies it again, so an upgrade that keeps failing would
// otherwise let any caller multiply that cost.
func TestFailedUpgradeOpenIsNotRetriedWithinTheCooldown(t *testing.T) {
	s := newOpenTestServer(t)
	open, calls := countingOpen(upgradeFailure())
	s.openJournal = open

	for range 5 {
		if _, err := s.rawJournal(context.Background()); err == nil {
			t.Fatal("a failing open succeeded")
		}
	}
	if *calls != 1 {
		t.Fatalf("Open tried %d times within the cooldown, want 1", *calls)
	}
	letNextOpenThrough(s)
	_, _ = s.rawJournal(context.Background())
	if *calls != 2 {
		t.Fatalf("Open tried %d times after the cooldown, want 2", *calls)
	}
}

// Any other failure -- busy, I/O, a refusal -- may clear on its own, so it is
// remembered only for the base cooldown: a request storm does not repeat it
// under journalMu, and a cleared cause is noticed within seconds.
func TestOtherOpenFailuresAreRememberedBrieflyAndRetried(t *testing.T) {
	s := newOpenTestServer(t)
	open, calls := countingOpen(errors.New("database is locked"))
	s.openJournal = open

	for range 5 {
		_, _ = s.rawJournal(context.Background())
	}
	if *calls != 1 {
		t.Fatalf("Open tried %d times within the base cooldown, want 1", *calls)
	}
	letNextOpenThrough(s)
	_, _ = s.rawJournal(context.Background())
	if *calls != 2 {
		t.Fatalf("Open tried %d times after the base cooldown, want 2", *calls)
	}
}

func TestCooldownDoublesUpToACap(t *testing.T) {
	for failures, want := range map[int]time.Duration{
		0: 5 * time.Second, 1: 5 * time.Second, 2: 10 * time.Second, 3: 20 * time.Second, 6: 160 * time.Second, 7: 5 * time.Minute, 100: 5 * time.Minute,
	} {
		if got := cooldownFor(failures, openMaxCooldown); got != want {
			t.Errorf("cooldownFor(%d) = %v, want %v", failures, got, want)
		}
	}
	if got := cooldownFor(100, plainMaxCooldown); got != time.Minute {
		t.Errorf("a plain failure streak is capped at %v, got %v", plainMaxCooldown, got)
	}
}

func TestBackoffStreakRules(t *testing.T) {
	now := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	plain := errors.New("input/output error")
	// advance records a failure at the moment the previous cooldown ended, as the
	// server does (it only tries again once blocked() has let a request through).
	advance := func(b *openBackoff, err error, at time.Time) time.Time {
		b.record(err, at)
		return b.until
	}

	t.Run("one streak: every failure doubles the cooldown", func(t *testing.T) {
		var b openBackoff
		at := now
		var got []time.Duration
		for _, err := range []error{upgradeFailure(), plain, upgradeFailure(), plain} {
			next := advance(&b, err, at)
			got = append(got, next.Sub(at))
			at = next
		}
		want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("cooldowns %v, want %v", got, want)
			}
		}
		if b.failures != 4 {
			t.Errorf("streak %d, want 4", b.failures)
		}
	})

	t.Run("the ceiling depends on the kind of the current failure", func(t *testing.T) {
		var b openBackoff
		at := now
		for range 12 {
			at = advance(&b, plain, at)
		}
		if got := b.until.Sub(b.lastAt); got != plainMaxCooldown {
			t.Fatalf("a long run of plain failures settles at %v, want %v", got, plainMaxCooldown)
		}
		advance(&b, upgradeFailure(), at)
		if got := b.until.Sub(b.lastAt); got != openMaxCooldown {
			t.Fatalf("the same streak, now a failed upgrade, gets %v, want %v", got, openMaxCooldown)
		}
	})

	t.Run("a cheap failure does not shorten a failing upgrade's backoff", func(t *testing.T) {
		var b openBackoff
		at := now
		for range 12 {
			at = advance(&b, upgradeFailure(), at)
		}
		advance(&b, plain, at)
		if got := b.until.Sub(b.lastAt); got != openMaxCooldown {
			t.Fatalf("a plain failure inside an upgrade streak got %v, want %v", got, openMaxCooldown)
		}
	})

	t.Run("a lock timeout is remembered briefly and stays outside the streak", func(t *testing.T) {
		var b openBackoff
		at := now
		for range 6 {
			at = advance(&b, fmt.Errorf("another process is upgrading: %w", journal.ErrUpgradeLocked), at)
		}
		if b.failures != 0 {
			t.Fatalf("lock timeouts counted %d failures, want 0", b.failures)
		}
		if got := b.until.Sub(at.Add(-openBaseCooldown)); got != openBaseCooldown {
			t.Fatalf("cooldown %v, want the base", got)
		}
	})

	t.Run("a lock timeout after a quiet spell does not revive the old streak", func(t *testing.T) {
		var b openBackoff
		at := now
		for range 6 {
			at = advance(&b, upgradeFailure(), at)
		}
		later := b.lastAt.Add(2 * streakDecay)
		b.record(fmt.Errorf("another process is upgrading: %w", journal.ErrUpgradeLocked), later)
		b.record(plain, later.Add(10*time.Second))
		if b.failures != 1 || b.until.Sub(b.lastAt) != openBaseCooldown {
			t.Fatalf("after a quiet spell: streak %d, cooldown %v; want 1 and the base", b.failures, b.until.Sub(b.lastAt))
		}
	})

	t.Run("a plain busy failure is outside the streak like a lock timeout", func(t *testing.T) {
		var b openBackoff
		at := now
		busy := fmt.Errorf("open: %w", busyCoded{})
		for range 6 {
			at = advance(&b, busy, at)
		}
		if b.failures != 0 || b.until.Sub(at.Add(-openBaseCooldown)) != openBaseCooldown {
			t.Fatalf("busy failures: streak %d, until %v; want 0 and the base cooldown", b.failures, b.until)
		}
	})

	t.Run("a panic or an abandoned open is costly like a failed upgrade", func(t *testing.T) {
		for _, err := range []error{errOpenPanicked, errOpenAbandoned} {
			var b openBackoff
			at := now
			for range 12 {
				at = advance(&b, err, at)
			}
			if got := b.until.Sub(b.lastAt); got != openMaxCooldown {
				t.Fatalf("%v settles at %v, want %v", err, got, openMaxCooldown)
			}
		}
	})

	t.Run("the streak is forgotten after it decays", func(t *testing.T) {
		var b openBackoff
		at := now
		for range 5 {
			at = advance(&b, upgradeFailure(), at)
		}
		later := b.lastAt.Add(2 * streakDecay)
		b.record(upgradeFailure(), later)
		if b.failures != 1 || b.until.Sub(later) != openBaseCooldown {
			t.Fatalf("after decay: streak %d, cooldown %v; want 1 and the base", b.failures, b.until.Sub(later))
		}
	})

	t.Run("blocked and clear", func(t *testing.T) {
		var b openBackoff
		b.record(plain, now)
		if b.blocked(now.Add(time.Second)) == nil {
			t.Error("not blocked inside the cooldown")
		}
		if b.blocked(now.Add(time.Minute)) != nil {
			t.Error("still blocked after the cooldown")
		}
		b.record(upgradeFailure(), now)
		b.clear()
		if b.blocked(now) != nil || b.failures != 0 {
			t.Error("clear left state behind")
		}
	})
}

// Requests that arrive while another request is opening the journal wait for that
// open and share its result -- the journal is opened once -- instead of
// each failing or opening it again.
func TestConcurrentRequestsShareOneJournalOpen(t *testing.T) {
	s := newOpenTestServer(t)
	started, release := make(chan struct{}), make(chan struct{})
	opens := 0
	s.openJournal = func(string) (*journal.Journal, error) {
		opens++
		close(started)
		<-release
		return journal.Open(filepath.Join(t.TempDir(), "journal.db"))
	}
	const requests = 6
	results := make(chan error, requests)
	go func() {
		_, err := s.rawJournal(context.Background())
		results <- err
	}()
	<-started
	for range requests - 1 {
		go func() {
			_, err := s.rawJournal(context.Background())
			results <- err
		}()
	}
	// Give the waiters time to arrive while the open is still in flight.
	time.Sleep(100 * time.Millisecond)
	close(release)
	for range requests {
		if err := <-results; err != nil {
			t.Fatalf("a request sharing the open failed: %v", err)
		}
	}
	if opens != 1 {
		t.Errorf("the journal was opened %d times, want 1", opens)
	}
}

// A request does not wait forever on a long open: after openWait it fails with
// errJournalOpening. A close during the open makes the opener drop its pool.
func TestCloseDuringAnOpenDoesNotLeakItsPool(t *testing.T) {
	s := newOpenTestServer(t)
	started, release := make(chan struct{}), make(chan struct{})
	var pool *journal.Journal
	s.openJournal = func(string) (*journal.Journal, error) {
		close(started)
		<-release
		j, err := journal.Open(filepath.Join(t.TempDir(), "journal.db"))
		pool = j
		return j, err
	}
	result := make(chan error, 1)
	go func() {
		_, err := s.rawJournal(context.Background())
		result <- err
	}()
	<-started
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-result; !errors.Is(err, errServerClosed) {
		t.Fatalf("the opener after Close = %v, want errServerClosed", err)
	}
	if pool == nil {
		t.Fatal("test bug: no pool was opened")
	}
	// The pool must already be closed: using it fails.
	if _, err := pool.Accounts().LookupUser("anyone"); err == nil {
		t.Error("the pool opened during Close was left open")
	}
}

// A panic while opening the journal must neither crash the process nor leave the
// open marked as running: the request that triggered it gets the failure (without
// the panic value, which is only logged), and the next request sees the
// remembered failure at once, not a wait behind a ghost open.
func TestPanicDuringAnOpenDoesNotWedgeLaterRequests(t *testing.T) {
	s := newOpenTestServer(t)
	var logged strings.Builder
	s.logger = log.New(&logged, "", 0)
	s.openJournal = func(string) (*journal.Journal, error) { panic("driver blew up") }

	begin := time.Now()
	_, err := s.rawJournal(context.Background())
	if !errors.Is(err, errOpenPanicked) || !strings.Contains(errors.Unwrap(err).Error(), "driver blew up") {
		t.Fatalf("the request that triggered a panicked open = %v, want errOpenPanicked carrying the panic value", err)
	}
	if strings.Contains(err.Error(), "driver blew up") {
		t.Errorf("the panic value reached what a client is told: %q", err.Error())
	}
	if !strings.Contains(logged.String(), "driver blew up") || !strings.Contains(logged.String(), "goroutine") {
		t.Errorf("the panic and its stack were not logged:\n%s", logged.String())
	}
	if _, err := s.rawJournal(context.Background()); !errors.Is(err, errOpenPanicked) {
		t.Fatalf("the request after a panicked open = %v, want the remembered errOpenPanicked", err)
	}
	if took := time.Since(begin); took > time.Second {
		t.Fatalf("requests around a panicked open took %v; none may wait on a ghost open", took)
	}
}

// An open whose goroutine exits through runtime.Goexit (t.FailNow in a hook, a
// driver calling it) still settles: later requests are told it was abandoned
// instead of waiting out openWait for an open that will never finish.
func TestGoexitDuringAnOpenDoesNotWedgeLaterRequests(t *testing.T) {
	s := newOpenTestServer(t)
	s.logger = log.New(io.Discard, "", 0)
	s.openJournal = func(string) (*journal.Journal, error) { runtime.Goexit(); return nil, nil }

	begin := time.Now()
	_, err := s.rawJournal(context.Background())
	if !errors.Is(err, errOpenAbandoned) {
		t.Fatalf("the request that triggered an abandoned open = %v, want errOpenAbandoned", err)
	}
	if _, err := s.rawJournal(context.Background()); !errors.Is(err, errOpenAbandoned) {
		t.Fatalf("the request after an abandoned open = %v, want the remembered errOpenAbandoned", err)
	}
	if took := time.Since(begin); took > time.Second {
		t.Fatalf("requests around an abandoned open took %v; none may wait on a ghost open", took)
	}
}

// A request waiting behind another request's long open stops waiting when its own
// context ends -- a client that went away does not pin a goroutine for openWait.
func TestWaitingRequestHonorsItsContext(t *testing.T) {
	s := newOpenTestServer(t)
	dir := t.TempDir()
	started, release := make(chan struct{}), make(chan struct{})
	s.openJournal = func(string) (*journal.Journal, error) {
		close(started)
		<-release
		return journal.Open(filepath.Join(dir, "journal.db"))
	}
	opener := make(chan struct{})
	go func() {
		defer close(opener)
		_, _ = s.rawJournal(context.Background())
	}()
	<-started

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	begin := time.Now()
	_, err := s.rawJournal(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a waiting request with a 100ms context = %v, want its deadline", err)
	}
	if took := time.Since(begin); took > 2*time.Second {
		t.Fatalf("the waiting request took %v to notice its context ended", took)
	}
	close(release)
	<-opener // do not outlive the test: the opener uses its directory
}

// Close does not report the server's pools closed while a journal open is still
// running: it waits for it, and the opener (seeing the server closed) drops its
// pool.
func TestCloseWaitsForAnInFlightOpen(t *testing.T) {
	s := newOpenTestServer(t)
	dir := t.TempDir()
	started, release := make(chan struct{}), make(chan struct{})
	s.openJournal = func(string) (*journal.Journal, error) {
		close(started)
		<-release
		return journal.Open(filepath.Join(dir, "journal.db"))
	}
	opener := make(chan struct{})
	go func() {
		defer close(opener)
		_, _ = s.rawJournal(context.Background())
	}()
	<-started

	closed := make(chan error, 1)
	go func() { closed <- s.Close() }()
	select {
	case <-closed:
		t.Fatal("Close returned while a journal open was still running")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	<-opener
}

// busyCoded is an error carrying SQLITE_BUSY's result code, as the driver's do.
type busyCoded struct{}

func (busyCoded) Error() string { return "database is locked" }
func (busyCoded) Code() int     { return 5 }
