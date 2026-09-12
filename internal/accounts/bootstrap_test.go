package accounts

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

// sentinelPassword is a value that appears nowhere else in this repository,
// so a test can assert its absence from an error string or a stored row and
// know the absence is meaningful.
const sentinelPassword = "Zz-sentinel-pw-41d3c9f0-never-store-me"

func openTestJournal(t *testing.T) *journal.Journal {
	t.Helper()
	j, err := journal.Open(filepath.Join(t.TempDir(), "journal.db"))
	if err != nil {
		t.Fatalf("open journal: %v", err)
	}
	t.Cleanup(func() { j.Close() })
	return j
}

func validRequest() BootstrapRequest {
	return BootstrapRequest{
		Email:       "  Operator@Example.COM  ",
		DisplayName: "  Operator  ",
		Password:    []byte(sentinelPassword),
		NowMS:       1_700_000_000_000,
	}
}

type identityRow struct {
	userID            string
	email             string
	emailKey          string
	displayName       string
	status            string
	role              string
	emailVerifiedAtMS sql.NullInt64
	createdAtMS       int64
	updatedAtMS       int64
}

func readSoleUser(t *testing.T, db *sql.DB) identityRow {
	t.Helper()
	var r identityRow
	if err := db.QueryRow(`SELECT user_id, email, email_key, display_name, status, role,
		email_verified_at_ms, created_at_ms, updated_at_ms FROM users`).Scan(
		&r.userID, &r.email, &r.emailKey, &r.displayName, &r.status, &r.role,
		&r.emailVerifiedAtMS, &r.createdAtMS, &r.updatedAtMS); err != nil {
		t.Fatalf("read sole user: %v", err)
	}
	return r
}

func countRows(t *testing.T, db *sql.DB, table string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// identityCounts is the four-row set the bootstrap transaction writes: all
// four land together or none of them do.
func identityCounts(t *testing.T, db *sql.DB) [4]int {
	t.Helper()
	return [4]int{
		countRows(t, db, "users"),
		countRows(t, db, "password_credentials"),
		countRows(t, db, "security_events"),
		countRows(t, db, "bootstrap_state"),
	}
}

func TestBootstrapCreatesPendingAdmin(t *testing.T) {
	j := openTestJournal(t)
	db := j.DB()

	got, err := Bootstrap(context.Background(), db, validRequest())
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	if got.UserID == "" {
		t.Fatal("Bootstrap returned an empty UserID")
	}
	if got.SetupStatus != SetupStatusCompleted {
		t.Errorf("SetupStatus = %q, want %q", got.SetupStatus, SetupStatusCompleted)
	}

	row := readSoleUser(t, db)
	if row.userID != string(got.UserID) {
		t.Errorf("stored user_id = %q, want %q", row.userID, got.UserID)
	}
	if row.role != string(auth.RoleAdmin) {
		t.Errorf("role = %q, want %q", row.role, auth.RoleAdmin)
	}
	if row.status != string(auth.StatusPending) {
		t.Errorf("status = %q, want %q", row.status, auth.StatusPending)
	}
	if row.emailVerifiedAtMS.Valid {
		t.Errorf("email_verified_at_ms = %d, want NULL", row.emailVerifiedAtMS.Int64)
	}
	// NormalizeEmail trims for display and additionally lowercases for the key.
	if row.email != "Operator@Example.COM" {
		t.Errorf("email = %q, want the trimmed display form", row.email)
	}
	if row.emailKey != "operator@example.com" {
		t.Errorf("email_key = %q, want the lowercased lookup form", row.emailKey)
	}
	if row.displayName != "Operator" {
		t.Errorf("display_name = %q, want the trimmed label", row.displayName)
	}
	if row.createdAtMS != 1_700_000_000_000 || row.updatedAtMS != 1_700_000_000_000 {
		t.Errorf("timestamps = (%d, %d), want both 1700000000000", row.createdAtMS, row.updatedAtMS)
	}

	if counts := identityCounts(t, db); counts != [4]int{1, 1, 1, 1} {
		t.Fatalf("row counts = %v, want one of each", counts)
	}
}

func TestBootstrapStoresAVerifiableCredentialAndNeverThePassword(t *testing.T) {
	j := openTestJournal(t)
	db := j.DB()

	res, err := Bootstrap(context.Background(), db, validRequest())
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}

	var userID, hash string
	var changedAt int64
	if err := db.QueryRow(`SELECT user_id, password_hash, changed_at_ms FROM password_credentials`).
		Scan(&userID, &hash, &changedAt); err != nil {
		t.Fatalf("read credential: %v", err)
	}
	if userID != string(res.UserID) {
		t.Errorf("credential user_id = %q, want %q", userID, res.UserID)
	}
	if changedAt != 1_700_000_000_000 {
		t.Errorf("changed_at_ms = %d, want 1700000000000", changedAt)
	}
	if strings.Contains(hash, sentinelPassword) {
		t.Fatal("password_hash contains the plaintext password")
	}
	stored := auth.EncodedHash(hash)
	if _, err := auth.VerifyPassword([]byte(sentinelPassword), &stored); err != nil {
		t.Fatalf("stored credential does not verify the bootstrap password: %v", err)
	}
	if _, err := auth.VerifyPassword([]byte("wrong-password"), &stored); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("wrong password verify error = %v, want ErrInvalidCredentials", err)
	}
}

