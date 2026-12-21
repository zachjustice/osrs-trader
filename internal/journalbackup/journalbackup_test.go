package journalbackup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/cryptotest"

	"filippo.io/age"

	"github.com/zachjustice/quality-flipping-algorithm/internal/deletionledger"
)

func newIdentity(t *testing.T) *age.X25519Identity {
	t.Helper()
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestParseRecipientsAcceptsPublicRecipientsAndComments(t *testing.T) {
	a, b := newIdentity(t), newIdentity(t)
	file := "# keep the private key offline\n" + a.Recipient().String() + "\n\n  # next key, during rotation\n  " + b.Recipient().String() + "  \n"
	got, err := ParseRecipients(strings.NewReader(file))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("parsed %d recipients, want 2", len(got))
	}
}

func TestParseRecipientsRefusesWithoutQuotingTheLine(t *testing.T) {
	recipient := newIdentity(t).Recipient().String()
	secret := newIdentity(t).String()
	pq, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, file, want string
		quoted           string
	}{
		{"native identity", recipient + "\n" + secret + "\n", "line 2 holds a private identity", secret},
		{"lower-case identity", strings.ToLower(secret), "line 1 holds a private identity", strings.ToLower(secret)},
		{"commented identity", recipient + "\n# " + secret + "\n", "line 2 holds a private identity", secret},
		{"spaced commented identity", recipient + "\n  # " + secret + "\n", "line 2 holds a private identity", secret},
		{"post-quantum identity", pq.String(), "line 1 holds a private identity", pq.String()},
		{"plugin identity", "AGE-PLUGIN-YUBIKEY-1QQQQQQQQQQQQQQQQQQQQQQ", "line 1 holds a private identity", "YUBIKEY-1QQQ"},
		{"ssh private key", "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\n", "line 1 holds a private identity", "OPENSSH"},
		{"commented PEM private key", recipient + "\n# -----BEGIN OPENSSH PRIVATE KEY-----\n", "line 2 holds a private identity", "OPENSSH"},
		{"ssh public key", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl operator", "line 1 is not an age public recipient", "AAAAC3Nza"},
		{"corrupt recipient", recipient[:len(recipient)-2] + "qq", "line 1 is not an age public recipient", recipient[:20]},
		{"passphrase", "correct horse battery staple", "line 1 is not an age public recipient", "horse"},
		{"empty", "# nothing yet\n\n", "lists no recipients", ""},
		{"mixed kinds", recipient + "\n" + pq.Recipient().String(), "mixes post-quantum and X25519", pq.Recipient().String()[:20]},
		{"oversized", strings.Repeat("# padding\n", maxRecipientsFile/10+1) + recipient, "longer than", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseRecipients(strings.NewReader(tc.file))
			if err == nil {
				t.Fatalf("ParseRecipients accepted %d recipients", len(got))
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q, want it to contain %q", err, tc.want)
			}
			if tc.quoted != "" && strings.Contains(err.Error(), tc.quoted) {
				t.Errorf("error %q quotes the offending line", err)
			}
		})
	}
}

// writeSnapshot stands a plaintext file in for journal.TakeSnapshot's copy.
func writeSnapshot(t *testing.T, body []byte) *os.File {
	t.Helper()
	path := filepath.Join(t.TempDir(), "journal.db")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

// unpack decrypts an artifact and returns its members in order.
func unpack(t *testing.T, path string, id age.Identity) (names []string, manifest Manifest, journal []byte) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	plain, err := age.Decrypt(f, id)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	zr, err := gzip.NewReader(plain)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		switch h.Name {
		case ManifestName:
			if err := json.Unmarshal(body, &manifest); err != nil {
				t.Fatal(err)
			}
		case JournalName:
			journal = body
		}
	}
	return names, manifest, journal
}

