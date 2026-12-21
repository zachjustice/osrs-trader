package main

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/deletionledger"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journalbackup"
)

const (
	restoreDeleted auth.UserID = "d0000000-0000-4000-8000-0000000000de"
	restoreKept    auth.UserID = "c0000000-0000-4000-8000-0000000000ce"
	// Snapshot times of the backup taken before the deletion and the one
	// taken after it, later than the fixture's real-clock registration.
	restoreOldMs int64 = 1_890_000_000_000
	restoreNewMs int64 = 1_890_000_360_000
	restoreNowMs int64 = 1_890_001_000_000
)

// restoreFixture is a served journal with two Accounts holding every kind
// of credential, a backup taken before one of them was deleted and one taken
// after, and the identity that opens both.
type restoreFixture struct {
	backupFixture
	oldArtifact, newArtifact string
	identityPath             string
	destination              string
}

// seedRestoreAccount gives userID a password, a Linked device, a live Browser
// session, Plugin session with access and refresh tokens, a refresh recovery
// result, an approved authorization code and a pending Account action. Every
// value is derived from the id, so a sentinel check can name them all.
func seedRestoreAccount(t *testing.T, path string, userID auth.UserID, role string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", path+"?_foreign_keys=on")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range []string{
		`INSERT INTO users(user_id,email,email_key,display_name,status,role,email_verified_at_ms,created_at_ms,updated_at_ms)
			VALUES(?1,'sentinel-'||?1||'@example.com','sentinel-'||?1||'@example.com','Sentinel '||?1,'active',?2,1,1,1)`,
		`INSERT INTO password_credentials(user_id,password_hash,changed_at_ms) VALUES(?1,'hash-'||?1,1)`,
		`INSERT INTO plugin_devices(device_id,user_id,name,created_at_ms) VALUES(?1||'-dev',?1,'laptop',1)`,
		`INSERT INTO browser_sessions(session_id,user_id,token_hash,data,created_at_ms,last_seen_at_ms,expires_at_ms,authenticated_at_ms,user_agent_label)
			VALUES(?1||'-browser',?1,?1||'-browser-hash',x'00',1,1,9999999999999,1,'Firefox')`,
		`INSERT INTO account_actions(action_id,user_id,token_hash,purpose,created_at_ms,expires_at_ms) VALUES(?1||'-action',?1,?1||'-action-hash','reset_password',1,9999999999999)`,
		`INSERT INTO plugin_sessions(session_id,user_id,device_id,scope,created_at_ms,expires_at_ms) VALUES(?1||'-plugin',?1,?1||'-dev','all',1,9999999999999)`,
		`INSERT INTO plugin_access_tokens(token_hash,user_id,session_id,created_at_ms,expires_at_ms) VALUES(?1||'-access',?1,?1||'-plugin',1,9999999999999)`,
		`INSERT INTO plugin_refresh_tokens(token_hash,user_id,session_id,created_at_ms,consumed_at_ms,consumed_request_hash) VALUES(?1||'-refresh-old',?1,?1||'-plugin',1,2,'req')`,
		`INSERT INTO plugin_refresh_tokens(token_hash,user_id,session_id,created_at_ms) VALUES(?1||'-refresh',?1,?1||'-plugin',2)`,
		`INSERT INTO plugin_refresh_recoveries(consumed_hash,user_id,session_id,successor_hash,access_expires_at_ms,created_at_ms,expires_at_ms,key_version,key_check,ciphertext)
			VALUES(?1||'-refresh-old',?1,?1||'-plugin',?1||'-refresh',9999999999999,2,9999999999999,1,'check',x'00')`,
		`INSERT INTO plugin_authorizations(request_id,client_id,redirect_uri,code_challenge,scope,state,device_name,user_id,device_id,status,created_at_ms,request_expires_at_ms,decided_at_ms,code_hash,code_expires_at_ms)
			VALUES(?1||'-auth','flip-runelite','http://127.0.0.1/cb','challenge','all','state','laptop',?1,?1||'-dev','approved',1,9999999999999,2,?1||'-code',9999999999999)`,
	} {
		if _, err := db.Exec(stmt, string(userID), role); err != nil {
			t.Fatalf("seed %s: %s: %v", userID, stmt, err)
		}
	}
	id := string(userID)
	return []string{id, "sentinel-" + id + "@example.com", "Sentinel " + id, "hash-" + id, id + "-browser-hash",
		id + "-action-hash", id + "-access", id + "-refresh", id + "-code", id + "-dev"}
}