func TestBootstrapRecordsAnAllowlistedSecurityEvent(t *testing.T) {
	j := openTestJournal(t)
	db := j.DB()

	res, err := Bootstrap(context.Background(), db, validRequest())
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}

	var eventID, eventType, outcome, metadata string
	var occurredAt int64
	var actor, subject, requestID sql.NullString
	if err := db.QueryRow(`SELECT event_id, occurred_at_ms, actor_user_id, subject_user_id,
		event_type, outcome, request_id, metadata_json FROM security_events`).Scan(
		&eventID, &occurredAt, &actor, &subject, &eventType, &outcome, &requestID, &metadata); err != nil {
		t.Fatalf("read security event: %v", err)
	}
	if eventID == "" {
		t.Error("event_id is empty")
	}
	if occurredAt != 1_700_000_000_000 {
		t.Errorf("occurred_at_ms = %d, want 1700000000000", occurredAt)
	}
	if actor.Valid {
		t.Errorf("actor_user_id = %q, want NULL (no authenticated principal bootstraps)", actor.String)
	}
	if !subject.Valid || subject.String != string(res.UserID) {
		t.Errorf("subject_user_id = %v, want %q", subject, res.UserID)
	}
	if eventType != EventTypeBootstrapAdminCreated {
		t.Errorf("event_type = %q, want %q", eventType, EventTypeBootstrapAdminCreated)
	}
	if outcome != OutcomeSuccess {
		t.Errorf("outcome = %q, want %q", outcome, OutcomeSuccess)
	}
	if requestID.Valid {
		t.Errorf("request_id = %q, want NULL (there is no request)", requestID.String)
	}

	// The allowlist is the whole point: metadata_json must carry exactly
	// these keys, and never email, credential material, IPs or cookies.
	var fields map[string]any
	if err := json.Unmarshal([]byte(metadata), &fields); err != nil {
		t.Fatalf("metadata_json is not an object: %v", err)
	}
	want := map[string]any{"source": "cli", "role": "admin", "status": "pending"}
	if len(fields) != len(want) {
		t.Fatalf("metadata_json keys = %v, want exactly %v", fields, want)
	}
	for k, v := range want {
		if fields[k] != v {
			t.Errorf("metadata_json[%q] = %v, want %v", k, fields[k], v)
		}
	}
	for _, forbidden := range []string{sentinelPassword, "operator@example.com", "Operator@Example.COM"} {
		if strings.Contains(strings.ToLower(metadata), strings.ToLower(forbidden)) {
			t.Errorf("metadata_json leaks %q", forbidden)
		}
	}
}

