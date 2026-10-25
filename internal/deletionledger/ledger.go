// Package deletionledger is the Deletion receipt ledger: the record that an
// Account was deliberately erased, kept apart from journal.db so that
// restoring a journal backup cannot also restore the Account.
//
// A receipt holds only the Account identifier and the time the deletion was
// recorded. That is all reapplying the deletion to a restored copy needs, and
// it identifies nobody once the Account is gone. The ledger is a small local
// file; every journal backup carries an encrypted copy of it off-host, which
// is what `flip accounts restore-check` reapplies.
//
// Three rules make the ledger trustworthy:
//
//   - It lives outside the journal's directory, where journal snapshots and
//     upgrade backups are written, so restoring a journal never overwrites
//     it.
//   - It is private (mode 0600). A wider mode is refused rather than
//     tightened, because it means something else has been writing it.
//   - Receipt reads validate the complete artifact while discarding the
//     journal as it is read, so they do not retain the whole snapshot in
//     memory. Initialization uses an exclusive create; subsequent writes
//     replace the whole file through a synced temporary file and rename, so a
//     crash leaves either the old ledger or the new one and never a torn
//     receipt. Recording is idempotent: a retried deletion keeps its first
//     receipt.
//
// A receipt must outlive every backup that could contain its Account.
// Prune therefore takes a retention of at least MinRetentionDays, which
// covers the planned 30-day backup policy with margin.
package deletionledger

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// MinRetentionDays is the shortest retention Prune accepts: the planned
// 30-day backup policy plus five days for a backup taken just before
// deletion to expire and be confirmed gone.
const MinRetentionDays = 35

const dayMs = int64(24 * 60 * 60 * 1000)

// Receipt records one deliberate Account deletion.
type Receipt struct {
	AccountID    auth.UserID `json:"account_id"`
	RecordedAtMs int64       `json:"recorded_at_ms"`
}

type document struct {
	Version  int       `json:"version"`
	Receipts []Receipt `json:"receipts"`
}

// Ledger is one ledger file.
type Ledger struct {
	path string
}

// Open validates path as a ledger location for the journal at journalPath.
// The file need not exist yet; Record creates it.
func Open(path, journalPath string) (*Ledger, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("deletion ledger: a ledger path is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("deletion ledger: resolve %s: %w", path, err)
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return nil, fmt.Errorf("deletion ledger: its directory must exist: %w", err)
	}
	resolved := filepath.Join(dir, filepath.Base(abs))
	if target, err := filepath.EvalSymlinks(resolved); err == nil {
		resolved = target
	}
	journalDir, err := filepath.Abs(filepath.Dir(journalPath))
	if err != nil {
		return nil, fmt.Errorf("deletion ledger: resolve the journal directory: %w", err)
	}
	if target, err := filepath.EvalSymlinks(journalDir); err == nil {
		journalDir = target
	}
	if rel, err := filepath.Rel(journalDir, resolved); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, errors.New("deletion ledger: must be outside the journal directory, where journal backups are written")
	}
	return &Ledger{path: resolved}, nil
}

// Path is the resolved ledger file.
func (l *Ledger) Path() string { return l.path }

