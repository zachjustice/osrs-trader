package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/zachjustice/quality-flipping-algorithm/internal/accounts"
	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/deletionledger"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journalbackup"
)

const (
	backupSentinelEmail = "backup-sentinel-person@example.com"
	backupSentinelName  = "Backup Sentinel Person"
)

// backupFixture is a journal holding one registered Account, a recipients
// file for one fresh identity, and an empty output directory.
type backupFixture struct {
	dir, journalPath, recipients, out, ledger string
	identity                                  *age.X25519Identity
	// secrets are values from the journal no output may contain.
	secrets []string
}

func newBackupFixture(t *testing.T) backupFixture {
	t.Helper()
	dir := t.TempDir()
	f := backupFixture{dir: dir, journalPath: filepath.Join(dir, "data", "journal.db"), out: filepath.Join(dir, "backups"), ledger: filepath.Join(t.TempDir(), "deletion-ledger.json")}
	delays := backupRetryDelays
	backupRetryDelays = []time.Duration{0, 0}
	t.Cleanup(func() { backupRetryDelays = delays })
	if err := os.Mkdir(f.out, 0o700); err != nil {
		t.Fatal(err)
	}
	j, err := journal.Open(f.journalPath)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	valid, err := accounts.ValidateRegistration(accounts.RegistrationRequest{
		Email: backupSentinelEmail, Password: "a sentinel password of some length", DisplayName: backupSentinelName,
	})
	if err != nil {
		t.Fatal(err)
	}
	write, err := valid.Prepare(nowMillis())
	if err != nil {
		t.Fatal(err)
	}
	reg, err := j.Accounts().Register(context.Background(), write)
	if err != nil || reg.Verification == nil {
		t.Fatalf("Register = %+v, %v", reg, err)
	}
	f.secrets = []string{backupSentinelEmail, backupSentinelName, string(write.UserID), string(write.Hash),
		string(reg.Verification.Token), string(reg.Verification.Token.Hash())}

	f.identity, err = age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	f.recipients = filepath.Join(dir, "recipients.txt")
	if err := os.WriteFile(f.recipients, []byte(f.identity.Recipient().String()+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ledger, err := deletionledger.Open(f.ledger, f.journalPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.Initialize(); err != nil {
		t.Fatal(err)
	}
	return f
}

// run executes `flip journal backup` in-process with the fixture's journal.
func (f backupFixture) run(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	config := filepath.Join(f.dir, "config.yaml")
	if err := os.WriteFile(config, []byte("journal_path: "+f.journalPath+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := newJournalCmd()
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetArgs(append([]string{"backup", "--config", config, "--ledger", f.ledger}, args...))
	cmd.SetContext(context.Background())
	err = cmd.Execute()
	return out.String(), errOut.String(), err
}

func (f backupFixture) requireNoPlaintextLeft(t *testing.T) {
	t.Helper()
	left, err := filepath.Glob(filepath.Join(filepath.Dir(f.journalPath), ".journal-snapshot-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Errorf("plaintext snapshot left behind: %v", left)
	}
}

func (f backupFixture) artifacts(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(f.out)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func requireNoSecrets(t *testing.T, what, text string, secrets []string) {
	t.Helper()
	for _, s := range secrets {
		if s != "" && strings.Contains(text, s) {
			t.Errorf("%s contains a personal or secret value %q:\n%s", what, s, text)
		}
	}
}

// restoreArtifact decrypts an artifact, writes its journal beside it and
// returns the manifest and the restored journal's path.
func restoreArtifact(t *testing.T, path string, id age.Identity) (journalbackup.Manifest, string) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	plain, err := age.Decrypt(f, id)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(plain)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	var m journalbackup.Manifest
	restored := filepath.Join(t.TempDir(), "journal.db")
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		switch h.Name {
		case journalbackup.ManifestName:
			if err := json.Unmarshal(body, &m); err != nil {
				t.Fatal(err)
			}
		case journalbackup.JournalName:
			if err := os.WriteFile(restored, body, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	return m, restored
}

func TestJournalBackupRestoresAndPrintsNothingPersonal(t *testing.T) {
	f := newBackupFixture(t)
	ledger, err := deletionledger.Open(f.ledger, f.journalPath)
	if err != nil {
		t.Fatal(err)
	}
	deleted := auth.UserID("d0000000-0000-4000-8000-00000000000d")
	if _, _, err := ledger.Record(deleted, 1234); err != nil {
		t.Fatal(err)
	}
	f.secrets = append(f.secrets, string(deleted))
	stdout, stderr, err := f.run(t, "--recipients", f.recipients, "--out", f.out)
	if err != nil {
		t.Fatalf("backup: %v\nstderr: %s", err, stderr)
	}
	requireNoSecrets(t, "stdout", stdout, f.secrets)
	requireNoSecrets(t, "stderr", stderr, f.secrets)
	f.requireNoPlaintextLeft(t)

	names := f.artifacts(t)
	if len(names) != 1 {
		t.Fatalf("backup wrote %v, want one artifact", names)
	}
	artifact := filepath.Join(f.out, names[0])
	info, err := os.Stat(artifact)
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("journal backup %s: %d bytes, schema version %d, 1 deletion receipt(s)\n", artifact, info.Size(), journal.SchemaVersion); stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
	raw, err := os.ReadFile(artifact)
	if err != nil {
		t.Fatal(err)
	}
	requireNoSecrets(t, "the artifact's bytes", string(raw), f.secrets)

	m, restored := restoreArtifact(t, artifact, f.identity)
	if m.Format != journalbackup.Format || m.SchemaVersion != journal.SchemaVersion || m.SnapshotAtMs <= 0 {
		t.Errorf("manifest = %+v", m)
	}
	contents, err := journalbackup.Read(t.Context(), bytes.NewReader(raw), []age.Identity{f.identity}, nil)
	if err != nil || !contents.HasReceipts || len(contents.Receipts) != 1 || contents.Receipts[0] != (deletionledger.Receipt{AccountID: deleted, RecordedAtMs: 1234}) {
		t.Errorf("artifact receipts = %+v %v", contents, err)
	}
	db, err := sql.Open("sqlite", restored)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var email string
	if err := db.QueryRow("SELECT email FROM users").Scan(&email); err != nil || email != backupSentinelEmail {
		t.Errorf("restored users.email = %q, %v", email, err)
	}

	if _, _, err := f.run(t, "--recipients", f.recipients, "--out", f.out); err != nil {
		t.Fatal(err)
	}
	if got := f.artifacts(t); len(got) != 2 {
		t.Errorf("a second backup left %v, want two artifacts", got)
	}
}

func TestJournalBackupSettingsFailClosedWithoutTheirValues(t *testing.T) {
	f := newBackupFixture(t)
	identityFile := filepath.Join(f.dir, "identity.txt")
	secret := f.identity.String()
	if err := os.WriteFile(identityFile, []byte("# created: today\n"+secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(f.dir, "missing-sentinel-path")
	notDir := f.recipients
	publicLedger := filepath.Join(f.dir, "public-ledger-sentinel.json")
	if err := os.WriteFile(publicLedger, []byte(`{"version":1,"receipts":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name  string
		args  []string
		want  string
		value string
	}{
		{"no recipients", []string{"--out", f.out}, "--recipients is required", ""},
		{"missing recipients", []string{"--recipients", missing, "--out", f.out}, "--recipients: no such file", missing},
		{"identity as recipients", []string{"--recipients", identityFile, "--out", f.out}, "--recipients: line 2 holds a private identity", secret},
		{"no destination", []string{"--recipients", f.recipients}, "--out or --publish is required", ""},
		{"missing out", []string{"--recipients", f.recipients, "--out", missing}, "--out: no such file", missing},
		{"out is a file", []string{"--recipients", f.recipients, "--out", notDir}, "--out: not a directory", notDir},
		{"ledger in the journal directory", []string{"--recipients", f.recipients, "--out", f.out, "--ledger", filepath.Join(filepath.Dir(f.journalPath), "ledger-sentinel.json")}, "--ledger: must be outside the journal directory", "ledger-sentinel"},
		{"ledger directory missing", []string{"--recipients", f.recipients, "--out", f.out, "--ledger", filepath.Join(missing, "ledger.json")}, "--ledger: its directory must exist", missing},
		{"ledger not private", []string{"--recipients", f.recipients, "--out", f.out, "--ledger", publicLedger}, "--ledger: not a private", publicLedger},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr, err := f.run(t, tc.args...)
			if err == nil {
				t.Fatalf("backup succeeded: %s", stdout)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q, want it to contain %q", err, tc.want)
			}
			secrets := append([]string{tc.value}, f.secrets...)
			for what, text := range map[string]string{"error": err.Error(), "stdout": stdout, "stderr": stderr} {
				requireNoSecrets(t, what, text, secrets)
			}
			if got := f.artifacts(t); len(got) != 0 {
				t.Errorf("refused backup wrote %v", got)
			}
			f.requireNoPlaintextLeft(t)
		})
	}
}

func TestJournalBackupRefusesASnapshotAtAnotherSchemaVersion(t *testing.T) {
	f := newBackupFixture(t)
	db, err := sql.Open("sqlite", f.journalPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", journal.SchemaVersion+1)); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if _, _, err := f.run(t, "--recipients", f.recipients, "--out", f.out); err == nil || !strings.Contains(err.Error(), "user_version") {
		t.Fatalf("backup of a journal at another version = %v, want its check to fail", err)
	}
	if got := f.artifacts(t); len(got) != 0 {
		t.Errorf("refused backup wrote %v", got)
	}
	f.requireNoPlaintextLeft(t)
}

func TestJournalBackupFailureErrorsHideSettingValues(t *testing.T) {
	f := newBackupFixture(t)
	secretConfig := filepath.Join(f.dir, "config-secret-value")
	secretJournal := filepath.Join(f.dir, "journal-secret-value")
	secretOut := filepath.Join(f.dir, "out-secret-value")

	cmd := newJournalCmd()
	cmd.SetArgs([]string{"backup", "--config", secretConfig, "--recipients", f.recipients, "--out", f.out})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "--config:") || strings.Contains(err.Error(), secretConfig) {
		t.Errorf("config failure = %v", err)
	}

	if err := runJournalBackup(context.Background(), io.Discard, backupOptions{journalPath: secretJournal, recipientsPath: f.recipients, ledgerPath: f.ledger, outDir: f.out}, nowMillis()); err == nil || !strings.Contains(err.Error(), "journal_path:") || strings.Contains(err.Error(), secretJournal) {
		t.Errorf("snapshot failure = %v", err)
	}

	for _, tc := range []struct {
		name string
		err  error
	}{
		{"artifact creation", fmt.Errorf("journalbackup: create artifact: %w", &fs.PathError{Op: "open", Path: secretOut, Err: fs.ErrPermission})},
		{"directory sync", fmt.Errorf("journalbackup: write artifact: %w", &fs.PathError{Op: "sync", Path: secretOut, Err: errors.New("I/O error")})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeBackupArtifact = func(context.Context, string, journalbackup.Manifest, []deletionledger.Receipt, *os.File, []age.Recipient) (journalbackup.Artifact, error) {
				return journalbackup.Artifact{}, tc.err
			}
			t.Cleanup(func() { writeBackupArtifact = journalbackup.Write })
			err := runJournalBackup(context.Background(), io.Discard, backupOptions{journalPath: f.journalPath, recipientsPath: f.recipients, ledgerPath: f.ledger, outDir: f.out}, nowMillis())
			if err == nil || !strings.Contains(err.Error(), "--out:") || strings.Contains(err.Error(), secretOut) {
				t.Errorf("artifact failure = %v", err)
			}
			f.requireNoPlaintextLeft(t)
		})
	}
}

func TestJournalBackupReportsPlaintextCleanupFailure(t *testing.T) {
	for _, tc := range []struct {
		name        string
		artifactErr bool
	}{
		{"after artifact write", false},
		{"with artifact failure", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBackupFixture(t)
			secretPath := filepath.Join(f.dir, "secret-path-in-remove-error")
			var snapshotPath string
			removeBackupSnapshot = func(s *journal.Snapshot) error {
				snapshotPath = s.Path
				return &fs.PathError{Op: "remove", Path: secretPath, Err: fs.ErrPermission}
			}
			defer func() {
				removeBackupSnapshot = (*journal.Snapshot).Remove
				if snapshotPath != "" {
					_ = os.RemoveAll(filepath.Dir(snapshotPath))
				}
			}()
			if tc.artifactErr {
				writeBackupArtifact = func(context.Context, string, journalbackup.Manifest, []deletionledger.Receipt, *os.File, []age.Recipient) (journalbackup.Artifact, error) {
					return journalbackup.Artifact{}, &fs.PathError{Op: "open", Path: secretPath, Err: fs.ErrPermission}
				}
				defer func() { writeBackupArtifact = journalbackup.Write }()
			}
			_, _, err := f.run(t, "--recipients", f.recipients, "--out", f.out)
			if err == nil || !strings.Contains(err.Error(), "plaintext snapshot cleanup failed") {
				t.Fatalf("backup error = %v, want plaintext cleanup warning", err)
			}
			if tc.artifactErr && !strings.Contains(err.Error(), "--out: permission denied") {
				t.Errorf("backup error = %v, want sanitized artifact error too", err)
			}
			if snapshotPath == "" {
				t.Fatal("snapshot removal was not attempted")
			}
			if _, statErr := os.Stat(snapshotPath); statErr != nil {
				t.Errorf("snapshot after forced removal failure: %v", statErr)
			}
			for _, value := range []string{secretPath, snapshotPath, f.journalPath, f.out} {
				if strings.Contains(err.Error(), value) {
					t.Errorf("backup error exposes a path: %v", err)
				}
			}
		})
	}
}

type cancelAfterChecks struct {
	context.Context
	cancel context.CancelFunc
	checks atomic.Int64
	limit  int64
}

func (c *cancelAfterChecks) Err() error {
	if c.checks.Add(1) >= c.limit {
		c.cancel()
	}
	return c.Context.Err()
}

func TestJournalBackupCancellationDuringEncryptionRemovesBothFiles(t *testing.T) {
	f := newBackupFixture(t)
	db, err := sql.Open("sqlite", f.journalPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE backup_padding (data BLOB)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO backup_padding VALUES (randomblob(2 * 1024 * 1024))"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	writeBackupArtifact = func(ctx context.Context, dir string, m journalbackup.Manifest, receipts []deletionledger.Receipt, input *os.File, recipients []age.Recipient) (journalbackup.Artifact, error) {
		child, cancel := context.WithCancel(ctx)
		defer cancel()
		interrupted := &cancelAfterChecks{Context: child, cancel: cancel, limit: 12}
		return journalbackup.Write(interrupted, dir, m, receipts, input, recipients)
	}
	t.Cleanup(func() { writeBackupArtifact = journalbackup.Write })
	err = runJournalBackup(context.Background(), io.Discard, backupOptions{journalPath: f.journalPath, recipientsPath: f.recipients, ledgerPath: f.ledger, outDir: f.out}, nowMillis())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted backup = %v, want context cancellation", err)
	}
	f.requireNoPlaintextLeft(t)
	if got := f.artifacts(t); len(got) != 0 {
		t.Errorf("interrupted encryption left artifacts %v", got)
	}
}

func TestJournalBackupRequiresALedger(t *testing.T) {
	f := newBackupFixture(t)
	err := runJournalBackup(context.Background(), io.Discard, backupOptions{journalPath: f.journalPath, recipientsPath: f.recipients, outDir: f.out}, nowMillis())
	if err == nil || !strings.Contains(err.Error(), "--ledger is required") {
		t.Fatalf("backup without a ledger = %v", err)
	}
	if got := f.artifacts(t); len(got) != 0 {
		t.Errorf("refused backup wrote %v", got)
	}
	f.requireNoPlaintextLeft(t)
	if err := os.Remove(f.ledger); err != nil {
		t.Fatal(err)
	}
	err = runJournalBackup(context.Background(), io.Discard, backupOptions{journalPath: f.journalPath, recipientsPath: f.recipients, ledgerPath: f.ledger, outDir: f.out}, nowMillis())
	if err == nil || !strings.Contains(err.Error(), "--ledger: file does not exist") {
		t.Fatalf("backup with missing ledger = %v", err)
	}
	if got := f.artifacts(t); len(got) != 0 {
		t.Errorf("missing ledger wrote artifacts %v", got)
	}
	configPath := filepath.Join(f.dir, "config.yaml")
	if err := os.WriteFile(configPath, []byte("journal_path: "+f.journalPath+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := newDeletionLedgerInitCmd()
	cmd.SetArgs([]string{"--config", configPath, "--ledger", f.ledger})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("initialize empty ledger: %v", err)
	}
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("reinitialize ledger = %v", err)
	}
	if _, _, err := f.run(t, "--recipients", f.recipients, "--out", f.out); err != nil {
		t.Fatalf("backup after initialization: %v", err)
	}
}
