package journal

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Snapshot is a private plaintext copy of a live journal, taken through the
// same VACUUM INTO and check as the upgrade's backup. It holds every
// Account's personal data, so its owner removes it as soon as it is
// consumed.
type Snapshot struct {
	// Path is the copy. Its directory is private to this process's user and
	// holds nothing else the caller needs.
	Path string
	// SchemaVersion is the user_version the copy was checked to carry.
	SchemaVersion int
	dir           string
}

// checkSnapshot is a test seam: production checks a snapshot exactly as it
// checks an upgrade backup.
var checkSnapshot = checkBackupContext
var vacuumSnapshot = vacuumInto

// TakeSnapshot copies the journal at journalPath, which flip web may be
// writing, into a fresh private directory beside it, then requires the copy
// to pass quick_check and to carry this binary's SchemaVersion. A copy that
// fails is removed and nothing is returned, so a caller never sees a snapshot
// it should not trust.
//
// The directory sits beside the journal rather than in the caller's
// destination: plaintext never enters a directory meant for artifacts that
// leave the host, and the copy lands on the journal's own filesystem.
func TakeSnapshot(ctx context.Context, journalPath string) (*Snapshot, error) {
	info, err := os.Stat(journalPath)
	if err != nil {
		return nil, fmt.Errorf("journal: snapshot %s: %w", journalPath, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("journal: snapshot %s: not a regular file", journalPath)
	}
	dir, err := os.MkdirTemp(filepath.Dir(journalPath), ".journal-snapshot-")
	if err != nil {
		return nil, fmt.Errorf("journal: snapshot %s: %w", journalPath, err)
	}
	s := &Snapshot{Path: filepath.Join(dir, "journal.db"), SchemaVersion: SchemaVersion, dir: dir}
	if err := s.fill(ctx, journalPath); err != nil {
		return nil, errors.Join(err, s.Remove())
	}
	return s, nil
}

func (s *Snapshot) fill(ctx context.Context, journalPath string) error {
	f, err := os.OpenFile(s.Path, os.O_RDWR|os.O_CREATE|os.O_EXCL, journalFileMode)
	if err != nil {
		return fmt.Errorf("journal: snapshot %s: %w", journalPath, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("journal: snapshot %s: %w", journalPath, err)
	}
	if err := vacuumSnapshot(ctx, journalPath, s.Path); err != nil {
		return fmt.Errorf("journal: snapshot %s: %w", journalPath, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := checkSnapshot(ctx, s.Path, s.SchemaVersion); err != nil {
		return fmt.Errorf("journal: snapshot of %s failed its check: %w", journalPath, err)
	}
	return nil
}

// Remove deletes the snapshot and anything SQLite left beside it.
func (s *Snapshot) Remove() error {
	return os.RemoveAll(s.dir)
}
