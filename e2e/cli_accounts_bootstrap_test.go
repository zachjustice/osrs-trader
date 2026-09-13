package e2e

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// `flip accounts bootstrap` creates this journal's one initial
// administrator. These tests exercise the real binary against a real
// journal.db: the command is the ONLY way an account comes to exist, so its
// black-box behavior -- what it writes, what it prints, and what it refuses
// -- is the whole contract.

// bootstrapNow is the frozen clock (FLIP_NOW, unix seconds) every case here
// runs under, so the stamped millisecond timestamps are assertable.
const bootstrapNow = 1787273002.0

// bootstrapNowMS is bootstrapNow in the milliseconds the schema stores.
const bootstrapNowMS = int64(1787273002000)

// sentinelPassword appears nowhere else in this repository or its fixtures,
// so finding it in output, an error, a process listing, or a stored row is
// unambiguous proof of a leak -- and not finding it is meaningful.
const sentinelPassword = "Zz-sentinel-pw-41d3c9f0-never-leak-me"

const (
	bootstrapEmail       = "Operator@Example.COM"
	bootstrapEmailKey    = "operator@example.com"
	bootstrapDisplayName = "Operator"
)

// exitAlreadyBootstrapped mirrors cmd/flip's ExitAlreadyBootstrapped: the
// status a repeat or losing invocation exits with, distinct from the generic
// failure status 1 so a retrying script never has to parse the message.
const exitAlreadyBootstrapped = 3

// identityTables are the four tables one successful bootstrap writes to.
var identityTables = []string{"users", "password_credentials", "security_events", "bootstrap_state"}

func bootstrapArgs() []string {
	return []string{"accounts", "bootstrap",
		"--email", bootstrapEmail,
		"--display-name", bootstrapDisplayName,
		"--password-stdin"}
}

// bootstrapOutput is the command's whole success shape: exactly these two
// fields, and nothing else.
type bootstrapOutput struct {
	UserID      string `json:"user_id"`
	SetupStatus string `json:"setup_status"`
}

// parseBootstrapOutput decodes stdout and proves it is EXACTLY
// {user_id, setup_status} -- no extra key, no extra line.
func parseBootstrapOutput(t *testing.T, res harness.Result) bootstrapOutput {
	t.Helper()
	lines := strings.Split(strings.TrimRight(res.Stdout, "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("stdout is %d lines, want exactly 1:\n%s", len(lines), res.Stdout)
	}
	var loose map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &loose); err != nil {
		t.Fatalf("stdout is not a JSON object: %v\n%s", err, res.Stdout)
	}
	if len(loose) != 2 || loose["user_id"] == nil || loose["setup_status"] == nil {
		t.Fatalf("stdout keys = %v, want exactly user_id and setup_status", loose)
	}
	var out bootstrapOutput
	if err := json.Unmarshal([]byte(lines[0]), &out); err != nil {
		t.Fatalf("decode stdout: %v", err)
	}
	if out.SetupStatus != "completed" {
		t.Errorf("setup_status = %q, want \"completed\"", out.SetupStatus)
	}
	if out.UserID == "" {
		t.Error("user_id is empty")
	}
	return out
}

// identityRecord is the created account as the database holds it -- the shape
// a fresh journal and a migrated proof-of-concept journal must both produce.
type identityRecord struct {
	UserID            string
	Email             string
	EmailKey          string
	DisplayName       string
	Status            string
	Role              string
	EmailVerifiedAtMS sql.NullInt64
	CreatedAtMS       int64
	UpdatedAtMS       int64
	CredentialUserID  string
	CredentialChanged int64
	EventType         string
	EventOutcome      string
	EventSubject      sql.NullString
	EventActor        sql.NullString
	EventRequestID    sql.NullString
	EventMetadata     string
	SetupSingleton    int
	SetupCompletedMS  int64
	SetupOwner        sql.NullString
	PasswordHash      string
}

