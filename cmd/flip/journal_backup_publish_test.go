package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/zachjustice/quality-flipping-algorithm/internal/artifactstore"
	"github.com/zachjustice/quality-flipping-algorithm/internal/deletionledger"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journalbackup"
)

// memoryStore is a create-only store whose answers a test can script.
type memoryStore struct {
	objects map[string][]byte
	calls   []string
	// fail, when it returns an error for a call, answers that call instead.
	fail func(key string, call int) error
	// landThenFail stores the object and still answers with fail's error, as
	// when a response is lost after the write.
	landThenFail bool
}

func newMemoryStore() *memoryStore { return &memoryStore{objects: map[string][]byte{}} }

func (s *memoryStore) Publish(_ context.Context, key string, body io.ReaderAt, size int64) error {
	s.calls = append(s.calls, key)
	var failure error
	if s.fail != nil {
		failure = s.fail(key, len(s.calls))
	}
	if failure != nil && !s.landThenFail {
		return failure
	}
	if _, ok := s.objects[key]; ok {
		return artifactstore.ErrExists
	}
	b := make([]byte, size)
	if _, err := body.ReadAt(b, 0); err != nil && err != io.EOF {
		return err
	}
	s.objects[key] = b
	return failure
}

func (s *memoryStore) keys() []string {
	var keys []string
	for k := range s.objects {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func (f backupFixture) stagingLeft(t *testing.T) []string {
	t.Helper()
	left, err := filepath.Glob(filepath.Join(filepath.Dir(f.journalPath), ".journal-artifact-*"))
	if err != nil {
		t.Fatal(err)
	}
	return left
}

// day is 2026-10-25 UTC; the second run is later that day and the third the
// next day.
const publishDayMs = 1_792_886_400_000

func TestJournalBackupPublishesHourlyAndOneDailyPerUTCDay(t *testing.T) {
	f := newBackupFixture(t)
	store := newMemoryStore()
	opts := backupOptions{journalPath: f.journalPath, recipientsPath: f.recipients, ledgerPath: f.ledger, store: store}
	var outputs []string
	for _, at := range []int64{publishDayMs + 3_600_000, publishDayMs + 7_200_000, publishDayMs + 86_400_000 + 60_000} {
		var out bytes.Buffer
		if err := runJournalBackup(context.Background(), &out, opts, at); err != nil {
			t.Fatalf("backup at %d: %v", at, err)
		}
		outputs = append(outputs, out.String())
	}
	f.requireNoPlaintextLeft(t)
	if left := f.stagingLeft(t); len(left) != 0 {
		t.Errorf("staged artifacts left beside the journal: %v", left)
	}

	var hourly, daily []string
	for _, k := range store.keys() {
		switch {
		case strings.HasPrefix(k, "hourly/flip-journal-"):
			hourly = append(hourly, k)
		case strings.HasPrefix(k, "daily/"):
			daily = append(daily, k)
		default:
			t.Errorf("published outside the lifecycle prefixes: %s", k)
		}
	}
	if len(hourly) != 3 {
		t.Errorf("hourly artifacts = %v, want one per run", hourly)
	}
	if want := []string{"daily/flip-journal-20261025.tar.gz.age", "daily/flip-journal-20261026.tar.gz.age"}; !slices.Equal(daily, want) {
		t.Errorf("daily artifacts = %v, want %v", daily, want)
	}
	// The first run of a day owns its daily; a later run does not replace it.
	first := strings.TrimSuffix(strings.Fields(outputs[0])[2], ":")
	if !strings.HasPrefix(first, "flip-journal-20261025T010000Z-") {
		t.Fatalf("first run named %q", first)
	}
	if !bytes.Equal(store.objects["daily/flip-journal-20261025.tar.gz.age"], store.objects["hourly/"+first]) {
		t.Error("the day's daily is not the first run's artifact")
	}
	if !strings.Contains(outputs[1], "daily/flip-journal-20261025.tar.gz.age was already published by an earlier run today") {
		t.Errorf("second run output = %q", outputs[1])
	}
	m, restored := restoreArtifactBytes(t, store.objects["daily/flip-journal-20261026.tar.gz.age"], f)
	if m.SchemaVersion != journal.SchemaVersion || m.SnapshotAtMs != publishDayMs+86_400_000+60_000 {
		t.Errorf("published manifest = %+v", m)
	}
	if info, err := os.Stat(restored); err != nil || info.Size() == 0 {
		t.Errorf("restored journal: %v", err)
	}
	for _, out := range outputs {
		requireNoSecrets(t, "stdout", out, f.secrets)
	}
}

func restoreArtifactBytes(t *testing.T, artifact []byte, f backupFixture) (m journalbackup.Manifest, restored string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "artifact.age")
	if err := os.WriteFile(path, artifact, 0o600); err != nil {
		t.Fatal(err)
	}
	return restoreArtifact(t, path, f.identity)
}

func TestJournalBackupPublishKeepsALocalCopyWithOut(t *testing.T) {
	f := newBackupFixture(t)
	store := newMemoryStore()
	if err := runJournalBackup(context.Background(), io.Discard, backupOptions{journalPath: f.journalPath, recipientsPath: f.recipients, ledgerPath: f.ledger, outDir: f.out, store: store}, publishDayMs); err != nil {
		t.Fatal(err)
	}
	local := f.artifacts(t)
	if len(local) != 1 {
		t.Fatalf("--out holds %v", local)
	}
	raw, err := os.ReadFile(filepath.Join(f.out, local[0]))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(store.objects["hourly/"+local[0]], raw) {
		t.Error("published hourly artifact differs from the local copy")
	}
}

func TestJournalBackupPublishRetriesWithinTheRunThenFails(t *testing.T) {
	outage := &artifactstore.RefusedError{Status: 503}
	for _, tc := range []struct {
		name      string
		fail      func(key string, call int) error
		land      bool
		wantErr   string
		wantCalls int
	}{
		{"transient outage recovers", func(_ string, call int) error {
			if call < 3 {
				return outage
			}
			return nil
		}, false, "", 4},
		{"lost answer after the write landed", func(_ string, call int) error {
			if call == 1 {
				return outage
			}
			return nil
		}, true, "", 3},
		{"outage outlasts the run", func(string, int) error { return outage }, false,
			"publish hourly/flip-journal-", 3},
		{"refused credential is final", func(string, int) error { return &artifactstore.RefusedError{Status: 403, Code: "AccessDenied"} }, false,
			"check FLIP_BACKUP_S3_ACCESS_KEY_ID", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBackupFixture(t)
			store := newMemoryStore()
			store.fail, store.landThenFail = tc.fail, tc.land
			var out bytes.Buffer
			err := runJournalBackup(context.Background(), &out, backupOptions{journalPath: f.journalPath, recipientsPath: f.recipients, ledgerPath: f.ledger, store: store}, publishDayMs)
			if tc.wantErr == "" && err != nil {
				t.Fatalf("backup = %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("backup = %v, want %q", err, tc.wantErr)
			}
			if tc.name == "outage outlasts the run" && !strings.Contains(err.Error(), "after 3 attempts") {
				t.Errorf("error %q does not say it retried", err)
			}
			if len(store.calls) != tc.wantCalls {
				t.Errorf("Publish called %d times (%v), want %d", len(store.calls), store.calls, tc.wantCalls)
			}
			if tc.wantErr == "" && len(store.keys()) != 2 {
				t.Errorf("published %v, want hourly and daily", store.keys())
			}
			f.requireNoPlaintextLeft(t)
			if left := f.stagingLeft(t); len(left) != 0 {
				t.Errorf("staged artifacts left beside the journal: %v", left)
			}
		})
	}
}

func TestJournalBackupRetriesATransientArtifactFailure(t *testing.T) {
	f := newBackupFixture(t)
	var attempts int
	writeBackupArtifact = func(ctx context.Context, dir string, m journalbackup.Manifest, receipts []deletionledger.Receipt, in *os.File, r []age.Recipient) (journalbackup.Artifact, error) {
		attempts++
		if attempts == 1 {
			return journalbackup.Artifact{}, errors.New("journalbackup: write artifact: I/O error")
		}
		return journalbackup.Write(ctx, dir, m, receipts, in, r)
	}
	t.Cleanup(func() { writeBackupArtifact = journalbackup.Write })
	if err := runJournalBackup(context.Background(), io.Discard, backupOptions{journalPath: f.journalPath, recipientsPath: f.recipients, ledgerPath: f.ledger, outDir: f.out}, publishDayMs); err != nil {
		t.Fatal(err)
	}
	if attempts != 2 || len(f.artifacts(t)) != 1 {
		t.Errorf("attempts = %d, artifacts = %v", attempts, f.artifacts(t))
	}
	f.requireNoPlaintextLeft(t)
}

func TestJournalBackupPublishSettingsFailClosedWithoutTheirValues(t *testing.T) {
	const secret = "host-secret-SENTINEL-0123456789"
	const keyID = "AKIDSENTINEL0001"
	complete := map[string]string{
		artifactstore.EnvEndpoint: "https://storage.example.com", artifactstore.EnvRegion: "auto",
		artifactstore.EnvBucket: "flip-backups", artifactstore.EnvAccessKeyID: keyID, artifactstore.EnvSecretAccessKey: secret,
	}
	for _, missing := range artifactstore.Env {
		t.Run(missing, func(t *testing.T) {
			f := newBackupFixture(t)
			for k, v := range complete {
				if k == missing {
					v = ""
				}
				t.Setenv(k, v)
			}
			stdout, stderr, err := f.run(t, "--recipients", f.recipients, "--publish")
			if err == nil || !strings.Contains(err.Error(), "invalid deployment configuration for "+missing) {
				t.Fatalf("backup = %v, want the missing %s named", err, missing)
			}
			for what, text := range map[string]string{"error": err.Error(), "stdout": stdout, "stderr": stderr} {
				requireNoSecrets(t, what, text, append([]string{secret, keyID}, f.secrets...))
			}
			f.requireNoPlaintextLeft(t)
			if left := f.stagingLeft(t); len(left) != 0 {
				t.Errorf("refused backup staged %v", left)
			}
		})
	}
}

func TestJournalBackupPublishInterruptedBetweenAttemptsStops(t *testing.T) {
	f := newBackupFixture(t)
	backupRetryDelays = []time.Duration{time.Hour, time.Hour}
	ctx, cancel := context.WithCancel(context.Background())
	store := newMemoryStore()
	store.fail = func(string, int) error {
		cancel()
		return &artifactstore.UnreachableError{}
	}
	err := runJournalBackup(ctx, io.Discard, backupOptions{journalPath: f.journalPath, recipientsPath: f.recipients, ledgerPath: f.ledger, store: store}, publishDayMs)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted publish = %v", err)
	}
	if left := f.stagingLeft(t); len(left) != 0 {
		t.Errorf("staged artifacts left beside the journal: %v", left)
	}
}