func TestBootstrapMarksBootstrapStateCompleted(t *testing.T) {
	j := openTestJournal(t)
	db := j.DB()

	res, err := Bootstrap(context.Background(), db, validRequest())
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}

	var singleton int
	var completedAt int64
	var owner sql.NullString
	if err := db.QueryRow(`SELECT singleton, completed_at_ms, initial_owner_id FROM bootstrap_state`).
		Scan(&singleton, &completedAt, &owner); err != nil {
		t.Fatalf("read bootstrap_state: %v", err)
	}
	if singleton != 1 {
		t.Errorf("singleton = %d, want 1", singleton)
	}
	if completedAt != 1_700_000_000_000 {
		t.Errorf("completed_at_ms = %d, want 1700000000000", completedAt)
	}
	if !owner.Valid || owner.String != string(res.UserID) {
		t.Errorf("initial_owner_id = %v, want %q", owner, res.UserID)
	}
}

func TestBootstrapTwiceFailsClosedAndChangesNothing(t *testing.T) {
	j := openTestJournal(t)
	db := j.DB()

	first, err := Bootstrap(context.Background(), db, validRequest())
	if err != nil {
		t.Fatalf("first Bootstrap: %v", err)
	}
	before := snapshotIdentity(t, db)

	second := validRequest()
	second.Email = "intruder@example.com"
	second.DisplayName = "Intruder"
	second.Password = []byte("a-different-password")
	second.NowMS = 1_700_000_999_000
	res, err := Bootstrap(context.Background(), db, second)
	if !errors.Is(err, ErrAlreadyBootstrapped) {
		t.Fatalf("second Bootstrap error = %v, want ErrAlreadyBootstrapped", err)
	}
	if res != (BootstrapResult{}) {
		t.Errorf("second Bootstrap result = %+v, want the zero value", res)
	}
	if got := snapshotIdentity(t, db); got != before {
		t.Errorf("identity state changed:\n got %q\nwant %q", got, before)
	}
	if readSoleUser(t, db).userID != string(first.UserID) {
		t.Error("the winning administrator was replaced")
	}
}

func TestAlreadyBootstrappedErrorIsRedacted(t *testing.T) {
	j := openTestJournal(t)
	db := j.DB()

	if _, err := Bootstrap(context.Background(), db, validRequest()); err != nil {
		t.Fatalf("first Bootstrap: %v", err)
	}
	_, err := Bootstrap(context.Background(), db, validRequest())
	if err == nil {
		t.Fatal("expected an error")
	}
	assertRedacted(t, err.Error())
}

func assertRedacted(t *testing.T, text string) {
	t.Helper()
	lower := strings.ToLower(text)
	for _, forbidden := range []string{
		sentinelPassword, "operator@example.com", "argon2id",
		"insert", "select", "sqlite", "constraint", "bootstrap_state", "users(",
	} {
		if strings.Contains(lower, strings.ToLower(forbidden)) {
			t.Errorf("error text %q leaks %q", text, forbidden)
		}
	}
}

// snapshotIdentity renders every identity row with SQLite's own quote()
// representation, so NULL/integer/text identity survives the comparison
// without being converted through Go types.
func snapshotIdentity(t *testing.T, db *sql.DB) string {
	t.Helper()
	var b strings.Builder
	queries := []string{
		`SELECT quote(user_id)||quote(email)||quote(email_key)||quote(display_name)||
			quote(status)||quote(role)||quote(email_verified_at_ms)||quote(created_at_ms)||
			quote(updated_at_ms) FROM users ORDER BY user_id`,
		`SELECT quote(user_id)||quote(password_hash)||quote(changed_at_ms)
			FROM password_credentials ORDER BY user_id`,
		`SELECT quote(event_id)||quote(occurred_at_ms)||quote(actor_user_id)||
			quote(subject_user_id)||quote(event_type)||quote(outcome)||quote(request_id)||
			quote(metadata_json) FROM security_events ORDER BY event_id`,
		`SELECT quote(singleton)||quote(completed_at_ms)||quote(initial_owner_id)
			FROM bootstrap_state ORDER BY singleton`,
	}
	for _, q := range queries {
		rows, err := db.Query(q)
		if err != nil {
			t.Fatalf("snapshot query: %v", err)
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				rows.Close()
				t.Fatalf("scan snapshot: %v", err)
			}
			b.WriteString(line)
			b.WriteString("\n")
		}
		rows.Close()
		b.WriteString("--\n")
	}
	return b.String()
}

