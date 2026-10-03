package web

import (
	"errors"
	"path/filepath"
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

// An open that already wrote a backup of an older journal must not be repeated
// by every request: each repeat writes another full copy, so an upgrade that
// keeps failing would otherwise let any caller multiply copies of the journal.
func TestFailedUpgradeOpenIsNotRetriedWithinTheCooldown(t *testing.T) {
	s := NewServer(Config{JournalPath: filepath.Join(t.TempDir(), "journal.db")})
	defer s.Close()
	open, calls := countingOpen(&journal.UpgradeError{JournalPath: "j.db", BackupPath: "j.db.bak", Err: errors.New("step failed")})
	s.openJournal = open

	for range 5 {
		if _, err := s.rawJournal(); err == nil {
			t.Fatal("a failing open succeeded")
		}
	}
	if *calls != 1 {
		t.Fatalf("Open tried %d times within the cooldown, want 1", *calls)
	}
	// Past the cooldown it tries again.
	s.journalMu.Lock()
	s.openUntil = time.Now().Add(-time.Second)
	s.journalMu.Unlock()
	_, _ = s.rawJournal()
	if *calls != 2 {
		t.Fatalf("Open tried %d times after the cooldown, want 2", *calls)
	}
}

// Any other failure -- busy, I/O, a refusal -- may clear on its own, so it is
// remembered only for the short cooldown: a request storm does not repeat it
// under journalMu, and a cleared cause is noticed within seconds.
func TestOtherOpenFailuresAreRememberedBrieflyAndRetried(t *testing.T) {
	s := NewServer(Config{JournalPath: filepath.Join(t.TempDir(), "journal.db")})
	defer s.Close()
	open, calls := countingOpen(errors.New("database is locked"))
	s.openJournal = open

	for range 5 {
		_, _ = s.rawJournal()
	}
	if *calls != 1 {
		t.Fatalf("Open tried %d times within the short cooldown, want 1", *calls)
	}
	s.journalMu.Lock()
	s.openUntil = time.Now().Add(-time.Second)
	s.journalMu.Unlock()
	_, _ = s.rawJournal()
	if *calls != 2 {
		t.Fatalf("Open tried %d times after the short cooldown, want 2", *calls)
	}
}

func TestOpenRetryCooldownDoublesUpToACap(t *testing.T) {
	for failures, want := range map[int]time.Duration{
		0: 5 * time.Second, 1: 5 * time.Second, 2: 10 * time.Second, 3: 20 * time.Second, 6: 160 * time.Second, 7: 5 * time.Minute, 100: 5 * time.Minute,
	} {
		if got := openRetryCooldown(failures); got != want {
			t.Errorf("openRetryCooldown(%d) = %v, want %v", failures, got, want)
		}
	}
}

// A failure that is not a failed upgrade does not extend the upgrade streak,
// but while a streak is active it is remembered just as long: alternating
// failure kinds cannot dodge the backoff.
func TestOtherFailureHonorsButDoesNotExtendTheUpgradeStreak(t *testing.T) {
	s := NewServer(Config{JournalPath: filepath.Join(t.TempDir(), "journal.db")})
	defer s.Close()
	upgrade := &journal.UpgradeError{JournalPath: "j.db", BackupPath: "j.db.bak", Err: errors.New("step failed")}
	var next error = upgrade
	s.openJournal = func(string) (*journal.Journal, error) { return nil, next }
	for range 3 {
		_, _ = s.rawJournal()
		s.journalMu.Lock()
		s.openUntil = time.Now().Add(-time.Second)
		s.journalMu.Unlock()
	}
	next = errors.New("input/output error")
	_, _ = s.rawJournal()
	s.journalMu.Lock()
	got, streak := time.Until(s.openUntil), s.openFailures
	s.openUntil = time.Now().Add(-time.Second)
	s.journalMu.Unlock()
	if streak != 3 || got < 15*time.Second || got > 20*time.Second {
		t.Fatalf("after a plain failure streak=%d cooldown=%v, want streak 3 and the streak's 20s", streak, got)
	}
	next = upgrade
	_, _ = s.rawJournal()
	s.journalMu.Lock()
	got, streak = time.Until(s.openUntil), s.openFailures
	s.journalMu.Unlock()
	if streak != 4 || got < 35*time.Second || got > 40*time.Second {
		t.Fatalf("next failed upgrade streak=%d cooldown=%v, want streak 4 and 40s", streak, got)
	}
}

// A lock another process holds is retried soon -- the first cooldowns are
// seconds -- and a failure that persists backs off to a few minutes, never
// beyond.
func TestFailingUpgradeBacksOffToTheCapAndNoFurther(t *testing.T) {
	s := NewServer(Config{JournalPath: filepath.Join(t.TempDir(), "journal.db")})
	defer s.Close()
	open, calls := countingOpen(&journal.UpgradeError{JournalPath: "j.db", BackupPath: "j.db.bak", Err: errors.New("database is locked")})
	s.openJournal = open
	var first, last time.Duration
	for round := 1; round <= 12; round++ {
		_, _ = s.rawJournal()
		s.journalMu.Lock()
		last = time.Until(s.openUntil)
		if round == 1 {
			first = last
		}
		s.openUntil = time.Now().Add(-time.Second)
		s.journalMu.Unlock()
		if *calls != round {
			t.Fatalf("round %d: Open tried %d times", round, *calls)
		}
	}
	if first > 5*time.Second || last > 5*time.Minute || last < 4*time.Minute {
		t.Errorf("first cooldown %v, last %v; want 5s first and capped near 5m", first, last)
	}
}

// An old failed upgrade must not lengthen the cooldown of a new, unrelated one:
// the streak is forgotten once the last failure is long past.
func TestUpgradeStreakDecays(t *testing.T) {
	s := NewServer(Config{JournalPath: filepath.Join(t.TempDir(), "journal.db")})
	defer s.Close()
	upgrade := &journal.UpgradeError{JournalPath: "j.db", BackupPath: "j.db.bak", Err: errors.New("step failed")}
	s.openJournal = func(string) (*journal.Journal, error) { return nil, upgrade }
	for range 5 {
		_, _ = s.rawJournal()
		s.journalMu.Lock()
		s.openUntil = time.Now().Add(-time.Second)
		s.journalMu.Unlock()
	}
	s.journalMu.Lock()
	s.openFailedAt = time.Now().Add(-2 * openStreakDecay)
	s.journalMu.Unlock()
	_, _ = s.rawJournal()
	s.journalMu.Lock()
	defer s.journalMu.Unlock()
	if s.openFailures != 1 || time.Until(s.openUntil) > 5*time.Second {
		t.Fatalf("after the streak decayed: streak=%d cooldown=%v, want 1 and the 5s base", s.openFailures, time.Until(s.openUntil))
	}
}
