package e2e

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

func TestAccountsAdminister(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	seedDeletionAccount(t, w, delUserA, delEmailA, "user")
	seedDeletionAccount(t, w, delUserB, delEmailB, "admin")
	path := w.JournalPath()
	bystander := journalDump(t, path, delUserB)
	for i, step := range []struct {
		action, confirm, status string
	}{
		{"disable", delUserA, "disabled"},
		{"enable", delUserA, "active"},
		{"revoke", delUserA, "active"},
		{"cleanup", "cleanup", "active"},
	} {
		args := []string{"accounts", "administer", step.action, "--journal", path, "--reason", "  operator's request  "}
		if step.action != "cleanup" {
			args = append(args, "--user", delUserA)
		}
		before := journalDump(t, path, "")
		preview := w.RunRaw(t, "", 1_750_000_000, args...)
		want := delEmailA
		if step.action == "cleanup" {
			want = "security_events"
		}
		if preview.ExitCode != 0 || !strings.Contains(preview.Stdout, want) || !strings.Contains(preview.Stdout, "Preview") {
			t.Fatalf("preview %s: %+v", step.action, preview)
		}
		if journalDump(t, path, "") != before {
			t.Fatalf("preview %s changed the journal", step.action)
		}
		event := fmt.Sprintf("e0000000-0000-4000-8000-00000000000%d", i)
		result := w.RunRaw(t, "", 1_750_000_000, append(args, "--confirm", step.confirm, "--event-id", event)...)
		if result.ExitCode != 0 || !strings.Contains(result.Stdout, "Committed audit event: "+event) {
			t.Fatalf("apply %s: %+v", step.action, result)
		}
		if got := journalQuery(t, path, `SELECT status FROM users WHERE user_id='`+delUserA+`'`); got != step.status {
			t.Fatalf("status after %s = %q, want %q", step.action, got, step.status)
		}
		wantSubject := delUserA
		if step.action == "cleanup" {
			wantSubject = "none"
		}
		if got := journalQuery(t, path, `SELECT event_type, outcome, coalesce(subject_user_id, 'none'),
			json_extract(metadata_json, '$.reason') FROM security_events
			WHERE actor_user_id IS NULL AND request_id IS NULL AND json_extract(metadata_json, '$.operator') <> '' AND event_id='`+event+`'`); got != "operator."+step.action+" success "+wantSubject+" operator's request" {
			t.Fatalf("audit event after %s = %q", step.action, got)
		}
		if journalDump(t, path, delUserB) != bystander {
			t.Fatalf("%s changed the other Account", step.action)
		}
	}
}

func TestAccountsAdministerRefusesInvalidRequests(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	seedDeletionAccount(t, w, delUserA, delEmailA, "admin")
	before := journalDump(t, w.JournalPath(), "")
	const event = "e0000000-0000-4000-8000-000000000000"
	for _, args := range [][]string{
		{"remove", "--user", delUserA},
		{"disable"},
		{"revoke", "--user", "bad"},
		{"revoke", "--user", delUserB},
		{"enable", "--user", delUserA},
		{"disable", "--user", delUserA},
		{"revoke", "--reason", "  ", "--user", delUserA},
		{"revoke", "--reason", strings.Repeat("é", 501), "--user", delUserA},
		{"cleanup", "--user", delUserA},
		{"cleanup", "--confirm", delUserA, "--event-id", event},
		{"revoke", "--user", delUserA, "--confirm", delUserB, "--event-id", event},
		{"revoke", "--user", delUserA, "--confirm", "", "--event-id", event},
		{"revoke", "--user", delUserA, "--confirm", delUserA, "--event-id", "bad"},
		{"revoke", "--user", delUserA, "--confirm", delUserA},
		{"revoke", "--user", delUserA, "--event-id", event},
	} {
		r := w.RunRaw(t, "", 1_750_000_000, append([]string{"accounts", "administer", "--journal", w.JournalPath(), "--reason", "request"}, args...)...)
		if r.ExitCode == 0 || strings.Contains(r.Stdout, "Committed") || journalDump(t, w.JournalPath(), "") != before {
			t.Errorf("invalid request %q: %+v", args, r)
		}
	}
}

func TestAccountsAdministerRequiresExistingCurrentSchema(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"missing", "unversioned", "older", "newer"} {
		w := harness.NewWorkdir(t)
		path := w.JournalPath()
		if kind != "missing" {
			db := harness.OpenJournalDB(t, path)
			var version int
			if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "older":
				version--
			case "newer":
				version++
			case "unversioned":
				version = 0
			}
			if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", version)); err != nil {
				t.Fatal(err)
			}
			db.Close()
		}
		before, err := os.ReadFile(path)
		if kind != "missing" && err != nil {
			t.Fatal(err)
		}
		args := []string{"accounts", "administer", "cleanup", "--journal", path, "--reason", "retention"}
		for _, command := range [][]string{args, append(args, "--confirm", "cleanup", "--event-id", "e0000000-0000-4000-8000-000000000000")} {
			r := w.RunRaw(t, "", 1_750_000_000, command...)
			if r.ExitCode == 0 || (kind != "missing" && !strings.Contains(r.Stderr, "schema version")) {
				t.Fatalf("unsupported schema %s: %+v", kind, r)
			}
			after, err := os.ReadFile(path)
			if (kind == "missing" && !os.IsNotExist(err)) || !bytes.Equal(before, after) {
				t.Fatalf("unsupported journal %s was created or modified", kind)
			}
		}
	}
}

