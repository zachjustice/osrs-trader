package e2e

// `flip journal backup` against the journal a compiled `flip web` is serving:
// the artifact decrypts with the standard age CLI under either of two
// throwaway identities and opens as a consistent journal holding what the
// server committed, while the server keeps serving.

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

const (
	backupUser  = "00000000-0000-4000-8000-00000000b001"
	backupEmail = "backup-e2e-sentinel@example.com"
)

// backupNow is the FLIP_NOW both backups run at, so the second one proves two
// artifacts of the same second get distinct names.
const backupNow = 1_790_000_000.25

var backupLine = regexp.MustCompile(`^journal backup (\S+): (\d+) bytes, schema version (\d+), (\d+) deletion receipt\(s\)\n$`)

// backupLedger is a Deletion receipt ledger path outside every workdir's
// journal directory. No deletion has written it, so it is an empty ledger.
func backupLedger(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "deletion-ledger.json")
	if err := os.WriteFile(path, []byte("{\"version\":1,\"receipts\":[]}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// ageKeygen writes a throwaway identity file and returns it with its public
// recipient. flags go to age-keygen, e.g. -pq for a hybrid identity.
func ageKeygen(t *testing.T, dir, name string, flags ...string) (identity, recipient string) {
	t.Helper()
	identity = filepath.Join(dir, name)
	if out, err := exec.Command(harness.AgeTool(t, "age-keygen"), append(flags, "-o", identity)...).CombinedOutput(); err != nil {
		t.Fatalf("age-keygen: %v\n%s", err, out)
	}
	out, err := exec.Command(harness.AgeTool(t, "age-keygen"), "-y", identity).Output()
	if err != nil {
		t.Fatalf("age-keygen -y: %v", err)
	}
	return identity, strings.TrimSpace(string(out))
}

// ageDecryptMembers decrypts an artifact with the age CLI and returns the
// tar members of its gzipped payload, in order.
func ageDecryptMembers(t *testing.T, artifact, identity string) (names []string, members map[string][]byte) {
	t.Helper()
	var stderr bytes.Buffer
	cmd := exec.Command(harness.AgeTool(t, "age"), "--decrypt", "--identity", identity, artifact)
	cmd.Stderr = &stderr
	plain, err := cmd.Output()
	if err != nil {
		t.Fatalf("age --decrypt: %v\n%s", err, stderr.String())
	}
	zr, err := gzip.NewReader(bytes.NewReader(plain))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	members = map[string][]byte{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return names, members
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
		members[h.Name] = body
	}
}

func TestJournalBackupBesideServingWebDecryptsWithTheAgeCLI(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	seedLoginFixture(t, w, backupUser, backupEmail, "active", true)
	proc := w.StartWeb(t, nil)
	// The session this login commits is the serving process's write; the
	// restored copy must hold it.
	user := loggedInClient(t, proc, backupEmail)

	keys := t.TempDir()
	current, currentRecipient := ageKeygen(t, keys, "current.txt")
	next, nextRecipient := ageKeygen(t, keys, "next.txt")
	recipients := filepath.Join(keys, "recipients.txt")
	if err := os.WriteFile(recipients, []byte("# current\n"+currentRecipient+"\n# next\n"+nextRecipient+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := w.Path("backups")
	if err := os.Mkdir(out, 0o700); err != nil {
		t.Fatal(err)
	}

	ledger := filepath.Join(t.TempDir(), "deletion-ledger.json")
	missing := w.RunRaw(t, "", backupNow, "journal", "backup", "--ledger", ledger, "--recipients", recipients, "--out", out)
	if missing.ExitCode == 0 || !strings.Contains(missing.Stderr, "--ledger: file does not exist") {
		t.Fatalf("backup with missing ledger: exit=%d %s%s", missing.ExitCode, missing.Stdout, missing.Stderr)
	}
	if entries, err := os.ReadDir(out); err != nil || len(entries) != 0 {
		t.Fatalf("backup with missing ledger left artifacts: %v %v", entries, err)
	}
	if init := w.RunRaw(t, "", backupNow, "accounts", "deletion-ledger", "init", "--ledger", ledger); init.ExitCode != 0 {
		t.Fatalf("initialize ledger: exit=%d %s%s", init.ExitCode, init.Stdout, init.Stderr)
	}
	res := w.RunRaw(t, "", backupNow, "journal", "backup", "--ledger", ledger, "--recipients", recipients, "--out", out)
	if res.ExitCode != 0 {
		t.Fatalf("journal backup exit %d\nstdout: %s\nstderr: %s", res.ExitCode, res.Stdout, res.Stderr)
	}
	m := backupLine.FindStringSubmatch(res.Stdout)
	if m == nil {
		t.Fatalf("stdout = %q, want one line naming the artifact, its size and schema version", res.Stdout)
	}
	artifact, version := m[1], m[3]
	if filepath.Dir(artifact) != out {
		t.Errorf("artifact %s is not in --out", artifact)
	}
	if info, err := os.Stat(artifact); err != nil || strconv.FormatInt(info.Size(), 10) != m[2] {
		t.Errorf("artifact size: %v, stdout said %s", err, m[2])
	}
	for what, text := range map[string]string{"stdout": res.Stdout, "stderr": res.Stderr} {
		if strings.Contains(text, backupEmail) || strings.Contains(text, loginFixtureHash) {
			t.Errorf("%s names a personal value: %s", what, text)
		}
	}
	if left, _ := filepath.Glob(w.Path("data", ".journal-snapshot-*")); len(left) != 0 {
		t.Errorf("plaintext snapshot left behind: %v", left)
	}

	for _, identity := range []string{current, next} {
		names, members := ageDecryptMembers(t, artifact, identity)
		if strings.Join(names, ",") != "manifest.json,deletion-ledger.json,journal.db" {
			t.Fatalf("payload members = %v, want the manifest, the ledger and the journal only", names)
		}
		var manifest struct {
			Format        string `json:"format"`
			SchemaVersion int    `json:"schema_version"`
			SnapshotAtMs  int64  `json:"snapshot_at_ms"`
		}
		if err := json.Unmarshal(members["manifest.json"], &manifest); err != nil {
			t.Fatal(err)
		}
		if manifest.Format != "flip-journal-backup/2" || strconv.Itoa(manifest.SchemaVersion) != version || manifest.SnapshotAtMs != 1_790_000_000_250 {
			t.Errorf("manifest = %+v, stdout said schema version %s", manifest, version)
		}
		restored := filepath.Join(t.TempDir(), "journal.db")
		if err := os.WriteFile(restored, members["journal.db"], 0o600); err != nil {
			t.Fatal(err)
		}
		requireRestoredJournal(t, restored, manifest.SchemaVersion)
	}

	resp, err := user.Get(proc.BaseURL + "/api/me")
	if err != nil {
		t.Fatal(err)
	}
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusOK {
		t.Errorf("GET /api/me after the backup = %d %s", resp.StatusCode, body)
	}
	if again := w.RunRaw(t, "", backupNow, "journal", "backup", "--ledger", backupLedger(t), "--recipients", recipients, "--out", out); again.ExitCode != 0 {
		t.Fatalf("second backup exit %d: %s", again.ExitCode, again.Stderr)
	}
	if entries, err := os.ReadDir(out); err != nil || len(entries) != 2 {
		t.Errorf("two backups left %v (%v), want two artifacts of the same second", entries, err)
	}
}

func requireRestoredJournal(t *testing.T, path string, version int) {
	t.Helper()
	db, err := sql.Open("sqlite", path+"?_foreign_keys=on")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var check string
	if err := db.QueryRow("PRAGMA integrity_check").Scan(&check); err != nil || check != "ok" {
		t.Errorf("integrity_check = %q, %v", check, err)
	}
	var violations int
	if err := db.QueryRow("SELECT count(*) FROM pragma_foreign_key_check").Scan(&violations); err != nil || violations != 0 {
		t.Errorf("foreign_key_check: %d violations, %v", violations, err)
	}
	if got := userVersion(t, db); got != version {
		t.Errorf("user_version = %d, manifest says %d", got, version)
	}
	var email string
	var sessions int
	if err := db.QueryRow(`SELECT email, (SELECT count(*) FROM browser_sessions s WHERE s.user_id = u.user_id)
		FROM users u WHERE user_id = ?`, backupUser).Scan(&email, &sessions); err != nil {
		t.Fatal(err)
	}
	if email != backupEmail || sessions == 0 {
		t.Errorf("restored Account %q has %d Browser sessions, want the served login's", email, sessions)
	}
}

func TestJournalBackupRefusesAnIdentityWithoutPrintingIt(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	seedLoginFixture(t, w, backupUser, backupEmail, "active", true)
	identity, recipient := ageKeygen(t, t.TempDir(), "identity.txt")
	secret, err := os.ReadFile(identity)
	if err != nil {
		t.Fatal(err)
	}
	// age-keygen's file: comments, then the AGE-SECRET-KEY line.
	mixed := filepath.Join(t.TempDir(), "recipients.txt")
	if err := os.WriteFile(mixed, append([]byte(recipient+"\n"), secret...), 0o600); err != nil {
		t.Fatal(err)
	}
	out := w.Path("backups")
	if err := os.Mkdir(out, 0o700); err != nil {
		t.Fatal(err)
	}
	res := w.RunRaw(t, "", backupNow, "journal", "backup", "--ledger", backupLedger(t), "--recipients", mixed, "--out", out)
	if res.ExitCode == 0 {
		t.Fatalf("backup to a recipients file holding an identity succeeded: %s", res.Stdout)
	}
	if !strings.Contains(res.Stderr, "--recipients: line 4 holds a private identity") {
		t.Errorf("stderr = %q, want the flag and line named", res.Stderr)
	}
	for _, line := range strings.Split(string(secret), "\n") {
		if strings.HasPrefix(line, "AGE-SECRET-KEY-") && strings.Contains(res.Stdout+res.Stderr, line[len("AGE-SECRET-KEY-"):][:16]) {
			t.Errorf("output quotes the identity: %s", res.Stderr)
		}
	}
	if entries, err := os.ReadDir(out); err != nil || len(entries) != 0 {
		t.Errorf("refused backup left %v (%v)", entries, err)
	}
	if left, _ := filepath.Glob(w.Path("data", ".journal-snapshot-*")); len(left) != 0 {
		t.Errorf("refused backup took a snapshot: %v", left)
	}
}

func TestJournalBackupFailureNamesSettingWithoutValue(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	_, recipient := ageKeygen(t, t.TempDir(), "identity.txt")
	recipients := w.Path("recipients.txt")
	if err := os.WriteFile(recipients, []byte(recipient+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := w.Path("backups")
	if err := os.Mkdir(out, 0o700); err != nil {
		t.Fatal(err)
	}

	check := func(name, setting, value string, args ...string) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			res := w.RunRaw(t, "", backupNow, args...)
			if res.ExitCode == 0 || !strings.Contains(res.Stderr, setting+":") {
				t.Errorf("exit %d, stderr %q; want %s failure", res.ExitCode, res.Stderr, setting)
			}
			if strings.Contains(res.Stdout+res.Stderr, value) {
				t.Errorf("%s failure exposed its value in output", setting)
			}
		})
	}

	missingConfig := w.Path("config-secret-value")
	check("config", "--config", missingConfig, "journal", "backup", "--ledger", backupLedger(t), "--config", missingConfig, "--recipients", recipients, "--out", out)

	missingJournal := w.Path("journal-secret-value")
	w.WriteConfig(t, harness.Config{JournalPath: &missingJournal})
	check("journal", "journal_path", missingJournal, "journal", "backup", "--ledger", backupLedger(t), "--recipients", recipients, "--out", out)

	if err := os.MkdirAll(filepath.Dir(w.JournalPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	db := harness.OpenJournalDB(t, w.JournalPath())
	db.Close()
	w.WriteConfig(t, harness.Config{})
	noWrite := w.Path("out-secret-value")
	if err := os.Mkdir(noWrite, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(noWrite, 0o700) })
	check("artifact", "--out", noWrite, "journal", "backup", "--ledger", backupLedger(t), "--recipients", recipients, "--out", noWrite)
}