func readIdentity(t *testing.T, db *sql.DB) identityRecord {
	t.Helper()
	var r identityRecord
	if err := db.QueryRow(`SELECT user_id, email, email_key, display_name, status, role,
		email_verified_at_ms, created_at_ms, updated_at_ms FROM users`).Scan(
		&r.UserID, &r.Email, &r.EmailKey, &r.DisplayName, &r.Status, &r.Role,
		&r.EmailVerifiedAtMS, &r.CreatedAtMS, &r.UpdatedAtMS); err != nil {
		t.Fatalf("read users row: %v", err)
	}
	if err := db.QueryRow(`SELECT user_id, password_hash, changed_at_ms FROM password_credentials`).
		Scan(&r.CredentialUserID, &r.PasswordHash, &r.CredentialChanged); err != nil {
		t.Fatalf("read password_credentials row: %v", err)
	}
	if err := db.QueryRow(`SELECT event_type, outcome, subject_user_id, actor_user_id,
		request_id, metadata_json FROM security_events`).Scan(
		&r.EventType, &r.EventOutcome, &r.EventSubject, &r.EventActor,
		&r.EventRequestID, &r.EventMetadata); err != nil {
		t.Fatalf("read security_events row: %v", err)
	}
	if err := db.QueryRow(`SELECT singleton, completed_at_ms, initial_owner_id FROM bootstrap_state`).
		Scan(&r.SetupSingleton, &r.SetupCompletedMS, &r.SetupOwner); err != nil {
		t.Fatalf("read bootstrap_state row: %v", err)
	}
	return r
}

// shape is the identity record with every value that is unpredictable by
// construction removed -- the random user id, the references to it, and the
// independently salted hash -- so two journals bootstrapped from different
// starting points can be compared field for field.
func (r identityRecord) shape() identityRecord {
	r.UserID = ""
	r.CredentialUserID = ""
	r.PasswordHash = ""
	r.EventSubject = sql.NullString{}
	r.SetupOwner = sql.NullString{}
	return r
}

func identityCounts(t *testing.T, db *sql.DB) [4]int {
	t.Helper()
	var counts [4]int
	for i, table := range identityTables {
		if err := db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&counts[i]); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
	}
	return counts
}

// assertNothingCreated proves the run wrote no identity rows -- including the
// case where it failed before ever opening the journal, so journal.db does
// not exist at all. A missing file is the strongest form of "nothing was
// created", not a reason to fail on an open error.
func assertNothingCreated(t *testing.T, w *harness.Workdir) {
	t.Helper()
	if _, err := os.Stat(w.JournalPath()); errors.Is(err, fs.ErrNotExist) {
		return
	}
	db := harness.OpenJournalDBAsIs(t, w.JournalPath())
	if counts := identityCounts(t, db); counts != [4]int{0, 0, 0, 0} {
		t.Fatalf("row counts = %v, want nothing created", counts)
	}
}

// assertIdentityIsTheBootstrappedAdmin checks everything about the created
// record that does not depend on which journal it was created in.
func assertIdentityIsTheBootstrappedAdmin(t *testing.T, got identityRecord, userID string) {
	t.Helper()
	if got.UserID != userID {
		t.Errorf("users.user_id = %q, want the reported %q", got.UserID, userID)
	}
	if got.Role != "admin" {
		t.Errorf("role = %q, want admin", got.Role)
	}
	if got.Status != "pending" {
		t.Errorf("status = %q, want pending", got.Status)
	}
	if got.EmailVerifiedAtMS.Valid {
		t.Errorf("email_verified_at_ms = %d, want NULL", got.EmailVerifiedAtMS.Int64)
	}
	if got.Email != bootstrapEmail {
		t.Errorf("email = %q, want the trimmed display form %q", got.Email, bootstrapEmail)
	}
	if got.EmailKey != bootstrapEmailKey {
		t.Errorf("email_key = %q, want the lowercased lookup form %q", got.EmailKey, bootstrapEmailKey)
	}
	if got.DisplayName != bootstrapDisplayName {
		t.Errorf("display_name = %q, want %q", got.DisplayName, bootstrapDisplayName)
	}
	if got.CreatedAtMS != bootstrapNowMS || got.UpdatedAtMS != bootstrapNowMS {
		t.Errorf("user timestamps = (%d, %d), want both %d", got.CreatedAtMS, got.UpdatedAtMS, bootstrapNowMS)
	}
	if got.CredentialUserID != userID {
		t.Errorf("password_credentials.user_id = %q, want %q", got.CredentialUserID, userID)
	}
	if got.CredentialChanged != bootstrapNowMS {
		t.Errorf("changed_at_ms = %d, want %d", got.CredentialChanged, bootstrapNowMS)
	}
	if got.EventType != "bootstrap.admin_created" || got.EventOutcome != "success" {
		t.Errorf("security event = (%q, %q), want (bootstrap.admin_created, success)", got.EventType, got.EventOutcome)
	}
	if !got.EventSubject.Valid || got.EventSubject.String != userID {
		t.Errorf("security_events.subject_user_id = %v, want %q", got.EventSubject, userID)
	}
	if got.EventActor.Valid {
		t.Errorf("security_events.actor_user_id = %q, want NULL", got.EventActor.String)
	}
	if got.EventRequestID.Valid {
		t.Errorf("security_events.request_id = %q, want NULL", got.EventRequestID.String)
	}
	if got.SetupSingleton != 1 || got.SetupCompletedMS != bootstrapNowMS {
		t.Errorf("bootstrap_state = (%d, %d), want (1, %d)", got.SetupSingleton, got.SetupCompletedMS, bootstrapNowMS)
	}
	if !got.SetupOwner.Valid || got.SetupOwner.String != userID {
		t.Errorf("bootstrap_state.initial_owner_id = %v, want %q", got.SetupOwner, userID)
	}
	assertMetadataIsAllowlisted(t, got.EventMetadata)
}

