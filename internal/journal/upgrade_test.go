package journal

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/billing"
)

// The upgrade mechanism is exercised with a schemaSpec one version ahead of
// the real one -- "a binary one version ahead" -- whose only change is a nickname column
// on users, so no test depends on a real step existing.

func addNickname(ctx context.Context, conn *sql.Conn) error {
	_, err := conn.ExecContext(ctx, `ALTER TABLE users ADD COLUMN nickname TEXT`)
	return err
}

func specAhead(step func(ctx context.Context, conn *sql.Conn) error) schemaSpec {
	return schemaSpec{
		version: SchemaVersion + 1,
		create: func(ctx context.Context, conn *sql.Conn) error {
			if err := createCurrentSchema(ctx, conn); err != nil {
				return err
			}
			return addNickname(ctx, conn)
		},
		steps:       []upgradeStep{{from: SchemaVersion, run: ignoreEnv(step)}},
		checkBackup: checkBackup,
	}
}

// specThrough is the production schema as a binary at version would know it,
// for a test about a step before the latest: the steps after version need
// inputs (the legacy Character mapping) that test does not concern.
func specThrough(version int) schemaSpec {
	spec := productionSchema()
	spec.version = version
	return spec
}

// ignoreEnv adapts a test step that needs nothing from the opener.
func ignoreEnv(step func(ctx context.Context, conn *sql.Conn) error) func(context.Context, *sql.Conn, upgradeEnv) error {
	return func(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error { return step(ctx, conn) }
}

const aliceID = "00000000-0000-4000-8000-0000000000a1"

// currentJournalWithRow builds a journal at SchemaVersion holding one Account.
func currentJournalWithRow(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "journal.db")
	j, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.db.Exec(`INSERT INTO users (user_id, email, email_key, display_name, status, role, email_verified_at_ms, created_at_ms, updated_at_ms)
		VALUES (?, 'a@example.com', 'a@example.com', 'Alice', 'active', 'user', 1, 1, 1)`, aliceID); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// lockedBuffer collects the upgrade notice from concurrent openers.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func captureNotice(t *testing.T) *lockedBuffer {
	t.Helper()
	buf := &lockedBuffer{}
	prev := upgradeNotice
	upgradeNotice = buf
	t.Cleanup(func() { upgradeNotice = prev })
	return buf
}

func fixedClock(t *testing.T) {
	t.Helper()
	prev := upgradeClock
	upgradeClock = func() time.Time { return time.Date(2026, 10, 3, 12, 30, 45, 0, time.UTC) }
	t.Cleanup(func() { upgradeClock = prev })
}

