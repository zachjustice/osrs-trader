// Package journalbackup writes the encrypted artifact a journal backup
// leaves on disk, and reads the age recipients it is encrypted to.
//
// Invariants:
//   - Recipients are public only. A recipients file holding a private
//     identity, or any line that is not an age public recipient, is refused
//     whole, and no error quotes the line: an identity pasted into the wrong
//     file must not reach a terminal or a log. Nothing here accepts an
//     identity or a passphrase, so the host that writes an artifact can never
//     read it back.
//   - An artifact is created exclusively under a fresh unique name and is
//     removed if writing it fails, so it never replaces an earlier one and a
//     partial file never looks like a backup.
//   - The payload, once decrypted with the standard age CLI, is a gzipped tar
//     holding manifest.json and then journal.db. The manifest carries the
//     snapshot time and schema version, so renaming the file cannot change
//     what it claims to hold.
//   - Off-host, an artifact lives under HourlyPrefix, and the first one of
//     each UTC day also under DailyKey. Bucket lifecycle rules retain each
//     prefix for its own period, so these names are part of the operator's
//     bucket setup (docs/journal-backup.md).
//
// The package holds no database handle: journal.TakeSnapshot produces the
// plaintext it encrypts.
package journalbackup

import (
	"archive/tar"
	"bufio"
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
)

// Format names the payload layout in every manifest, so a reader can refuse
// a layout it does not know.
const Format = "flip-journal-backup/1"

// Payload member names, in the order they appear.
const (
	ManifestName = "manifest.json"
	JournalName  = "journal.db"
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

// Write encrypts the journal snapshot to recipients and writes it to a new
// file in dir, named for the snapshot time with a random suffix. On any
// failure the new file is removed.
func Write(ctx context.Context, dir string, m Manifest, journal *os.File, recipients []age.Recipient) (Artifact, error) {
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
	f, path, err := create(dir, time.UnixMilli(m.SnapshotAtMs))
	if err != nil {
		return Artifact{}, err
	}
	size, err := writePayload(ctx, f, manifest, time.UnixMilli(m.SnapshotAtMs), journal, recipients)
	err = errors.Join(err, f.Close())
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = syncDir(dir)
	}
	if err != nil {
		_ = os.Remove(path)
		return Artifact{}, fmt.Errorf("journalbackup: write %s: %w", filepath.Base(path), err)
	}
	return Artifact{Path: path, Size: size}, nil
}

// create claims a new file in dir. The time orders artifacts by name and the
// random suffix separates two taken in the same second.
func create(dir string, at time.Time) (*os.File, string, error) {
	for range 10 {
		var suffix [6]byte
		if _, err := rand.Read(suffix[:]); err != nil {
			return nil, "", err
		}
		name := fmt.Sprintf("flip-journal-%s-%s.tar.gz.age", at.UTC().Format("20060102T150405Z"), hex.EncodeToString(suffix[:]))
		path := filepath.Join(dir, name)
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			return f, path, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, "", fmt.Errorf("journalbackup: create artifact: %w", err)
		}
	}
	return nil, "", errors.New("journalbackup: no free artifact name")
}

func writePayload(ctx context.Context, f *os.File, manifest []byte, at time.Time, journal *os.File, recipients []age.Recipient) (int64, error) {
	enc, err := age.Encrypt(contextWriter{ctx, f}, recipients...)
	if err != nil {
		return 0, err
	}
	zw := gzip.NewWriter(enc)
	tw := tar.NewWriter(zw)
	if err := tw.WriteHeader(&tar.Header{Name: ManifestName, Mode: 0o600, Size: int64(len(manifest)), ModTime: at}); err != nil {
		return 0, err
	}
	if _, err := tw.Write(manifest); err != nil {
		return 0, err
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