// takeBackup runs `flip journal backup` at snapshotMs and returns the new
// artifact.
func (f backupFixture) takeBackup(t *testing.T, snapshotMs int64) string {
	t.Helper()
	before := f.artifacts(t)
	if err := runJournalBackup(context.Background(), io.Discard, backupOptions{journalPath: f.journalPath, recipientsPath: f.recipients, ledgerPath: f.ledger, outDir: f.out}, snapshotMs); err != nil {
		t.Fatal(err)
	}
	for _, name := range f.artifacts(t) {
		if !strings.Contains(strings.Join(before, "\n"), name) {
			return filepath.Join(f.out, name)
		}
	}
	t.Fatal("backup wrote no new artifact")
	return ""
}

func newRestoreFixture(t *testing.T) restoreFixture {
	t.Helper()
	f := restoreFixture{backupFixture: newBackupFixture(t)}
	f.secrets = append(f.secrets, seedRestoreAccount(t, f.journalPath, restoreDeleted, "user")...)
	f.secrets = append(f.secrets, seedRestoreAccount(t, f.journalPath, restoreKept, "admin")...)
	db, err := sql.Open("sqlite", f.journalPath)
	if err != nil {
		t.Fatal(err)
	}
	// An undecided Plugin request belongs to nobody yet.
	if _, err := db.Exec(`INSERT INTO plugin_authorizations(request_id,client_id,redirect_uri,code_challenge,scope,state,device_name,status,created_at_ms,request_expires_at_ms)
		VALUES('pending-request','flip-runelite','http://127.0.0.1/cb','challenge','all','state','laptop','pending',1,9999999999999)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	f.oldArtifact = f.takeBackup(t, restoreOldMs)

	ledger, err := deletionledger.Open(f.ledger, f.journalPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ledger.Record(restoreDeleted, restoreOldMs+1); err != nil {
		t.Fatal(err)
	}
	j, err := journal.Open(f.journalPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.EraseAccount(context.Background(), restoreDeleted, restoreOldMs+2); err != nil {
		t.Fatal(err)
	}
	j.Close()
	f.newArtifact = f.takeBackup(t, restoreNewMs)

	f.identityPath = filepath.Join(t.TempDir(), "identity.txt")
	if err := os.WriteFile(f.identityPath, []byte("# created: today\n"+f.identity.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.secrets = append(f.secrets, f.identity.String())
	f.destination = filepath.Join(t.TempDir(), "restored", "journal.db")
	if err := os.Mkdir(filepath.Dir(f.destination), 0o700); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f restoreFixture) options() restoreCheckOptions {
	return restoreCheckOptions{backupPath: f.oldArtifact, receiptsPath: f.newArtifact, identityPath: f.identityPath, destination: f.destination,
		lookupCustomers: func(context.Context, []auth.UserID) (map[auth.UserID]string, error) { return nil, nil }}
}

// requireNothingWritten checks a refused run left no destination and no
// private directory beside it.
func (f restoreFixture) requireNothingWritten(t *testing.T) {
	t.Helper()
	if _, err := os.Lstat(f.destination); !os.IsNotExist(err) {
		t.Errorf("destination exists after a refusal: %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(f.destination), ".restore-check-*")); len(left) != 0 {
		t.Errorf("private directory left behind: %v", left)
	}
}

func fileBytes(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func restoredCount(t *testing.T, path, query string, args ...any) int {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func TestRestoreCheckReappliesNewerReceiptsAndRetiresEveryCredential(t *testing.T) {
	f := newRestoreFixture(t)
	oldBytes, newBytes := fileBytes(t, f.oldArtifact), fileBytes(t, f.newArtifact)
	var out bytes.Buffer
	if err := runRestoreCheck(t.Context(), &out, f.options(), restoreNowMs); err != nil {
		t.Fatalf("restore-check: %v\n%s", err, out.String())
	}
	report := out.String()
	for _, want := range []string{
		fmt.Sprintf("Decrypted backup: schema version %d, snapshot %s.", journal.SchemaVersion, formatMs(restoreOldMs)),
		fmt.Sprintf("Receipts: 1 Deletion receipt(s) from the receipts source, snapshot %s.", formatMs(restoreNewMs)),
		fmt.Sprintf("Opened: schema version %d.", journal.SchemaVersion),
		"Reapplied 1 receipt(s): 1 Account(s) erased, 0 already absent, 0 Cancellation obligation(s) retained.",
		"Retired credentials: 1 Browser session(s), 1 Plugin session(s) with their access and refresh tokens, 1 refresh recovery result(s), 1 approved authorization code(s), 1 pending Plugin request(s), 1 Account action(s).",
		fmt.Sprintf("Checks passed: integrity, foreign keys, schema version %d.", journal.SchemaVersion),
		"Restored copy written to " + f.destination,
	} {
		if !strings.Contains(report, want) {
			t.Errorf("report lacks %q:\n%s", want, report)
		}
	}
	requireNoSecrets(t, "report", report, f.secrets)

	if info, err := os.Stat(f.destination); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("destination: %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(f.destination), ".restore-check-*")); len(left) != 0 {
		t.Errorf("private directory left behind: %v", left)
	}
	if _, err := os.Stat(f.destination + "-wal"); !os.IsNotExist(err) {
		t.Errorf("destination has a WAL beside it: %v", err)
	}
	db, err := sql.Open("sqlite", f.destination)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT m.name FROM sqlite_master m JOIN pragma_table_info(m.name) c WHERE m.type='table' AND c.name='user_id'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	rows.Close()
	for _, table := range append(tables, "users") {
		if n := restoredCount(t, f.destination, `SELECT count(*) FROM `+table+` WHERE user_id=?`, string(restoreDeleted)); n != 0 {
			t.Errorf("%s keeps %d rows of the deleted Account", table, n)
		}
	}
	for query, want := range map[string]int{
		`SELECT count(*) FROM users WHERE user_id='` + string(restoreKept) + `'`:                                              1,
		`SELECT count(*) FROM browser_sessions WHERE revoked_at_ms IS NULL`:                                                   0,
		`SELECT count(*) FROM plugin_sessions WHERE revoked_at_ms IS NULL`:                                                    0,
		`SELECT count(*) FROM plugin_refresh_recoveries`:                                                                      0,
		`SELECT count(*) FROM plugin_authorizations WHERE status IN ('pending','approved')`:                                   0,
		fmt.Sprintf(`SELECT count(*) FROM account_actions WHERE consumed_at_ms IS NULL AND expires_at_ms > %d`, restoreNowMs): 0,
	} {
		if n := restoredCount(t, f.destination, query); n != want {
			t.Errorf("%s = %d, want %d", query, n, want)
		}
	}
	if !bytes.Equal(fileBytes(t, f.oldArtifact), oldBytes) || !bytes.Equal(fileBytes(t, f.newArtifact), newBytes) {
		t.Error("restore-check changed a source artifact")
	}
}

func TestRestoreCheckReplaysAFormerLastAdministrator(t *testing.T) {
	f := newBackupFixture(t)
	seedRestoreAccount(t, f.journalPath, restoreKept, "admin")
	before := f.takeBackup(t, restoreOldMs)
	seedRestoreAccount(t, f.journalPath, restoreDeleted, "admin")
	ledger, err := deletionledger.Open(f.ledger, f.journalPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ledger.Record(restoreKept, restoreOldMs+1); err != nil {
		t.Fatal(err)
	}
	j, err := journal.Open(f.journalPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.EraseAccount(t.Context(), restoreKept, restoreOldMs+2); err != nil {
		t.Fatal(err)
	}
	j.Close()
	after := f.takeBackup(t, restoreNewMs)
	identityPath := filepath.Join(t.TempDir(), "identity.txt")
	if err := os.WriteFile(identityPath, []byte(f.identity.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "journal.db")
	opts := restoreCheckOptions{backupPath: before, receiptsPath: after, identityPath: identityPath, destination: destination,
		lookupCustomers: func(context.Context, []auth.UserID) (map[auth.UserID]string, error) { return nil, nil }}
	var out bytes.Buffer
	if err := runRestoreCheck(t.Context(), &out, opts, restoreNowMs); err != nil {
		t.Fatalf("replay former administrator: %v\n%s", err, out.String())
	}
	if n := restoredCount(t, destination, `SELECT count(*) FROM users WHERE user_id=?`, string(restoreKept)); n != 0 {
		t.Fatalf("former administrator remains: %d", n)
	}
	if n := restoredCount(t, destination, `SELECT count(*) FROM users WHERE user_id=?`, string(restoreDeleted)); n != 0 {
		t.Fatalf("post-snapshot administrator was revived: %d", n)
	}
}

type failingJournalWriter struct{}

func (failingJournalWriter) Write([]byte) (int, error) {
	return 0, &os.PathError{Op: "write", Path: "/private/decrypted-journal.db", Err: os.ErrPermission}
}

func TestReadArtifactReportsTheUnderlyingJournalWriteFailure(t *testing.T) {
	f := newRestoreFixture(t)
	_, err := readArtifact(t.Context(), "--backup", f.oldArtifact, []age.Identity{f.identity}, failingJournalWriter{})
	if err == nil || !strings.Contains(err.Error(), "permission denied") || strings.Contains(err.Error(), "/private/decrypted-journal.db") || strings.Contains(err.Error(), "%!w(<nil>)") {
		t.Fatalf("journal write error = %v", err)
	}
}

// journalArtifact encrypts an arbitrary journal file as a backup, for
// journals `flip journal backup` refuses to take.
func journalArtifact(t *testing.T, f restoreFixture, path string, version int, receipts []deletionledger.Receipt) string {
	t.Helper()
	in, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	a, err := journalbackup.Write(context.Background(), t.TempDir(), journalbackup.Manifest{SchemaVersion: version, SnapshotAtMs: restoreOldMs}, receipts, in, []age.Recipient{f.identity.Recipient()})
	if err != nil {
		t.Fatal(err)
	}
	return a.Path
}

// alteredJournal copies the served journal and applies stmts to the copy.
func alteredJournal(t *testing.T, f restoreFixture, stmts ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "journal.db")
	db, err := sql.Open("sqlite", f.journalPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`VACUUM INTO ?`, path); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	return path
}

func TestRestoreCheckRefusalsLeaveNothingAtTheDestination(t *testing.T) {
	f := newRestoreFixture(t)
	oldBytes, newBytes := fileBytes(t, f.oldArtifact), fileBytes(t, f.newArtifact)
	other, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name string, body []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	wrongIdentity := write("wrong-identity.txt", []byte(other.String()+"\n"))
	recipientsAsIdentity := f.recipients
	truncated := write("truncated.age", oldBytes[:len(oldBytes)/2])
	corruptReceipts := write("corrupt-receipts.age", append(bytes.Clone(newBytes[:200]), bytes.Repeat([]byte{0}, 64)...))
	newer := journalArtifact(t, f, alteredJournal(t, f, fmt.Sprintf(`PRAGMA user_version=%d`, journal.SchemaVersion+1)), journal.SchemaVersion+1, nil)
	orphan := journalArtifact(t, f, alteredJournal(t, f, `PRAGMA foreign_keys=OFF`,
		`INSERT INTO password_credentials(user_id,password_hash,changed_at_ms) VALUES('nobody','x',1)`), journal.SchemaVersion, nil)

	for _, tc := range []struct {
		name string
		edit func(*restoreCheckOptions)
		want string
	}{
		{"no identity", func(o *restoreCheckOptions) { o.identityPath = "" }, "--identity is required"},
		{"missing identity", func(o *restoreCheckOptions) { o.identityPath = filepath.Join(dir, "missing") }, "--identity: no such file"},
		{"recipients as identity", func(o *restoreCheckOptions) { o.identityPath = recipientsAsIdentity }, "--identity: not an age identity file"},
		{"wrong identity", func(o *restoreCheckOptions) { o.identityPath = wrongIdentity }, "--receipts-from: --identity does not decrypt it"},
		{"no backup", func(o *restoreCheckOptions) { o.backupPath = "" }, "--backup is required"},
		{"corrupt backup", func(o *restoreCheckOptions) { o.backupPath = truncated }, "--backup: not a complete, readable backup artifact"},
		{"unreadable receipts source", func(o *restoreCheckOptions) { o.receiptsPath = corruptReceipts }, "--receipts-from: not a complete, readable backup artifact"},
		{"missing receipts source", func(o *restoreCheckOptions) { o.receiptsPath = filepath.Join(dir, "missing.age") }, "--receipts-from: no such file"},
		{"missing current identities", func(o *restoreCheckOptions) { o.currentPath = filepath.Join(dir, "missing.db") }, "--current-journal"},
		{"receipt artifact as identity evidence", func(o *restoreCheckOptions) { o.currentPath = f.newArtifact }, "--current-journal"},
		{"older receipts source", func(o *restoreCheckOptions) { o.backupPath, o.receiptsPath = f.newArtifact, f.oldArtifact }, "--receipts-from was taken at"},
		{"no destination", func(o *restoreCheckOptions) { o.destination = "" }, "--destination is required"},
		{"destination directory missing", func(o *restoreCheckOptions) { o.destination = filepath.Join(dir, "missing", "journal.db") }, "--destination: its directory"},
		{"newer schema", func(o *restoreCheckOptions) { o.backupPath = newer }, "newer than this binary"},
		{"foreign key violation", func(o *restoreCheckOptions) { o.backupPath = orphan }, "foreign key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := f.options()
			tc.edit(&opts)
			var out bytes.Buffer
			err := runRestoreCheck(t.Context(), &out, opts, restoreNowMs)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q\n%s", err, tc.want, out.String())
			}
			requireNoSecrets(t, "error", err.Error(), f.secrets)
			requireNoSecrets(t, "report", out.String(), f.secrets)
			f.requireNothingWritten(t)
		})
	}

	existing := []byte("an existing journal")
	if err := os.WriteFile(f.destination, existing, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runRestoreCheck(t.Context(), io.Discard, f.options(), restoreNowMs); err == nil || !strings.Contains(err.Error(), "--destination already exists") {
		t.Fatalf("existing destination = %v", err)
	}
	if !bytes.Equal(fileBytes(t, f.destination), existing) {
		t.Error("a refusal changed the existing destination")
	}
	if err := os.Remove(f.destination); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "nowhere"), f.destination); err != nil {
		t.Fatal(err)
	}
	if err := runRestoreCheck(t.Context(), io.Discard, f.options(), restoreNowMs); err == nil || !strings.Contains(err.Error(), "--destination already exists") {
		t.Fatalf("dangling symlink destination = %v", err)
	}
	if !bytes.Equal(fileBytes(t, f.oldArtifact), oldBytes) || !bytes.Equal(fileBytes(t, f.newArtifact), newBytes) {
		t.Error("a refusal changed a source artifact")
	}
}

func TestRestoreCheckUpgradesAnOlderSchemaThroughTheNormalOpenPath(t *testing.T) {
	f := newRestoreFixture(t)
	previous := journal.SchemaVersion - 1
	golden, err := os.ReadFile(filepath.Join("..", "..", "internal", "journal", "testdata", fmt.Sprintf("schema_v%d.sql", previous)))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "journal.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(golden)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(fmt.Sprintf(`PRAGMA user_version=%d`, previous)); err != nil {
		t.Fatal(err)
	}
	db.Close()
	opts := f.options()
	opts.backupPath = journalArtifact(t, f, path, previous, nil)
	var out bytes.Buffer
	if err := runRestoreCheck(t.Context(), &out, opts, restoreNowMs); err != nil {
		t.Fatalf("restore-check of schema version %d: %v\n%s", previous, err, out.String())
	}
	if want := fmt.Sprintf("Opened: upgraded schema version %d to %d.", previous, journal.SchemaVersion); !strings.Contains(out.String(), want) {
		t.Errorf("report lacks %q:\n%s", want, out.String())
	}
	if got := restoredCount(t, f.destination, `PRAGMA user_version`); got != journal.SchemaVersion {
		t.Errorf("destination is at schema version %d", got)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(f.destination), "*")); len(left) != 1 {
		t.Errorf("destination directory holds %v, want the journal alone", left)
	}
}

func TestPromoteStagedSyncFailure(t *testing.T) {
	const (
		rolledBack   = "rolled back"
		removeFailed = "unlink failed"
		resyncFailed = "rollback sync failed"
		replaced     = "destination replaced"
	)
	for _, tc := range []struct {
		fault           string
		want, remaining string
	}{
		{fault: rolledBack, want: "restored copy removed"},
		{fault: removeFailed, want: "remove restored copy: permission denied", remaining: "checked"},
		{fault: resyncFailed, want: "sync removal: permission denied"},
		{fault: replaced, want: "destination changed", remaining: "replacement"},
	} {
		t.Run(tc.fault, func(t *testing.T) {
			dir := t.TempDir()
			staged, dest := filepath.Join(dir, "staged"), filepath.Join(dir, "journal.db")
			if err := os.WriteFile(staged, []byte("checked"), 0o600); err != nil {
				t.Fatal(err)
			}
			syncs := 0
			syncParent := func(parent string) error {
				if parent != dir {
					t.Fatalf("syncing wrong directory %q", parent)
				}
				syncs++
				if syncs == 1 {
					if tc.fault == replaced {
						if err := os.Remove(dest); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(dest, []byte("replacement"), 0o600); err != nil {
							t.Fatal(err)
						}
					}
					return &os.PathError{Op: "sync", Path: parent, Err: io.ErrUnexpectedEOF}
				}
				if tc.fault == resyncFailed {
					return os.ErrPermission
				}
				return nil
			}
			remove := os.Remove
			if tc.fault == removeFailed {
				remove = func(path string) error { return &os.PathError{Op: "remove", Path: path, Err: os.ErrPermission} }
			}
			err := promoteStaged(staged, dest, syncParent, remove)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "unexpected EOF") {
				t.Fatalf("got %v, want sync error and %q", err, tc.want)
			}
			msg := err.Error()
			if strings.Contains(msg, dir) || strings.Contains(msg, restoreNotWritten) || strings.Contains(msg, "publication uncertain") != (tc.fault != rolledBack) {
				t.Fatalf("misleading or unredacted error: %v", err)
			}
			if tc.remaining == "" {
				if _, err := os.Lstat(dest); !os.IsNotExist(err) {
					t.Fatalf("destination after rollback: %v", err)
				}
			} else if got := string(fileBytes(t, dest)); got != tc.remaining {
				t.Errorf("destination = %q, want %q", got, tc.remaining)
			}
		})
	}
}

func TestPromoteStagedRefusesLateDestination(t *testing.T) {
	dir := t.TempDir()
	staged, dest := filepath.Join(dir, "staged"), filepath.Join(dir, "journal.db")
	if err := os.WriteFile(staged, []byte("checked"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := requireNewDestination(dest); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := promoteStaged(staged, dest, syncDir, os.Remove)
	if err == nil || !strings.Contains(err.Error(), restoreNotWritten) || string(fileBytes(t, dest)) != "existing" {
		t.Fatalf("late destination was not preserved and reported: %v", err)
	}
}