func TestBootstrapConcurrentlyLeavesExactlyOneAdministrator(t *testing.T) {
	j := openTestJournal(t)
	db := j.DB()

	// Every contender is held at the transaction boundary until all of them
	// have reached it, then released together -- so this is a race over the
	// bootstrap_state transition itself, not over goroutine start order.
	const contenders = 6
	var arrived sync.WaitGroup
	arrived.Add(contenders)
	release := make(chan struct{})
	t.Cleanup(func() { stageHook = nil })
	stageHook = func(s stage) error {
		if s == stageBeforeBegin {
			arrived.Done()
			<-release
		}
		return nil
	}

	var done sync.WaitGroup
	results := make([]error, contenders)
	ids := make([]auth.UserID, contenders)
	for i := range contenders {
		done.Add(1)
		go func() {
			defer done.Done()
			req := validRequest()
			req.Email = "operator@example.com"
			res, err := bootstrapRetryingBusy(t, db, req)
			results[i], ids[i] = err, res.UserID
		}()
	}
	arrived.Wait()
	close(release)
	done.Wait()

	winners := 0
	for i, err := range results {
		switch {
		case err == nil:
			winners++
			if ids[i] == "" {
				t.Error("a winning Bootstrap returned an empty UserID")
			}
		case errors.Is(err, ErrAlreadyBootstrapped):
			if ids[i] != "" {
				t.Error("a losing Bootstrap returned a UserID")
			}
		default:
			t.Errorf("contender %d: unexpected error %v", i, err)
		}
	}
	if winners != 1 {
		t.Fatalf("winners = %d, want exactly 1", winners)
	}
	if counts := identityCounts(t, db); counts != [4]int{1, 1, 1, 1} {
		t.Fatalf("row counts = %v, want one of each", counts)
	}
	// The durable end state is the assertion; which contender won is not.
	winner := readSoleUser(t, db)
	if winner.role != string(auth.RoleAdmin) || winner.status != string(auth.StatusPending) {
		t.Errorf("surviving account = (%s, %s), want (admin, pending)", winner.role, winner.status)
	}
}

