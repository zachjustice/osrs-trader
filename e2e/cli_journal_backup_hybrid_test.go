package e2e

// The setup docs/journal-backup.md documents: a hybrid ML-KEM-768/X25519
// identity from the pinned age-keygen, a backup encrypted to its public
// recipient only, and the normal restore check with the private identity.
// Classical backups keep restoring, and a recipients file mixing the two
// kinds is refused before anything is snapshotted.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

func TestHybridJournalBackupPassesTheRestoreCheck(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedLoginFixture(t, w, backupUser, backupEmail, "active", true)

	keys := t.TempDir()
	hybrid, hybridRecipient := ageKeygen(t, keys, "hybrid-identity.txt", "-pq")
	classic, classicRecipient := ageKeygen(t, keys, "classic-identity.txt")
	if !strings.HasPrefix(hybridRecipient, "age1pq1") || strings.HasPrefix(classicRecipient, "age1pq1") {
		t.Fatalf("recipients %.12s… and %.12s…, want one hybrid and one classical", hybridRecipient, classicRecipient)
	}
	recipientsFile := func(name string, lines ...string) string {
		t.Helper()
		path := filepath.Join(keys, name)
		if err := os.WriteFile(path, []byte("# flip backup\n"+strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	out := w.Path("backups")
	if err := os.Mkdir(out, 0o700); err != nil {
		t.Fatal(err)
	}
	now := func() float64 { return float64(time.Now().UnixMilli()) / 1000 }
	backup := func(recipients string) harness.Result {
		t.Helper()
		return w.RunRaw(t, "", now(), "journal", "backup", "--ledger", backupLedger(t), "--recipients", recipients, "--out", out)
	}
	restoreCheck := func(artifact, identity string) (harness.Result, string) {
		t.Helper()
		destination := filepath.Join(t.TempDir(), "journal.db")
		return w.RunRaw(t, "", now(), "accounts", "restore-check", "--backup", artifact, "--identity", identity, "--destination", destination), destination
	}

	mixed := backup(recipientsFile("mixed-recipients.txt", classicRecipient, hybridRecipient))
	if mixed.ExitCode == 0 || !strings.Contains(mixed.Stderr, "--recipients: mixes post-quantum and X25519 recipients") {
		t.Errorf("mixed recipients: exit=%d %s%s", mixed.ExitCode, mixed.Stdout, mixed.Stderr)
	}
	if entries, err := os.ReadDir(out); err != nil || len(entries) != 0 {
		t.Errorf("mixed recipients left %v (%v)", entries, err)
	}
	if left, _ := filepath.Glob(w.Path("data", ".journal-snapshot-*")); len(left) != 0 {
		t.Errorf("mixed recipients took a snapshot: %v", left)
	}

	for _, tc := range []struct {
		name, recipient, identity, other string
	}{
		{"hybrid", hybridRecipient, hybrid, classic},
		{"classical", classicRecipient, classic, hybrid},
	} {
		res := backup(recipientsFile(tc.name+"-recipients.txt", tc.recipient))
		m := backupLine.FindStringSubmatch(res.Stdout)
		if res.ExitCode != 0 || m == nil {
			t.Fatalf("%s backup: exit=%d %s%s", tc.name, res.ExitCode, res.Stdout, res.Stderr)
		}
		artifact := m[1]

		if got, destination := restoreCheck(artifact, tc.other); got.ExitCode == 0 || !strings.Contains(got.Stderr, "--identity does not decrypt it") {
			t.Errorf("%s backup with the other identity: exit=%d %s%s", tc.name, got.ExitCode, got.Stdout, got.Stderr)
		} else if _, err := os.Lstat(destination); !os.IsNotExist(err) {
			t.Errorf("%s backup with the other identity wrote the destination: %v", tc.name, err)
		}

		got, destination := restoreCheck(artifact, tc.identity)
		if got.ExitCode != 0 ||
			!strings.Contains(got.Stdout, "Decrypted backup: schema version "+m[3]) ||
			!strings.Contains(got.Stdout, "Checks passed: integrity, foreign keys, schema version") ||
			!strings.Contains(got.Stdout, "Restored copy written to "+destination) {
			t.Fatalf("%s restore-check: exit=%d %s%s", tc.name, got.ExitCode, got.Stdout, got.Stderr)
		}
		if n := journalInt(t, destination, `SELECT count(*) FROM users WHERE user_id=?`, backupUser); n != 1 {
			t.Errorf("%s restored copy has %d of the backed-up Account, want 1", tc.name, n)
		}
		if strings.Contains(got.Stdout+got.Stderr, backupEmail) {
			t.Errorf("%s restore-check names a personal value", tc.name)
		}
	}
}
