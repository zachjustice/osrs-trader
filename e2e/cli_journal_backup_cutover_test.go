package e2e

// The classical-to-hybrid cutover docs/journal-backup.md section 4 walks
// through, rehearsed with throwaway keys against a journal the compiled server
// is serving and a fake bucket: an installation publishing classical backups
// has its recipients file replaced by one rename, the next hourly artifact
// restore-checks with the hybrid identity only, everything published before
// still restore-checks with the classical identity, and renaming the kept
// classical file back rolls the cutover back.

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// recipientKinds is the awk program section 4's recipient_kinds runs to name
// each recipient's kind by line number. It prints no line's content, so it is
// safe to run on a file that might hold a private identity.
const recipientKinds = `{ sub(/^[ \t]+/, "") }
/^(#|$)/   { next }
/^age1pq1/ { print NR ": hybrid"; next }
/^age1/    { print NR ": classical"; next }
           { print NR ": not a public recipient" }`

func runRecipientKinds(t *testing.T, path string) string {
	t.Helper()
	out, err := exec.Command("awk", recipientKinds, path).CombinedOutput()
	if err != nil {
		t.Fatalf("awk: %v\n%s", err, out)
	}
	return string(out)
}

func TestJournalBackupCutoverFromClassicalToHybrid(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	seedLoginFixture(t, w, backupUser, backupEmail, "active", true)
	proc := w.StartWeb(t, nil)
	loggedInClient(t, proc, backupEmail)
	bucket := harness.StartFakeS3(t)

	// The trusted machine's throwaway identities.
	trusted := t.TempDir()
	classic, classicRecipient := ageKeygen(t, trusted, "classic-identity.txt")
	hybrid, hybridRecipient := ageKeygen(t, trusted, "hybrid-identity.txt", "-pq")

	// The host's recipients file and the directory the replacement is staged
	// in beside it, so the replacement is a rename within one filesystem.
	etc := w.Path("etc")
	if err := os.Mkdir(etc, 0o755); err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(etc, "backup-recipients.txt")
	writeRecipients := func(path, recipient string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("# flip backup, throwaway\n"+recipient+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeRecipients(live, classicRecipient)
	if got := runRecipientKinds(t, live); got != "2: classical\n" {
		t.Errorf("classical file reads as %q", got)
	}

	hourlies := func() []string {
		var keys []string
		for k := range bucket.Objects() {
			if strings.HasPrefix(k, "hourly/") {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		return keys
	}
	publish := func(at float64) string {
		t.Helper()
		before := hourlies()
		res := w.RunRawEnv(t, bucket.Env(), "", at, "journal", "backup", "--ledger", backupLedger(t), "--recipients", live, "--publish")
		if res.ExitCode != 0 {
			t.Fatalf("publish exit %d\nstdout: %s\nstderr: %s", res.ExitCode, res.Stdout, res.Stderr)
		}
		after := hourlies()
		if len(after) != len(before)+1 {
			t.Fatalf("publish left hourly artifacts %v after %v, want one more", after, before)
		}
		for _, k := range after {
			if !slices.Contains(before, k) {
				return k
			}
		}
		panic("unreachable")
	}
	// download fetches a published object to the trusted machine, as the
	// read credential would.
	download := func(key string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "artifact.age")
		if err := os.WriteFile(path, bucket.Objects()[key], 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	requireOpensWithOnly := func(key, identity, other string) {
		t.Helper()
		artifact := download(key)
		destination := filepath.Join(t.TempDir(), "journal.db")
		if res := w.RunRaw(t, "", backupNow, "accounts", "restore-check", "--backup", artifact, "--identity", other, "--destination", destination); res.ExitCode == 0 || !strings.Contains(res.Stderr, "--identity does not decrypt it") {
			t.Errorf("%s with the other identity: exit=%d %s%s", key, res.ExitCode, res.Stdout, res.Stderr)
		}
		res := w.RunRaw(t, "", backupNow, "accounts", "restore-check", "--backup", artifact, "--identity", identity, "--destination", destination)
		if res.ExitCode != 0 ||
			!strings.Contains(res.Stdout, "Checks passed: integrity, foreign keys, schema version") ||
			!strings.Contains(res.Stdout, "Restored copy written to "+destination) {
			t.Fatalf("%s restore-check: exit=%d %s%s", key, res.ExitCode, res.Stdout, res.Stderr)
		}
		if n := journalInt(t, destination, `SELECT count(*) FROM users WHERE user_id=?`, backupUser); n != 1 {
			t.Errorf("%s restored copy has %d of the backed-up Account, want 1", key, n)
		}
	}

	classicalHourly := publish(backupNow)
	if _, ok := bucket.Objects()[dailyKey]; !ok {
		t.Fatalf("the first run of the day published no daily artifact")
	}

	// Stage the hybrid file beside the live one, keep the classical file for
	// rollback, and replace the live file in one rename.
	staged := live + ".new"
	writeRecipients(staged, hybridRecipient)
	if got := runRecipientKinds(t, staged); got != "2: hybrid\n" {
		t.Errorf("staged file reads as %q", got)
	}
	kept := live + ".classical"
	if err := os.Link(live, kept); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(staged, live); err != nil {
		t.Fatal(err)
	}
	if got := runRecipientKinds(t, live); got != "2: hybrid\n" {
		t.Errorf("live file after the rename reads as %q", got)
	}

	hybridHourly := publish(backupNow + 3600)
	requireOpensWithOnly(hybridHourly, hybrid, classic)
	// The day's daily was published before the cutover, so it and the
	// earlier hourly stay classical: legacy artifacts need the old identity.
	requireOpensWithOnly(dailyKey, classic, hybrid)
	requireOpensWithOnly(classicalHourly, classic, hybrid)

	// Rollback is the same rename with the kept classical file.
	if err := os.Rename(kept, live); err != nil {
		t.Fatal(err)
	}
	requireOpensWithOnly(publish(backupNow+7200), classic, hybrid)

	// Naming kinds never echoes a line, even one holding a private identity.
	secret, err := os.ReadFile(hybrid)
	if err != nil {
		t.Fatal(err)
	}
	pasted := filepath.Join(t.TempDir(), "pasted.txt")
	if err := os.WriteFile(pasted, append([]byte(hybridRecipient+"\n"), secret...), 0o600); err != nil {
		t.Fatal(err)
	}
	got := runRecipientKinds(t, pasted)
	if !strings.HasPrefix(got, "1: hybrid\n") || !strings.Contains(got, ": not a public recipient\n") || strings.Contains(got, "AGE-SECRET-KEY") {
		t.Errorf("kinds of a file holding a private identity: %q", got)
	}
}