// Exists reports whether the ledger file has been created.
func (l *Ledger) Exists() (bool, error) {
	_, err := os.Lstat(l.path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// Receipts reads every receipt. A missing file is an empty ledger; a file
// that is not private or does not parse is refused.
func (l *Ledger) Receipts() ([]Receipt, error) {
	doc, err := l.read()
	return doc.Receipts, err
}

// ExistingReceipts refuses a missing file, as a backup must never mistake a
// wrong ledger path for a ledger with no deletions.
func (l *Ledger) ExistingReceipts() ([]Receipt, error) {
	doc, err := l.readFile(true)
	return doc.Receipts, err
}

func (l *Ledger) read() (document, error) { return l.readFile(false) }

func (l *Ledger) readFile(required bool) (document, error) {
	info, err := os.Lstat(l.path)
	if errors.Is(err, os.ErrNotExist) {
		if required {
			return document{}, fmt.Errorf("deletion ledger: %w", err)
		}
		return document{Version: 1}, nil
	}
	if err != nil {
		return document{}, fmt.Errorf("deletion ledger: %w", err)
	}
	if !info.Mode().IsRegular() {
		return document{}, fmt.Errorf("deletion ledger: %s is not a regular file", l.path)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return document{}, fmt.Errorf("deletion ledger: %s must be private (mode 0600), not %#o", l.path, info.Mode().Perm())
	}
	raw, err := os.ReadFile(l.path)
	if err != nil {
		return document{}, fmt.Errorf("deletion ledger: %w", err)
	}
	doc, err := parse(raw)
	if err != nil {
		return document{}, fmt.Errorf("deletion ledger: %s %w", l.path, err)
	}
	return doc, nil
}

// Initialize creates an empty ledger exactly once, before the first backup.
func (l *Ledger) Initialize() error {
	if _, err := l.ExistingReceipts(); err == nil {
		return os.ErrExist
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	raw, err := Marshal(nil)
	if err != nil {
		return err
	}
	dir := filepath.Dir(l.path)
	tmp, err := os.CreateTemp(dir, ".ledger-*")
	if err != nil {
		return fmt.Errorf("deletion ledger: %w", err)
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Link(tmp.Name(), l.path); err != nil {
		return fmt.Errorf("deletion ledger: %w", err)
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// Parse reads receipts from a ledger document, such as the copy a journal
// backup carries. Its errors never quote the document.
func Parse(raw []byte) ([]Receipt, error) {
	doc, err := parse(raw)
	if err != nil {
		return nil, fmt.Errorf("deletion ledger: %w", err)
	}
	return doc.Receipts, nil
}

func parse(raw []byte) (document, error) {
	var doc document
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil || doc.Version != 1 || dec.More() {
		return document{}, errors.New("is not a version 1 ledger")
	}
	for _, r := range doc.Receipts {
		if _, err := auth.ParseUserID(string(r.AccountID)); err != nil || r.RecordedAtMs <= 0 {
			return document{}, errors.New("holds a malformed receipt")
		}
	}
	return doc, nil
}

// Marshal encodes receipts as a ledger document.
func Marshal(receipts []Receipt) ([]byte, error) {
	if receipts == nil {
		receipts = []Receipt{}
	}
	raw, err := json.MarshalIndent(document{Version: 1, Receipts: receipts}, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("deletion ledger: encode: %w", err)
	}
	return append(raw, '\n'), nil
}

// Record durably adds a receipt for accountID, or returns the one already
// recorded. created is false for a retry.
func (l *Ledger) Record(accountID auth.UserID, nowMs int64) (receipt Receipt, created bool, err error) {
	doc, err := l.read()
	if err != nil {
		return Receipt{}, false, err
	}
	if i := slices.IndexFunc(doc.Receipts, func(r Receipt) bool { return r.AccountID == accountID }); i >= 0 {
		return doc.Receipts[i], false, nil
	}
	receipt = Receipt{AccountID: accountID, RecordedAtMs: nowMs}
	doc.Receipts = append(doc.Receipts, receipt)
	if err := l.write(doc); err != nil {
		return Receipt{}, false, err
	}
	return receipt, true, nil
}

// Prune removes receipts recorded more than retentionDays before nowMs and
// returns how many it removed.
func (l *Ledger) Prune(retentionDays int, nowMs int64) (int, error) {
	if retentionDays < MinRetentionDays {
		return 0, fmt.Errorf("deletion ledger: retention must be at least %d days", MinRetentionDays)
	}
	if int64(retentionDays) > math.MaxInt64/dayMs {
		return 0, errors.New("deletion ledger: retention is too large")
	}
	doc, err := l.read()
	if err != nil {
		return 0, err
	}
	cutoff := nowMs - int64(retentionDays)*dayMs
	kept := slices.DeleteFunc(slices.Clone(doc.Receipts), func(r Receipt) bool { return r.RecordedAtMs < cutoff })
	removed := len(doc.Receipts) - len(kept)
	if removed == 0 {
		return 0, nil
	}
	doc.Receipts = kept
	return removed, l.write(doc)
}

func (l *Ledger) write(doc document) error {
	raw, err := Marshal(doc.Receipts)
	if err != nil {
		return err
	}
	dir := filepath.Dir(l.path)
	tmp, err := os.CreateTemp(dir, ".ledger-*")
	if err != nil {
		return fmt.Errorf("deletion ledger: %w", err)
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("deletion ledger: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return fmt.Errorf("deletion ledger: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("deletion ledger: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("deletion ledger: %w", err)
	}
	if err := os.Rename(tmp.Name(), l.path); err != nil {
		return fmt.Errorf("deletion ledger: %w", err)
	}
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("deletion ledger: %w", err)
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("deletion ledger: sync directory: %w", err)
	}
	return nil
}
