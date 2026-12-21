// Package journalbackup writes the encrypted artifact a journal backup
// leaves on disk, reads the age recipients it is encrypted to, and reads an
// artifact back for a restore.
//
// Invariants:
//   - Recipients are public only. A recipients file holding a private
//     identity, or any line that is not an age public recipient, is refused
//     whole, and no error quotes the line: an identity pasted into the wrong
//     file must not reach a terminal or a log. Writing accepts no identity
//     or passphrase, so the host that writes an artifact can never read it
//     back; Read takes identities the operator supplies on a trusted
//     machine, and its errors never quote them either.
//   - Only a synced, closed artifact gets a final name. Publication is
//     exclusive, so a backup never replaces an earlier one.
//   - The payload, once decrypted with the standard age CLI, is a gzipped tar
//     holding manifest.json, deletion-ledger.json and then journal.db. The
//     manifest carries the snapshot time and schema version, so renaming the
//     file cannot change what it claims to hold.
//   - Every artifact carries the Deletion receipt ledger as it stood just
//     after its snapshot, so the newest artifact holds a receipt for every
//     Account any restorable artifact could contain. The ledger comes before
//     the journal. Read always drains and validates the complete artifact;
//     callers reading only receipts discard the journal as it is read rather
//     than retaining the snapshot in memory.
//   - Off-host, an artifact lives under HourlyPrefix, and the first one of
//     each UTC day also under DailyKey. Bucket lifecycle rules retain each
//     prefix for its own period, so these names are part of the operator's
//     bucket setup (docs/journal-backup.md).
//
// The package holds no database handle: journal.TakeSnapshot produces the
// plaintext it encrypts, and Read hands the decrypted snapshot to a writer
// the caller owns.
package journalbackup

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"filippo.io/age"

	"github.com/zachjustice/quality-flipping-algorithm/internal/deletionledger"
)

// Format names the payload layout in every manifest, so a reader can refuse
// a layout it does not know.
const Format = "flip-journal-backup/2"

// JournalOnlyFormat is a layout without the ledger member. Read still
// restores its journal, but it cannot supply Deletion receipts.
const JournalOnlyFormat = "flip-journal-backup/1"

// Payload member names, in the order they appear.
const (
	ManifestName = "manifest.json"
	LedgerName   = "deletion-ledger.json"
	JournalName  = "journal.db"
)

// Size bounds Read applies to the small members, so a hostile artifact cannot
// make it buffer without limit.
const (
	maxManifest = 64 << 10
	maxLedger   = 16 << 20
)

// Off-host prefixes. Lifecycle rules expire hourly artifacts after 48 hours
// and daily ones after 30 days.
const (
	HourlyPrefix = "hourly/"
	DailyPrefix  = "daily/"
)

// DailyKey names the one daily artifact of the UTC day holding at. Every run
// that day asks for the same name, and the store's conditional create lets
// only the first have it, so choosing the daily run needs no listing,
// reading or state on the host.
func DailyKey(at time.Time) string {
	return DailyPrefix + "flip-journal-" + at.UTC().Format("20060102") + ".tar.gz.age"
}

// maxRecipientsFile bounds what ParseRecipients reads; a real file lists a
// handful of keys.
const maxRecipientsFile = 64 << 10

// Manifest describes the snapshot inside an artifact.
type Manifest struct {
	Format        string `json:"format"`
	SchemaVersion int    `json:"schema_version"`
	SnapshotAtMs  int64  `json:"snapshot_at_ms"`
}