// assertMetadataIsAllowlisted proves security_events.metadata_json carries
// exactly the allowlisted fields and nothing personal -- no email, no
// credential material, no request body.
func assertMetadataIsAllowlisted(t *testing.T, metadata string) {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal([]byte(metadata), &fields); err != nil {
		t.Fatalf("metadata_json is not a JSON object: %v (%q)", err, metadata)
	}
	want := map[string]any{"source": "cli", "role": "admin", "status": "pending"}
	if len(fields) != len(want) {
		t.Fatalf("metadata_json = %v, want exactly %v", fields, want)
	}
	for k, v := range want {
		if fields[k] != v {
			t.Errorf("metadata_json[%q] = %v, want %v", k, fields[k], v)
		}
	}
	assertNoSecrets(t, "metadata_json", metadata)
}

// assertNoSecrets fails if text contains the sentinel password, the
// operator's email, or any recognizable credential encoding.
func assertNoSecrets(t *testing.T, what, text string) {
	t.Helper()
	lower := strings.ToLower(text)
	for _, forbidden := range []string{sentinelPassword, bootstrapEmail, "argon2id", "$m=", "salt"} {
		if strings.Contains(lower, strings.ToLower(forbidden)) {
			t.Errorf("%s leaks %q:\n%s", what, forbidden, text)
		}
	}
}

// assertErrorIsRedacted proves a failure message names no SQL, no driver
// detail, and no personal value.
func assertErrorIsRedacted(t *testing.T, text string) {
	t.Helper()
	lower := strings.ToLower(text)
	for _, forbidden := range []string{
		sentinelPassword, "intruder@example.com", "operator@example.com",
		"insert", "select", "sqlite", "constraint", "bootstrap_state", "users(",
	} {
		if strings.Contains(lower, strings.ToLower(forbidden)) {
			t.Errorf("error output leaks %q:\n%s", forbidden, text)
		}
	}
}

func TestAccountsBootstrapCreatesPendingAdminOnAFreshJournal(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})

	res := w.RunStdin(t, []byte(sentinelPassword), "", bootstrapNow, bootstrapArgs()...)
	if res.ExitCode != 0 {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	if res.Stderr != "" {
		t.Errorf("stderr = %q, want empty", res.Stderr)
	}
	out := parseBootstrapOutput(t, res)
	assertNoSecrets(t, "stdout", res.Stdout)
	assertNoSecrets(t, "stderr", res.Stderr)

	db := harness.OpenJournalDBAsIs(t, w.JournalPath())
	if counts := identityCounts(t, db); counts != [4]int{1, 1, 1, 1} {
		t.Fatalf("row counts = %v, want one user, credential, event and marker", counts)
	}
	got := readIdentity(t, db)
	assertIdentityIsTheBootstrappedAdmin(t, got, out.UserID)
	if strings.Contains(got.PasswordHash, sentinelPassword) {
		t.Error("password_credentials.password_hash contains the plaintext password")
	}
}