// bootstrapRetryingBusy retries past auth.ErrPasswordHashBusy, which this
// test would otherwise hit whenever the number of contenders exceeds
// internal/auth's hashing-concurrency bound. A contender that never got a
// hashing slot never reached the transaction, so counting it as a "loser"
// would quietly weaken the race this test exists to run.
func bootstrapRetryingBusy(t *testing.T, db *sql.DB, req BootstrapRequest) (BootstrapResult, error) {
	t.Helper()
	for attempt := 0; ; attempt++ {
		res, err := Bootstrap(context.Background(), db, req)
		if !errors.Is(err, auth.ErrPasswordHashBusy) {
			return res, err
		}
		if attempt >= 100 {
			return res, err
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestBootstrapRollsBackEveryStage(t *testing.T) {
	for _, failAt := range allStages {
		t.Run(string(failAt), func(t *testing.T) {
			j := openTestJournal(t)
			db := j.DB()

			injected := errors.New("injected failure")
			t.Cleanup(func() { stageHook = nil })
			stageHook = func(s stage) error {
				if s == failAt {
					return injected
				}
				return nil
			}

			_, err := Bootstrap(context.Background(), db, validRequest())
			if !errors.Is(err, injected) {
				t.Fatalf("Bootstrap error = %v, want the injected failure", err)
			}
			if counts := identityCounts(t, db); counts != [4]int{0, 0, 0, 0} {
				t.Fatalf("row counts after a failure at %s = %v, want none", failAt, counts)
			}
		})
	}
}

func TestBootstrapRejectsInvalidInput(t *testing.T) {
	cases := map[string]struct {
		mutate func(*BootstrapRequest)
		want   string
		is     func(error) bool
	}{
		"empty email": {
			func(r *BootstrapRequest) { r.Email = "   " },
			"*auth.InvalidEmailError",
			func(err error) bool { var t *auth.InvalidEmailError; return errors.As(err, &t) },
		},
		"malformed email": {
			func(r *BootstrapRequest) { r.Email = "not-an-email" },
			"*auth.InvalidEmailError",
			func(err error) bool { var t *auth.InvalidEmailError; return errors.As(err, &t) },
		},
		"empty display name": {
			func(r *BootstrapRequest) { r.DisplayName = "  " },
			"*accounts.InvalidDisplayNameError",
			func(err error) bool { var t *InvalidDisplayNameError; return errors.As(err, &t) },
		},
		"long display name": {
			func(r *BootstrapRequest) { r.DisplayName = strings.Repeat("n", MaxDisplayNameBytes+1) },
			"*accounts.InvalidDisplayNameError",
			func(err error) bool { var t *InvalidDisplayNameError; return errors.As(err, &t) },
		},
		"empty password": {
			func(r *BootstrapRequest) { r.Password = nil },
			"*accounts.InvalidPasswordError",
			func(err error) bool { var t *InvalidPasswordError; return errors.As(err, &t) },
		},
		"oversized password": {
			func(r *BootstrapRequest) { r.Password = make([]byte, auth.MaxPasswordBytes+1) },
			"*auth.PasswordTooLargeError",
			func(err error) bool { var t *auth.PasswordTooLargeError; return errors.As(err, &t) },
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			j := openTestJournal(t)
			db := j.DB()
			req := validRequest()
			tc.mutate(&req)
			_, err := Bootstrap(context.Background(), db, req)
			if err == nil {
				t.Fatal("expected an error")
			}
			if !tc.is(err) {
				t.Fatalf("error = %#v, want a %s", err, tc.want)
			}
			if counts := identityCounts(t, db); counts != [4]int{0, 0, 0, 0} {
				t.Fatalf("row counts = %v, want none", counts)
			}
			assertRedacted(t, err.Error())
		})
	}
}

// TestBootstrapStorageFailureIsTypedAndRedacted provokes a real driver error
// -- not an injected one -- by removing a table the transaction writes to,
// and proves what reaches the caller names the failing step and nothing else.
// Without this, StorageError's whole reason for existing (see the package doc
// comment) is asserted nowhere.
func TestBootstrapStorageFailureIsTypedAndRedacted(t *testing.T) {
	j := openTestJournal(t)
	db := j.DB()
	if _, err := db.Exec(`DROP TABLE password_credentials`); err != nil {
		t.Fatalf("drop password_credentials: %v", err)
	}

	_, err := Bootstrap(context.Background(), db, validRequest())
	var storage *StorageError
	if !errors.As(err, &storage) {
		t.Fatalf("error = %#v, want a *StorageError", err)
	}
	if storage.Op != StorageOpStoreCredential {
		t.Errorf("Op = %q, want %q", storage.Op, StorageOpStoreCredential)
	}
	assertRedacted(t, err.Error())
	// The failing write must take the account row with it.
	if n := countRows(t, db, "users"); n != 0 {
		t.Errorf("users rows = %d, want 0 after a rolled-back bootstrap", n)
	}
}

// TestBootstrapReportsEntropyFailureWithoutLeakingIt covers the one path
// newRandomUUID exists to make reachable: the operating system refusing to
// supply random bytes for the audit event's identifier.
func TestBootstrapReportsEntropyFailureWithoutLeakingIt(t *testing.T) {
	j := openTestJournal(t)
	db := j.DB()

	t.Cleanup(func() { newRandomUUID = uuid.NewRandom })
	newRandomUUID = func() (uuid.UUID, error) {
		return uuid.UUID{}, errors.New("/dev/urandom: no entropy available")
	}

	_, err := Bootstrap(context.Background(), db, validRequest())
	var generation *IdentifierGenerationError
	if !errors.As(err, &generation) {
		t.Fatalf("error = %#v, want an *IdentifierGenerationError", err)
	}
	if strings.Contains(err.Error(), "urandom") {
		t.Errorf("error text %q leaks the entropy source's own message", err)
	}
	if counts := identityCounts(t, db); counts != [4]int{0, 0, 0, 0} {
		t.Fatalf("row counts = %v, want none", counts)
	}
}