func TestWriteEncryptsToEveryRecipient(t *testing.T) {
	current, next := newIdentity(t), newIdentity(t)
	body := []byte("SQLite format 3\x00 sentinel-personal-row")
	dir := t.TempDir()
	m := Manifest{SchemaVersion: 35, SnapshotAtMs: 1_790_000_000_123}
	receipts := []deletionledger.Receipt{{AccountID: "a0000000-0000-4000-8000-000000000001", RecordedAtMs: 1_790_000_000_000}}
	a, err := Write(context.Background(), dir, m, receipts, writeSnapshot(t, body), []age.Recipient{current.Recipient(), next.Recipient()})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(a.Path) != dir || !strings.HasPrefix(filepath.Base(a.Path), "flip-journal-20260921T") || !strings.HasSuffix(a.Path, ".tar.gz.age") {
		t.Errorf("artifact path %s", a.Path)
	}
	info, err := os.Stat(a.Path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != a.Size {
		t.Errorf("Size = %d, file is %d", a.Size, info.Size())
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("artifact mode = %o, want 600", info.Mode().Perm())
	}
	raw, err := os.ReadFile(a.Path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("sentinel-personal-row")) {
		t.Error("artifact holds plaintext")
	}
	for _, id := range []age.Identity{current, next} {
		names, got, journal := unpack(t, a.Path, id)
		if strings.Join(names, ",") != ManifestName+","+LedgerName+","+JournalName {
			t.Errorf("members = %v, want manifest, ledger, then journal", names)
		}
		if want := (Manifest{Format: Format, SchemaVersion: 35, SnapshotAtMs: 1_790_000_000_123}); got != want {
			t.Errorf("manifest = %+v, want %+v", got, want)
		}
		if !bytes.Equal(journal, body) {
			t.Errorf("journal = %q, want %q", journal, body)
		}
	}
	if _, err := age.Decrypt(bytes.NewReader(raw), newIdentity(t)); err == nil {
		t.Error("an unlisted identity decrypted the artifact")
	}
}

func TestWriteNeverReusesAName(t *testing.T) {
	dir := t.TempDir()
	recipients := []age.Recipient{newIdentity(t).Recipient()}
	m := Manifest{SchemaVersion: 35, SnapshotAtMs: 1_790_000_000_000}
	// Replay the same randomness so the second backup collides with the first.
	cryptotest.SetGlobalRandom(t, 1)
	first, err := Write(context.Background(), dir, m, nil, writeSnapshot(t, []byte("first")), recipients)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(first.Path)
	if err != nil {
		t.Fatal(err)
	}
	cryptotest.SetGlobalRandom(t, 1)
	second, err := Write(context.Background(), dir, m, nil, writeSnapshot(t, []byte("second")), recipients)
	if err != nil {
		t.Fatal(err)
	}
	if second.Path == first.Path {
		t.Fatal("two backups of the same second share a name")
	}
	after, err := os.ReadFile(first.Path)
	if err != nil || !bytes.Equal(before, after) {
		t.Errorf("the first artifact changed: %v", err)
	}
}

type interruptRecipient func()

func (interrupt interruptRecipient) Wrap([]byte) ([]*age.Stanza, error) {
	interrupt()
	return nil, errors.New("interrupted encryption")
}

func TestWriteKeepsInterruptedEncryptionPrivate(t *testing.T) {
	dir := t.TempDir()
	// Inspect the directory before Write can clean up, as a crash would leave it.
	interrupted := false
	recipient := interruptRecipient(func() {
		interrupted = true
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), ".age") {
				t.Errorf("unfinished artifact already visible as %s", entry.Name())
			}
		}
	})
	_, err := Write(t.Context(), dir, Manifest{SchemaVersion: 35}, nil, writeSnapshot(t, []byte("journal")), []age.Recipient{recipient})
	if !interrupted || err == nil {
		t.Fatalf("expected encryption to be interrupted, got %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("after interruption: %v, %v", entries, err)
	}
}

func TestWriteRemovesAFailedArtifact(t *testing.T) {
	dir := t.TempDir()
	snapshot := writeSnapshot(t, []byte("journal"))
	snapshot.Close()
	if _, err := Write(context.Background(), dir, Manifest{SchemaVersion: 35}, nil, snapshot, []age.Recipient{newIdentity(t).Recipient()}); err == nil {
		t.Fatal("Write of an unreadable snapshot succeeded")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("failed Write left %v", entries)
	}
}