// TestAccountsBootstrapRefusesTheProofOfConceptJournalWithoutTouchingIt
// pins what happens when setup meets an unconverted journal.
//
// Bootstrap used to be the one command that could add tables to a
// proof-of-concept journal, and that was deliberate: it is a setup step, and
// the identity tables were purely additive. The owned schema is not
// additive -- every personal table changes shape and gains an owner -- so
// no ordinary command may open that journal any more, bootstrap included.
// It refuses, names the conversion command, and leaves every trade record
// exactly as it found it.
//
// The sequencing this implies is the intended one: an operator bootstraps
// their account BEFORE the owned schema lands (that is what makes the
// supported conversion source "version 6 plus the identity tables"), then
// converts with `accounts migrate-owner`.
func TestAccountsBootstrapRefusesTheProofOfConceptJournalWithoutTouchingIt(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	harness.SeedV6Journal(t, w.JournalPath())

	before := func() string {
		db := harness.OpenJournalDBAsIs(t, w.JournalPath())
		return harness.PersonalRowSnapshot(t, db, harness.V6PersonalTables)
	}()
	if !strings.Contains(before, "Nature rune") {
		t.Fatalf("the v6 fixture seeded no recognizable trade records:\n%s", before)
	}

	res := w.RunStdin(t, []byte(sentinelPassword), "", bootstrapNow, bootstrapArgs()...)
	if res.ExitCode == 0 {
		t.Fatalf("expected bootstrap to refuse a proof-of-concept journal, got exit 0\nstdout:\n%s", res.Stdout)
	}
	if res.Stdout != "" {
		t.Errorf("a refused bootstrap wrote to stdout: %q", res.Stdout)
	}
	if !strings.Contains(res.Stderr, "accounts migrate-owner") {
		t.Errorf("stderr = %q, want the owner-migration guidance", res.Stderr)
	}

	db := harness.OpenJournalDBAsIs(t, w.JournalPath())
	if after := harness.PersonalRowSnapshot(t, db, harness.V6PersonalTables); after != before {
		t.Errorf("a refused bootstrap changed the trade records\nbefore:\n%s\nafter:\n%s", before, after)
	}
	for _, table := range identityTables {
		var count int
		err := db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&count)
		if err != nil {
			t.Fatalf("inspect %s: %v", table, err)
		}
		if count != 0 {
			t.Errorf("a refused bootstrap created the %s table", table)
		}
	}
}

func TestAccountsBootstrapRepeatedFailsClosed(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})

	first := w.RunStdin(t, []byte(sentinelPassword), "", bootstrapNow, bootstrapArgs()...)
	if first.ExitCode != 0 {
		t.Fatalf("first bootstrap exit %d\nstderr:\n%s", first.ExitCode, first.Stderr)
	}
	firstOut := parseBootstrapOutput(t, first)
	db := harness.OpenJournalDBAsIs(t, w.JournalPath())
	before := harness.PersonalRowSnapshot(t, db, identityTables)

	// A different operator, a different password, a later clock: none of it
	// may displace the account that already won.
	second := w.RunStdin(t, []byte("a-completely-different-password"), "", bootstrapNow+3600,
		"accounts", "bootstrap", "--email", "intruder@example.com",
		"--display-name", "Intruder", "--password-stdin")
	if second.ExitCode != exitAlreadyBootstrapped {
		t.Fatalf("second bootstrap exit %d, want %d\nstdout:\n%s\nstderr:\n%s",
			second.ExitCode, exitAlreadyBootstrapped, second.Stdout, second.Stderr)
	}
	if second.Stdout != "" {
		t.Errorf("a refused bootstrap wrote to stdout: %q", second.Stdout)
	}
	if !strings.Contains(second.Stderr, "already has its initial administrator") {
		t.Errorf("stderr = %q, want the typed already-bootstrapped message", second.Stderr)
	}
	assertErrorIsRedacted(t, second.Stderr)

	if after := harness.PersonalRowSnapshot(t, db, identityTables); after != before {
		t.Errorf("the refused bootstrap changed durable state\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if got := readIdentity(t, db); got.UserID != firstOut.UserID {
		t.Errorf("surviving user_id = %q, want the original winner %q", got.UserID, firstOut.UserID)
	}
}