func TestAccountsAdministerPreviewReadsWALWithoutChangingFiles(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	seedLoginFixture(t, w, delUserA, delEmailA, "active", true)
	path := w.JournalPath()
	db := harness.OpenJournalDBAsIs(t, path)
	defer db.Close()
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; UPDATE users SET status='disabled'`); err != nil {
		t.Fatal(err)
	}
	alias := w.Path("maintenance.db")
	if err := os.Symlink(path, alias); err != nil {
		t.Fatal(err)
	}
	before, wal := artifactBytes(t, path), artifactBytes(t, path+"-wal")
	result := w.RunRaw(t, "", 1_750_000_000, "accounts", "administer", "enable", "--journal", alias, "--user", delUserA, "--reason", strings.Repeat("é", 500))
	if result.ExitCode != 0 || !strings.Contains(result.Stdout, "disabled -> active") {
		t.Fatalf("preview did not see committed WAL changes: %+v", result)
	}
	if !bytes.Equal(before, artifactBytes(t, path)) || !bytes.Equal(wal, artifactBytes(t, path+"-wal")) {
		t.Fatal("preview changed the journal or WAL")
	}
}

func TestAccountsAdministerRollsBackMissingAudit(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	seedLoginFixture(t, w, delUserA, delEmailA, "active", true)
	path := w.JournalPath()
	journalExec(t, path, `CREATE TRIGGER skip_audit BEFORE INSERT ON security_events BEGIN SELECT RAISE(IGNORE); END`)
	before := journalDump(t, path, "")
	result := w.RunRaw(t, "", 1_750_000_000, "accounts", "administer", "disable", "--journal", path, "--reason", "access review", "--user", delUserA, "--confirm", delUserA, "--event-id", "e0000000-0000-4000-8000-000000000000")
	if result.ExitCode == 0 || strings.Contains(result.Stdout, "Committed") || before != journalDump(t, path, "") {
		t.Fatalf("unaudited change: %+v", result)
	}
}

func TestAccountsAdministerUsesPreviewedJournalThroughSymlink(t *testing.T) {
	t.Parallel()
	original, target := harness.NewWorkdir(t), harness.NewWorkdir(t)
	seedLoginFixture(t, original, delUserA, delEmailA, "active", true)
	seedLoginFixture(t, target, delUserA, delEmailB, "active", true)
	nested := target.Path("data", "nested")
	if err := os.Mkdir(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	link := original.Path("data", "link")
	if err := os.Symlink(nested, link); err != nil {
		t.Fatal(err)
	}
	// Resolve the symlink before '..'. Cleaning this string would point
	// at another valid copy of the same Account in the original journal.
	path := link + "/../journal.db"
	before := journalDump(t, original.JournalPath(), "")
	args := []string{"accounts", "administer", "disable", "--journal", path, "--user", delUserA, "--reason", "access review"}
	preview := original.RunRaw(t, "", 1_750_000_000, args...)
	if preview.ExitCode != 0 || !strings.Contains(preview.Stdout, delEmailB) {
		t.Fatalf("preview: %+v", preview)
	}
	applied := original.RunRaw(t, "", 1_750_000_000, append(args, "--confirm", delUserA, "--event-id", "e0000000-0000-4000-8000-000000000000")...)
	if applied.ExitCode != 0 || journalQuery(t, target.JournalPath(), `SELECT status FROM users`) != "disabled" || journalDump(t, original.JournalPath(), "") != before {
		t.Fatalf("write missed the previewed Account: %+v", applied)
	}
}

func TestAccountsAdministerRefusesHardLinks(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	seedLoginFixture(t, w, delUserA, delEmailA, "active", true)
	path, alias := w.JournalPath(), w.Path("linked.db")
	if err := os.Link(path, alias); err != nil {
		t.Fatal(err)
	}
	before := artifactBytes(t, path)
	for _, journalPath := range []string{path, alias} {
		args := []string{"accounts", "administer", "disable", "--journal", journalPath, "--user", delUserA, "--reason", "access review"}
		for _, cmd := range [][]string{args, append(args, "--confirm", delUserA, "--event-id", "e0000000-0000-4000-8000-000000000000")} {
			result := w.RunRaw(t, "", 1_750_000_000, cmd...)
			if result.ExitCode == 0 || !bytes.Equal(before, artifactBytes(t, path)) {
				t.Fatalf("accepted a journal whose WAL might be under another name: %+v", result)
			}
		}
	}
}
