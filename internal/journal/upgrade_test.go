package journal

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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
		steps:       []upgradeStep{{from: SchemaVersion, run: step}},
		checkBackup: checkBackup,
		lockWait:    defaultUpgradeLockWait,
	}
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
	if _, err := j.db.Exec(`INSERT INTO users (user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
		VALUES (?, 'a@example.com', 'a@example.com', 'Alice', 'active', 'user', 1, 1)`, aliceID); err != nil {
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

// upgradedLines counts the "journal: upgraded ..." lines in a notice: the line an
// opener that ran an upgrade prints, as opposed to the lines of one that waited.
func upgradedLines(notice string) int {
	n := 0
	for _, line := range strings.Split(notice, "\n") {
		if strings.HasPrefix(line, "journal: upgraded ") {
			n++
		}
	}
	return n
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
	if !slices.Contains(columnNames(t, j.db, "users"), "nickname") {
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
	if v, err := checkBackup(wantBackup, SchemaVersion); err != nil || v != SchemaVersion {
		t.Errorf("backup check = %d, %v; want version %d and no error", v, err, SchemaVersion)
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
	if !slices.Contains(columnNames(t, j.db, "users"), "nickname") {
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
	if got := userVersion(t, path); got != SchemaVersion {
		t.Errorf("user_version = %d, want %d", got, SchemaVersion)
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
	spec.checkBackup = func(string, int) (int, error) { return 0, errors.New("quick_check: corrupt") }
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

func TestCheckBackupReportsVersionAndRejectsCorruption(t *testing.T) {
	path := currentJournalWithRow(t)
	if v, err := checkBackup(path, SchemaVersion); err != nil || v != SchemaVersion {
		t.Errorf("checkBackup = %d, %v; want %d", v, err, SchemaVersion)
	}
	// A copy at another version is reported as such, not scanned or rejected.
	if v, err := checkBackup(path, SchemaVersion-1); err != nil || v != SchemaVersion {
		t.Errorf("checkBackup at another version = %d, %v; want %d, nil", v, err, SchemaVersion)
	}
	bad := filepath.Join(t.TempDir(), "bad.db")
	if err := os.WriteFile(bad, bytes.Repeat([]byte("not a database"), 400), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := checkBackup(bad, SchemaVersion); err == nil {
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
	spec.steps = []upgradeStep{{from: SchemaVersion + 1, run: addNickname}}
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
	if lines := upgradedLines(notice.String()); lines != 1 {
		t.Errorf("notice lines = %d (%q), want exactly one", lines, notice.String())
	}
	for _, b := range backupsOf(t, path) {
		if v, err := checkBackup(b, SchemaVersion); err != nil || v != SchemaVersion {
			t.Errorf("backup %s: version %d, %v", b, v, err)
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

// seedBaseRows seeds rows valid under both v13 and v14.
func seedBaseRows(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, stmt := range []string{
		`INSERT INTO users (user_id, email, email_key, display_name, status, role, email_verified_at_ms, created_at_ms, updated_at_ms)
			VALUES ('u1', 'a@example.com', 'a@example.com', 'Alice', 'active', 'user', 5, 1, 2)`,
		`INSERT INTO password_credentials (user_id, password_hash, changed_at_ms) VALUES ('u1', 'hash', 3)`,
		`INSERT INTO plugin_devices (device_id, user_id, name, created_at_ms) VALUES ('d1', 'u1', 'Laptop', 4)`,
		`INSERT INTO runs (user_id, created_at_ms, source, git_sha, semantics, config_json) VALUES ('u1', 10, 'cli', 'abc', 1, '{}')`,
		`INSERT INTO suggestions (user_id, run_id, item_id, name, buy_price, sell_price, qty, net_unit, e_profit, p_buy, p_sell, q, horizon_hours)
			VALUES ('u1', 1, 561, 'Nature rune', 100, 120, 50, 18.5, 925.0, 0.5, 0.5, 1.0, 4)`,
		`INSERT INTO ge_offers (user_id, uuid, device_id, item_id, item_name, is_buy, price, qty_filled, qty_total, slot, state, imported_at_ms, spent)
			VALUES ('u1', 'offer-1', 'd1', 561, 'Nature rune', 1, 100, 10, 50, 2, 'BUYING', 11, 1000)`,
		`INSERT INTO ge_offer_observations (user_id, event_id, device_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, spent, state, kind, received_at_ms)
			VALUES ('u1', 'ev-1', 'd1', 'offer-1', 0, 12, 10, 1000, 'BUYING', 'posted', 13)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed %q: %v", stmt, err)
		}
	}
}

// rowDigest renders every row of every table, restricted to the columns the
// table had in the old schema and still has, so a step may add columns but
// not lose or rewrite what was there.
func rowDigest(t *testing.T, db *sql.DB, oldColumns map[string][]string) string {
	t.Helper()
	var tables []string
	for table := range oldColumns {
		tables = append(tables, table)
	}
	slices.Sort(tables)
	var b strings.Builder
	for _, table := range tables {
		have := columnNames(t, db, table)
		var quoted []string
		for _, c := range oldColumns[table] {
			if slices.Contains(have, c) {
				quoted = append(quoted, fmt.Sprintf("quote(%q)", c))
			}
		}
		if len(quoted) == 0 {
			continue
		}
		rows, err := db.Query(fmt.Sprintf("SELECT %s FROM %q", strings.Join(quoted, "||'|'||"), table))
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
	before := rowDigest(t, db, oldColumns)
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
	if got, want := schemaStructure(t, j.db), schemaStructure(t, fresh.db); got != want {
		problems = append(problems, "upgraded structure differs from a fresh journal's: "+firstDifference(got, want))
	}
	if after := rowDigest(t, j.db, oldColumns); after != before {
		problems = append(problems, fmt.Sprintf("rows did not survive the upgrade:\nbefore:\n%s\nafter:\n%s", before, after))
	}
	return problems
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

func TestSchemaVersionErrorNamesTheCase(t *testing.T) {
	for stored, want := range map[int]string{
		0:                 "no schema version but is not empty",
		SchemaVersion + 1: "newer than this binary",
		SchemaVersion - 1: "no upgrade path",
	} {
		err := (&SchemaVersionError{JournalPath: "j.db", StoredVersion: stored}).Error()
		if !strings.Contains(err, want) {
			t.Errorf("stored %d: %q does not contain %q", stored, err, want)
		}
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
				email_verified_at_ms INTEGER, created_at_ms INTEGER NOT NULL, updated_at_ms INTEGER NOT NULL)`,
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
		if _, err := db.Exec(`INSERT INTO ge_offer_observations (user_id, event_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, state, kind, received_at_ms)
			VALUES (?, ?, ?, 0, 1, 1, 'BUYING', 'posted', 1)`, aliceID, "ev-"+uuid, uuid); err != nil {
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
		_, err := conn.ExecContext(ctx, `INSERT INTO ge_offer_observations (user_id, event_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, state, kind, received_at_ms)
			VALUES (?, 'ev-missing-2', 'missing-2', 0, 1, 1, 'BUYING', 'posted', 1)`, aliceID)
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

	j, err := Open(path)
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

// A failing upgrade that is retried must not leave a full copy of the journal
// behind each time: a copy identical to an earlier backup of this same upgrade
// is discarded in favour of it. Once the journal's content changes, the next
// attempt keeps its own.
func TestRetriedFailingUpgradeKeepsOneBackupPerJournalState(t *testing.T) {
	captureNotice(t)
	path := currentJournalWithRow(t)
	failing := specAhead(func(context.Context, *sql.Conn) error { return errors.New("boom") })

	var first *UpgradeError
	if _, err := openWith(path, failing); !errors.As(err, &first) {
		t.Fatalf("first attempt = %v, want *UpgradeError", err)
	}
	for range 3 {
		var again *UpgradeError
		if _, err := openWith(path, failing); !errors.As(err, &again) || again.BackupPath != first.BackupPath {
			t.Fatalf("retry = %v, want an UpgradeError naming the same backup %s", err, first.BackupPath)
		}
	}
	if got := backupsOf(t, path); len(got) != 1 {
		t.Fatalf("backups after 4 failing attempts = %v, want exactly one", got)
	}

	// Writing to the journal makes that backup stale: the next attempt keeps a
	// fresh one that includes the write.
	j, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.db.Exec(`UPDATE users SET display_name = 'Changed' WHERE user_id = ?`, aliceID); err != nil {
		t.Fatal(err)
	}
	j.Close()
	var third *UpgradeError
	if _, err := openWith(path, failing); !errors.As(err, &third) || third.BackupPath == first.BackupPath {
		t.Fatalf("attempt after a journal write = %v, want a new backup", err)
	}
	if got := backupsOf(t, path); len(got) != 2 {
		t.Errorf("backups = %v, want two", got)
	}
}

// Only an open that wrote a backup is an UpgradeError: a refusal costs nothing
// to repeat and must stay a plain error.
func TestRefusalIsNotAnUpgradeError(t *testing.T) {
	captureNotice(t)
	path := filepath.Join(t.TempDir(), "journal.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE stray (x INTEGER)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	_, err = Open(path)
	var up *UpgradeError
	if err == nil || errors.As(err, &up) {
		t.Fatalf("Open = %v, want a refusal that is not an UpgradeError", err)
	}
}

// A backup that fails its check is left on disk, so the open that wrote it is
// an UpgradeError too: repeating it would write another.
func TestFailedBackupCheckIsAnUpgradeErrorNamingTheCopy(t *testing.T) {
	captureNotice(t)
	path := currentJournalWithRow(t)
	spec := specAhead(addNickname)
	spec.checkBackup = func(string, int) (int, error) { return 0, errors.New("quick_check: corrupt") }
	_, err := openWith(path, spec)
	var up *UpgradeError
	if !errors.As(err, &up) || up.BackupPath == "" {
		t.Fatalf("Open = %v, want an *UpgradeError naming the bad copy", err)
	}
	if got := backupsOf(t, path); len(got) != 1 || got[0] != up.BackupPath {
		t.Errorf("backups on disk = %v, want exactly the named copy %s", got, up.BackupPath)
	}
}

// A lock held while upgrading is still an open that wrote a backup, so it is an
// UpgradeError: callers that retry need to throttle it like any other.
func TestBusyFailureAfterBackupIsAnUpgradeError(t *testing.T) {
	captureNotice(t)
	path := currentJournalWithRow(t)
	busy := &fakeCodedError{code: 5}
	_, err := openWith(path, specAhead(func(context.Context, *sql.Conn) error { return busy }))
	var up *UpgradeError
	if !errors.As(err, &up) {
		t.Fatalf("Open = %v, want an *UpgradeError", err)
	}
}

type fakeCodedError struct{ code int }

func (e *fakeCodedError) Error() string { return "database is locked" }
func (e *fakeCodedError) Code() int     { return e.code }

// A copy that reports a version the journal itself is not at is damaged, not a
// race: it is kept as evidence and the upgrade refuses.
func TestCopyDisagreeingWithTheJournalIsKeptNotDiscardedAsARace(t *testing.T) {
	captureNotice(t)
	path := currentJournalWithRow(t)
	spec := specAhead(addNickname)
	spec.checkBackup = func(string, int) (int, error) { return 99, nil }
	_, err := openWith(path, spec)
	var up *UpgradeError
	if !errors.As(err, &up) || up.BackupPath == "" {
		t.Fatalf("Open = %v, want an *UpgradeError naming the kept copy", err)
	}
	if got := backupsOf(t, path); len(got) != 1 {
		t.Errorf("backups = %v, want the one damaged copy kept", got)
	}
	if got := userVersion(t, path); got != SchemaVersion {
		t.Errorf("journal user_version = %d, want it untouched at %d", got, SchemaVersion)
	}
}

// Every connection of the pool a caller gets has foreign keys enforced; the
// dedicated initialization pool that runs steps with them off never leaks one.
func TestCallerPoolEnforcesForeignKeysOnEveryConnection(t *testing.T) {
	captureNotice(t)
	path := currentJournalWithRow(t)
	j, err := openWith(path, specAhead(addNickname)) // initialization pool runs first
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	ctx := context.Background()
	var conns []*sql.Conn
	for range 4 {
		c, err := j.db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
		var on int
		if err := c.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&on); err != nil || on != 1 {
			t.Fatalf("connection %d has foreign_keys = %d (%v), want 1", len(conns), on, err)
		}
	}
	for _, c := range conns {
		c.Close()
	}
}

// Dedupe must work however the journal path is spelled: names are compared, not
// spelled paths, so a "./" prefix cannot make every earlier copy look later.
func TestBackupDedupeWorksForAnUncleanedRelativePath(t *testing.T) {
	captureNotice(t)
	dir := t.TempDir()
	t.Chdir(dir)
	j, err := Open("./journal.db")
	if err != nil {
		t.Fatal(err)
	}
	j.Close()
	failing := specAhead(func(context.Context, *sql.Conn) error { return errors.New("boom") })
	for range 3 {
		if _, err := openWith("./journal.db", failing); err == nil {
			t.Fatal("a failing upgrade succeeded")
		}
	}
	if got, _ := filepath.Glob("journal.db.v*-pre-v*"); len(got) != 1 {
		t.Fatalf("backups after 3 failing attempts via ./journal.db = %v, want exactly one", got)
	}
}

// A lock during the integrity check says nothing about the copy: it is neither
// verified nor damaged, so it is removed rather than kept as a backup or as
// evidence, and the open is an UpgradeError naming no backup.
func TestLockDuringBackupCheckLeavesNoCopy(t *testing.T) {
	captureNotice(t)
	path := currentJournalWithRow(t)
	spec := specAhead(addNickname)
	checks := 0
	spec.checkBackup = func(string, int) (int, error) { checks++; return 0, &fakeCodedError{code: 5} }
	_, err := openWith(path, spec)
	var up *UpgradeError
	if !errors.As(err, &up) || up.BackupPath != "" {
		t.Fatalf("Open = %v, want an *UpgradeError naming no backup", err)
	}
	if checks != 1 {
		t.Errorf("the journal was copied and checked %d times; a lock after the copy must not repeat it", checks)
	}
	if got := backupsOf(t, path); len(got) != 0 {
		t.Errorf("an unchecked copy was left behind: %v", got)
	}
}

// A failure after the upgrade committed must say so: the notice that reported
// it is long gone from the log, and the next open finds the journal current and
// stays silent.
func TestFailureAfterACommittedUpgradeSaysSo(t *testing.T) {
	err := afterUpgrade(13, 14, "j.db.v13-pre-v14-x", errors.New("journal: open j.db: database is locked"))
	for _, want := range []string{"database is locked", "already been upgraded from schema version 13 to 14", "j.db.v13-pre-v14-x"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	if plain := errors.New("x"); afterUpgrade(0, 14, "", plain) != plain {
		t.Error("an open that upgraded nothing must not claim it did")
	}
}

// The dedupe rests on VACUUM INTO writing the same bytes for the same content
// whatever the WAL's state. Pin that here, so a SQLite build where it stops
// being true fails loudly instead of silently turning the bound into one backup
// per attempt.
func TestVacuumIntoIsDeterministicForTheDedupe(t *testing.T) {
	path := currentJournalWithRow(t)
	copyOnce := func() []byte {
		dst := filepath.Join(t.TempDir(), "copy.db")
		db, err := sql.Open("sqlite", plainDSN(path))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.Exec("VACUUM INTO ?", dst); err != nil {
			t.Fatal(err)
		}
		return readFile(t, dst)
	}
	first := copyOnce()
	if !bytes.Equal(first, copyOnce()) {
		t.Fatal("two VACUUM INTO copies of an unchanged journal differ")
	}
	// Opening and closing through Open checkpoints and churns the WAL; the
	// logical content, and so the copy, must not change.
	j, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	j.Close()
	if !bytes.Equal(first, copyOnce()) {
		t.Fatal("a VACUUM INTO copy changed after an open and close that wrote nothing")
	}
}

// A failure before any copy was written costs nothing to repeat and is not an
// UpgradeError; one after a full copy was written is.
func TestOnlyFailuresAfterACompletedCopyAreUpgradeErrors(t *testing.T) {
	captureNotice(t)
	path := currentJournalWithRow(t)
	// A directory squatting on the backup name makes claiming it fail: no copy.
	fixedClock(t)
	for i := 1; i <= 100; i++ {
		name := fmt.Sprintf("%s.v%d-pre-v%d-20261003T123045Z", path, SchemaVersion, SchemaVersion+1)
		if i > 1 {
			name = fmt.Sprintf("%s-%03d", name, i)
		}
		if err := os.Mkdir(name, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	_, err := openWith(path, specAhead(addNickname))
	var up *UpgradeError
	if err == nil || errors.As(err, &up) {
		t.Fatalf("Open = %v, want a plain error for a failure before any copy was written", err)
	}
}

// Backing up happens under the same write lock as the upgrade, so openers of one
// old journal are serialized and exactly one of them takes the backup; the rest
// wait and find it upgraded.
func TestRacingOpenersLeaveExactlyOneBackupAndOneNotice(t *testing.T) {
	notice := captureNotice(t)
	path := currentJournalWithRow(t)
	const openers = 6
	var start, done sync.WaitGroup
	start.Add(1)
	errs := make([]error, openers)
	for i := range openers {
		done.Add(1)
		go func() {
			defer done.Done()
			start.Wait()
			j, err := openWith(path, specAhead(addNickname))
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
	if got := backupsOf(t, path); len(got) != 1 {
		t.Errorf("backups = %v, want exactly one: racing openers are serialized and only one backs up", got)
	}
	if lines := upgradedLines(notice.String()); lines != 1 {
		t.Errorf("notice = %q, want exactly one line", notice.String())
	}
}

// dedupeBackup keeps an earlier identical backup of the same upgrade and drops
// the fresh copy; with no twin it keeps the fresh copy.
func TestDedupeBackupKeepsTheEarlierTwin(t *testing.T) {
	captureNotice(t)
	path := currentJournalWithRow(t)
	spec := specAhead(addNickname)
	first, copied, err := takeBackup(path, SchemaVersion, spec)
	if err != nil || !copied || first == "" {
		t.Fatalf("takeBackup = %q, %v, %v", first, copied, err)
	}
	// A second copy of the unchanged journal is the same bytes: it collapses
	// onto the first.
	second, _, err := takeBackup(path, SchemaVersion, spec)
	if err != nil || second != first {
		t.Fatalf("second takeBackup = %q, %v; want the first copy %q", second, err, first)
	}
	if got := backupsOf(t, path); len(got) != 1 {
		t.Errorf("backups = %v, want one", got)
	}
}

// While another process holds the upgrade lock, an opener of the same old
// journal waits a few seconds and then fails with a clear error -- it does not
// hold its caller for the length of someone else's backup, and it changes
// nothing. Once the lock is released it upgrades normally.
func TestUpgradeLockSerializesOpenersAndFailsFast(t *testing.T) {
	probe, held, why, err := lockUpgrade(filepath.Join(t.TempDir(), "probe.db"), time.Second)
	if err != nil || !held {
		t.Skipf("no advisory file locks here (%v %s)", err, why)
	}
	probe()
	notice := captureNotice(t)
	path := currentJournalWithRow(t)
	unlock, _, _, err := lockUpgrade(path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	before := readFile(t, path)

	waiter := specAhead(addNickname)
	waiter.lockWait = lockWaitNoticeAfter + 500*time.Millisecond
	start := time.Now()
	_, err = openWith(path, waiter)
	if err == nil || !strings.Contains(err.Error(), "another process is upgrading") {
		t.Fatalf("Open with the lock held = %v, want an 'another process is upgrading' error", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("a contended Open took %v; it must give up after its short lock wait", took)
	}
	var up *UpgradeError
	if errors.As(err, &up) {
		t.Error("an Open that never copied the journal must not be an UpgradeError")
	}
	if !bytes.Equal(before, readFile(t, path)) || len(backupsOf(t, path)) != 0 || upgradedLines(notice.String()) != 0 {
		t.Error("a refused contended Open changed the journal, wrote a backup or reported an upgrade")
	}
	if !strings.Contains(notice.String(), "waiting for another process to finish upgrading") {
		t.Errorf("a waiter said nothing while it waited: %q", notice.String())
	}

	unlock()
	j, err := openWith(path, specAhead(addNickname))
	if err != nil {
		t.Fatalf("Open after the lock was released: %v", err)
	}
	j.Close()
	if got := userVersion(t, path); got != SchemaVersion+1 {
		t.Errorf("user_version = %d, want %d", got, SchemaVersion+1)
	}
}

// The lock file exists only to order the upgrade of an OLDER journal: creating a
// journal or opening a current one must not leave one behind.
func TestUpgradeLockFileOnlyForOlderJournals(t *testing.T) {
	captureNotice(t)
	path := filepath.Join(t.TempDir(), "journal.db")
	j, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	j.Close()
	j, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	j.Close()
	if _, err := os.Stat(path + upgradeLockSuffix); err == nil {
		t.Error("creating and reopening a current journal left an upgrade lock file")
	}

	old := currentJournalWithRow(t)
	j, err = openWith(old, specAhead(addNickname))
	if err != nil {
		t.Fatal(err)
	}
	j.Close()
	if info, err := os.Stat(old + upgradeLockSuffix); err == nil && info.Mode().Perm() != journalFileMode {
		t.Errorf("upgrade lock file mode = %v, want %v", info.Mode().Perm(), journalFileMode)
	}
}

// An opener that inspected an empty file and so decided no backup was needed must
// not go on to upgrade a journal another process has since created at an older
// version: that upgrade has no backup. initialize refuses it.
func TestInitializeRefusesAnOlderJournalItWasNotToldToBackUp(t *testing.T) {
	path := currentJournalWithRow(t)
	before := readFile(t, path)
	db, err := sql.Open("sqlite", sqliteDSN(path, walPragma, busyPragma))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	spec := specAhead(addNickname)
	if _, err := (&Journal{JournalPath: path, db: db}).initializeWaitingOutContention(spec, false); !errors.Is(err, errNeedsBackup) {
		t.Fatalf("initialize without a backup = %v, want errNeedsBackup", err)
	}
	db.Close()
	if !bytes.Equal(before, readFile(t, path)) {
		t.Error("a refused initialization changed the journal")
	}
}

// A process on a binary that predates the upgrade lock can upgrade the journal
// between an opener's inspection and its copy. That is a race, not a damaged
// copy: the copy is discarded and the caller looks again.
func TestCopyOfAJournalUpgradedBehindTheLocksBackIsDiscardedAsARace(t *testing.T) {
	captureNotice(t)
	spec := specAhead(addNickname)
	path := filepath.Join(t.TempDir(), "journal.db")
	j, err := openWith(path, spec) // already one version ahead
	if err != nil {
		t.Fatal(err)
	}
	j.Close()
	got, copied, err := takeBackup(path, SchemaVersion, spec) // inspected before that upgrade
	if !errors.Is(err, errJournalChanged) || got != "" || !copied {
		t.Fatalf("takeBackup = %q, %v, %v; want errJournalChanged and no kept copy", got, copied, err)
	}
	if left := backupsOf(t, path); len(left) != 0 {
		t.Errorf("a raced copy was kept: %v", left)
	}
}

// A copy is written under a .partial name and takes its backup name only once
// complete: a crash mid-copy leaves a *.partial file that is never mistaken for a
// backup. (Removing it is the lock-holding opener's job; see
// TestStalePartialsAreRemovedOnlyUnderTheLock.)
func TestBackupIsWrittenUnderAPartialNameUntilComplete(t *testing.T) {
	captureNotice(t)
	fixedClock(t)
	path := currentJournalWithRow(t)
	name := fmt.Sprintf("%s.v%d-pre-v%d-20261003T123045Z", path, SchemaVersion, SchemaVersion+1)
	// What a process killed mid-copy would have left behind.
	if err := os.WriteFile(name+partialSuffix, []byte("half a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, _, err := takeBackup(path, SchemaVersion, specAhead(addNickname))
	if err != nil {
		t.Fatal(err)
	}
	if got == name+partialSuffix || strings.HasSuffix(got, partialSuffix) {
		t.Fatalf("backup %q is a partial file", got)
	}
	if v, err := checkBackup(got, SchemaVersion); err != nil || v != SchemaVersion {
		t.Errorf("the backup does not check out: %d, %v", v, err)
	}
	if _, err := os.Stat(got + partialSuffix); err == nil {
		t.Error("the finished backup left its .partial file behind")
	}
	if _, err := os.Stat(name + partialSuffix); err != nil {
		t.Errorf("takeBackup removed the stranded partial; only a lock holder may: %v", err)
	}
}

// A copy stranded by a crash is removed whatever version pair it was for -- but
// only once it has gone quiet: one modified recently may belong to a live opener.
// This holds with the upgrade lock or without it.
func TestStalePartialsAreRemovedOnlyWhenQuiet(t *testing.T) {
	exists := func(f string) bool { _, err := os.Stat(f); return err == nil }
	for name, breakLock := range map[string]bool{"with the lock": false, "without the lock": true} {
		t.Run(name, func(t *testing.T) {
			captureNotice(t)
			path := currentJournalWithRow(t)
			old := path + ".v12-pre-v14-20260101T000000Z" + partialSuffix
			live := path + ".v13-pre-v14-20260101T000001Z" + partialSuffix
			lookalike := path + ".vX-pre-vY-sibling" + partialSuffix // not a version pair
			unrelated := path + ".notes"
			for f, body := range map[string]string{old: "died long ago", live: "being written now", lookalike: "someone else's", unrelated: "keep me"} {
				if err := os.WriteFile(f, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			longAgo := time.Now().Add(-2 * stalePartialAge)
			if err := os.Chtimes(old, longAgo, longAgo); err != nil {
				t.Fatal(err)
			}
			if breakLock {
				// A directory squatting on the lock file's name makes it unopenable.
				if err := os.Mkdir(path+upgradeLockSuffix, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			j, err := openWith(path, specAhead(addNickname))
			if err != nil {
				t.Fatal(err)
			}
			j.Close()
			if exists(old) {
				t.Error("a partial copy untouched for a long time was left on disk")
			}
			if !exists(live) {
				t.Error("a recently modified partial copy was removed: it may be in use")
			}
			if !exists(unrelated) || !exists(lookalike) {
				t.Error("a file that is not a version-pair partial was removed")
			}
		})
	}
}

// However a journal is spelled, its openers derive the same lock file, so they
// really do take turns: here a relative path and its absolute form contend.
func TestUpgradeLockIsSharedAcrossSpellingsOfOnePath(t *testing.T) {
	probe, held, _, err := lockUpgrade(filepath.Join(t.TempDir(), "probe.db"), time.Second)
	if err != nil || !held {
		t.Skip("no advisory file locks here")
	}
	probe()
	dir := t.TempDir()
	t.Chdir(dir)
	abs := filepath.Join(dir, "journal.db")
	if err := os.WriteFile(abs, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	unlock, held, _, err := lockUpgrade("./journal.db", time.Second)
	if err != nil || !held {
		t.Fatalf("first lock: %v %v", held, err)
	}
	defer unlock()
	if _, _, _, err := lockUpgrade(abs, 200*time.Millisecond); err == nil || !strings.Contains(err.Error(), "another process is upgrading") {
		t.Fatalf("locking the same journal by its absolute path = %v, want it to wait and give up", err)
	}
}

// Finishing a copy never replaces a backup that already sits at the final name:
// an opener that raced this one (without the lock) may have put one there.
func TestFinishBackupNeverOverwritesAnExistingBackup(t *testing.T) {
	dir := t.TempDir()
	partial := filepath.Join(dir, "journal.db.v13-pre-v14-X.partial")
	final := filepath.Join(dir, "journal.db.v13-pre-v14-X")
	if err := os.WriteFile(partial, []byte("new copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(final, []byte("someone else's finished backup"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := finishBackup(partial, final); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("finishBackup over an existing backup = %v, want fs.ErrExist", err)
	}
	if got := string(readFile(t, final)); got != "someone else's finished backup" {
		t.Errorf("the existing backup was overwritten: %q", got)
	}

	if err := os.Remove(final); err != nil {
		t.Fatal(err)
	}
	if err := finishBackup(partial, final); err != nil {
		t.Fatal(err)
	}
	if got := string(readFile(t, final)); got != "new copy" {
		t.Errorf("the finished backup holds %q", got)
	}
	if _, err := os.Stat(partial); err == nil {
		t.Error("the .partial was left behind after finishing")
	}
}

// wrap never invents a failure: after a discarded copy, a later success stays one.
func TestWrapOfNoErrorIsNoError(t *testing.T) {
	o := upgradeOutcome{copied: true}
	if err := o.wrap("journal.db", nil); err != nil {
		t.Fatalf("wrap(nil) = %v, want nil", err)
	}
}