func backupsOf(t *testing.T, journalPath string) []string {
	t.Helper()
	matches, err := filepath.Glob(journalPath + ".v*-pre-v*")
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

func userVersion(t *testing.T, path string) int {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var v int
	if err := db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func columnNames(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	rows, err := db.Query("SELECT name FROM pragma_table_info(?)", table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

func TestOpenAtCurrentVersionWritesNoBackupAndPrintsNothing(t *testing.T) {
	notice := captureNotice(t)
	path := currentJournalWithRow(t)
	for range 2 {
		j, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := j.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if got := backupsOf(t, path); len(got) != 0 {
		t.Errorf("backups = %v, want none", got)
	}
	if notice.String() != "" {
		t.Errorf("notice = %q, want nothing", notice.String())
	}
}

func TestOpenEmptyFileCreatesTheSpecsSchemaWithoutBackup(t *testing.T) {
	notice := captureNotice(t)
	path := filepath.Join(t.TempDir(), "journal.db")
	j, err := openWith(path, specAhead(addNickname))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	if got := userVersion(t, path); got != SchemaVersion+1 {
		t.Errorf("user_version = %d, want %d", got, SchemaVersion+1)
	}
	if !slices.Contains(columnNames(t, j.db.DB, "users"), "nickname") {
		t.Error("fresh journal lacks the spec's schema")
	}
	if len(backupsOf(t, path)) != 0 || notice.String() != "" {
		t.Errorf("fresh create wrote a backup %v or notice %q", backupsOf(t, path), notice.String())
	}
}

func TestOpenOlderJournalBacksUpThenUpgrades(t *testing.T) {
	notice := captureNotice(t)
	fixedClock(t)
	path := currentJournalWithRow(t)

	j, err := openWith(path, specAhead(addNickname))
	if err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	defer j.Close()

	wantBackup := fmt.Sprintf("%s.v%d-pre-v%d-20261003T123045Z", path, SchemaVersion, SchemaVersion+1)
	if got := backupsOf(t, path); !slices.Equal(got, []string{wantBackup}) {
		t.Fatalf("backups = %v, want [%s]", got, wantBackup)
	}
	if err := checkBackup(wantBackup, SchemaVersion); err != nil {
		t.Errorf("backup fails its own check: %v", err)
	}
	if info, err := os.Stat(wantBackup); err != nil || info.Mode().Perm() != journalFileMode {
		t.Errorf("backup mode = %v (%v), want %v: it holds password hashes", info.Mode().Perm(), err, journalFileMode)
	}
	bdb, err := sql.Open("sqlite", wantBackup)
	if err != nil {
		t.Fatal(err)
	}
	defer bdb.Close()
	if slices.Contains(columnNames(t, bdb, "users"), "nickname") {
		t.Error("backup already carries the upgrade")
	}

	if got := userVersion(t, path); got != SchemaVersion+1 {
		t.Errorf("user_version = %d, want %d", got, SchemaVersion+1)
	}
	if !slices.Contains(columnNames(t, j.db.DB, "users"), "nickname") {
		t.Error("step did not run")
	}
	var name string
	if err := j.db.QueryRow(`SELECT display_name FROM users WHERE user_id = ?`, aliceID).Scan(&name); err != nil || name != "Alice" {
		t.Errorf("existing row = %q, %v", name, err)
	}
	want := fmt.Sprintf("journal: upgraded %s from schema version %d to %d (backup: %s)\n", path, SchemaVersion, SchemaVersion+1, wantBackup)
	if notice.String() != want {
		t.Errorf("notice = %q, want %q", notice.String(), want)
	}
	// An upgraded journal is a no-op to open again.
	j2, err := openWith(path, specAhead(addNickname))
	if err != nil {
		t.Fatal(err)
	}
	j2.Close()
	if n := len(backupsOf(t, path)); n != 1 {
		t.Errorf("reopening wrote another backup: %d backups", n)
	}
	if notice.String() != want {
		t.Errorf("reopening printed again: %q", notice.String())
	}
}

func TestFailingStepLeavesJournalUntouchedAndKeepsBackup(t *testing.T) {
	notice := captureNotice(t)
	fixedClock(t)
	path := currentJournalWithRow(t)
	before := readFile(t, path)

	boom := errors.New("boom")
	_, err := openWith(path, specAhead(func(ctx context.Context, conn *sql.Conn) error {
		// Change something first, so a rollback has work to do.
		if err := addNickname(ctx, conn); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `UPDATE users SET display_name = 'changed'`); err != nil {
			return err
		}
		return boom
	}))
	if !errors.Is(err, boom) {
		t.Fatalf("Open = %v, want the step's error", err)
	}
	if !bytes.Equal(before, readFile(t, path)) {
		t.Error("failed upgrade changed the journal file")
	}
	if got := backupsOf(t, path); len(got) != 1 {
		t.Errorf("backups = %v, want the one taken before the step", got)
	}
	if notice.String() != "" {
		t.Errorf("notice = %q, want none for a failed upgrade", notice.String())
	}
}

func TestFailedBackupCheckAbortsBeforeAnyStep(t *testing.T) {
	captureNotice(t)
	path := currentJournalWithRow(t)
	before := readFile(t, path)

	ran := false
	spec := specAhead(func(context.Context, *sql.Conn) error { ran = true; return nil })
	spec.checkBackup = func(string, int) error { return errors.New("quick_check: corrupt") }
	_, err := openWith(path, spec)
	if err == nil || !strings.Contains(err.Error(), "corrupt") {
		t.Fatalf("Open = %v, want the backup check's failure", err)
	}
	if ran {
		t.Error("a step ran after the backup failed its check")
	}
	if !bytes.Equal(before, readFile(t, path)) {
		t.Error("journal changed")
	}
}

func TestCheckBackupRejectsWrongVersionAndCorruption(t *testing.T) {
	path := currentJournalWithRow(t)
	if err := checkBackup(path, SchemaVersion+5); err == nil || !strings.Contains(err.Error(), "user_version") {
		t.Errorf("wrong version accepted: %v", err)
	}
	bad := filepath.Join(t.TempDir(), "bad.db")
	if err := os.WriteFile(bad, bytes.Repeat([]byte("not a database"), 400), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkBackup(bad, SchemaVersion); err == nil {
		t.Error("corrupt file accepted")
	}
}

func TestNewerAndUnversionedJournalsAreRefusedUnchanged(t *testing.T) {
	for name, prepare := range map[string]func(t *testing.T, path string){
		"newer": func(t *testing.T, path string) {
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", SchemaVersion+1)); err != nil {
				t.Fatal(err)
			}
		},
		"unversioned and non-empty": func(t *testing.T, path string) {
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(`CREATE TABLE stray (x INTEGER)`); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			notice := captureNotice(t)
			path := filepath.Join(t.TempDir(), "journal.db")
			prepare(t, path)
			before := readFile(t, path)
			_, err := Open(path)
			var versionErr *SchemaVersionError
			if !errors.As(err, &versionErr) {
				t.Fatalf("Open = %v, want *SchemaVersionError", err)
			}
			if !bytes.Equal(before, readFile(t, path)) {
				t.Error("refused Open changed the file")
			}
			if len(backupsOf(t, path)) != 0 || notice.String() != "" {
				t.Error("a refused journal produced a backup or notice")
			}
		})
	}
}

func TestOlderJournalWithNoStepPathIsRefusedUnchanged(t *testing.T) {
	notice := captureNotice(t)
	path := currentJournalWithRow(t)
	before := readFile(t, path)
	// Two ahead, with a step only for the second hop: the first has no step.
	spec := specAhead(addNickname)
	spec.version = SchemaVersion + 2
	spec.steps = []upgradeStep{{from: SchemaVersion + 1, run: ignoreEnv(addNickname)}}
	_, err := openWith(path, spec)
	var versionErr *SchemaVersionError
	if !errors.As(err, &versionErr) || versionErr.StoredVersion != SchemaVersion {
		t.Fatalf("Open = %v, want a refusal naming version %d", err, SchemaVersion)
	}
	if !bytes.Equal(before, readFile(t, path)) || len(backupsOf(t, path)) != 0 || notice.String() != "" {
		t.Error("refusal wrote something")
	}
}

func TestConcurrentOpensOfAnOlderJournalUpgradeItOnce(t *testing.T) {
	notice := captureNotice(t)
	path := currentJournalWithRow(t)

	var runs atomic.Int32
	spec := specAhead(func(ctx context.Context, conn *sql.Conn) error {
		runs.Add(1)
		return addNickname(ctx, conn)
	})

	const openers = 8
	var start, done sync.WaitGroup
	start.Add(1)
	errs := make([]error, openers)
	for i := range openers {
		done.Add(1)
		go func() {
			defer done.Done()
			start.Wait()
			j, err := openWith(path, spec)
			if err == nil {
				err = j.Close()
			}
			errs[i] = err
		}()
	}
	start.Done()
	done.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("opener %d: %v", i, err)
		}
	}
	if got := runs.Load(); got != 1 {
		t.Errorf("step ran %d times, want exactly once", got)
	}
	if got := userVersion(t, path); got != SchemaVersion+1 {
		t.Errorf("user_version = %d, want %d", got, SchemaVersion+1)
	}
	if lines := strings.Count(notice.String(), "\n"); lines != 1 {
		t.Errorf("notice lines = %d (%q), want exactly one", lines, notice.String())
	}
	for _, b := range backupsOf(t, path) {
		if err := checkBackup(b, SchemaVersion); err != nil {
			t.Errorf("backup %s: %v", b, err)
		}
	}
}

func TestUpgradeStepsAreOrdered(t *testing.T) {
	prev := 0
	for _, s := range upgradeSteps {
		if s.from <= prev || s.from >= SchemaVersion || s.run == nil {
			t.Errorf("upgradeSteps entry from=%d is out of order (after %d), not below SchemaVersion %d, or has no function", s.from, prev, SchemaVersion)
		}
		prev = s.from
	}
}

// -- the previous-golden upgrade test --------------------------------------

// upgradeFixtures seed representative rows into a journal built from the
// golden file of the version they are keyed by. A new step's author adds one
// for the version it upgrades from; a fixture for a version the live journal
// has passed may be deleted with its step.
var upgradeFixtures = map[int]func(t *testing.T, db *sql.DB){
	13: seedV13Rows,
	14: seedBaseRows,
	15: seedV15Rows,
	16: seedV16Rows,
	17: seedV17Rows,
	18: seedV18Rows,
	19: seedV19Rows,
	20: seedV18Rows,
	21: seedV21Rows,
	22: seedV22Rows,
	23: seedV23Rows,
	24: seedV24Rows,
	25: seedV25Rows,
	26: seedV26Rows,
	27: seedV27Rows,
	28: seedV28Rows,
	29: seedV29Rows,
	30: seedV30Rows,
	31: seedV31Rows,
	32: seedV32Rows,
	33: seedV33Rows,
	34: seedV34Rows,
	35: seedV35Rows,
	36: seedV36Rows,
	37: seedV37Rows,
	38: seedV38Rows,
	39: seedV38Rows,
	40: seedV38Rows,
	41: seedV38Rows,
	42: seedV38Rows,
	43: seedV38Rows,
	44: seedV38Rows,
	45: seedV38Rows,
	46: seedV38Rows,
	47: seedV38Rows,
	48: seedV38Rows,
	49: seedV38Rows,
	50: seedV38Rows,
	51: seedV38Rows,
	52: seedV38Rows,
	53: seedV53Rows,
	54: seedV53Rows,
	55: seedV53Rows,
	56: seedV53Rows,
	57: seedV57Rows,
	58: seedV57Rows,
	59: seedV57Rows,
}

func seedV57Rows(t *testing.T, db *sql.DB) {
	t.Helper()
	seedV53Rows(t, db)
	if _, err := db.Exec(`UPDATE recommendations SET served_assignment_id='a1' WHERE request_key='key-1'`); err != nil {
		t.Fatal(err)
	}
}

func seedV53Rows(t *testing.T, db *sql.DB) {
	t.Helper()
	seedV38Rows(t, db)
	if _, err := db.Exec(`INSERT INTO billing_contexts(handle_digest,characters,interval,expires_at_ms)
		VALUES(zeroblob(32),3,'annual',1800000)`); err != nil {
		t.Fatal(err)
	}
}

// seedV13Rows is the base rows plus an adopted Offer, which v13 could store
// without establishing progress and v14 may not.
func seedV13Rows(t *testing.T, db *sql.DB) {
	t.Helper()
	seedBaseRows(t, db)
	if _, err := db.Exec(`INSERT INTO ge_offers (user_id, uuid, device_id, item_id, item_name, is_buy, price, qty_filled, qty_total, slot, state, imported_at_ms, spent, origin)
		VALUES ('u1', 'offer-adopted', 'd1', 561, 'Nature rune', 1, 100, 20, 50, 3, 'BUYING', 14, 2000, 'adopted')`); err != nil {
		t.Fatalf("seed adopted offer: %v", err)
	}
}

// seedV15Rows is the base rows plus what the runs-to-recommendations rename
// (v15 to v16) must carry across: a second run with an idempotency key and a
// saved response, a second Suggestion, and a Decision linked to an Offer.
func seedV15Rows(t *testing.T, db *sql.DB) {
	t.Helper()
	seedBaseRows(t, db)
	for _, stmt := range []string{
		`INSERT INTO runs (user_id, created_at_ms, score_generated_at_ms, source, git_sha, semantics, config_json, request_key, request_hash, response_json, preferences_version)
			VALUES ('u1', 20, 19, 'recommendation', 'def', 6, '{"a":1}', 'key-1', 'hash-1', '{"items":[]}', 1)`,
		`INSERT INTO suggestions (user_id, run_id, item_id, name, buy_price, sell_price, qty, net_unit, e_profit, p_buy, p_sell, q, horizon_hours)
			VALUES ('u1', 2, 561, 'Nature rune', 101, 121, 40, 17.5, 700.0, 0.4, 0.6, 1.0, 1)`,
		`INSERT INTO decisions (user_id, device_id, decided_at_ms, run_id, item_id, action, buy, sell, qty, net_unit, offer_uuid, decision_id)
			VALUES ('u1', 'd1', 21, 2, 561, 'accept', 101, 121, 40, 17.5, 'offer-1', 'dec-1')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
}

// seedBaseRows seeds rows valid under v13, v14 and v15.
func seedBaseRows(t *testing.T, db *sql.DB) {
	t.Helper()
	seedRowsNamed(t, db, "runs", "run_id")
}

// seedV16Rows is the same rows under the names v16 gave the run table and its
// identity column.
func seedV16Rows(t *testing.T, db *sql.DB) {
	t.Helper()
	seedRowsNamed(t, db, "recommendations", "recommendation_id")
}

// seedV17Rows is the v16 rows plus a Plugin session with an access digest
// and one consumed and one live refresh digest.
func seedV17Rows(t *testing.T, db *sql.DB) {
	t.Helper()
	seedV16Rows(t, db)
	seedPluginSessionRows(t, db)
}

// seedPluginSessionRows seeds, for the Account and device seedIdentityRows
// creates, a Plugin session with an access digest and one consumed and one
// live refresh digest. It is valid from v17 on.
func seedPluginSessionRows(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, stmt := range []string{
		`INSERT INTO plugin_sessions (session_id, user_id, device_id, scope, created_at_ms, expires_at_ms)
			VALUES ('s1', 'u1', 'd1', 'trades:read', 30, 31)`,
		`INSERT INTO plugin_access_tokens (token_hash, user_id, session_id, created_at_ms, expires_at_ms)
			VALUES ('a1', 'u1', 's1', 30, 31)`,
		`INSERT INTO plugin_refresh_tokens (token_hash, user_id, session_id, created_at_ms, consumed_at_ms, consumed_request_hash)
			VALUES ('r1', 'u1', 's1', 30, 31, 'q1'), ('r2', 'u1', 's1', 31, NULL, NULL)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
}

// seedV18Rows is the v17 rows plus the encrypted recovery result of the
// rotation that consumed r1 and issued r2.
func seedV18Rows(t *testing.T, db *sql.DB) {
	t.Helper()
	seedV17Rows(t, db)
	if _, err := db.Exec(`INSERT INTO plugin_refresh_recoveries
		(consumed_hash, user_id, session_id, successor_hash, access_expires_at_ms, created_at_ms, expires_at_ms, key_version, key_check, ciphertext)
		VALUES ('r1', 'u1', 's1', 'r2', 31, 31, 32, 1, 'check', x'00')`); err != nil {
		t.Fatalf("seed plugin refresh recovery: %v", err)
	}
}

func seedV19Rows(t *testing.T, db *sql.DB) {
	t.Helper()
	seedV18Rows(t, db)
	if _, err := db.Exec(`UPDATE plugin_sessions SET client_id = 'flip-runelite-persistent' WHERE session_id = 's1'`); err != nil {
		t.Fatalf("seed persistent Plugin capability: %v", err)
	}
}

// seedV21Rows is an Account with Plugin credentials and a linked Character
// that is the Primary character and holds the Account's free slot, and no
// trading records: the upgrade to v22 needs a legacy mapping for any, which
// upgrade_v22_test.go supplies for its own populated journal.
func seedV21Rows(t *testing.T, db *sql.DB) {
	t.Helper()
	seedIdentityRows(t, db)
	seedPluginSessionRows(t, db)
	if _, err := db.Exec(`INSERT INTO plugin_refresh_recoveries
		(consumed_hash, user_id, session_id, successor_hash, access_expires_at_ms, created_at_ms, expires_at_ms, key_version, key_check, ciphertext)
		VALUES ('r1', 'u1', 's1', 'r2', 31, 31, 32, 1, 'check', x'00')`); err != nil {
		t.Fatalf("seed plugin refresh recovery: %v", err)
	}
	seedCharacterRows(t, db)
}

// seedV22Rows is the v21 rows plus a trading record of every kind under the
// linked Character.
func seedV22Rows(t *testing.T, db *sql.DB) {
	t.Helper()
	seedV21Rows(t, db)
	for _, stmt := range []string{
		`INSERT INTO recommendations (user_id, character_id, created_at_ms, source, git_sha, semantics, config_json, request_key, request_hash, response_json)
			VALUES ('u1', 'c1', 10, 'recommendation', 'abc', 6, '{}', 'key-1', 'hash-1', '{"items":[]}')`,
		`INSERT INTO suggestions (user_id, character_id, recommendation_id, item_id, name, buy_price, sell_price, qty, net_unit, e_profit, p_buy, p_sell, q, horizon_hours)
			VALUES ('u1', 'c1', 1, 561, 'Nature rune', 100, 120, 50, 18.5, 925.0, 0.5, 0.5, 1.0, 4)`,
		`INSERT INTO ge_offers (user_id, character_id, uuid, device_id, item_id, item_name, is_buy, price, qty_filled, qty_total, slot, state, imported_at_ms, spent)
			VALUES ('u1', 'c1', 'offer-1', 'd1', 561, 'Nature rune', 1, 100, 10, 50, 2, 'BUYING', 11, 1000)`,
		`INSERT INTO ge_offer_observations (user_id, character_id, event_id, device_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, spent, state, kind, received_at_ms)
			VALUES ('u1', 'c1', 'ev-1', 'd1', 'offer-1', 0, 12, 10, 1000, 'BUYING', 'posted', 13)`,
		`INSERT INTO decisions (user_id, character_id, device_id, decided_at_ms, recommendation_id, item_id, action, buy, sell, qty, net_unit, offer_uuid, decision_id)
			VALUES ('u1', 'c1', 'd1', 21, 1, 561, 'accept', 100, 120, 40, 18.5, 'offer-1', 'dec-1')`,
		`INSERT INTO flip_overrides (user_id, character_id, uuid, override, updated_at_ms) VALUES ('u1', 'c1', 'offer-1', 'not_flip', 22)`,
		`INSERT INTO notified_fills (user_id, character_id, uuid, notified_at_ms) VALUES ('u1', 'c1', 'offer-1', 23)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
}

// seedV23Rows adds a pending and a confirmed Character connection.
func seedV23Rows(t *testing.T, db *sql.DB) {
	t.Helper()
	seedV22Rows(t, db)
	for _, stmt := range []string{
		`INSERT INTO character_connections (handle_digest, user_id, account_hash, display_name, membership, created_at_ms, expires_at_ms)
			VALUES ('digest-pending', 'u1', 43, 'Alt', 'f2p', 50, 60)`,
		`INSERT INTO character_connections (handle_digest, user_id, account_hash, display_name, membership, created_at_ms, expires_at_ms,
			confirmed_at_ms, character_id, outcome)
			VALUES ('digest-confirmed', 'u1', 42, NULL, 'unknown', 30, 40, 35, 'c1', 'inactive')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
}

// seedV24Rows adds a purchased slot in its Reassignment cooldown and a
// retired one to the v23 rows.
func seedV24Rows(t *testing.T, db *sql.DB) {
	t.Helper()
	seedV23Rows(t, db)
	for _, stmt := range []string{
		`INSERT INTO character_slots (slot_id, user_id, kind, created_at_ms, cooldown_ends_at_ms) VALUES ('slot2', 'u1', 'purchased', 40, 90)`,
		`INSERT INTO character_slots (slot_id, user_id, kind, created_at_ms, retired_at_ms) VALUES ('slot3', 'u1', 'purchased', 40, 60)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
}

// seedV25Rows adds a Usage window with one idea acted on through the v22
// buy Offer to the v24 rows.
func seedV25Rows(t *testing.T, db *sql.DB) {
	t.Helper()
	seedV24Rows(t, db)
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	end := 86400005
	if version >= 58 {
		end = 604800005
	}
	if _, err := db.Exec(`INSERT INTO usage_windows (user_id, opened_at_ms, ends_at_ms) VALUES ('u1', 5, ?)`, end); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`INSERT INTO usage_ideas (user_id, window_opened_at_ms, character_id, item_id, first_served_at_ms, last_served_at_ms)
			VALUES ('u1', 5, 'c1', 561, 10, 10)`,
		`INSERT INTO usage_uses (user_id, window_opened_at_ms, character_id, item_id, recorded_at_ms) VALUES ('u1', 5, 'c1', 561, 11)`,
		`INSERT INTO usage_allocated_buys (user_id, character_id, offer_uuid, window_opened_at_ms, item_id, allocated_at_ms)
			VALUES ('u1', 'c1', 'offer-1', 5, 561, 11)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
}

func seedV26Rows(t *testing.T, db *sql.DB) {
	t.Helper()
	seedV25Rows(t, db)
	for _, stmt := range []string{
		`INSERT INTO billing_accounts(user_id,customer_id,subscription_id,subscription_status,interval,capacity,period_end_ms) VALUES('u1','cus_1','sub_1','active','monthly',1,100)`,
		`INSERT INTO billing_purchases(purchase_id,user_id,mutation_key,characters,interval,target_character_id,session_id,checkout_url,status,created_at_ms) VALUES('p1','u1','key-1',1,'monthly','c1','cs_1','https://checkout.example/p1','completed',50)`,
		`INSERT INTO billing_events(event_id,customer_id,applied_at_ms) VALUES('evt_1','cus_1',60)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
}

func seedV27Rows(t *testing.T, db *sql.DB) {
	t.Helper()
	seedV25Rows(t, db)
	for _, stmt := range []string{
		`INSERT INTO billing_accounts(user_id,customer_id,subscription_id,subscription_status,interval,capacity,period_end_ms,stripe_period_end_ms,stripe_invoice_created,stripe_invoice_id,stripe_stage) VALUES('u1','cus_1','sub_1','active','monthly',1,100,100,50,'in_1',2)`,
		`INSERT INTO billing_purchases(purchase_id,user_id,mutation_key,characters,interval,target_character_id,session_id,checkout_url,status,created_at_ms,checkout_origin,checkout_expires_at_ms) VALUES('p1','u1','key-1',1,'monthly','c1','cs_1','https://checkout.example/p1','completed',50,'https://example.com',2400050)`,
		`INSERT INTO billing_events(event_id,customer_id,applied_at_ms) VALUES('evt_1','cus_1',60)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
}

func seedV28Rows(t *testing.T, db *sql.DB) {
	t.Helper()
	seedV27Rows(t, db)
	if _, err := db.Exec(`INSERT INTO billing_increases(increase_id,user_id,mutation_key,characters,target_character_id,subscription_id,invoice_id,status,created_at_ms) VALUES('i1','u1','increase-key',3,'c1','sub_1','in_2','completed',70)`); err != nil {
		t.Fatal(err)
	}
}

func seedV29Rows(t *testing.T, db *sql.DB) {
	t.Helper()
	seedV28Rows(t, db)
	if _, err := db.Exec(`UPDATE billing_increases SET proration_date=1700000000 WHERE increase_id='i1'`); err != nil {
		t.Fatal(err)
	}
}

func seedV30Rows(t *testing.T, db *sql.DB) {
	t.Helper()
	seedV29Rows(t, db)
	for _, stmt := range []string{
		`UPDATE billing_accounts SET future_revision=1 WHERE user_id='u1'`,
		`INSERT INTO billing_futures(user_id,subscription_id,quantity,interval,renew,effective_at_ms) VALUES('u1','sub_1',1,'monthly',0,100)`,
		`INSERT INTO billing_future_mutations(user_id,mutation_key,revision,renew,result_revision) VALUES('u1','cancel-key',0,0,1)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
}

func seedV31Rows(t *testing.T, db *sql.DB) {
	t.Helper()
	seedV30Rows(t, db)
	for _, stmt := range []string{
		`UPDATE billing_futures SET kept_character_ids='["c1"]' WHERE user_id='u1'`,
		`INSERT INTO billing_reduction_mutations(user_id,mutation_key,revision,quantity,kept_character_ids,result_revision) VALUES('u1','reduce-key',1,1,'["c1"]',2)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
}

func seedV32Rows(t *testing.T, db *sql.DB) {
	t.Helper()
	seedV31Rows(t, db)
	if _, err := db.Exec(`UPDATE billing_reduction_mutations SET result_json='{"revision":2,"future_capacity":1}' WHERE user_id='u1'`); err != nil {
		t.Fatal(err)
	}
}

// seedCharacterRows links Character c1 to u1 as its Primary character on the
// free slot. It is valid from v21 on.
func seedCharacterRows(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, stmt := range []string{
		`INSERT INTO characters (character_id, user_id, account_hash, display_name, membership, membership_observed_at_ms, linked_at_ms)
			VALUES ('c1', 'u1', 42, 'Zezima', 'member', 40, 40)`,
		`INSERT INTO primary_characters (user_id, character_id) VALUES ('u1', 'c1')`,
		`INSERT INTO character_slots (slot_id, user_id, kind, created_at_ms) VALUES ('slot1', 'u1', 'free', 40)`,
		`INSERT INTO character_assignments (assignment_id, user_id, slot_id, character_id, assigned_at_ms)
			VALUES ('a1', 'u1', 'slot1', 'c1', 40)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
}

func TestPluginRecoveryRejectsCrossAccountTokenReferences(t *testing.T) {
	seedV17Credentials := func(t *testing.T, db *sql.DB) {
		seedIdentityRows(t, db)
		seedPluginSessionRows(t, db)
	}
	for _, path := range []string{"fresh", "upgraded from v17"} {
		t.Run(path, func(t *testing.T) {
			journalPath := filepath.Join(t.TempDir(), "journal.db")
			var j *Journal
			if path == "fresh" {
				var err error
				j, err = Open(journalPath)
				if err != nil {
					t.Fatal(err)
				}
				seedV17Credentials(t, j.db.DB)
			} else {
				_, golden := readGolden(t, 17)
				old, err := sql.Open("sqlite", journalPath+"?_foreign_keys=on")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := old.Exec(golden); err != nil {
					t.Fatal(err)
				}
				if _, err := old.Exec("PRAGMA user_version = 17"); err != nil {
					t.Fatal(err)
				}
				seedV17Credentials(t, old)
				if err := old.Close(); err != nil {
					t.Fatal(err)
				}
				j, err = Open(journalPath)
				if err != nil {
					t.Fatal(err)
				}
			}
			defer j.Close()
			for _, stmt := range []string{
				`INSERT INTO users (user_id, email, email_key, display_name, status, role, email_verified_at_ms, created_at_ms, updated_at_ms) VALUES ('u2', 'b@example.com', 'b@example.com', 'Bob', 'active', 'user', 1, 1, 1)`,
				`INSERT INTO plugin_devices (device_id, user_id, name, created_at_ms) VALUES ('d2', 'u2', 'Laptop', 2)`,
				`INSERT INTO plugin_sessions (session_id, user_id, device_id, scope, created_at_ms, expires_at_ms) VALUES ('s2', 'u2', 'd2', 'trades:read', 30, 31)`,
				`INSERT INTO plugin_refresh_tokens (token_hash, user_id, session_id, created_at_ms, consumed_at_ms, consumed_request_hash) VALUES ('c2', 'u2', 's2', 30, 31, 'q2'), ('n2', 'u2', 's2', 31, NULL, NULL)`,
			} {
				if _, err := j.db.Exec(stmt); err != nil {
					t.Fatal(err)
				}
			}
			for _, tc := range []struct{ name, consumed, successor string }{
				{"consumed token", "c2", "r2"},
				{"successor token", "r1", "n2"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					_, err := j.db.Exec(`INSERT INTO plugin_refresh_recoveries
						(consumed_hash, user_id, session_id, successor_hash, access_expires_at_ms, created_at_ms, expires_at_ms, key_version, key_check, ciphertext)
						VALUES (?, 'u1', 's1', ?, 31, 31, 32, 1, 'check', x'00')`, tc.consumed, tc.successor)
					if err == nil {
						t.Fatal("cross-Account token reference was accepted")
					}
					if !strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
						t.Fatalf("cross-Account reference failed for the wrong reason: %v", err)
					}
				})
			}
		})
	}
}

// seedIdentityRows seeds an Account u1 with a password and a Linked device
// d1. It is valid from v13 on.
func seedIdentityRows(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, stmt := range []string{
		`INSERT INTO users (user_id, email, email_key, display_name, status, role, email_verified_at_ms, created_at_ms, updated_at_ms)
			VALUES ('u1', 'a@example.com', 'a@example.com', 'Alice', 'active', 'user', 5, 1, 2)`,
		`INSERT INTO password_credentials (user_id, password_hash, changed_at_ms) VALUES ('u1', 'hash', 3)`,
		`INSERT INTO plugin_devices (device_id, user_id, name, created_at_ms) VALUES ('d1', 'u1', 'Laptop', 4)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
}

// seedRowsNamed is the identity rows plus trading records valid before v22,
// under the given name for the Recommendation table and its id column.
func seedRowsNamed(t *testing.T, db *sql.DB, table, idCol string) {
	t.Helper()
	seedIdentityRows(t, db)
	rename := strings.NewReplacer("runs", table, "run_id", idCol).Replace
	for _, stmt := range []string{
		`INSERT INTO runs (user_id, created_at_ms, source, git_sha, semantics, config_json) VALUES ('u1', 10, 'cli', 'abc', 1, '{}')`,
		`INSERT INTO suggestions (user_id, run_id, item_id, name, buy_price, sell_price, qty, net_unit, e_profit, p_buy, p_sell, q, horizon_hours)
			VALUES ('u1', 1, 561, 'Nature rune', 100, 120, 50, 18.5, 925.0, 0.5, 0.5, 1.0, 4)`,
		`INSERT INTO ge_offers (user_id, uuid, device_id, item_id, item_name, is_buy, price, qty_filled, qty_total, slot, state, imported_at_ms, spent)
			VALUES ('u1', 'offer-1', 'd1', 561, 'Nature rune', 1, 100, 10, 50, 2, 'BUYING', 11, 1000)`,
		`INSERT INTO ge_offer_observations (user_id, event_id, device_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, spent, state, kind, received_at_ms)
			VALUES ('u1', 'ev-1', 'd1', 'offer-1', 0, 12, 10, 1000, 'BUYING', 'posted', 13)`,
	} {
		if _, err := db.Exec(rename(stmt)); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
}

// rowDigest renders every row of every table, restricted to the columns the
// table had in the old schema and still has, so a step may add columns but
// not lose or rewrite what was there.
//
// renames maps an old table or column name to its new one, for a step that
// renames rather than adds: the digest still labels everything with the old
// name, so before and after compare row for row.
func rowDigest(t *testing.T, db *sql.DB, oldColumns map[string][]string, renames map[string]string) string {
	t.Helper()
	renamed := func(name string) string {
		if n, ok := renames[name]; ok {
			return n
		}
		return name
	}
	var tables []string
	for table := range oldColumns {
		tables = append(tables, table)
	}
	slices.Sort(tables)
	var b strings.Builder
	for _, table := range tables {
		have := columnNames(t, db, renamed(table))
		var quoted []string
		for _, c := range oldColumns[table] {
			if slices.Contains(have, renamed(c)) {
				quoted = append(quoted, fmt.Sprintf("quote(%q)", renamed(c)))
			}
		}
		if len(quoted) == 0 {
			continue
		}
		rows, err := db.Query(fmt.Sprintf("SELECT %s FROM %q", strings.Join(quoted, "||'|'||"), renamed(table)))
		if err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		var lines []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			lines = append(lines, line)
		}
		rows.Close()
		slices.Sort(lines)
		fmt.Fprintf(&b, "%s: %d rows\n%s\n", table, len(lines), strings.Join(lines, "\n"))
	}
	return b.String()
}

// upgradeProblems builds a journal from the golden file of spec.version-1,
// seeds representative rows, opens it with spec so the steps run, and returns
// what is wrong: a result whose structure differs from a fresh journal's, or
// rows that did not survive. Setup failures are fatal.
func upgradeProblems(t *testing.T, spec schemaSpec) (problems []string) {
	t.Helper()
	captureNotice(t)
	from := spec.version - 1
	fixture, ok := upgradeFixtures[from]
	if !ok {
		t.Fatalf("no upgradeFixtures entry for version %d: add one that seeds representative rows into a journal built from %s", from, goldenPath(from))
	}
	header, golden := readGolden(t, from)
	if header != from {
		t.Fatalf("%s declares version %d, want %d", goldenPath(from), header, from)
	}

	path := filepath.Join(t.TempDir(), "journal.db")
	db, err := sql.Open("sqlite", path+"?_foreign_keys=on&_journal_mode=WAL")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(golden); err != nil {
		t.Fatalf("execute %s: %v", goldenPath(from), err)
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", from)); err != nil {
		t.Fatal(err)
	}
	fixture(t, db)
	oldColumns := map[string][]string{}
	for _, table := range tableNames(t, db) {
		oldColumns[table] = columnNames(t, db, table)
	}
	// The one rename so far is v15 to v16. A later step that
	// renames something adds its own entries here, keyed by what it upgrades from.
	var renames map[string]string
	if from == 15 {
		renames = map[string]string{"runs": "recommendations", "run_id": "recommendation_id"}
	}
	// v19 to v20 drops plugin_sessions.client_id, so the digest compares the
	// columns that remain.
	if from == 19 {
		oldColumns["plugin_sessions"] = slices.DeleteFunc(oldColumns["plugin_sessions"], func(c string) bool { return c == "client_id" })
	}
	// v46 to v47 replaces billing_increases.target_superseded with target_state.
	if from == 46 {
		oldColumns["billing_increases"] = slices.DeleteFunc(oldColumns["billing_increases"], func(c string) bool { return c == "target_superseded" })
	}
	if from == 36 {
		delete(oldColumns, "user_preferences")
		oldColumns["recommendations"] = slices.DeleteFunc(oldColumns["recommendations"], func(c string) bool { return c == "preferences_version" })
	}
	if from == 57 {
		for _, table := range []string{"usage_windows", "usage_ideas", "usage_uses", "usage_allocated_buys"} {
			delete(oldColumns, table)
		}
	}
	before := rowDigest(t, db, oldColumns, nil)
	beforeSeq := autoincrementCounters(t, db, renames)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	j, err := openWith(path, spec)
	if err != nil {
		t.Fatalf("open the v%d journal: %v", from, err)
	}
	defer j.Close()
	if got := userVersion(t, path); got != spec.version {
		problems = append(problems, fmt.Sprintf("user_version = %d, want %d", got, spec.version))
	}

	fresh, err := openWith(filepath.Join(t.TempDir(), "fresh.db"), spec)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	if got, want := schemaStructure(t, j.db.DB), schemaStructure(t, fresh.db.DB); got != want {
		problems = append(problems, "upgraded structure differs from a fresh journal's: "+firstDifference(got, want))
	}
	if afterSeq := autoincrementCounters(t, j.db.DB, nil); afterSeq != beforeSeq {
		problems = append(problems, fmt.Sprintf("AUTOINCREMENT counters changed:\nbefore: %s\nafter:  %s", beforeSeq, afterSeq))
	}
	if from == 57 && countRowsIn(t, j, "usage_windows") != 0 {
		problems = append(problems, "daily usage survived the weekly cutover")
	}
	if after := rowDigest(t, j.db.DB, oldColumns, renames); after != before {
		problems = append(problems, fmt.Sprintf("rows did not survive the upgrade:\nbefore:\n%s\nafter:\n%s", before, after))
	}
	return problems
}

// autoincrementCounters renders sqlite_sequence, so an upgrade that moves an
// AUTOINCREMENT table keeps the next identity it would have allocated. renames
// maps old table names to new ones.
func autoincrementCounters(t *testing.T, db *sql.DB, renames map[string]string) string {
	t.Helper()
	rows, err := db.Query(`SELECT name, seq FROM sqlite_sequence`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		var seq int64
		if err := rows.Scan(&name, &seq); err != nil {
			t.Fatal(err)
		}
		if n, ok := renames[name]; ok {
			name = n
		}
		out = append(out, fmt.Sprintf("%s=%d", name, seq))
	}
	slices.Sort(out)
	return strings.Join(out, ",")
}

func tableNames(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

// TestUpgradeFromPreviousGolden is the proof of the latest real step. It skips
// while upgradeSteps is empty, so it costs nothing until the first step exists.
func TestUpgradeFromPreviousGolden(t *testing.T) {
	if len(upgradeSteps) == 0 {
		t.Skip("no upgrade steps yet")
	}
	for _, p := range upgradeProblems(t, productionSchema()) {
		t.Error(p)
	}
}

func TestUpgradeKeepsUnsentIncreaseForStripeCheck(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(readFile(t, goldenPath(38)))); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA user_version=38`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO users(user_id,email,email_key,display_name,status,role,email_verified_at_ms,created_at_ms,updated_at_ms) VALUES(?, 'a@example.com','a@example.com','Alice','active','user',1,1,1)`, aliceID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO billing_accounts(user_id,customer_id,subscription_id,subscription_status,interval,capacity) VALUES(?,'cus_1','sub_1','active','monthly',1)`, aliceID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO billing_increases(increase_id,user_id,mutation_key,characters,subscription_id,status,created_at_ms,proration_date) VALUES('stuck',?,'increase-key',3,'sub_1','pending',100,50)`, aliceID); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	j, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	var status string
	var date int64
	if err := j.db.QueryRow(`SELECT status,proration_date FROM billing_increases WHERE increase_id='stuck'`).Scan(&status, &date); err != nil {
		t.Fatal(err)
	}
	if status != "pending" || date != 50 {
		t.Fatalf("upgraded intent = %s, %d", status, date)
	}
	account, err := j.ForUser(auth.UserID(aliceID))
	if err != nil {
		t.Fatal(err)
	}
	if err := account.Billing().FailUnsentIncrease(t.Context(), "stuck"); err != nil {
		t.Fatal(err)
	}
	if err := j.db.QueryRow(`SELECT status FROM billing_increases WHERE increase_id='stuck'`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "failed_unsent" {
		t.Fatalf("upgraded intent status = %s", status)
	}
}

// An active Account without a verification time would pass every
// status-only gate, and the new triggers check only later writes, so the
// upgrade demotes one to pending and leaves a verified one active.
func TestUpgradeToV40DemotesAnUnverifiedActiveAccount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(readFile(t, goldenPath(39)))); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA user_version=39`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO users(user_id,email,email_key,display_name,status,role,email_verified_at_ms,created_at_ms,updated_at_ms) VALUES
		('verified','v@example.com','v@example.com','V','active','user',5,1,1),
		('unverified','u@example.com','u@example.com','U','active','user',NULL,1,1),
		('disabled','d@example.com','d@example.com','D','disabled','user',NULL,1,1)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	j, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	for user, want := range map[string]string{"verified": "active", "unverified": "pending", "disabled": "disabled"} {
		var status string
		if err := j.db.QueryRow(`SELECT status FROM users WHERE user_id = ?`, user).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if status != want {
			t.Errorf("%s status = %s, want %s", user, status, want)
		}
	}
	if _, err := j.db.Exec(`UPDATE users SET email_verified_at_ms = NULL WHERE user_id = 'verified'`); err == nil {
		t.Fatal("upgraded journal let an active Account lose its verification")
	}
}

// An empty state was the open state of a record with no "st" key. The new
// triggers check only later writes, so the upgrade gives each such Offer the
// open state of its side, which every reader already treated it as, and
// leaves known states alone.
func TestUpgradeToV41GivesAnEmptyStateOfferItsOpenState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		string(readFile(t, goldenPath(40))),
		`PRAGMA user_version=40`,
		`INSERT INTO users(user_id,email,email_key,display_name,status,role,email_verified_at_ms,created_at_ms,updated_at_ms)
			VALUES('u1','a@example.com','a@example.com','A','active','user',1,1,1)`,
		`INSERT INTO characters (character_id, user_id, account_hash, membership, linked_at_ms) VALUES ('c1', 'u1', 7, 'unknown', 1)`,
		`INSERT INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price, qty_filled, qty_total, state, imported_at_ms, departed) VALUES
			('u1', 'c1', 'stateless-buy', 561, 'Nature rune', 1, 100, 3, 10, '', 1, 0),
			('u1', 'c1', 'stateless-sell', 561, 'Nature rune', 0, 200, 0, 10, '', 1, 1),
			('u1', 'c1', 'bought', 561, 'Nature rune', 1, 100, 10, 10, 'BOUGHT', 1, 1)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	j, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	for uuid, want := range map[string]struct {
		state    string
		departed bool
	}{
		"stateless-buy":  {"BUYING", false},
		"stateless-sell": {"SELLING", true},
		"bought":         {"BOUGHT", true},
	} {
		var state string
		var departed bool
		if err := j.db.QueryRow(`SELECT state, departed FROM ge_offers WHERE uuid = ?`, uuid).Scan(&state, &departed); err != nil {
			t.Fatal(err)
		}
		if state != want.state || departed != want.departed {
			t.Errorf("%s = %s departed=%v, want %s departed=%v", uuid, state, departed, want.state, want.departed)
		}
	}
	if _, err := j.db.Exec(`UPDATE ge_offers SET state = '' WHERE uuid = 'stateless-buy'`); err == nil {
		t.Fatal("upgraded journal let an Offer take the empty state")
	}
}

// Any other unknown state, or a fill above the total, has no faithful repair,
// so the upgrade refuses it and leaves the journal at v40.
func TestUpgradeToV41RefusesAnOfferItCannotRepair(t *testing.T) {
	for name, row := range map[string]string{
		"unknown state":      `('u1', 'c1', 'o1', 561, 'Nature rune', 1, 100, 10, 10, 'COMPLETED', 1)`,
		"filled above total": `('u1', 'c1', 'o1', 561, 'Nature rune', 1, 100, 11, 10, 'BOUGHT', 1)`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "journal.db")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			for _, stmt := range []string{
				string(readFile(t, goldenPath(40))),
				`PRAGMA user_version=40`,
				`INSERT INTO users(user_id,email,email_key,display_name,status,role,email_verified_at_ms,created_at_ms,updated_at_ms)
					VALUES('u1','a@example.com','a@example.com','A','active','user',1,1,1)`,
				`INSERT INTO characters (character_id, user_id, account_hash, membership, linked_at_ms) VALUES ('c1', 'u1', 7, 'unknown', 1)`,
				`INSERT INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price, qty_filled, qty_total, state, imported_at_ms) VALUES ` + row,
			} {
				if _, err := db.Exec(stmt); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			if j, err := Open(path); err == nil {
				j.Close()
				t.Fatal("Open upgraded a journal holding an Offer the new triggers refuse")
			}
			if got := userVersion(t, path); got != 40 {
				t.Fatalf("user_version = %d, want 40", got)
			}
		})
	}
}

// TestUpgradeCheckAgainstAnInjectedStep keeps the checker above honest while
// no real step exists: it must pass for a correct step and fail for one that
// leaves the structure different from a fresh journal or loses rows.
func TestUpgradeCheckAgainstAnInjectedStep(t *testing.T) {
	t.Run("correct step passes", func(t *testing.T) {
		for _, p := range upgradeProblems(t, specAhead(addNickname)) {
			t.Error(p)
		}
	})
	for name, step := range map[string]func(ctx context.Context, conn *sql.Conn) error{
		"step that adds the wrong column": func(ctx context.Context, conn *sql.Conn) error {
			_, err := conn.ExecContext(ctx, `ALTER TABLE users ADD COLUMN handle TEXT`)
			return err
		},
		"step that loses rows": func(ctx context.Context, conn *sql.Conn) error {
			if err := addNickname(ctx, conn); err != nil {
				return err
			}
			_, err := conn.ExecContext(ctx, `DELETE FROM suggestions`)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			if len(upgradeProblems(t, specAhead(step))) == 0 {
				t.Error("the upgrade check accepted a wrong step")
			}
		})
	}
}

func TestFailedUpgradeErrorNamesTheBackup(t *testing.T) {
	captureNotice(t)
	fixedClock(t)
	path := currentJournalWithRow(t)
	_, err := openWith(path, specAhead(func(context.Context, *sql.Conn) error { return errors.New("boom") }))
	if err == nil || !strings.Contains(err.Error(), backupsOf(t, path)[0]) {
		t.Fatalf("error = %v, want it to name the backup", err)
	}
}

// TestBackupOfAJournalUpgradedMeanwhileIsDiscardedNotAnError covers an opener
// that inspected an old journal, then lost the race: by the time its VACUUM
// INTO ran, another process had already upgraded it. That opener must carry
// on (the journal is current), not fail on a "wrong version" backup.
func TestBackupOfAJournalUpgradedMeanwhileIsDiscardedNotAnError(t *testing.T) {
	captureNotice(t)
	spec := specAhead(addNickname)
	path := filepath.Join(t.TempDir(), "journal.db")
	j, err := openWith(path, spec) // already one version ahead
	if err != nil {
		t.Fatal(err)
	}
	j.Close()

	got, err := backupJournal(path, SchemaVersion, spec)
	if err != nil || got != "" {
		t.Fatalf("backupJournal = %q, %v; want no backup and no error", got, err)
	}
	if left := backupsOf(t, path); len(left) != 0 {
		t.Errorf("a backup of the upgraded journal was left behind: %v", left)
	}
}

// A step may rebuild a parent table the documented way (create new, copy, drop
// old, rename). That must not cascade-delete the children, which it would if
// foreign keys were enforced while the old table is dropped.
func TestStepMayRebuildAParentTableWithoutCascadingToChildren(t *testing.T) {
	captureNotice(t)
	path := currentJournalWithRow(t)
	j, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.db.Exec(`INSERT INTO password_credentials (user_id, password_hash, changed_at_ms) VALUES (?, 'hash', 1)`, aliceID); err != nil {
		t.Fatal(err)
	}
	j.Close()

	rebuildUsers := func(ctx context.Context, conn *sql.Conn) error {
		for _, stmt := range []string{
			`CREATE TABLE users_new (
				user_id TEXT NOT NULL PRIMARY KEY, email TEXT NOT NULL, email_key TEXT NOT NULL UNIQUE,
				display_name TEXT NOT NULL,
				status TEXT NOT NULL CHECK (status IN ('pending', 'active', 'deactivated', 'disabled')),
				role TEXT NOT NULL CHECK (role IN ('user', 'admin')),
				email_verified_at_ms INTEGER, created_at_ms INTEGER NOT NULL, updated_at_ms INTEGER NOT NULL,
				live_mode INTEGER NOT NULL DEFAULT 1 CHECK (live_mode IN (0, 1)))`,
			`INSERT INTO users_new SELECT * FROM users`,
			`DROP TABLE users`,
			`ALTER TABLE users_new RENAME TO users`,
		} {
			if _, err := conn.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
		return nil
	}
	j, err = openWith(path, specAhead(rebuildUsers))
	if err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	defer j.Close()
	var n int
	if err := j.db.QueryRow(`SELECT count(*) FROM password_credentials`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("password_credentials rows after parent rebuild = %d (%v), want 1", n, err)
	}
	// Foreign keys are back on for the pooled connection afterwards.
	if _, err := j.db.Exec(`INSERT INTO password_credentials (user_id, password_hash, changed_at_ms) VALUES ('nobody', 'h', 1)`); err == nil {
		t.Error("foreign keys were left off after the upgrade")
	}
}

func TestUpgradeThatLeavesAnOrphanRollsBack(t *testing.T) {
	captureNotice(t)
	path := currentJournalWithRow(t)
	before := readFile(t, path)
	_, err := openWith(path, specAhead(func(ctx context.Context, conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, `INSERT INTO password_credentials (user_id, password_hash, changed_at_ms) VALUES ('nobody', 'h', 1)`)
		return err
	}))
	if err == nil || !strings.Contains(err.Error(), "foreign key violation") {
		t.Fatalf("Open = %v, want a foreign key violation", err)
	}
	if !bytes.Equal(before, readFile(t, path)) {
		t.Error("a rolled-back upgrade changed the journal")
	}
}

// A violation already in the journal before the upgrade (a journal once
// written with foreign keys off) must not block it; only ones the steps add do.
func TestPreexistingForeignKeyViolationDoesNotBlockUpgrade(t *testing.T) {
	captureNotice(t)
	path := currentJournalWithRow(t)
	raw, err := sql.Open("sqlite", path) // foreign keys default off here
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO password_credentials (user_id, password_hash, changed_at_ms) VALUES ('orphan', 'h', 1)`); err != nil {
		t.Fatal(err)
	}
	raw.Close()

	j, err := openWith(path, specAhead(addNickname))
	if err != nil {
		t.Fatalf("a pre-existing orphan blocked the upgrade: %v", err)
	}
	j.Close()
	if got := userVersion(t, path); got != SchemaVersion+1 {
		t.Errorf("user_version = %d, want %d", got, SchemaVersion+1)
	}
}

// A violation added next to a pre-existing one (the key is table and parent, not
// rowid, which WITHOUT ROWID tables lack) must still be seen.
func TestUpgradeThatAddsAnOrphanInAWithoutRowidTableRollsBack(t *testing.T) {
	captureNotice(t)
	path := currentJournalWithRow(t)
	insert := func(db *sql.DB, uuid string) {
		t.Helper()
		if _, err := db.Exec(`INSERT INTO ge_offer_observations (user_id, character_id, event_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, state, kind, received_at_ms)
			VALUES (?, 'c1', ?, ?, 0, 1, 1, 'BUYING', 'posted', 1)`, aliceID, "ev-"+uuid, uuid); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	insert(raw, "missing-1") // pre-existing orphan: its Offer parent does not exist
	raw.Close()

	_, err = openWith(path, specAhead(func(ctx context.Context, conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, `INSERT INTO ge_offer_observations (user_id, character_id, event_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, state, kind, received_at_ms)
			VALUES (?, 'c1', 'ev-missing-2', 'missing-2', 0, 1, 1, 'BUYING', 'posted', 1)`, aliceID)
		return err
	}))
	if err == nil || !strings.Contains(err.Error(), "foreign key violation") {
		t.Fatalf("Open = %v, want a foreign key violation", err)
	}
}

// TestUpgradeV13ToV14BackfillsAdoptedOffersAndEnforcesTheNewChecks proves what
// the structure and row-survival comparison cannot see: the rebuilt table's
// CHECKs and write-once trigger are live, adopted Offers got their establishing
// progress, and the rebuild neither cascaded into observations nor lost the
// indexes and triggers.
func TestUpgradeV13ToV14BackfillsAdoptedOffersAndEnforcesTheNewChecks(t *testing.T) {
	captureNotice(t)
	_, golden := readGolden(t, 13)
	path := filepath.Join(t.TempDir(), "journal.db")
	db, err := sql.Open("sqlite", path+"?_foreign_keys=on&_journal_mode=WAL")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(golden); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA user_version = 13"); err != nil {
		t.Fatal(err)
	}
	seedV13Rows(t, db)
	db.Close()

	j, err := openWith(path, specThrough(21))
	if err != nil {
		t.Fatalf("upgrade v13 journal: %v", err)
	}
	defer j.Close()

	var state string
	var qty int
	if err := j.db.QueryRow(`SELECT first_state, first_qty_filled FROM ge_offers WHERE uuid = 'offer-adopted'`).Scan(&state, &qty); err != nil || state != "BUYING" || qty != 20 {
		t.Errorf("adopted offer first progress = %q, %d (%v), want its current BUYING, 20", state, qty, err)
	}
	var nulls int
	if err := j.db.QueryRow(`SELECT count(*) FROM ge_offers WHERE uuid = 'offer-1' AND first_state IS NULL AND first_qty_filled IS NULL`).Scan(&nulls); err != nil || nulls != 1 {
		t.Errorf("non-adopted offer was given first progress (%d, %v)", nulls, err)
	}
	var obs int
	if err := j.db.QueryRow(`SELECT count(*) FROM ge_offer_observations`).Scan(&obs); err != nil || obs != 1 {
		t.Errorf("observations after rebuilding their parent = %d (%v), want 1", obs, err)
	}
	if _, err := j.db.Exec(`INSERT INTO ge_offers (user_id, uuid, item_id, item_name, is_buy, price, qty_filled, qty_total, state, imported_at_ms, origin)
		VALUES ('u1', 'bad-adopted', 561, 'Nature rune', 1, 100, 0, 10, 'BUYING', 1, 'adopted')`); err == nil {
		t.Error("an adopted offer without first progress was accepted: the table CHECK was lost")
	}
	if _, err := j.db.Exec(`UPDATE ge_offers SET first_qty_filled = 99 WHERE uuid = 'offer-adopted'`); err == nil || !strings.Contains(err.Error(), "first_progress is set once") {
		t.Errorf("rewriting first progress = %v, want the write-once trigger", err)
	}
	if _, err := j.db.Exec(`UPDATE ge_offers SET origin = 'posted' WHERE uuid = 'offer-1'`); err == nil || !strings.Contains(err.Error(), "origin is immutable") {
		t.Errorf("changing origin = %v, want the immutability trigger", err)
	}
}

func seedV33Rows(t *testing.T, db *sql.DB) {
	t.Helper()
	seedV32Rows(t, db)
	if _, err := db.Exec(`INSERT INTO billing_interval_mutations(user_id,mutation_key,revision,interval,result_revision) VALUES('u1','interval-key',2,'annual',3)`); err != nil {
		t.Fatal(err)
	}
}

func seedV34Rows(t *testing.T, db *sql.DB) {
	t.Helper()
	seedV33Rows(t, db)
	if _, err := db.Exec(`UPDATE billing_accounts SET grace_period_end_ms=2000,grace_deadline_ms=3000 WHERE user_id='u1'`); err != nil {
		t.Fatal(err)
	}
}

func seedV35Rows(t *testing.T, db *sql.DB) {
	t.Helper()
	seedV34Rows(t, db)
	if _, err := db.Exec(`INSERT INTO billing_cancellations(customer_id,subscription_id,retained_at_ms,keep_until_ms,next_attempt_at_ms) VALUES('cus_deleted','sub_deleted',4000,4000,4000)`); err != nil {
		t.Fatal(err)
	}
}

func seedV36Rows(t *testing.T, db *sql.DB) {
	t.Helper()
	seedV37Rows(t, db)
	if _, err := db.Exec(`INSERT INTO user_preferences VALUES ('u-test', 1, 30, 1, '[]', 0, 0, '{}', '{}', 1)`); err != nil {
		t.Fatal(err)
	}
}

func seedV37Rows(t *testing.T, db *sql.DB) {
	t.Helper()
	seedV35Rows(t, db)
	if _, err := db.Exec(`INSERT INTO users (user_id, email, email_key, display_name, status, role, email_verified_at_ms, created_at_ms, updated_at_ms, live_mode)
		VALUES ('u-test', 'test@example.com', 'test@example.com', 'Test', 'active', 'user', 4000, 4000, 4000, 0)`); err != nil {
		t.Fatal(err)
	}
}

// seedV38Rows is the v37 rows with Characters whose Offer history has moved
// their offer_revision.
func seedV38Rows(t *testing.T, db *sql.DB) {
	t.Helper()
	seedV37Rows(t, db)
	if _, err := db.Exec(`UPDATE characters SET offer_revision = offer_revision + 3`); err != nil {
		t.Fatal(err)
	}
}

// v42 refuses an expired grace with capacity or no deadline on later writes.
// A journal already holding one has no faithful repair, so the upgrade
// refuses it and leaves the journal at v41; a clean one gains the check.
func TestUpgradeToV42EnforcesTheExpiredGraceInvariant(t *testing.T) {
	for name, tc := range map[string]struct {
		row      string
		upgrades bool
	}{
		"valid expired grace":      {`('u1',0,20,30)`, true},
		"expired with capacity":    {`('u1',3,20,30)`, false},
		"expired with no deadline": {`('u1',0,NULL,30)`, false},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "journal.db")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			for _, stmt := range []string{
				string(readFile(t, goldenPath(41))),
				`PRAGMA user_version=41`,
				`INSERT INTO users(user_id,email,email_key,display_name,status,role,email_verified_at_ms,created_at_ms,updated_at_ms)
					VALUES('u1','a@example.com','a@example.com','A','active','user',1,1,1)`,
				`INSERT INTO billing_accounts(user_id,capacity,grace_deadline_ms,grace_expired_at_ms) VALUES ` + tc.row,
			} {
				if _, err := db.Exec(stmt); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			j, err := Open(path)
			if !tc.upgrades {
				if err == nil {
					j.Close()
					t.Fatal("Open upgraded a journal holding an expired grace the new triggers refuse")
				}
				if got := userVersion(t, path); got != 41 {
					t.Fatalf("user_version = %d, want 41", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer j.Close()
			if _, err := j.db.Exec(`UPDATE billing_accounts SET capacity=3 WHERE user_id='u1'`); err == nil {
				t.Fatal("upgraded journal let an expired grace hold capacity")
			}
		})
	}
}

// v43 refuses an open assignment on a retired slot on later writes. A journal
// already holding one has no faithful repair, so the upgrade refuses it and
// leaves the journal at v42; a clean one gains the check.
func TestUpgradeToV43RefusesAnOpenAssignmentOnARetiredSlot(t *testing.T) {
	for name, tc := range map[string]struct {
		endedAt  string
		upgrades bool
	}{
		"ended assignment on a retired slot": {"5", true},
		"open assignment on a retired slot":  {"NULL", false},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "journal.db")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			for _, stmt := range []string{
				string(readFile(t, goldenPath(42))),
				`PRAGMA user_version=42`,
				`INSERT INTO users(user_id,email,email_key,display_name,status,role,email_verified_at_ms,created_at_ms,updated_at_ms)
					VALUES('u1','a@example.com','a@example.com','A','active','user',1,1,1)`,
				`INSERT INTO characters(character_id,user_id,account_hash,membership,linked_at_ms) VALUES('c1','u1',1001,'unknown',1)`,
				`INSERT INTO character_slots(slot_id,user_id,kind,created_at_ms,retired_at_ms) VALUES('s1','u1','purchased',1,5)`,
				`INSERT INTO character_assignments(assignment_id,user_id,slot_id,character_id,assigned_at_ms,ended_at_ms) VALUES('a1','u1','s1','c1',2,` + tc.endedAt + `)`,
			} {
				if _, err := db.Exec(stmt); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			j, err := Open(path)
			if !tc.upgrades {
				if err == nil {
					j.Close()
					t.Fatal("Open upgraded a journal holding an open assignment on a retired slot")
				}
				if got := userVersion(t, path); got != 42 {
					t.Fatalf("user_version = %d, want 42", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer j.Close()
			if _, err := j.db.Exec(`UPDATE character_assignments SET ended_at_ms=NULL WHERE assignment_id='a1'`); err == nil {
				t.Fatal("upgraded journal let a retired slot take an open assignment")
			}
		})
	}
}

// v44 keeps a request key and its hash together on later writes. The v22
// upgrade left hashes without keys, which nothing reads, so the upgrade clears
// them; a key without its hash has no faithful repair, so the upgrade refuses
// it and leaves the journal at v43. A retry of a Recommendation keyed before
// v44 must still find it, so a valid pair survives with its exact values.
const (
	v44KeptID, v44OrphanID, v44EmptyID = 1, 2, 3
	v44Key, v44Hash                    = "key-1", "hash-1"
)

// v43JournalWithRequests writes a v43 journal holding Recommendations whose
// request columns are given as SQL literals, by recommendation id.
func v43JournalWithRequests(t *testing.T, requests map[int64][2]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "journal.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	stmts := []string{
		string(readFile(t, goldenPath(43))),
		`PRAGMA user_version=43`,
		`INSERT INTO users(user_id,email,email_key,display_name,status,role,email_verified_at_ms,created_at_ms,updated_at_ms)
			VALUES('u1','a@example.com','a@example.com','A','active','user',1,1,1)`,
		`INSERT INTO characters(character_id,user_id,account_hash,membership,linked_at_ms) VALUES('c1','u1',1001,'unknown',1)`,
	}
	for id, req := range requests {
		stmts = append(stmts, fmt.Sprintf(`INSERT INTO recommendations(recommendation_id,user_id,character_id,created_at_ms,source,git_sha,semantics,config_json,request_key,request_hash,response_json)
			VALUES(%d,'u1','c1',1,'recommendation','sha',%d,'{}',%s,%s,'{"recommendation_id":%d}')`, id, SemanticsServedRecommendation, req[0], req[1], id))
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func v43JournalWithMixedRequests(t *testing.T) string {
	return v43JournalWithRequests(t, map[int64][2]string{
		v44KeptID:   {"'" + v44Key + "'", "'" + v44Hash + "'"},
		v44OrphanID: {"NULL", "'hash-2'"},
		v44EmptyID:  {"NULL", "NULL"},
	})
}

func upgradedPortfolio(t *testing.T, j *Journal) *Portfolio {
	t.Helper()
	u, err := j.ForUser("u1")
	if err != nil {
		t.Fatal(err)
	}
	pf, err := u.CharacterPortfolio(t.Context(), "c1")
	if err != nil {
		t.Fatal(err)
	}
	return pf
}

// v44RequestPairKept reports how the upgrade lost the valid pair, read back
// both by id and by the key a retry would send.
func v44RequestPairKept(ctx context.Context, pf *Portfolio) error {
	rec, err := pf.GetRecommendation(v44KeptID)
	if err != nil {
		return err
	}
	if rec == nil {
		return errors.New("keyed Recommendation is gone")
	}
	if rec.RequestKey == nil || *rec.RequestKey != v44Key || rec.RequestHash == nil || *rec.RequestHash != v44Hash {
		return fmt.Errorf("keyed Recommendation holds key %v and hash %v, want %q and %q",
			deref(rec.RequestKey), deref(rec.RequestHash), v44Key, v44Hash)
	}
	served, err := pf.ServedRecommendationForKey(ctx, v44Key)
	if err != nil {
		return err
	}
	if served == nil || served.RecommendationID != v44KeptID || served.RequestHash != v44Hash {
		return fmt.Errorf("retry with %q reads %+v, want Recommendation %d with hash %q", v44Key, served, v44KeptID, v44Hash)
	}
	return nil
}

func deref(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func TestUpgradeToV44KeepsARequestKeyWithItsHash(t *testing.T) {
	j, err := Open(v43JournalWithMixedRequests(t))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	pf := upgradedPortfolio(t, j)
	if err := v44RequestPairKept(t.Context(), pf); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{v44OrphanID, v44EmptyID} {
		rec, err := pf.GetRecommendation(id)
		if err != nil || rec == nil {
			t.Fatalf("Recommendation %d = %+v, %v", id, rec, err)
		}
		if rec.RequestKey != nil || rec.RequestHash != nil {
			t.Errorf("Recommendation %d holds key %v and hash %v, want neither", id, deref(rec.RequestKey), deref(rec.RequestHash))
		}
	}
	for name, set := range map[string]string{
		"a key without its hash": `request_key='key-2', request_hash=NULL`,
		"a hash without its key": `request_key=NULL, request_hash='hash-2'`,
	} {
		if _, err := j.db.Exec(`UPDATE recommendations SET `+set+` WHERE recommendation_id=?`, v44EmptyID); err == nil {
			t.Errorf("upgraded journal stored %s", name)
		}
	}
}

func TestUpgradeToV44RefusesARequestKeyWithoutItsHash(t *testing.T) {
	path := v43JournalWithRequests(t, map[int64][2]string{1: {"'key-1'", "NULL"}})
	j, err := Open(path)
	if err == nil {
		j.Close()
		t.Fatal("Open upgraded a journal holding a request key without its hash")
	}
	if got := userVersion(t, path); got != 43 {
		t.Fatalf("user_version = %d, want 43", got)
	}
}

// The preservation check must catch a v44 step that erases or rewrites a valid
// pair -- a both-or-neither check accepts erasure -- and pass the shipped step.
func TestV44RequestPairCheckCatchesALossyUpgrade(t *testing.T) {
	for name, tc := range map[string]struct {
		damage string
		lossy  bool
	}{
		"the shipped step":  {"", false},
		"clearing both":     {`request_key=NULL, request_hash=NULL`, true},
		"changing the key":  {`request_key='key-2'`, true},
		"changing the hash": {`request_hash='hash-2'`, true},
	} {
		t.Run(name, func(t *testing.T) {
			spec := productionSchema()
			spec.steps = slices.Clone(spec.steps)
			i := slices.IndexFunc(spec.steps, func(s upgradeStep) bool { return s.from == 43 })
			shipped := spec.steps[i].run
			spec.steps[i].run = func(ctx context.Context, conn *sql.Conn, env upgradeEnv) error {
				if err := shipped(ctx, conn, env); err != nil || tc.damage == "" {
					return err
				}
				_, err := conn.ExecContext(ctx, `UPDATE recommendations SET `+tc.damage+` WHERE request_hash IS NOT NULL`)
				return err
			}
			j, err := openWith(v43JournalWithMixedRequests(t), spec)
			if err != nil {
				t.Fatal(err)
			}
			defer j.Close()
			err = v44RequestPairKept(t.Context(), upgradedPortfolio(t, j))
			if tc.lossy && err == nil {
				t.Fatal("preservation check accepted a lossy upgrade")
			}
			if !tc.lossy && err != nil {
				t.Fatalf("preservation check rejected the shipped upgrade: %v", err)
			}
		})
	}
}

func TestUpgradeToV47RecordsEachIncreaseTargetDisposition(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		string(readFile(t, goldenPath(46))),
		`PRAGMA user_version=46`,
		`INSERT INTO users(user_id,email,email_key,display_name,status,role,email_verified_at_ms,created_at_ms,updated_at_ms) VALUES('u1','a@example.com','a@example.com','A','active','user',1,1,1)`,
		`INSERT INTO characters(character_id,user_id,account_hash,membership,linked_at_ms) VALUES('c1','u1',1001,'unknown',1),('c2','u1',1002,'unknown',1)`,
		`INSERT INTO billing_accounts(user_id,customer_id,subscription_id,subscription_status,interval,capacity) VALUES('u1','cus_1','sub_current','active','monthly',5)`,
		`INSERT INTO character_slots(slot_id,user_id,kind,created_at_ms) VALUES('s1','u1','purchased',1)`,
		`INSERT INTO character_assignments(assignment_id,user_id,slot_id,character_id,assigned_at_ms) VALUES('a1','u1','s1','c1',150)`,
		`INSERT INTO billing_increases(increase_id,user_id,mutation_key,characters,target_character_id,subscription_id,status,created_at_ms,target_superseded) VALUES
			('assigned','u1','k1',3,'c1','sub_current','completed',100,1),
			('superseded','u1','k2',3,'c2','sub_current','completed',100,1),
			('waiting','u1','k3',5,'c2','sub_current','completed',200,0),
			('replaced','u1','k4',3,'c2','sub_ended','completed',50,0),
			('unpaid','u1','k5',3,'c2','sub_ended','failed',40,0)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	j, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	want := map[string]IncreaseTargetState{"assigned": IncreaseTargetAssigned, "superseded": IncreaseTargetSuperseded,
		"waiting": IncreaseTargetOpen, "replaced": IncreaseTargetRetired, "unpaid": IncreaseTargetOpen}
	for id, state := range want {
		var got IncreaseTargetState
		if err := j.db.QueryRow(`SELECT target_state FROM billing_increases WHERE increase_id=?`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != state {
			t.Errorf("%s target state = %q, want %q", id, got, state)
		}
	}
}

// v48 refuses retiring a slot that has an open assignment. A journal already
// holding an open assignment on a retired slot has no faithful repair, so the
// upgrade refuses it and leaves the journal at v47; a clean one gains the check.
func TestUpgradeToV48RefusesRetiringAnAssignedSlot(t *testing.T) {
	for name, tc := range map[string]struct {
		retiredAt string
		upgrades  bool
	}{
		"open assignment on an active slot": {"NULL", true},
		"open assignment on a retired slot": {"5", false},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "journal.db")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			for _, stmt := range []string{
				string(readFile(t, goldenPath(47))),
				`PRAGMA user_version=47`,
				`INSERT INTO users(user_id,email,email_key,display_name,status,role,email_verified_at_ms,created_at_ms,updated_at_ms)
					VALUES('u1','a@example.com','a@example.com','A','active','user',1,1,1)`,
				`INSERT INTO characters(character_id,user_id,account_hash,membership,linked_at_ms) VALUES('c1','u1',1001,'unknown',1)`,
				`INSERT INTO character_slots(slot_id,user_id,kind,created_at_ms) VALUES('s1','u1','purchased',1)`,
				`INSERT INTO character_assignments(assignment_id,user_id,slot_id,character_id,assigned_at_ms) VALUES('a1','u1','s1','c1',2)`,
				// v47 checked only the assignment side, so the slot side could retire.
				`UPDATE character_slots SET retired_at_ms=` + tc.retiredAt + ` WHERE slot_id='s1'`,
			} {
				if _, err := db.Exec(stmt); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			j, err := Open(path)
			if !tc.upgrades {
				if err == nil {
					j.Close()
					t.Fatal("Open upgraded a journal holding an open assignment on a retired slot")
				}
				if got := userVersion(t, path); got != 47 {
					t.Fatalf("user_version = %d, want 47", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer j.Close()
			if _, err := j.db.Exec(`UPDATE character_slots SET retired_at_ms=5 WHERE slot_id='s1'`); err == nil {
				t.Fatal("upgraded journal retired a slot with an open assignment")
			}
		})
	}
}

// A pending Account with a verification time passed the v48 triggers. Every
// gate already refused it as pending, so the upgrade clears the time and
// leaves every other status's payload alone.
func TestUpgradeToV49ClearsAPendingAccountsVerification(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		string(readFile(t, goldenPath(48))),
		`PRAGMA user_version=48`,
		`INSERT INTO users(user_id,email,email_key,display_name,status,role,email_verified_at_ms,created_at_ms,updated_at_ms) VALUES
			('pending-verified','pv@example.com','pv@example.com','PV','pending','user',5,1,1),
			('pending','p@example.com','p@example.com','P','pending','user',NULL,1,1),
			('active','a@example.com','a@example.com','A','active','user',5,1,1),
			('disabled','d@example.com','d@example.com','D','disabled','user',5,1,1),
			('deactivated','x@example.com','x@example.com','X','deactivated','user',5,1,1)`,
		`INSERT INTO characters(character_id,user_id,account_hash,membership,linked_at_ms) VALUES('c1','pending-verified',1001,'unknown',1)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	j, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	for user, want := range map[string]string{
		"pending-verified": "pending <nil>",
		"pending":          "pending <nil>",
		"active":           "active 5",
		"disabled":         "disabled 5",
		"deactivated":      "deactivated 5",
	} {
		if got := dumpRows(t, j, `SELECT status, email_verified_at_ms FROM users WHERE user_id = ?`, user); got != want {
			t.Errorf("%s = %s, want %s", user, got, want)
		}
	}
	if n := countWhere(t, j, `SELECT count(*) FROM characters WHERE user_id = 'pending-verified'`); n != 1 {
		t.Errorf("upgrade dropped the pending Account's Character: %d rows", n)
	}
	if _, err := j.db.Exec(`UPDATE users SET email_verified_at_ms = 6 WHERE user_id = 'pending'`); err == nil {
		t.Fatal("upgraded journal let a pending Account gain a verification time")
	}
}

func TestUpgradeToV50KeepsEachConsumptionInsideItsInterval(t *testing.T) {
	seed := func(t *testing.T, actions string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "journal.db")
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		for _, stmt := range []string{
			string(readFile(t, goldenPath(49))),
			`PRAGMA user_version=49`,
			`INSERT INTO users(user_id,email,email_key,display_name,status,role,email_verified_at_ms,created_at_ms,updated_at_ms) VALUES
				('u1','u1@example.com','u1@example.com','U1','active','user',1,1,1)`,
			`INSERT INTO account_actions(action_id,user_id,token_hash,purpose,created_at_ms,expires_at_ms,consumed_at_ms) VALUES ` + actions,
		} {
			if _, err := db.Exec(stmt); err != nil {
				t.Fatal(err)
			}
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		return path
	}

	t.Run("a refusal that collapsed a consumed expiry", func(t *testing.T) {
		j, err := Open(seed(t, `
			('valid','u1','h1','reset_password',10,20,15),
			('live','u1','h2','reset_password',10,20,NULL),
			('at','u1','h3','reset_password',10,15,15),
			('behind','u1','h4','reset_password',10,12,15)`))
		if err != nil {
			t.Fatal(err)
		}
		defer j.Close()
		for id, want := range map[string]string{
			"valid":  "10 20 15",
			"live":   "10 20 <nil>",
			"at":     "10 16 15",
			"behind": "10 16 15",
		} {
			if got := dumpRows(t, j, `SELECT created_at_ms, expires_at_ms, consumed_at_ms
				FROM account_actions WHERE action_id = ?`, id); got != want {
				t.Errorf("%s = %s, want %s", id, got, want)
			}
		}
		if _, err := j.db.Exec(`UPDATE account_actions SET consumed_at_ms = 20 WHERE action_id = 'live'`); err == nil {
			t.Fatal("upgraded journal let an action be consumed at its expiry")
		}
	})

	t.Run("a consumption before creation", func(t *testing.T) {
		if j, err := Open(seed(t, `('early','u1','h1','reset_password',10,20,9)`)); err == nil {
			j.Close()
			t.Fatal("upgrade kept an action consumed before it was created")
		}
	})
}

func TestUpgradeToV51BoundsPluginAuthorizationTiming(t *testing.T) {
	seed := func(t *testing.T, rows string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "journal.db")
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		for _, stmt := range []string{
			string(readFile(t, goldenPath(50))),
			`PRAGMA user_version=50`,
			`INSERT INTO users(user_id,email,email_key,display_name,status,role,email_verified_at_ms,created_at_ms,updated_at_ms) VALUES
				('u1','u1@example.com','u1@example.com','U1','active','user',1,1,1)`,
			`INSERT INTO plugin_devices(device_id,user_id,name,created_at_ms) VALUES ('d1','u1','Laptop',1)`,
			`INSERT INTO plugin_authorizations(request_id,client_id,redirect_uri,code_challenge,scope,state,device_name,
				user_id,device_id,status,created_at_ms,request_expires_at_ms,decided_at_ms,code_hash,code_expires_at_ms,consumed_at_ms) VALUES ` + rows,
		} {
			if _, err := db.Exec(stmt); err != nil {
				t.Fatal(err)
			}
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		return path
	}
	const cols = `'flip-runelite','http://127.0.0.1/cb','c','trades:read','s','Laptop'`

	t.Run("rows inside their windows", func(t *testing.T) {
		j, err := Open(seed(t, `
			('late',`+cols+`,'u1','d1','consumed',10,20,19,'h1',30,25),
			('live',`+cols+`,'u1','d1','approved',10,20,15,'h2',30,NULL)`))
		if err != nil {
			t.Fatal(err)
		}
		defer j.Close()
		if got := dumpRows(t, j, `SELECT request_id, consumed_at_ms FROM plugin_authorizations ORDER BY request_id`); got != "late 25|live <nil>" {
			t.Errorf("rows = %q", got)
		}
		if _, err := j.db.Exec(`UPDATE plugin_authorizations SET status = 'consumed', consumed_at_ms = 30 WHERE request_id = 'live'`); err == nil {
			t.Fatal("upgraded journal let a code be consumed at its expiry")
		}
	})

	for name, row := range map[string]string{
		"a decision at request expiry":    `('r',` + cols + `,NULL,NULL,'denied',10,20,20,NULL,NULL,NULL)`,
		"a consumption at code expiry":    `('r',` + cols + `,'u1','d1','consumed',10,20,15,'h1',30,30)`,
		"a consumption after code expiry": `('r',` + cols + `,'u1','d1','consumed',10,20,15,'h1',30,31)`,
	} {
		t.Run(name, func(t *testing.T) {
			if j, err := Open(seed(t, row)); err == nil {
				j.Close()
				t.Fatal("upgrade kept a plugin authorization outside its window")
			}
		})
	}
}

func TestUpgradeToV52KeepsRecoveriesInsideTheirSession(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	const recovery = `INSERT INTO plugin_refresh_recoveries(consumed_hash,user_id,session_id,successor_hash,access_expires_at_ms,created_at_ms,expires_at_ms,key_version,key_check,ciphertext) VALUES `
	for _, stmt := range []string{
		string(readFile(t, goldenPath(51))),
		`PRAGMA user_version=51`,
		`INSERT INTO users(user_id,email,email_key,display_name,status,role,email_verified_at_ms,created_at_ms,updated_at_ms) VALUES
			('u1','u1@example.com','u1@example.com','U1','active','user',1,1,1)`,
		`INSERT INTO plugin_devices(device_id,user_id,name,created_at_ms) VALUES ('d1','u1','Laptop',1)`,
		`INSERT INTO plugin_sessions(session_id,user_id,device_id,scope,created_at_ms,expires_at_ms) VALUES
			('s1','u1','d1','all',1,9999),('s2','u1','d1','all',1,9999)`,
		`INSERT INTO plugin_refresh_tokens(token_hash,user_id,session_id,created_at_ms,consumed_at_ms,consumed_request_hash) VALUES
			('s1-old','u1','s1',1,2,'r1'),('s1-new','u1','s1',2,NULL,NULL),
			('s2-old','u1','s2',1,2,'r2'),('s2-mid','u1','s2',2,3,'r3'),('s2-new','u1','s2',3,NULL,NULL)`,
		recovery + `('s1-old','u1','s1','s1-new',9999,2,9999,1,'k',x'00')`,
		recovery + `('s2-old','u1','s1','s2-new',9999,2,9999,1,'k',x'00')`,
		recovery + `('s2-mid','u1','s2','s1-old',9999,3,9999,1,'k',x'00')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	j, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	if got := dumpRows(t, j, `SELECT consumed_hash, session_id, successor_hash FROM plugin_refresh_recoveries ORDER BY consumed_hash`); got != "s1-old s1 s1-new" {
		t.Errorf("recoveries = %q, want only the row inside one session", got)
	}
	if _, err := j.db.Exec(recovery + `('s2-old','u1','s1','s2-new',9999,2,9999,1,'k',x'00')`); err == nil {
		t.Fatal("upgraded journal stored a recovery row naming another session's credentials")
	}
}

func TestUpgradeToV53RefusesASkipLinkedToAnOffer(t *testing.T) {
	seed := func(t *testing.T, action string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "journal.db")
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		for _, stmt := range []string{
			string(readFile(t, goldenPath(52))),
			`PRAGMA user_version=52`,
			`INSERT INTO users(user_id,email,email_key,display_name,status,role,email_verified_at_ms,created_at_ms,updated_at_ms) VALUES
				('u1','u1@example.com','u1@example.com','U1','active','user',1,1,1)`,
			`INSERT INTO characters (character_id, user_id, account_hash, membership, linked_at_ms) VALUES ('c1', 'u1', 7, 'unknown', 1)`,
			`INSERT INTO recommendations (user_id, character_id, created_at_ms, source, git_sha, semantics, config_json, request_key, request_hash, response_json)
				VALUES ('u1', 'c1', 10, 'recommendation', 'abc', 6, '{}', 'key-1', 'hash-1', '{"items":[]}')`,
			`INSERT INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price, qty_filled, qty_total, state, imported_at_ms)
				VALUES ('u1', 'c1', 'offer-1', 561, 'Nature rune', 1, 100, 0, 10, 'BUYING', 1)`,
			`INSERT INTO decisions (user_id, character_id, decided_at_ms, recommendation_id, item_id, action, buy, sell, qty, net_unit, offer_uuid, decision_id)
				VALUES ('u1', 'c1', 21, 1, 561, '` + action + `', 100, 120, 10, 18.5, 'offer-1', 'dec-1')`,
		} {
			if _, err := db.Exec(stmt); err != nil {
				t.Fatal(err)
			}
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		return path
	}

	t.Run("a linked accept", func(t *testing.T) {
		j, err := Open(seed(t, "accept"))
		if err != nil {
			t.Fatal(err)
		}
		defer j.Close()
		if _, err := j.db.Exec(`UPDATE decisions SET action = 'skip' WHERE decision_id = 'dec-1'`); err == nil {
			t.Fatal("upgraded journal let a linked accept become a skip")
		}
	})
	t.Run("a linked skip", func(t *testing.T) {
		path := seed(t, "skip")
		if j, err := Open(path); err == nil {
			j.Close()
			t.Fatal("upgrade kept a skip linked to an Offer")
		}
		if got := userVersion(t, path); got != 52 {
			t.Fatalf("user_version = %d, want 52", got)
		}
	})
}

func TestUpgradeToV55RequiresADistinctCountedPairingTarget(t *testing.T) {
	seed := func(t *testing.T, rows string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "journal.db")
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		for _, stmt := range []string{
			string(readFile(t, goldenPath(54))),
			`PRAGMA user_version=54`,
			`INSERT INTO users(user_id,email,email_key,display_name,status,role,email_verified_at_ms,created_at_ms,updated_at_ms) VALUES
				('u1','u1@example.com','u1@example.com','U1','active','user',1,1,1)`,
			`INSERT INTO characters(user_id,character_id,account_hash,membership,linked_at_ms) VALUES ('u1','c1',1,'unknown',1)`,
			`INSERT INTO ge_offers(user_id,character_id,uuid,item_id,item_name,is_buy,price,qty_filled,qty_total,state,imported_at_ms,pairing,duplicate_of) VALUES ` + rows,
		} {
			if _, err := db.Exec(stmt); err != nil {
				t.Fatal(err)
			}
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		return path
	}
	row := func(uuid, pairing, duplicateOf string) string {
		dup := "NULL"
		if duplicateOf != "" {
			dup = "'" + duplicateOf + "'"
		}
		return fmt.Sprintf(`('u1','c1','%s',554,'Fire rune',1,100,0,10,'BUYING',1,'%s',%s)`, uuid, pairing, dup)
	}

	t.Run("a valid pair", func(t *testing.T) {
		j, err := Open(seed(t, row("counted", "none", "")+","+row("dup", "paired", "counted")+","+row("fresh", "none", "")))
		if err != nil {
			t.Fatal(err)
		}
		defer j.Close()
		if got := dumpRows(t, j, `SELECT uuid, pairing FROM ge_offers ORDER BY uuid`); got != "counted none|dup paired|fresh none" {
			t.Errorf("offers = %q", got)
		}
		if _, err := j.db.Exec(`UPDATE ge_offers SET pairing = 'paired', duplicate_of = 'dup' WHERE uuid = 'fresh'`); err == nil {
			t.Fatal("upgraded journal paired an Offer with a duplicate")
		}
	})

	for name, rows := range map[string]string{
		"a self link":         row("self", "paired", "self"),
		"a chain":             row("counted", "none", "") + "," + row("dup", "paired", "counted") + "," + row("chained", "paired", "dup"),
		"an ambiguous target": row("ambiguous", "ambiguous", "") + "," + row("dup", "paired", "ambiguous"),
	} {
		t.Run(name, func(t *testing.T) {
			if j, err := Open(seed(t, rows)); err == nil {
				j.Close()
				t.Fatal("upgrade kept a pairing without a distinct counted target")
			}
		})
	}
}

// Simulate a legacy journal after an INSERT OR REPLACE of a counted target.
func TestUpgradeToV55RejectsReplacedPairingTarget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		string(readFile(t, goldenPath(54))),
		`PRAGMA user_version=54`,
		`INSERT INTO users(user_id,email,email_key,display_name,status,role,email_verified_at_ms,created_at_ms,updated_at_ms) VALUES ('u1','u1@example.com','u1@example.com','U1','active','user',1,1,1)`,
		`INSERT INTO characters(user_id,character_id,account_hash,membership,linked_at_ms) VALUES ('u1','c1',1,'unknown',1)`,
		`INSERT INTO ge_offers(user_id,character_id,uuid,item_id,item_name,is_buy,price,qty_filled,qty_total,state,imported_at_ms,pairing,duplicate_of) VALUES
            ('u1','c1','target',554,'Fire rune',1,100,0,10,'BUYING',1,'none',NULL),
            ('u1','c1','duplicate',554,'Fire rune',1,100,0,10,'BUYING',1,'paired','target')`,
		`INSERT OR REPLACE INTO ge_offers(user_id,character_id,uuid,item_id,item_name,is_buy,price,qty_filled,qty_total,state,imported_at_ms,pairing) VALUES
            ('u1','c1','target',554,'Fire rune',1,100,0,10,'BUYING',1,'ambiguous')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	if j, err := Open(path); err == nil {
		j.Close()
		t.Fatal("upgrade accepted a paired Offer whose target was replaced as ambiguous")
	} else if !strings.Contains(err.Error(), "paired with themselves or an Offer that is not counted") {
		t.Fatalf("Open error = %v, want pairing validation error", err)
	}
	if got := userVersion(t, path); got != 54 {
		t.Errorf("user_version = %d, want 54 after refused upgrade", got)
	}
}

func TestUpgradeToV55RejectsOfferKeyReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		string(readFile(t, goldenPath(54))),
		`PRAGMA user_version=54`,
		`INSERT INTO users(user_id,email,email_key,display_name,status,role,email_verified_at_ms,created_at_ms,updated_at_ms) VALUES ('u1','u1@example.com','u1@example.com','U1','active','user',1,1,1)`,
		`INSERT INTO characters(user_id,character_id,account_hash,membership,linked_at_ms) VALUES ('u1','c1',1,'unknown',1)`,
		`INSERT INTO ge_offers(user_id,character_id,uuid,item_id,item_name,is_buy,price,qty_filled,qty_total,state,imported_at_ms) VALUES
			('u1','c1','target',554,'Fire rune',1,100,0,10,'BUYING',1),
			('u1','c1','duplicate',554,'Fire rune',1,100,0,10,'BUYING',1),
			('u1','c1','source',554,'Fire rune',1,100,0,10,'BUYING',1),
			('u1','c1','fresh',554,'Fire rune',1,100,0,10,'BUYING',1),
			('u1','c1','other',554,'Fire rune',1,100,0,10,'BUYING',1)`,
		`UPDATE ge_offers SET pairing='paired', duplicate_of='target' WHERE uuid='duplicate'`,
		`UPDATE ge_offers SET pairing='paired', duplicate_of='other' WHERE uuid='source'`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	j, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	for _, statement := range []string{
		`UPDATE OR REPLACE ge_offers SET uuid='target' WHERE uuid='source'`,
		`UPDATE OR REPLACE ge_offers SET uuid='duplicate' WHERE uuid='fresh'`,
	} {
		if _, err := j.db.Exec(statement); err == nil || !strings.Contains(err.Error(), "pairing target or established pair cannot be replaced") {
			t.Fatalf("upgraded journal accepted key replacement %q: %v", statement, err)
		}
	}
	if got := dumpRows(t, j, `SELECT uuid, pairing, COALESCE(duplicate_of, '-') FROM ge_offers ORDER BY uuid`); got !=
		"duplicate paired target|fresh none -|other none -|source paired other|target none -" {
		t.Errorf("offers after refused replacements = %q", got)
	}
}

func TestV55PurchaseReplayBindsLiveContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile("testdata/schema_v55.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(string(schema)); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`PRAGMA user_version=55`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO users(user_id,email,email_key,display_name,status,role,email_verified_at_ms,created_at_ms,updated_at_ms) VALUES(?,'a@example.com','a@example.com','Alice','active','user',1,1,1)`, aliceID); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO billing_purchases(purchase_id,user_id,mutation_key,characters,interval,status,created_at_ms,session_id,checkout_url) VALUES('purchase',?,'legacy-key',3,'monthly','pending',100,'cs_old','https://checkout.example/old')`, aliceID); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	j, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	user, err := j.ForUser(auth.UserID(aliceID))
	if err != nil {
		t.Fatal(err)
	}
	repo := user.Billing()
	plan, _ := billing.ParsePlan(3, "monthly")
	original, err := repo.PurchaseByMutationKey(t.Context(), "legacy-key")
	if err != nil || !original.LegacyContext() {
		t.Fatalf("upgraded purchase = %+v, %v", original, err)
	}
	const now = int64(1_700_000_000_000)
	handle, err := j.CreateBillingContext(t.Context(), BillingContext{Plan: plan}, now)
	if err != nil {
		t.Fatal(err)
	}
	wrong, err := j.CreateBillingContext(t.Context(), BillingContext{Plan: billing.Plan{Characters: 1, Interval: billing.Monthly}}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.StartPurchase(t.Context(), "legacy-key", plan, "", "https://example.com", now, wrong); !errors.Is(err, ErrBillingMutationConflict) {
		t.Fatalf("wrong context = %v", err)
	}
	replay, err := repo.StartPurchase(t.Context(), "legacy-key", plan, "", "https://example.com", now, handle)
	if err != nil || replay.ID != original.ID || replay.SessionID != original.SessionID || replay.CheckoutURL != original.CheckoutURL || replay.ContextDigest == "" || replay.LegacyContext() {
		t.Fatalf("replay = %+v, %v", replay, err)
	}
	if _, err := repo.StartPurchase(t.Context(), "legacy-key", plan, "", "https://example.com", now+31*60*1000, handle); err != nil {
		t.Fatalf("bound context replay after expiry: %v", err)
	}
	if _, err := repo.StartPurchase(t.Context(), "legacy-key", plan, "", "https://example.com", now, wrong); !errors.Is(err, ErrBillingMutationConflict) {
		t.Fatalf("changed context = %v", err)
	}
	if _, err := j.db.Exec(`UPDATE billing_purchases SET status='abandoned' WHERE purchase_id='purchase'`); err != nil {
		t.Fatal(err)
	}
	direct, err := repo.StartPurchase(t.Context(), "direct-key", plan, "", "https://example.com", now)
	if err != nil || direct.LegacyContext() {
		t.Fatalf("direct purchase = %+v, %v", direct, err)
	}
	if _, err := repo.StartPurchase(t.Context(), "direct-key", plan, "", "https://example.com", now, handle); !errors.Is(err, ErrBillingMutationConflict) {
		t.Fatalf("direct context switch = %v", err)
	}
}

func TestUpgradeToV57KeepsHistoryButRejectsUnboundReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		string(readFile(t, goldenPath(56))),
		`PRAGMA user_version=56`,
		`INSERT INTO users(user_id,email,email_key,display_name,status,role,email_verified_at_ms,created_at_ms,updated_at_ms)
			VALUES('u1','a@example.com','a@example.com','A','active','user',1,1,1)`,
		`INSERT INTO characters(character_id,user_id,account_hash,membership,linked_at_ms) VALUES('c1','u1',1001,'unknown',1)`,
		`INSERT INTO character_slots(slot_id,user_id,kind,created_at_ms) VALUES('s1','u1','purchased',1)`,
		`INSERT INTO character_assignments(assignment_id,user_id,slot_id,character_id,assigned_at_ms) VALUES('a1','u1','s1','c1',1)`,
		fmt.Sprintf(`INSERT INTO recommendations(user_id,character_id,created_at_ms,source,git_sha,semantics,config_json,request_key,request_hash,response_json)
			VALUES('u1','c1',2,'recommendation','sha',%d,'{}','key-1','hash-1','{"recommendation_id":1}')`, SemanticsServedRecommendation),
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	j, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	u, err := j.ForUser("u1")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	pf, err := u.CharacterPortfolio(ctx, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pf.ServeRecommendation(ctx, "key-1", "hash-1", func() int64 { return 3 }, func(AdviceGate) (ServedRecommendationDraft, error) {
		t.Fatal("an unbound legacy key must not build advice")
		return ServedRecommendationDraft{}, nil
	}); !errors.Is(err, ErrAdviceAssignmentChanged) {
		t.Fatalf("legacy key replay = %v, want ErrAdviceAssignmentChanged", err)
	}
	saved, err := pf.GetRecommendation(1)
	if err != nil || saved == nil || saved.ResponseJSON == nil || *saved.ResponseJSON != `{"recommendation_id":1}` {
		t.Fatalf("legacy Recommendation = %+v, %v; want the original response retained in history", saved, err)
	}
}

func TestUpgradeKeepsLegacyResendsButRetiresLinksWithDiscardedSignupPasswords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(readFile(t, goldenPath(58))) + `
		PRAGMA user_version=58;
		INSERT INTO users(user_id,email,email_key,display_name,status,role,created_at_ms,updated_at_ms)
		VALUES('u1','a@example.com','a@example.com','A','pending','user',1,1),
		      ('u2','b@example.com','b@example.com','B','pending','user',1,1);
		INSERT INTO security_events(event_id,occurred_at_ms,subject_user_id,event_type,outcome,metadata_json)
		VALUES('e1',2,'u1','account.verification_requested','success','{"source":"registration"}'),
		      ('e2',2,'u2','account.verification_requested','success','{"source":"verification_request"}');`); err != nil {
		t.Fatal(err)
	}
	retry, err := auth.NewActionToken()
	if err != nil {
		t.Fatal(err)
	}
	resend, err := auth.NewActionToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO account_actions(action_id,user_id,token_hash,purpose,target_email,target_email_key,created_at_ms,expires_at_ms)
		VALUES('a1','u1',?,'verify_email','a@example.com','a@example.com',2,100),
		      ('a2','u2',?,'verify_email','b@example.com','b@example.com',2,100)`, string(retry.Hash()), string(resend.Hash())); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	j, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	if _, err := j.AccountActions().Redeem(t.Context(), auth.ActionVerifyEmail, string(retry), 3, ConsumeOnly{}); !errors.Is(err, ErrInvalidAction) {
		t.Fatalf("legacy registration retry = %v, want invalid action", err)
	}
	if _, err := j.AccountActions().Redeem(t.Context(), auth.ActionVerifyEmail, string(resend), 3, ConsumeOnly{}); err != nil {
		t.Fatalf("ordinary resend stopped working: %v", err)
	}
}
