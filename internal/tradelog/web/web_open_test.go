package web

import (
	"errors"
	"path/filepath"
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
		if _, err := s.rawJournal(); err == nil {
			t.Fatal("a failing open succeeded")
		}
	}
	if *calls != 1 {
		t.Fatalf("Open tried %d times within the cooldown, want 1", *calls)
	}
	letNextOpenThrough(s)
	_, _ = s.rawJournal()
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
		_, _ = s.rawJournal()
	}
	if *calls != 1 {
		t.Fatalf("Open tried %d times within the base cooldown, want 1", *calls)
	}
	letNextOpenThrough(s)
	_, _ = s.rawJournal()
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

	t.Run("the two streaks are independent", func(t *testing.T) {
		var b openBackoff
		for i := 1; i <= 3; i++ {
			b.record(upgradeFailure(), now)
		}
		if b.failures != 3 || b.until.Sub(now) != 20*time.Second {
			t.Fatalf("after 3 failed upgrades: streak %d, cooldown %v; want 3 and 20s", b.failures, b.until.Sub(now))
		}
		// The next attempt happens once that cooldown has run out.
		t1 := now.Add(20 * time.Second)
		b.record(plain, t1)
		if b.failures != 3 || b.plainFailures != 1 || b.until.Sub(t1) != openBaseCooldown {
			t.Fatalf("after a plain failure: upgrade streak %d, plain streak %d, cooldown %v; want 3, 1 and the %v base",
				b.failures, b.plainFailures, b.until.Sub(t1), openBaseCooldown)
		}
		t2 := t1.Add(openBaseCooldown)
		b.record(upgradeFailure(), t2)
		if b.failures != 4 || b.until.Sub(t2) != 40*time.Second {
			t.Fatalf("next failed upgrade: streak %d, cooldown %v; want 4 and 40s", b.failures, b.until.Sub(t2))
		}
	})

	t.Run("a persistent plain failure backs off to a minute", func(t *testing.T) {
		var b openBackoff
		var last time.Duration
		at := now
		for range 10 {
			b.record(plain, at)
			last = b.until.Sub(at)
			at = b.until // the next attempt, once the cooldown runs out
		}
		if last != plainMaxCooldown {
			t.Fatalf("after 10 plain failures the cooldown is %v, want the %v cap", last, plainMaxCooldown)
		}
		if b.failures != 0 {
			t.Errorf("plain failures lengthened the upgrade streak to %d", b.failures)
		}
	})

	t.Run("a plain failure with no streak is the base", func(t *testing.T) {
		var b openBackoff
		b.record(plain, now)
		if b.until.Sub(now) != openBaseCooldown {
			t.Fatalf("cooldown %v, want the %v base", b.until.Sub(now), openBaseCooldown)
		}
	})

	t.Run("the streak is forgotten after it decays", func(t *testing.T) {
		var b openBackoff
		for range 5 {
			b.record(upgradeFailure(), now)
		}
		later := now.Add(2 * streakDecay)
		b.record(upgradeFailure(), later)
		if b.failures != 1 || b.until.Sub(later) != openBaseCooldown {
			t.Fatalf("after decay: streak %d, cooldown %v; want 1 and the base", b.failures, b.until.Sub(later))
		}
		b.record(plain, later.Add(2*streakDecay))
		if b.failures != 0 {
			t.Fatalf("a plain failure long after the streak left streak %d, want 0", b.failures)
		}
	})

	t.Run("cap", func(t *testing.T) {
		var b openBackoff
		at := now
		for range 20 {
			b.record(upgradeFailure(), at)
			at = b.until
		}
		b.record(upgradeFailure(), at)
		if b.until.Sub(at) != openMaxCooldown {
			t.Fatalf("cooldown %v, want the %v cap", b.until.Sub(at), openMaxCooldown)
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
		_, err := s.rawJournal()
		results <- err
	}()
	<-started
	for range requests - 1 {
		go func() {
			_, err := s.rawJournal()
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
		_, err := s.rawJournal()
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

// A panic while opening the journal must not leave the open marked as running:
// the request dies (the HTTP server recovers it), but the next request must see
// a remembered failure at once, not wait out openWait behind a ghost.
func TestPanicDuringAnOpenDoesNotWedgeLaterRequests(t *testing.T) {
	s := newOpenTestServer(t)
	s.openJournal = func(string) (*journal.Journal, error) { panic("driver blew up") }
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic was swallowed")
			}
		}()
		_, _ = s.rawJournal()
	}()
	begin := time.Now()
	_, err := s.rawJournal()
	if !errors.Is(err, errOpenPanicked) || !strings.Contains(err.Error(), "driver blew up") {
		t.Fatalf("the request after a panicked open = %v, want the remembered errOpenPanicked carrying the panic value", err)
	}
	if took := time.Since(begin); took > time.Second {
		t.Fatalf("the request after a panicked open took %v; it must not wait on a ghost open", took)
	}
}

// A panic is treated as a costly failure for the backoff: it may follow a full
// copy of the journal, and it repeats until someone acts.
func TestPanickedOpenBacksOffLikeAFailedUpgrade(t *testing.T) {
	now := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	var b openBackoff
	for range 7 {
		b.record(errOpenPanicked, now)
	}
	if b.failures != 7 || b.until.Sub(now) != openMaxCooldown {
		t.Fatalf("after 7 panicked opens: streak %d, cooldown %v; want 7 and the %v cap", b.failures, b.until.Sub(now), openMaxCooldown)
	}
}