func TestAccountsBootstrapConcurrentInvocationsLeaveExactlyOneAdministrator(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})

	// Each contender is a separate OS process holding its own connection.
	// They block reading the password from standard input, so closing every
	// pipe at once releases them onto the transaction together -- that, not
	// process start order, is what makes this a race.
	const contenders = 5
	procs := make([]*harness.Process, contenders)
	for i := range procs {
		procs[i] = w.StartStdinPipe(t, "", bootstrapNow,
			"accounts", "bootstrap",
			"--email", fmt.Sprintf("operator+%d@example.com", i),
			"--display-name", fmt.Sprintf("Operator %d", i),
			"--password-stdin")
		procs[i].Write([]byte(sentinelPassword))
	}
	// Give every child time to reach its blocking read before any is released.
	time.Sleep(250 * time.Millisecond)

	results := make([]harness.Result, contenders)
	var wg sync.WaitGroup
	for i, p := range procs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p.CloseStdin()
			results[i] = p.Wait()
		}()
	}
	wg.Wait()

	winners, losers := 0, 0
	for i, res := range results {
		switch res.ExitCode {
		case 0:
			winners++
			parseBootstrapOutput(t, res)
		case exitAlreadyBootstrapped:
			losers++
			assertErrorIsRedacted(t, res.Stderr)
			if res.Stdout != "" {
				t.Errorf("contender %d lost but wrote to stdout: %q", i, res.Stdout)
			}
		default:
			t.Errorf("contender %d exited %d\nstdout:\n%s\nstderr:\n%s",
				i, res.ExitCode, res.Stdout, res.Stderr)
		}
	}
	if winners != 1 {
		t.Fatalf("winners = %d, want exactly 1", winners)
	}
	if losers != contenders-1 {
		t.Fatalf("losers = %d, want %d", losers, contenders-1)
	}

	// The assertion is the durable end state, not which contender won.
	db := harness.OpenJournalDBAsIs(t, w.JournalPath())
	if counts := identityCounts(t, db); counts != [4]int{1, 1, 1, 1} {
		t.Fatalf("row counts = %v, want exactly one of each", counts)
	}
	got := readIdentity(t, db)
	if got.Role != "admin" || got.Status != "pending" {
		t.Errorf("surviving account = (%s, %s), want (admin, pending)", got.Role, got.Status)
	}
	if !got.SetupOwner.Valid || got.SetupOwner.String != got.UserID {
		t.Errorf("bootstrap_state.initial_owner_id = %v, want the surviving user %q", got.SetupOwner, got.UserID)
	}
	if got.CredentialUserID != got.UserID || !got.EventSubject.Valid || got.EventSubject.String != got.UserID {
		t.Error("the credential and audit event do not belong to the surviving account")
	}
}

func TestAccountsBootstrapPasswordNeverReachesArgvOrTheProcessListing(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})

	p := w.StartStdinPipe(t, "", bootstrapNow, bootstrapArgs()...)
	p.Write([]byte(sentinelPassword))

	// Sample the live process's command line as the OPERATING SYSTEM reports
	// it, while it is still blocked reading the password, so this is a fact
	// about the running process rather than about the args the harness chose.
	sampled := false
	for range 20 {
		args := harness.ProcessArgs(t, p.PID)
		if args == "" {
			time.Sleep(25 * time.Millisecond)
			continue
		}
		sampled = true
		if strings.Contains(args, sentinelPassword) {
			t.Fatalf("the password appears in the process listing: %s", args)
		}
		if !strings.Contains(args, "bootstrap") {
			t.Fatalf("sampled the wrong process: %s", args)
		}
		break
	}
	if !sampled {
		t.Fatal("never observed the bootstrap process in the process listing")
	}

	p.CloseStdin()
	res := p.Wait()
	if res.ExitCode != 0 {
		t.Fatalf("exit %d\nstderr:\n%s", res.ExitCode, res.Stderr)
	}
	assertNoSecrets(t, "stdout", res.Stdout)
	assertNoSecrets(t, "stderr", res.Stderr)

	db := harness.OpenJournalDBAsIs(t, w.JournalPath())
	got := readIdentity(t, db)
	assertNoSecrets(t, "security_events.metadata_json", got.EventMetadata)
	if strings.Contains(got.PasswordHash, sentinelPassword) {
		t.Error("the stored credential contains the plaintext password")
	}
}

