package web

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A journal this binary cannot open must not be re-opened by every request:
// opening an older one writes a full backup first, so an upgrade that keeps
// failing would otherwise let any caller multiply copies of the journal.
func TestFailedJournalOpenIsNotRetriedWithinTheCooldown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	if err := os.WriteFile(path, []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := NewServer(Config{JournalPath: path})
	defer s.Close()

	_, first := s.rawJournal()
	if first == nil {
		t.Fatal("opening a corrupt file succeeded")
	}
	// Make the file openable; a retry would now succeed.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := s.rawJournal(); err == nil || err.Error() != first.Error() {
		t.Fatalf("second call within the cooldown = %v, want the remembered error %v", err, first)
	}
	// Past the cooldown it tries again.
	s.journalMu.Lock()
	s.openErrAt = s.openErrAt.Add(-time.Hour)
	s.journalMu.Unlock()
	opened, err := s.rawJournal()
	if err != nil {
		t.Fatalf("after the cooldown: %v", err)
	}
	if cached, err := s.rawJournal(); err != nil || cached != opened {
		t.Fatalf("after a successful retry: got (%p, %v), want the same pool %p", cached, err, opened)
	}
}

func TestOpenRetryCooldownDoublesUpToACap(t *testing.T) {
	for failures, want := range map[int]time.Duration{
		1: 5 * time.Second, 2: 10 * time.Second, 3: 20 * time.Second, 6: 160 * time.Second, 7: 5 * time.Minute, 100: 5 * time.Minute,
	} {
		if got := openRetryCooldown(failures); got != want {
			t.Errorf("openRetryCooldown(%d) = %v, want %v", failures, got, want)
		}
	}
}

// Close is terminal: a handler still running past its response deadline, or a
// late OpenJournal, must not open a pool the shut-down Server no longer owns.
func TestClosedServerNeverReopensItsJournal(t *testing.T) {
	for _, start := range []string{"before opening", "after opening", "during backoff", "after backoff expires"} {
		t.Run(start, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "journal.db")
			s := NewServer(Config{JournalPath: path})
			t.Cleanup(func() { _ = s.Close() })
			switch start {
			case "after opening":
				if err := s.OpenJournal(); err != nil {
					t.Fatal(err)
				}
			case "during backoff", "after backoff expires":
				if err := os.WriteFile(path, []byte("not a database"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := s.OpenJournal(); err == nil {
					t.Fatal("opening a corrupt file succeeded")
				}
				// Remove the corrupt file so an erroneous retry would create a pool.
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if start == "after backoff expires" {
					s.journalMu.Lock()
					s.openErrAt = s.openErrAt.Add(-time.Hour)
					s.journalMu.Unlock()
				}
			}
			if err := s.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			if err := s.OpenJournal(); !errors.Is(err, errServerClosed) {
				t.Fatalf("OpenJournal after Close = %v, want errServerClosed", err)
			}
			if _, err := s.rawJournal(); !errors.Is(err, errServerClosed) {
				t.Fatalf("rawJournal after Close = %v, want errServerClosed", err)
			}
			if j := s.openJournal.Load(); j != nil {
				t.Fatal("a pool was published after Close")
			}
			if _, err := os.Stat(path); start != "after opening" && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("journal.db was created after Close: %v", err)
			}
			if err := s.Close(); err != nil {
				t.Fatalf("second Close: %v", err)
			}
		})
	}
}
