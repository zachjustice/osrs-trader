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
	s.openErrAt = s.openErrAt.Add(-time.Hour)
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
	s.openErrAt = s.openErrAt.Add(-6 * time.Second)
	s.journalMu.Unlock()
	_, _ = s.rawJournal()
	if *calls != 2 {
		t.Fatalf("Open tried %d times after the short cooldown, want 2", *calls)
	}
}

func TestOpenRetryCooldownDoublesUpToACap(t *testing.T) {
	for failures, want := range map[int]time.Duration{
		1: 5 * time.Second, 2: 10 * time.Second, 3: 20 * time.Second, 6: 160 * time.Second, 7: 5 * time.Minute, 100: 5 * time.Minute,
	} {
		if got := openRetryCooldown(failures, false); got != want {
			t.Errorf("openRetryCooldown(%d, false) = %v, want %v", failures, got, want)
		}
	}
	// A transient failure never backs off past the first step.
	if got := openRetryCooldown(100, true); got != 5*time.Second {
		t.Errorf("openRetryCooldown(100, true) = %v, want 5s", got)
	}
}

// A lock another process holds may clear at any moment: the open that hit it is
// still throttled (it wrote a backup), but only for the first, short cooldown.
func TestTransientUpgradeFailureKeepsTheShortCooldown(t *testing.T) {
	s := NewServer(Config{JournalPath: filepath.Join(t.TempDir(), "journal.db")})
	defer s.Close()
	open, calls := countingOpen(&journal.UpgradeError{JournalPath: "j.db", BackupPath: "j.db.bak", Transient: true, Err: errors.New("database is locked")})
	s.openJournal = open
	for round := 1; round <= 4; round++ {
		_, _ = s.rawJournal()
		s.journalMu.Lock()
		s.openErrAt = s.openErrAt.Add(-6 * time.Second) // just past a 5s cooldown
		s.journalMu.Unlock()
		if *calls != round {
			t.Fatalf("after %d rounds Open was tried %d times, want one per 5s cooldown", round, *calls)
		}
	}
}