// encryptMembers builds an artifact by hand, for layouts Write never makes.
func encryptMembers(t *testing.T, r age.Recipient, members ...[2]string) []byte {
	t.Helper()
	var out bytes.Buffer
	enc, err := age.Encrypt(&out, r)
	if err != nil {
		t.Fatal(err)
	}
	zw := gzip.NewWriter(enc)
	tw := tar.NewWriter(zw)
	for _, m := range members {
		if err := tw.WriteHeader(&tar.Header{Name: m[0], Mode: 0o600, Size: int64(len(m[1]))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(m[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(tw.Close(), zw.Close(), enc.Close()); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestReadReturnsTheJournalAndReceiptsWrittenAndRefusesDamage(t *testing.T) {
	id := newIdentity(t)
	body := bytes.Repeat([]byte("SQLite format 3\x00 journal page "), 4096)
	receipts := []deletionledger.Receipt{{AccountID: "a0000000-0000-4000-8000-000000000001", RecordedAtMs: 7}}
	m := Manifest{SchemaVersion: 35, SnapshotAtMs: 1_790_000_000_123}
	a, err := Write(context.Background(), t.TempDir(), m, receipts, writeSnapshot(t, body), []age.Recipient{id.Recipient()})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(a.Path)
	if err != nil {
		t.Fatal(err)
	}

	var journal bytes.Buffer
	got, err := Read(t.Context(), bytes.NewReader(raw), []age.Identity{newIdentity(t), id}, &journal)
	if err != nil {
		t.Fatal(err)
	}
	if want := (Manifest{Format: Format, SchemaVersion: 35, SnapshotAtMs: 1_790_000_000_123}); got.Manifest != want || !got.HasReceipts ||
		len(got.Receipts) != 1 || got.Receipts[0] != receipts[0] || !bytes.Equal(journal.Bytes(), body) {
		t.Fatalf("Read = %+v, journal %d bytes", got, journal.Len())
	}
	if only, err := Read(t.Context(), bytes.NewReader(raw), []age.Identity{id}, nil); err != nil || !only.HasReceipts || len(only.Receipts) != 1 {
		t.Fatalf("receipts only = %+v %v", only, err)
	}

	if _, err := Read(t.Context(), bytes.NewReader(raw), []age.Identity{newIdentity(t)}, io.Discard); !errors.Is(err, ErrNoMatchingIdentity) {
		t.Errorf("wrong identity = %v", err)
	}
	flipped := bytes.Clone(raw)
	flipped[len(flipped)/2] ^= 0xff
	for name, damaged := range map[string][]byte{
		"truncated": raw[:len(raw)-100],
		"flipped":   flipped,
		"empty":     nil,
		"plaintext": []byte("SQLite format 3\x00"),
	} {
		if _, err := Read(t.Context(), bytes.NewReader(damaged), []age.Identity{id}, io.Discard); !errors.Is(err, ErrUnreadable) {
			t.Errorf("%s = %v, want ErrUnreadable", name, err)
		}
		if _, err := Read(t.Context(), bytes.NewReader(damaged), []age.Identity{id}, nil); !errors.Is(err, ErrUnreadable) {
			t.Errorf("receipts only, %s = %v, want ErrUnreadable", name, err)
		}
	}

	manifest := func(format string) [2]string {
		return [2]string{ManifestName, `{"format":"` + format + `","schema_version":35,"snapshot_at_ms":5}`}
	}
	for name, members := range map[string][][2]string{
		"unknown format":       {manifest("flip-journal-backup/9"), {LedgerName, `{"version":1,"receipts":[]}`}, {JournalName, "db"}},
		"members out of order": {manifest(Format), {JournalName, "db"}, {LedgerName, `{"version":1,"receipts":[]}`}},
		"malformed ledger":     {manifest(Format), {LedgerName, `{"version":1,"receipts":[{"account_id":"x","recorded_at_ms":1}]}`}, {JournalName, "db"}},
		"extra member":         {manifest(Format), {LedgerName, `{"version":1,"receipts":[]}`}, {JournalName, "db"}, {"other", "x"}},
		"journal missing":      {manifest(Format), {LedgerName, `{"version":1,"receipts":[]}`}},
	} {
		raw := encryptMembers(t, id.Recipient(), members...)
		if _, err := Read(t.Context(), bytes.NewReader(raw), []age.Identity{id}, io.Discard); !errors.Is(err, ErrUnreadable) {
			t.Errorf("%s = %v, want ErrUnreadable", name, err)
		}
		if _, err := Read(t.Context(), bytes.NewReader(raw), []age.Identity{id}, nil); !errors.Is(err, ErrUnreadable) {
			t.Errorf("receipts only, %s = %v, want ErrUnreadable", name, err)
		}
	}

	journalOnly := encryptMembers(t, id.Recipient(), manifest(JournalOnlyFormat), [2]string{JournalName, "db"})
	journal.Reset()
	if got, err := Read(t.Context(), bytes.NewReader(journalOnly), []age.Identity{id}, &journal); err != nil || got.HasReceipts || journal.String() != "db" {
		t.Errorf("journal-only artifact = %+v %v %q", got, err, journal.String())
	}
}

func TestParseIdentitiesNeverQuotesTheFile(t *testing.T) {
	id := newIdentity(t)
	if got, err := ParseIdentities(strings.NewReader("# created\n" + id.String() + "\n")); err != nil || len(got) != 1 {
		t.Fatalf("identity file = %v %v", got, err)
	}
	secret := id.String()
	for _, file := range []string{"", id.Recipient().String(), secret[:len(secret)-4] + "QQQQ", "AGE-SECRET-KEY-1 " + secret[16:]} {
		if _, err := ParseIdentities(strings.NewReader(file)); err == nil {
			t.Errorf("%q was accepted", file)
		} else if strings.Contains(err.Error(), secret[16:30]) {
			t.Errorf("error quotes the identity: %v", err)
		}
	}
}
