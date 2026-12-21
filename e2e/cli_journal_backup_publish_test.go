package e2e

// `flip journal backup --publish` against a loopback fake S3-compatible
// bucket that accepts only new objects: the compiled command publishes under
// hourly/ and, once per UTC day, daily/, sends nothing but conditional
// creates, and what it published decrypts with the age CLI.

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

var hourlyKey = regexp.MustCompile(`^hourly/flip-journal-20260921T141320Z-[0-9a-f]{12}\.tar\.gz\.age$`)

const dailyKey = "daily/flip-journal-20260921.tar.gz.age"

// publishFixture is a journal the compiled server has written to, a
// recipients file for one throwaway identity, and a fake bucket.
func publishFixture(t *testing.T) (w *harness.Workdir, bucket *harness.FakeS3, identity, recipients string) {
	t.Helper()
	w = harness.NewWorkdir(t)
	seedLoginFixture(t, w, backupUser, backupEmail, "active", true)
	proc := w.StartWeb(t, nil)
	loggedInClient(t, proc, backupEmail)
	identity, recipient := ageKeygen(t, t.TempDir(), "identity.txt")
	recipients = filepath.Join(t.TempDir(), "recipients.txt")
	if err := os.WriteFile(recipients, []byte(recipient+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return w, harness.StartFakeS3(t), identity, recipients
}

func requireNothingLeftBesideJournal(t *testing.T, w *harness.Workdir) {
	t.Helper()
	for _, pattern := range []string{".journal-snapshot-*", ".journal-artifact-*"} {
		if left, _ := filepath.Glob(w.Path("data", pattern)); len(left) != 0 {
			t.Errorf("left beside the journal: %v", left)
		}
	}
}

func requireNoCredentialIn(t *testing.T, res harness.Result) {
	t.Helper()
	for _, value := range []string{harness.FakeS3SecretAccessKey, harness.FakeS3AccessKeyID, backupEmail, loginFixtureHash} {
		if strings.Contains(res.Stdout+res.Stderr, value) {
			t.Errorf("output carries a credential or personal value %q:\nstdout: %s\nstderr: %s", value, res.Stdout, res.Stderr)
		}
	}
}

func TestJournalBackupPublishesOnlyNewObjectsToTheBucket(t *testing.T) {
	t.Parallel()
	w, bucket, identity, recipients := publishFixture(t)

	res := w.RunRawEnv(t, bucket.Env(), "", backupNow, "journal", "backup", "--ledger", backupLedger(t), "--recipients", recipients, "--publish")
	if res.ExitCode != 0 {
		t.Fatalf("publish exit %d\nstdout: %s\nstderr: %s", res.ExitCode, res.Stdout, res.Stderr)
	}
	requireNoCredentialIn(t, res)
	requireNothingLeftBesideJournal(t, w)

	objects := bucket.Objects()
	var keys []string
	for k := range objects {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if len(keys) != 2 || keys[0] != dailyKey || !hourlyKey.MatchString(keys[1]) {
		t.Fatalf("bucket holds %v, want one hourly artifact and the day's daily", keys)
	}
	first := keys[1]
	if !strings.Contains(res.Stdout, "published "+first+"\n") || !strings.Contains(res.Stdout, "published "+dailyKey+"\n") {
		t.Errorf("stdout = %q, want both published keys named", res.Stdout)
	}
	for _, key := range keys {
		artifact := filepath.Join(t.TempDir(), "artifact.age")
		if err := os.WriteFile(artifact, objects[key], 0o600); err != nil {
			t.Fatal(err)
		}
		names, members := ageDecryptMembers(t, artifact, identity)
		if strings.Join(names, ",") != "manifest.json,deletion-ledger.json,journal.db" {
			t.Fatalf("%s payload members = %v", key, names)
		}
		restored := filepath.Join(t.TempDir(), "journal.db")
		if err := os.WriteFile(restored, members["journal.db"], 0o600); err != nil {
			t.Fatal(err)
		}
		requireRestoredJournal(t, restored, userVersion(t, harness.OpenJournalDB(t, w.JournalPath())))
	}

	// A later run the same UTC day adds an hourly artifact and leaves the
	// day's daily as the first run published it.
	again := w.RunRawEnv(t, bucket.Env(), "", backupNow+3600, "journal", "backup", "--ledger", backupLedger(t), "--recipients", recipients, "--publish")
	if again.ExitCode != 0 {
		t.Fatalf("second publish exit %d: %s", again.ExitCode, again.Stderr)
	}
	if !strings.Contains(again.Stdout, dailyKey+" was already published by an earlier run today") {
		t.Errorf("second stdout = %q", again.Stdout)
	}
	after := bucket.Objects()
	if len(after) != 3 || string(after[dailyKey]) != string(objects[dailyKey]) || string(after[first]) != string(objects[first]) {
		t.Errorf("after a second run the bucket holds %d objects; earlier ones must be unchanged", len(after))
	}
	for _, req := range bucket.Requests() {
		if !strings.HasPrefix(req, "PUT /"+harness.FakeS3Bucket+"/") || !strings.HasSuffix(req, " If-None-Match=*") {
			t.Errorf("flip sent %q; the host may only create objects", req)
		}
	}
	requireNothingLeftBesideJournal(t, w)
}

func TestJournalBackupPublishFailsClosedAndRetriesWithinTheRun(t *testing.T) {
	t.Parallel()
	w, bucket, _, recipients := publishFixture(t)

	t.Run("partial settings", func(t *testing.T) {
		env := bucket.Env()
		env["FLIP_BACKUP_S3_ACCESS_KEY_ID"] = ""
		res := w.RunRawEnv(t, env, "", backupNow, "journal", "backup", "--ledger", backupLedger(t), "--recipients", recipients, "--publish")
		if res.ExitCode == 0 || !strings.Contains(res.Stderr, "invalid deployment configuration for FLIP_BACKUP_S3_ACCESS_KEY_ID") {
			t.Errorf("exit %d, stderr %q; want the missing setting named", res.ExitCode, res.Stderr)
		}
		requireNoCredentialIn(t, res)
		if got := bucket.Requests(); len(got) != 0 {
			t.Errorf("a refused configuration reached the bucket: %v", got)
		}
	})

	t.Run("plain http off loopback", func(t *testing.T) {
		env := bucket.Env()
		env["FLIP_BACKUP_S3_ENDPOINT"] = "http://storage.invalid"
		res := w.RunRawEnv(t, env, "", backupNow, "journal", "backup", "--ledger", backupLedger(t), "--recipients", recipients, "--publish")
		if res.ExitCode == 0 || !strings.Contains(res.Stderr, "FLIP_BACKUP_S3_ENDPOINT: must use https") || strings.Contains(res.Stderr, "storage.invalid") {
			t.Errorf("exit %d, stderr %q", res.ExitCode, res.Stderr)
		}
	})

	t.Run("refused credential", func(t *testing.T) {
		env := bucket.Env()
		env["FLIP_BACKUP_S3_ACCESS_KEY_ID"] = "AKIDNOTTHEHOSTKEY01"
		res := w.RunRawEnv(t, env, "", backupNow, "journal", "backup", "--ledger", backupLedger(t), "--recipients", recipients, "--publish")
		if res.ExitCode == 0 || !strings.Contains(res.Stderr, "HTTP 403 AccessDenied; check FLIP_BACKUP_S3_ACCESS_KEY_ID") {
			t.Errorf("exit %d, stderr %q", res.ExitCode, res.Stderr)
		}
		if strings.Contains(res.Stderr, "AKIDNOTTHEHOSTKEY01") {
			t.Errorf("stderr carries the access key id: %s", res.Stderr)
		}
		requireNothingLeftBesideJournal(t, w)
	})

	t.Run("outage", func(t *testing.T) {
		bucket.FailWith(http.StatusServiceUnavailable)
		before := len(bucket.Requests())
		res := w.RunRawEnv(t, bucket.Env(), "", backupNow, "journal", "backup", "--ledger", backupLedger(t), "--recipients", recipients, "--publish")
		if res.ExitCode == 0 || !strings.Contains(res.Stderr, "HTTP 503") || !strings.Contains(res.Stderr, "after 3 attempts") {
			t.Errorf("exit %d, stderr %q; want an outage reported after bounded retries", res.ExitCode, res.Stderr)
		}
		if got := len(bucket.Requests()) - before; got != 3 {
			t.Errorf("outage run sent %d requests, want 3 attempts", got)
		}
		requireNoCredentialIn(t, res)
		requireNothingLeftBesideJournal(t, w)
		if len(bucket.Objects()) != 0 {
			t.Errorf("bucket holds %d objects after only failed runs", len(bucket.Objects()))
		}
	})
}