func TestAccountsBootstrapRefusesAPasswordOnTheCommandLine(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})

	// There is deliberately no argv surface for the password at all.
	res := w.RunStdin(t, nil, "", bootstrapNow,
		"accounts", "bootstrap", "--email", bootstrapEmail,
		"--display-name", bootstrapDisplayName, "--password", sentinelPassword)
	if res.ExitCode == 0 {
		t.Fatalf("a --password flag was accepted:\n%s", res.Stdout)
	}
	if !strings.Contains(res.Stderr, "unknown flag: --password") {
		t.Errorf("stderr = %q, want an unknown-flag rejection", res.Stderr)
	}

	// And omitting --password-stdin is refused rather than silently reading
	// an empty password.
	res = w.RunStdin(t, nil, "", bootstrapNow,
		"accounts", "bootstrap", "--email", bootstrapEmail, "--display-name", bootstrapDisplayName)
	if res.ExitCode != 1 {
		t.Fatalf("exit %d, want 1\nstdout:\n%s\nstderr:\n%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "--password-stdin is required") {
		t.Errorf("stderr = %q, want the --password-stdin requirement", res.Stderr)
	}

	assertNothingCreated(t, w)
}

func TestAccountsBootstrapRejectsInvalidIdentityWithoutWritingAnything(t *testing.T) {
	cases := map[string]struct {
		args     []string
		password string
		wantErr  string
	}{
		"malformed email": {
			[]string{"accounts", "bootstrap", "--email", "not-an-email",
				"--display-name", bootstrapDisplayName, "--password-stdin"},
			sentinelPassword, "invalid email",
		},
		"empty display name": {
			[]string{"accounts", "bootstrap", "--email", bootstrapEmail,
				"--display-name", "   ", "--password-stdin"},
			sentinelPassword, "invalid display name",
		},
		"empty password": {
			bootstrapArgs(), "\n", "empty password",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			w := harness.NewWorkdir(t)
			w.WriteConfig(t, harness.Config{})
			res := w.RunStdin(t, []byte(tc.password), "", bootstrapNow, tc.args...)
			if res.ExitCode != 1 {
				t.Fatalf("exit %d, want 1\nstdout:\n%s\nstderr:\n%s", res.ExitCode, res.Stdout, res.Stderr)
			}
			if res.Stdout != "" {
				t.Errorf("stdout = %q, want empty", res.Stdout)
			}
			if !strings.Contains(res.Stderr, tc.wantErr) {
				t.Errorf("stderr = %q, want it to contain %q", res.Stderr, tc.wantErr)
			}
			assertErrorIsRedacted(t, res.Stderr)
			assertNothingCreated(t, w)
		})
	}
}

// The delimiter rules themselves -- exactly one trailing newline, a "\r"
// only when a "\n" followed it, nothing else trimmed -- are pinned in
// cmd/flip/accounts_test.go, not here. This module is hermetic and has no
// access to internal/auth, so it can read the stored Argon2id hash but can
// never verify a candidate password against it; what it CAN prove is that a
// piped password with surrounding spaces is accepted end to end and that
// each credential is independently salted.
func TestAccountsBootstrapAcceptsAPipedPasswordAndSaltsEachCredential(t *testing.T) {
	// A password piped by `echo` arrives with a trailing newline that is a
	// delimiter, not content; everything else is the password verbatim,
	// surrounding spaces included.
	const padded = "  spaces matter  "
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	if res := w.RunStdin(t, []byte(padded+"\r\n"), "", bootstrapNow, bootstrapArgs()...); res.ExitCode != 0 {
		t.Fatalf("exit %d\nstderr:\n%s", res.ExitCode, res.Stderr)
	}

	db := harness.OpenJournalDBAsIs(t, w.JournalPath())
	var hash string
	if err := db.QueryRow(`SELECT password_hash FROM password_credentials`).Scan(&hash); err != nil {
		t.Fatalf("read credential: %v", err)
	}
	if strings.Contains(hash, padded) {
		t.Error("password_hash contains the plaintext password")
	}

	// Hashing the same password into a second journal must produce a
	// different stored value: the salts are independent per credential.
	other := harness.NewWorkdir(t)
	other.WriteConfig(t, harness.Config{})
	if res := other.RunStdin(t, []byte(padded+"\n"), "", bootstrapNow, bootstrapArgs()...); res.ExitCode != 0 {
		t.Fatalf("second exit %d\nstderr:\n%s", res.ExitCode, res.Stderr)
	}
	otherDB := harness.OpenJournalDBAsIs(t, other.JournalPath())
	var otherHash string
	if err := otherDB.QueryRow(`SELECT password_hash FROM password_credentials`).Scan(&otherHash); err != nil {
		t.Fatalf("read second credential: %v", err)
	}
	if hash == otherHash {
		t.Error("the same password hashed to the same stored value twice (salts are not independent)")
	}
}
