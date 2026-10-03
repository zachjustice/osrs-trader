package web

import (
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
	if _, err := s.rawJournal(); err != nil {
		t.Fatalf("after the cooldown: %v", err)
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