// ParseRecipients reads an age recipients file: one public recipient per
// line, with blank lines and lines starting with # ignored. Errors name a line
// number, never its content.
func ParseRecipients(r io.Reader) ([]age.Recipient, error) {
	lr := &io.LimitedReader{R: r, N: maxRecipientsFile + 1}
	scanner := bufio.NewScanner(lr)
	var recipients []age.Recipient
	var hybrid, classic bool
	for n := 1; scanner.Scan(); n++ {
		line := strings.TrimSpace(scanner.Text())
		if isPrivate(line) {
			return nil, fmt.Errorf("line %d holds a private identity; list public recipients only, and keep the identity off this host", n)
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var rec age.Recipient
		var err error
		if strings.HasPrefix(line, "age1pq1") {
			rec, err = age.ParseHybridRecipient(line)
			hybrid = true
		} else {
			rec, err = age.ParseX25519Recipient(line)
			classic = true
		}
		if err != nil {
			// age's own error quotes the line.
			return nil, fmt.Errorf("line %d is not an age public recipient", n)
		}
		recipients = append(recipients, rec)
	}
	if err := scanner.Err(); err != nil {
		return nil, errors.New("cannot read recipients")
	}
	if lr.N == 0 {
		return nil, fmt.Errorf("longer than %d bytes", maxRecipientsFile)
	}
	if len(recipients) == 0 {
		return nil, errors.New("lists no recipients")
	}
	if hybrid && classic {
		// age refuses to mix them, because the classic one would undo the
		// post-quantum one's protection.
		return nil, errors.New("mixes post-quantum and X25519 recipients; list one kind")
	}
	return recipients, nil
}

// isPrivate recognizes age native and plugin identities and PEM private keys,
// the private material most likely to be pasted into a recipients file.
func isPrivate(line string) bool {
	upper := strings.ToUpper(line)
	return strings.Contains(upper, "AGE-SECRET-KEY-") ||
		strings.Contains(upper, "AGE-PLUGIN-") ||
		strings.Contains(upper, "-----BEGIN ") && strings.Contains(upper, " PRIVATE KEY-----")
}

// Artifact is a written backup.
type Artifact struct {
	Path string
	Size int64
}

// Write encrypts the journal snapshot and the Deletion receipts to recipients
// and writes them to a new file in dir, named for the snapshot time with a
// random suffix.
func Write(ctx context.Context, dir string, m Manifest, receipts []deletionledger.Receipt, journal *os.File, recipients []age.Recipient) (Artifact, error) {
	if err := ctx.Err(); err != nil {
		return Artifact{}, err
	}
	if len(recipients) == 0 {
		return Artifact{}, errors.New("journalbackup: no recipients")
	}
	m.Format = Format
	manifest, err := json.Marshal(m)
	if err != nil {
		return Artifact{}, err
	}
	ledger, err := deletionledger.Marshal(receipts)
	if err != nil {
		return Artifact{}, err
	}
	f, err := os.CreateTemp(dir, ".journal-backup-*")
	if err != nil {
		return Artifact{}, fmt.Errorf("journalbackup: stage artifact: %w", err)
	}
	at := time.UnixMilli(m.SnapshotAtMs)
	size, err := writePayload(ctx, f, manifest, ledger, at, journal, recipients)
	if err = errors.Join(err, f.Close(), ctx.Err()); err != nil {
		return Artifact{}, fmt.Errorf("journalbackup: write artifact: %w", errors.Join(err, os.Remove(f.Name())))
	}
	path, err := publish(dir, f.Name(), at)
	if err = errors.Join(err, os.Remove(f.Name()), syncDir(dir)); err != nil {
		if path != "" {
			err = errors.Join(err, os.Remove(path))
		}
		return Artifact{}, fmt.Errorf("journalbackup: publish artifact: %w", err)
	}
	return Artifact{Path: path, Size: size}, nil
}

// Link publishes the staged file atomically and, unlike rename, refuses
// to replace an existing artifact even if two random suffixes collide.
func publish(dir, staged string, at time.Time) (string, error) {
	for range 10 {
		var suffix [6]byte
		if _, err := rand.Read(suffix[:]); err != nil {
			return "", err
		}
		name := fmt.Sprintf("flip-journal-%s-%s.tar.gz.age", at.UTC().Format("20060102T150405Z"), hex.EncodeToString(suffix[:]))
		path := filepath.Join(dir, name)
		err := os.Link(staged, path)
		if err == nil {
			return path, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
	}
	return "", errors.New("no free artifact name")
}

func writePayload(ctx context.Context, f *os.File, manifest, ledger []byte, at time.Time, journal *os.File, recipients []age.Recipient) (int64, error) {
	enc, err := age.Encrypt(contextWriter{ctx, f}, recipients...)
	if err != nil {
		return 0, err
	}
	zw := gzip.NewWriter(enc)
	tw := tar.NewWriter(zw)
	for _, member := range []struct {
		name string
		body []byte
	}{{ManifestName, manifest}, {LedgerName, ledger}} {
		if err := tw.WriteHeader(&tar.Header{Name: member.name, Mode: 0o600, Size: int64(len(member.body)), ModTime: at}); err != nil {
			return 0, err
		}
		if _, err := tw.Write(member.body); err != nil {
			return 0, err
		}
	}
	info, err := journal.Stat()
	if err != nil {
		return 0, err
	}
	if err := tw.WriteHeader(&tar.Header{Name: JournalName, Mode: 0o600, Size: info.Size(), ModTime: at}); err != nil {
		return 0, err
	}
	if _, err := io.Copy(tw, contextReader{ctx, journal}); err != nil {
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if err := errors.Join(tw.Close(), zw.Close(), enc.Close()); err != nil {
		return 0, err
	}
	if err := f.Sync(); err != nil {
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if info, err = f.Stat(); err != nil {
		return 0, err
	}
	return info.Size(), nil
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

type contextWriter struct {
	ctx context.Context
	w   io.Writer
}

func (w contextWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	return w.w.Write(p)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// ErrNoMatchingIdentity means the artifact is intact but encrypted to none of
// the identities supplied.
var ErrNoMatchingIdentity = errors.New("journalbackup: the identity does not open this artifact")

// ErrUnreadable means the artifact is not a complete backup in a known
// layout: truncated, corrupted, or not a backup at all.
var ErrUnreadable = errors.New("journalbackup: not a readable backup artifact")

// Contents is what Read found in an artifact.
type Contents struct {
	Manifest Manifest
	// Receipts is meaningful only when HasReceipts: a JournalOnlyFormat
	// artifact carries none, which is not the same as an empty ledger.
	Receipts    []deletionledger.Receipt
	HasReceipts bool
}

// ParseIdentities reads an age identity file. Its errors never quote a line.
func ParseIdentities(r io.Reader) ([]age.Identity, error) {
	ids, err := age.ParseIdentities(r)
	if err != nil {
		return nil, errors.New("not an age identity file")
	}
	return ids, nil
}

// Read decrypts an artifact and checks its layout. With a non-nil journal it
// copies the snapshot there and reads the payload to its end; with nil it
// validates the whole artifact while discarding the journal. Its errors
// are ErrNoMatchingIdentity, ErrUnreadable, or the context's.
func Read(ctx context.Context, artifact io.Reader, identities []age.Identity, journal io.Writer) (Contents, error) {
	c, err := read(ctx, artifact, identities, journal)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Contents{}, ctxErr
		}
		if _, ok := errors.AsType[*age.NoIdentityMatchError](err); ok {
			return Contents{}, ErrNoMatchingIdentity
		}
		if _, ok := errors.AsType[*JournalWriteError](err); ok {
			return Contents{}, err
		}
		return Contents{}, ErrUnreadable
	}
	return c, nil
}

// JournalWriteError distinguishes a caller's output failure from damage to
// the encrypted artifact. Cause is kept separate for path-safe CLI reporting.
type JournalWriteError struct{ Cause error }

func (e *JournalWriteError) Error() string {
	return "journalbackup: write the restored journal: " + e.Cause.Error()
}
func (e *JournalWriteError) Unwrap() error { return e.Cause }

func read(ctx context.Context, artifact io.Reader, identities []age.Identity, journal io.Writer) (Contents, error) {
	plain, err := age.Decrypt(contextReader{ctx, artifact}, identities...)
	if err != nil {
		return Contents{}, err
	}
	zr, err := gzip.NewReader(plain)
	if err != nil {
		return Contents{}, err
	}
	tr := tar.NewReader(zr)
	var c Contents
	raw, err := member(tr, ManifestName, maxManifest)
	if err != nil {
		return Contents{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c.Manifest); err != nil {
		return Contents{}, err
	}
	m := c.Manifest
	if (m.Format != Format && m.Format != JournalOnlyFormat) || m.SchemaVersion <= 0 || m.SnapshotAtMs <= 0 {
		return Contents{}, errors.New("unknown manifest")
	}
	if m.Format == Format {
		raw, err := member(tr, LedgerName, maxLedger)
		if err != nil {
			return Contents{}, err
		}
		if c.Receipts, err = deletionledger.Parse(raw); err != nil {
			return Contents{}, err
		}
		c.HasReceipts = true
	}
	if journal == nil {
		journal = io.Discard
	}
	h, err := tr.Next()
	if err != nil {
		return Contents{}, err
	}
	if h.Name != JournalName || h.Typeflag != tar.TypeReg {
		return Contents{}, errors.New("unexpected member")
	}
	if _, err := io.Copy(journalWriter{journal}, tr); err != nil {
		return Contents{}, err
	}
	if _, err := tr.Next(); err != io.EOF {
		return Contents{}, errors.New("unexpected member after the journal")
	}
	// Reading both streams to their end checks gzip's checksum and age's
	// final chunk, which is what detects a truncated artifact.
	if _, err := io.Copy(io.Discard, zr); err != nil {
		return Contents{}, err
	}
	if _, err := io.Copy(io.Discard, plain); err != nil {
		return Contents{}, err
	}
	return c, nil
}

func member(tr *tar.Reader, name string, limit int64) ([]byte, error) {
	h, err := tr.Next()
	if err != nil {
		return nil, err
	}
	if h.Name != name || h.Typeflag != tar.TypeReg || h.Size > limit {
		return nil, errors.New("unexpected member")
	}
	return io.ReadAll(tr)
}

// journalWriter marks failures of the caller's writer, so Read reports a
// full disk as that rather than as a corrupt artifact.
type journalWriter struct{ w io.Writer }

func (j journalWriter) Write(p []byte) (int, error) {
	n, err := j.w.Write(p)
	if err != nil {
		err = &JournalWriteError{Cause: err}
	}
	return n, err
}
