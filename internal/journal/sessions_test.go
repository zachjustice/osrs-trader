package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// commitAtRequestTime keeps synthetic fixture timestamps independent of wall time.
func (s *Sessions) commitAtRequestTime(ctx context.Context, tokenHash string, data []byte, nowMs, expiresAtMs int64, owner *SessionOwner, userAgentLabel string) error {
	fixture := *s
	fixture.clock = func() int64 { return nowMs }
	return fixture.Commit(ctx, tokenHash, data, nowMs, expiresAtMs, owner, userAgentLabel)
}

func seedBrowserLogin(t *testing.T, j *Journal, id, email string) *BrowserLogin {
	t.Helper()
	seedUser(t, j, id, email, "Owner", "active", "user", 1)
	if _, err := j.db.Exec(`INSERT INTO password_credentials (user_id, password_hash, changed_at_ms)
		VALUES (?, 'fixture', 1)`, id); err != nil {
		t.Fatal(err)
	}
	return &BrowserLogin{EmailKey: email, ExpectedHash: "fixture", Status: auth.StatusActive, EmailVerified: true}
}

var expectedSessionColumns = map[string][]columnSpec{
	"browser_sessions": {
		{"session_id", "TEXT", 1, 1},
		{"user_id", "TEXT", 0, 0},
		{"token_hash", "TEXT", 1, 0},
		{"data", "BLOB", 1, 0},
		{"created_at_ms", "INTEGER", 1, 0},
		{"last_seen_at_ms", "INTEGER", 1, 0},
		{"expires_at_ms", "INTEGER", 1, 0},
		{"authenticated_at_ms", "INTEGER", 0, 0},
		{"revoked_at_ms", "INTEGER", 0, 0},
		{"user_agent_label", "TEXT", 1, 0},
	},
}

var expectedSessionForeignKeys = map[string][]foreignKeySpec{
	"browser_sessions": {
		{"users", "user_id", "user_id", "CASCADE"},
	},
}

func TestFreshSchemaSessionConstraints(t *testing.T) {
	j := newTestJournal(t)
	for table, wantColumns := range expectedSessionColumns {
		gotColumns := tableColumns(t, j.db.DB, table)
		if !slices.Equal(gotColumns, wantColumns) {
			t.Errorf("%s columns = %+v, want %+v", table, gotColumns, wantColumns)
		}
		gotForeignKeys := tableForeignKeys(t, j.db.DB, table)
		wantForeignKeys := append([]foreignKeySpec(nil), expectedSessionForeignKeys[table]...)
		sortForeignKeys(gotForeignKeys)
		sortForeignKeys(wantForeignKeys)
		if !slices.Equal(gotForeignKeys, wantForeignKeys) {
			t.Errorf("%s foreign keys = %+v, want %+v", table, gotForeignKeys, wantForeignKeys)
		}
	}
	if got := indexColumns(t, j.db.DB, "browser_sessions_user_expiry"); !slices.Equal(got, []string{"user_id", "expires_at_ms"}) {
		t.Errorf("browser_sessions_user_expiry columns = %v, want [user_id expires_at_ms]", got)
	}
	if got := indexColumns(t, j.db.DB, "browser_sessions_expiry"); !slices.Equal(got, []string{"expires_at_ms"}) {
		t.Errorf("browser_sessions_expiry columns = %v, want [expires_at_ms]", got)
	}

	seedUser(t, j, "u1", "sessions@example.com", "Owner", "active", "user", 1)

	if _, err := j.db.Exec(
		`INSERT INTO browser_sessions
		 (session_id, user_id, token_hash, data, created_at_ms, last_seen_at_ms, expires_at_ms, authenticated_at_ms, user_agent_label)
		 VALUES ('s1', NULL, 'th1', X'00', 1, 1, 2, 1, '')`,
	); err == nil {
		t.Fatal("expected authenticated_at_ms without user_id to violate the pairing CHECK")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "CHECK") {
		t.Fatalf("expected a CHECK constraint error, got %v", err)
	}
	if _, err := j.db.Exec(
		`INSERT INTO browser_sessions
		 (session_id, user_id, token_hash, data, created_at_ms, last_seen_at_ms, expires_at_ms, authenticated_at_ms, user_agent_label)
		 VALUES ('s2', 'u1', 'th2', X'00', 1, 1, 2, NULL, '')`,
	); err == nil {
		t.Fatal("expected user_id without authenticated_at_ms to violate the pairing CHECK")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "CHECK") {
		t.Fatalf("expected a CHECK constraint error, got %v", err)
	}
	if _, err := j.db.Exec(
		`INSERT INTO browser_sessions
		 (session_id, user_id, token_hash, data, created_at_ms, last_seen_at_ms, expires_at_ms, authenticated_at_ms, user_agent_label)
		 VALUES ('s3', 'u1', 'th3', X'00', 1, 1, 2, 1, '')`,
	); err != nil {
		t.Fatalf("expected a fully-paired authenticated row to be accepted: %v", err)
	}
	if _, err := j.db.Exec(
		`INSERT INTO browser_sessions
		 (session_id, user_id, token_hash, data, created_at_ms, last_seen_at_ms, expires_at_ms, authenticated_at_ms, user_agent_label)
		 VALUES ('s4', NULL, 'th4', X'00', 1, 1, 2, NULL, '')`,
	); err != nil {
		t.Fatalf("expected a fully-unowned pre-auth row to be accepted: %v", err)
	}
	if _, err := j.db.Exec(
		`INSERT INTO browser_sessions
		 (session_id, user_id, token_hash, data, created_at_ms, last_seen_at_ms, expires_at_ms, authenticated_at_ms, user_agent_label)
		 VALUES ('s5', 'u1', 'th3', X'00', 1, 1, 2, 1, '')`,
	); err == nil {
		t.Fatal("expected a duplicate token_hash to violate its UNIQUE constraint")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "UNIQUE") {
		t.Fatalf("expected a UNIQUE constraint error, got %v", err)
	}

	if _, err := j.db.Exec(`DELETE FROM users WHERE user_id = 'u1'`); err != nil {
		t.Fatalf("delete owning user: %v", err)
	}
	var remaining int
	if err := j.db.QueryRow(`SELECT count(*) FROM browser_sessions WHERE session_id = 's3'`).Scan(&remaining); err != nil {
		t.Fatalf("count browser_sessions after owner deletion: %v", err)
	}
	if remaining != 0 {
		t.Error("expected an authenticated session to cascade-delete with its owning user")
	}
}

func TestSessionFindMissingRevokedAndExpired(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "find@example.com", "Owner", "active", "user", 1)
	sessions := j.Sessions()
	ctx := context.Background()

	if _, found, err := sessions.Find(ctx, "unknown-hash", 100); err != nil || found {
		t.Fatalf("Find(unknown) = found=%v err=%v, want found=false err=nil", found, err)
	}

	if err := sessions.commitAtRequestTime(ctx, "th-live", []byte("data"), 100, 200, nil, "ua"); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if data, found, err := sessions.Find(ctx, "th-live", 150); err != nil || !found || string(data) != "data" {
		t.Fatalf("Find(live) = data=%q found=%v err=%v, want data=%q found=true err=nil", data, found, err, "data")
	}
	if _, found, err := sessions.Find(ctx, "th-live", 200); err != nil || found {
		t.Fatalf("Find at exactly expires_at_ms = found=%v err=%v, want found=false (half-open)", found, err)
	}
	if _, found, err := sessions.Find(ctx, "th-live", 999); err != nil || found {
		t.Fatalf("Find(expired) = found=%v err=%v, want found=false", found, err)
	}

	if err := sessions.commitAtRequestTime(ctx, "th-revoked", []byte("data"), 100, 200, nil, "ua"); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if err := sessions.Revoke(ctx, "th-revoked", 110); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if _, found, err := sessions.Find(ctx, "th-revoked", 150); err != nil || found {
		t.Fatalf("Find(revoked) = found=%v err=%v, want found=false", found, err)
	}
}

func TestSessionRevokeUnknownTokenIsANoOp(t *testing.T) {
	j := newTestJournal(t)
	if err := j.Sessions().Revoke(context.Background(), "never-existed", 100); err != nil {
		t.Fatalf("Revoke(unknown): %v", err)
	}
}

func TestSessionCommitAttachesOwnerAtomicallyWithAuthenticatedAtMs(t *testing.T) {
	j := newTestJournal(t)
	login := seedBrowserLogin(t, j, "u1", "attach@example.com")
	sessions := j.Sessions()
	ctx := context.Background()

	owner := &SessionOwner{UserID: "u1", Login: login, AuthenticatedAtMs: 500}
	if err := sessions.commitAtRequestTime(ctx, "th-auth", []byte("data"), 500, 24*3600*1000+500, owner, "ua"); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	var userID sql.NullString
	var authAtMs sql.NullInt64
	if err := j.db.QueryRow(
		`SELECT user_id, authenticated_at_ms FROM browser_sessions WHERE token_hash = 'th-auth'`,
	).Scan(&userID, &authAtMs); err != nil {
		t.Fatalf("read committed row: %v", err)
	}
	if !userID.Valid || userID.String != "u1" || !authAtMs.Valid || authAtMs.Int64 != 500 {
		t.Errorf("committed row user_id=%v authenticated_at_ms=%v, want u1/500", userID, authAtMs)
	}
}

func TestSessionCommitRequiresCurrentLoginWhenAttachingAnOwner(t *testing.T) {
	j := newTestJournal(t)
	login := seedBrowserLogin(t, j, "alice", "alice@example.com")
	other := seedBrowserLogin(t, j, "bob", "bob@example.com")
	seedSession(t, j, "", "pre-auth", 1, 500)
	ctx := t.Context()
	commit := func(token string, proof *BrowserLogin) error {
		owner := &SessionOwner{UserID: "alice", AuthenticatedAtMs: 100, Login: proof}
		return j.Sessions().commitAtRequestTime(ctx, token, []byte("login"), 100, 500, owner, "Browser")
	}
	for _, token := range []string{"fresh", "pre-auth"} {
		// The fixtures even share a hash. The proof must match this
		// Account and its own normalized sign-in address.
		for _, proof := range []*BrowserLogin{nil, other} {
			if err := commit(token, proof); !errors.Is(err, auth.ErrInvalidCredentials) {
				t.Fatalf("invalid proof for %s: %v", token, err)
			}
		}
	}
	if _, found, err := j.Sessions().Find(ctx, "fresh", 100); err != nil || found {
		t.Fatalf("refused session found = %v, err = %v", found, err)
	}
	if data, found, err := j.Sessions().Find(ctx, "pre-auth", 100); err != nil || !found || string(data) != "data" {
		t.Fatalf("pre-auth session changed: found = %v, data = %q, err = %v", found, data, err)
	}
	if err := commit("pre-auth", login); err != nil {
		t.Fatalf("current credentials: %v", err)
	}

	seedBrowserSessions(t, j, "alice", MaxActiveSessionsPerAccount-1)
	stale := *login
	stale.ExpectedHash = "old"
	if err := commit("fresh", &stale); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("stale login exposed Account capacity: %v", err)
	}
}

func TestSessionCommitRollsBackRotationOnInsertFailure(t *testing.T) {
	j := newTestJournal(t)
	login := seedBrowserLogin(t, j, "alice", "alice@example.com")
	seedUser(t, j, "bob", "bob@example.com", "Bob", "active", "user", 1)
	login.PreviousTokenHash = seedSession(t, j, "bob", "previous", 1, 500)
	if _, err := j.db.Exec(`CREATE TRIGGER fail_login BEFORE INSERT ON browser_sessions
		BEGIN SELECT RAISE(ABORT, 'injected failure'); END`); err != nil {
		t.Fatal(err)
	}
	owner := &SessionOwner{UserID: "alice", AuthenticatedAtMs: 100, Login: login}
	ctx := t.Context()
	err := j.Sessions().commitAtRequestTime(ctx, "new", []byte("login"), 100, 500, owner, "Browser")
	if err == nil || !strings.Contains(err.Error(), "injected failure") {
		t.Fatalf("session insert: %v", err)
	}
	if _, found, err := j.Sessions().Find(ctx, "previous", 100); err != nil || !found {
		t.Fatalf("previous session found = %v, err = %v", found, err)
	}
	if _, found, err := j.Sessions().Find(ctx, "new", 100); err != nil || found {
		t.Fatalf("new session found = %v, err = %v", found, err)
	}
}

func TestSessionCommitRefusesToResurrectARevokedToken(t *testing.T) {
	j := newTestJournal(t)
	sessions := j.Sessions()
	ctx := context.Background()

	if err := sessions.commitAtRequestTime(ctx, "th-race", []byte("v1"), 100, 200, nil, "ua"); err != nil {
		t.Fatalf("initial Commit: %v", err)
	}
	if err := sessions.Revoke(ctx, "th-race", 150); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	// A save loaded before the revocation and committed after it -- the
	// "loaded request racing with logout" scenario -- must not clear the
	// tombstone or write fresh data over it.
	err := sessions.commitAtRequestTime(ctx, "th-race", []byte("v2-post-revoke"), 160, 260, nil, "ua")
	if !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("Commit after revoke = %v, want ErrSessionRevoked", err)
	}
	var revokedAtMs sql.NullInt64
	var data []byte
	if err := j.db.QueryRow(`SELECT revoked_at_ms, data FROM browser_sessions WHERE token_hash = 'th-race'`).
		Scan(&revokedAtMs, &data); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if !revokedAtMs.Valid || revokedAtMs.Int64 != 150 {
		t.Errorf("revoked_at_ms = %v, want still 150 (unchanged by the losing save)", revokedAtMs)
	}
	if string(data) != "v1" {
		t.Errorf("data = %q, want the original %q (the losing save must not overwrite it)", data, "v1")
	}
}

// TestSessionRevocationSurvivesReopen proves the tombstone is a durable
// column, not in-memory bookkeeping: a session revoked, then the journal
// closed and reopened (a real process restart), must still refuse to
// authenticate.
func TestSessionRevocationSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	ctx := context.Background()

	j1, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := j1.Sessions().commitAtRequestTime(ctx, "th-reopen", []byte("data"), 100, 999_999_999_999, nil, "ua"); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if err := j1.Sessions().Revoke(ctx, "th-reopen", 150); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if err := j1.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	j2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer j2.Close()
	if _, found, err := j2.Sessions().Find(ctx, "th-reopen", 200); err != nil || found {
		t.Fatalf("Find after reopen = found=%v err=%v, want found=false (revocation must survive restart)", found, err)
	}
	// A save racing after reopen must still refuse to resurrect it.
	err = j2.Sessions().commitAtRequestTime(ctx, "th-reopen", []byte("resurrected"), 200, 999_999_999_999, nil, "ua")
	if !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("Commit after reopen = %v, want ErrSessionRevoked", err)
	}
}

func TestSessionCommitEnforcesCapacityAtomicallyAndDoesNotEvict(t *testing.T) {
	j := newTestJournal(t)
	login := seedBrowserLogin(t, j, "u1", "capacity@example.com")
	sessions := j.Sessions()
	ctx := context.Background()

	for i := 0; i < MaxActiveSessionsPerAccount; i++ {
		owner := &SessionOwner{UserID: "u1", Login: login, AuthenticatedAtMs: 100}
		tokenHash := "th-" + string(rune('a'+i))
		if err := sessions.commitAtRequestTime(ctx, tokenHash, []byte("d"), 100, 10_000, owner, "ua"); err != nil {
			t.Fatalf("Commit #%d: %v", i, err)
		}
	}

	owner := &SessionOwner{UserID: "u1", Login: login, AuthenticatedAtMs: 100}
	err := sessions.commitAtRequestTime(ctx, "th-overflow", []byte("d"), 100, 10_000, owner, "ua")
	if !errors.Is(err, ErrSessionLimitReached) {
		t.Fatalf("Commit at capacity = %v, want ErrSessionLimitReached", err)
	}
	if _, found, findErr := sessions.Find(ctx, "th-overflow", 100); findErr != nil || found {
		t.Errorf("the refused session must not have been written: found=%v err=%v", found, findErr)
	}

	var count int
	if err := j.db.QueryRow(
		`SELECT count(*) FROM browser_sessions WHERE user_id = 'u1' AND revoked_at_ms IS NULL`,
	).Scan(&count); err != nil {
		t.Fatalf("count sessions: %v", err)
	}
	if count != MaxActiveSessionsPerAccount {
		t.Errorf("active session count = %d, want exactly %d (no implicit eviction)", count, MaxActiveSessionsPerAccount)
	}

	// Revoking one frees a slot for a replacement -- the cap denies new
	// sessions, it does not permanently lock the account out.
	if err := sessions.Revoke(ctx, "th-a", 100); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if err := sessions.commitAtRequestTime(ctx, "th-replacement", []byte("d"), 100, 10_000, owner, "ua"); err != nil {
		t.Fatalf("Commit replacement after revoke: %v", err)
	}
}

func TestSessionCommitConcurrentLoginsCannotExceedCapacity(t *testing.T) {
	j := newTestJournal(t)
	login := seedBrowserLogin(t, j, "u1", "concurrent@example.com")
	sessions := j.Sessions()
	ctx := context.Background()

	// Pre-fill to one below the cap so the race is over the LAST slot.
	for i := 0; i < MaxActiveSessionsPerAccount-1; i++ {
		owner := &SessionOwner{UserID: "u1", Login: login, AuthenticatedAtMs: 100}
		tokenHash := "th-pre-" + string(rune('a'+i))
		if err := sessions.commitAtRequestTime(ctx, tokenHash, []byte("d"), 100, 10_000, owner, "ua"); err != nil {
			t.Fatalf("Commit #%d: %v", i, err)
		}
	}

	const contenders = 8
	var wg sync.WaitGroup
	results := make([]error, contenders)
	for i := 0; i < contenders; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			owner := &SessionOwner{UserID: "u1", Login: login, AuthenticatedAtMs: 100}
			tokenHash := "th-race-" + string(rune('a'+i))
			results[i] = sessions.commitAtRequestTime(ctx, tokenHash, []byte("d"), 100, 10_000, owner, "ua")
		}(i)
	}
	wg.Wait()

	succeeded := 0
	for _, err := range results {
		if err == nil {
			succeeded++
		} else if !errors.Is(err, ErrSessionLimitReached) {
			t.Errorf("unexpected error from concurrent Commit: %v", err)
		}
	}
	if succeeded != 1 {
		t.Errorf("%d concurrent logins for the last slot succeeded, want exactly 1", succeeded)
	}

	var count int
	if err := j.db.QueryRow(
		`SELECT count(*) FROM browser_sessions WHERE user_id = 'u1' AND revoked_at_ms IS NULL`,
	).Scan(&count); err != nil {
		t.Fatalf("count sessions: %v", err)
	}
	if count != MaxActiveSessionsPerAccount {
		t.Errorf("active session count = %d, want exactly %d", count, MaxActiveSessionsPerAccount)
	}
}

func TestSessionListActiveReturnsOnlyTheOwnersLiveSessionsAndMarksCurrent(t *testing.T) {
	j := newTestJournal(t)
	logins := map[auth.UserID]*BrowserLogin{
		"u1": seedBrowserLogin(t, j, "u1", "owner@example.com"),
		"u2": seedBrowserLogin(t, j, "u2", "other@example.com"),
	}
	sessions := j.Sessions()
	ctx := context.Background()

	for _, fixture := range []struct {
		tokenHash string
		userID    auth.UserID
		nowMs     int64
		expiresMs int64
		label     string
	}{
		{"current-hash", "u1", 100, 1_000, "Browser"},
		{"other-hash", "u1", 200, 1_000, "Laptop"},
		{"expired-hash", "u1", 100, 300, "Expired"},
		{"foreign-hash", "u2", 100, 1_000, "Foreign"},
	} {
		owner := &SessionOwner{UserID: fixture.userID, Login: logins[fixture.userID], AuthenticatedAtMs: fixture.nowMs}
		if err := sessions.commitAtRequestTime(ctx, fixture.tokenHash, []byte("data"), fixture.nowMs, fixture.expiresMs, owner, fixture.label); err != nil {
			t.Fatalf("Commit(%s): %v", fixture.tokenHash, err)
		}
	}
	if err := sessions.commitAtRequestTime(ctx, "revoked-hash", []byte("data"), 100, 1_000,
		&SessionOwner{UserID: "u1", Login: logins["u1"], AuthenticatedAtMs: 100}, "Revoked"); err != nil {
		t.Fatalf("Commit(revoked): %v", err)
	}
	if err := sessions.Revoke(ctx, "revoked-hash", 250); err != nil {
		t.Fatalf("Revoke: %v", err)
	}

	got, err := sessions.ListActive(ctx, "u1", "current-hash", 500)
	if err != nil {
		t.Fatalf("ListActive: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("ListActive returned %d sessions, want 2: %+v", len(got), got)
	}
	var current *BrowserSession
	for i := range got {
		if got[i].Current {
			if current != nil {
				t.Fatalf("more than one current session: %+v", got)
			}
			current = &got[i]
		}
	}
	if current == nil {
		t.Fatalf("no current session in %+v", got)
	}
	if current.CreatedAtMs != 100 || current.LastSeenAtMs == nil || *current.LastSeenAtMs != 100 || current.ExpiresAtMs != 1_000 {
		t.Errorf("current session metadata = %+v, want 100/100/1000", current)
	}
	if got[0].ID == "" || got[1].ID == "" || got[0].ID == got[1].ID {
		t.Errorf("session ids must be distinct nonempty opaque values: %+v", got)
	}
}

func TestSessionRevokeActiveByIDIsOwnerScopedAndReportsCurrent(t *testing.T) {
	j := newTestJournal(t)
	logins := map[auth.UserID]*BrowserLogin{
		"u1": seedBrowserLogin(t, j, "u1", "owner@example.com"),
		"u2": seedBrowserLogin(t, j, "u2", "other@example.com"),
	}
	sessions := j.Sessions()
	ctx := context.Background()

	for _, fixture := range []struct {
		tokenHash string
		userID    auth.UserID
	}{
		{"current-hash", "u1"},
		{"other-hash", "u1"},
		{"foreign-hash", "u2"},
	} {
		if err := sessions.commitAtRequestTime(ctx, fixture.tokenHash, []byte("data"), 100, 1_000,
			&SessionOwner{UserID: fixture.userID, Login: logins[fixture.userID], AuthenticatedAtMs: 100}, "Browser"); err != nil {
			t.Fatalf("Commit(%s): %v", fixture.tokenHash, err)
		}
	}

	ownerSessions, err := sessions.ListActive(ctx, "u1", "current-hash", 200)
	if err != nil {
		t.Fatalf("ListActive(owner): %v", err)
	}
	foreignSessions, err := sessions.ListActive(ctx, "u2", "", 200)
	if err != nil {
		t.Fatalf("ListActive(foreign): %v", err)
	}

	var currentID, otherID string
	for _, session := range ownerSessions {
		if session.Current {
			currentID = session.ID
		} else {
			otherID = session.ID
		}
	}
	if currentID == "" || otherID == "" {
		t.Fatalf("owner sessions do not contain one current and one other session: %+v", ownerSessions)
	}

	revoked, current, err := sessions.RevokeActiveByID(ctx, "u1", otherID, "current-hash", 250)
	if err != nil || !revoked || current {
		t.Fatalf("revoke other = revoked=%v current=%v err=%v, want true/false/nil", revoked, current, err)
	}
	if _, found, err := sessions.Find(ctx, "other-hash", 300); err != nil || found {
		t.Fatalf("Find(revoked other) = found=%v err=%v, want false/nil", found, err)
	}

	for name, id := range map[string]string{"foreign": foreignSessions[0].ID, "missing": "missing-session-id"} {
		revoked, current, err := sessions.RevokeActiveByID(ctx, "u1", id, "current-hash", 300)
		if err != nil || revoked || current {
			t.Errorf("revoke %s = revoked=%v current=%v err=%v, want false/false/nil", name, revoked, current, err)
		}
	}
	if _, found, err := sessions.Find(ctx, "foreign-hash", 300); err != nil || !found {
		t.Fatalf("foreign session changed: found=%v err=%v, want true/nil", found, err)
	}

	revoked, current, err = sessions.RevokeActiveByID(ctx, "u1", currentID, "current-hash", 350)
	if err != nil || !revoked || !current {
		t.Fatalf("revoke current = revoked=%v current=%v err=%v, want true/true/nil", revoked, current, err)
	}
}

func TestSessionTargetedRevocationWinsAgainstAStaleSaveAcrossConnections(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	writer, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	login := seedBrowserLogin(t, writer, "u1", "race@example.com")
	revoker, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = revoker.Close() })

	ctx := context.Background()
	owner := &SessionOwner{UserID: "u1", Login: login, AuthenticatedAtMs: 100}
	if err := writer.Sessions().commitAtRequestTime(ctx, "stale-save-hash", []byte("before"), 100, 1_000, owner, "Browser"); err != nil {
		t.Fatalf("initial Commit: %v", err)
	}
	owner.Login = nil
	listed, err := revoker.Sessions().ListActive(ctx, "u1", "stale-save-hash", 200)
	if err != nil || len(listed) != 1 {
		t.Fatalf("ListActive through second connection = %+v, err=%v", listed, err)
	}

	loaded := make(chan struct{})
	allowSave := make(chan struct{})
	saveResult := make(chan error, 1)
	go func() {
		if _, found, err := writer.Sessions().Find(ctx, "stale-save-hash", 200); err != nil || !found {
			saveResult <- fmt.Errorf("stale request Find: found=%v err=%w", found, err)
			return
		}
		close(loaded)
		<-allowSave
		saveResult <- writer.Sessions().commitAtRequestTime(ctx, "stale-save-hash", []byte("after"), 300, 1_300, owner, "Browser")
	}()

	<-loaded
	revoked, current, err := revoker.Sessions().RevokeActiveByID(ctx, "u1", listed[0].ID, "stale-save-hash", 250)
	if err != nil || !revoked || !current {
		t.Fatalf("RevokeActiveByID = revoked=%v current=%v err=%v", revoked, current, err)
	}
	close(allowSave)
	if err := <-saveResult; !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("stale Commit after targeted revoke = %v, want ErrSessionRevoked", err)
	}

	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if _, found, err := reopened.Sessions().Find(ctx, "stale-save-hash", 400); err != nil || found {
		t.Fatalf("Find after reopen = found=%v err=%v, want false/nil", found, err)
	}
	if err := reopened.Sessions().commitAtRequestTime(ctx, "stale-save-hash", []byte("resurrect"), 400, 1_400, owner, "Browser"); !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("Commit after reopen = %v, want ErrSessionRevoked", err)
	}
}

func TestSessionListAcrossConnectionsObservesCreateAndRefresh(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	writer, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	login := seedBrowserLogin(t, writer, "u1", "list-race@example.com")
	reader, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close() })

	created := make(chan struct{})
	listed := make(chan struct{})
	writeResult := make(chan error, 1)
	owner := &SessionOwner{UserID: "u1", Login: login, AuthenticatedAtMs: 100}
	go func() {
		if err := writer.Sessions().commitAtRequestTime(context.Background(), "interleaved-hash", []byte("v1"), 100, 1_000, owner, "Browser"); err != nil {
			writeResult <- err
			return
		}
		owner.Login = nil
		close(created)
		<-listed
		writeResult <- writer.Sessions().commitAtRequestTime(context.Background(), "interleaved-hash", []byte("v2"), 300, 1_300, owner, "Browser")
	}()

	<-created
	got, err := reader.Sessions().ListActive(context.Background(), "u1", "interleaved-hash", 200)
	if err != nil || len(got) != 1 || !got[0].Current {
		t.Fatalf("ListActive between create and refresh = %+v, err=%v", got, err)
	}
	close(listed)
	if err := <-writeResult; err != nil {
		t.Fatalf("refresh Commit: %v", err)
	}
	got, err = reader.Sessions().ListActive(context.Background(), "u1", "interleaved-hash", 400)
	if err != nil || len(got) != 1 || got[0].LastSeenAtMs == nil || *got[0].LastSeenAtMs != 300 || got[0].ExpiresAtMs != 1_300 {
		t.Fatalf("ListActive after refresh = %+v, err=%v", got, err)
	}
}

// TestSessionCommitRefusesToRefreshAnExpiredToken walks one token through
// refresh, expiry, and revocation: a save that reaches storage after the
// row's expiry must not push it forward, while a fresh token still starts.
func TestSessionCommitRefusesToRefreshAnExpiredToken(t *testing.T) {
	j := newTestJournal(t)
	login := seedBrowserLogin(t, j, "u1", "expired@example.com")
	sessions := j.Sessions()
	ctx := context.Background()
	owner := &SessionOwner{UserID: "u1", Login: login, AuthenticatedAtMs: 100}

	if err := sessions.commitAtRequestTime(ctx, "th-owned", []byte("v1"), 100, 200, owner, "ua"); err != nil {
		t.Fatalf("initial Commit: %v", err)
	}
	owner.Login = nil
	if err := sessions.commitAtRequestTime(ctx, "th-owned", []byte("v2"), 150, 300, owner, "ua"); err != nil {
		t.Fatalf("refresh before expiry: %v", err)
	}
	// Expiry is half-open, matching Find: a save at exactly expires_at_ms
	// is already too late.
	for _, nowMs := range []int64{300, 400} {
		err := sessions.commitAtRequestTime(ctx, "th-owned", []byte("late"), nowMs, nowMs+100, owner, "ua")
		if !errors.Is(err, ErrSessionExpired) {
			t.Fatalf("Commit at %d after expiry = %v, want ErrSessionExpired", nowMs, err)
		}
	}
	var data []byte
	var lastSeen, expiresAt int64
	if err := j.db.QueryRow(`SELECT data, last_seen_at_ms, expires_at_ms FROM browser_sessions
		WHERE token_hash = 'th-owned'`).Scan(&data, &lastSeen, &expiresAt); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if string(data) != "v2" || lastSeen != 150 || expiresAt != 300 {
		t.Errorf("row = data %q last_seen %d expires %d, want v2/150/300 (unchanged by the late save)", data, lastSeen, expiresAt)
	}
	if _, found, err := sessions.Find(ctx, "th-owned", 400); err != nil || found {
		t.Fatalf("Find after refused refresh = found=%v err=%v, want found=false", found, err)
	}

	// An expired pre-auth row cannot be authenticated in place either.
	if err := sessions.commitAtRequestTime(ctx, "th-preauth", []byte("csrf"), 100, 200, nil, "ua"); err != nil {
		t.Fatalf("pre-auth Commit: %v", err)
	}
	err := sessions.commitAtRequestTime(ctx, "th-preauth", []byte("login"), 250, 350, owner, "ua")
	if !errors.Is(err, ErrSessionExpired) {
		t.Fatalf("attach owner after expiry = %v, want ErrSessionExpired", err)
	}
	var userID sql.NullString
	if err := j.db.QueryRow(`SELECT user_id FROM browser_sessions WHERE token_hash = 'th-preauth'`).Scan(&userID); err != nil {
		t.Fatalf("read pre-auth row: %v", err)
	}
	if userID.Valid {
		t.Errorf("expired pre-auth row user_id = %v, want still unowned", userID)
	}

	// Revocation outranks expiry: the tombstone is the durable answer.
	if err := sessions.Revoke(ctx, "th-owned", 500); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if err := sessions.commitAtRequestTime(ctx, "th-owned", []byte("late"), 600, 700, owner, "ua"); !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("Commit after expiry and revoke = %v, want ErrSessionRevoked", err)
	}

	owner.Login = login
	if err := sessions.commitAtRequestTime(ctx, "th-fresh", []byte("new"), 600, 700, owner, "ua"); err != nil {
		t.Fatalf("fresh session after expiry: %v", err)
	}
	if data, found, err := sessions.Find(ctx, "th-fresh", 650); err != nil || !found || string(data) != "new" {
		t.Fatalf("Find(fresh) = data=%q found=%v err=%v, want new/true/nil", data, found, err)
	}
}

// The request may load a live row, then wait behind another journal write
// until its persisted expiry passes.
func TestSessionCommitSamplesClockAfterWriteLock(t *testing.T) {
	j := newTestJournal(t)
	sessions := j.Sessions()
	ctx := context.Background()
	var clock atomic.Int64
	clock.Store(150)
	sessions.clock = clock.Load
	if err := sessions.commitAtRequestTime(ctx, "wait-expiry", []byte("before"), 100, 200, nil, "ua"); err != nil {
		t.Fatalf("initial Commit: %v", err)
	}
	if _, found, err := sessions.Find(ctx, "wait-expiry", 150); err != nil || !found {
		t.Fatalf("loaded session: found=%v err=%v", found, err)
	}
	locked := make(chan struct{})
	release := make(chan struct{})
	holderResult := make(chan error, 1)
	go func() {
		holderResult <- withImmediateTx(ctx, j.db, func(context.Context, *sql.Conn) error {
			close(locked)
			<-release
			return nil
		})
	}()
	<-locked
	started := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		close(started)
		result <- sessions.Commit(ctx, "wait-expiry", []byte("after"), 150, 250, nil, "ua")
	}()
	<-started
	clock.Store(200)
	close(release)
	if err := <-holderResult; err != nil {
		t.Fatalf("holder transaction: %v", err)
	}
	if err := <-result; !errors.Is(err, ErrSessionExpired) {
		t.Fatalf("Commit after expiry = %v, want ErrSessionExpired", err)
	}
	var data []byte
	var expiry int64
	if err := j.db.QueryRow(`SELECT data, expires_at_ms FROM browser_sessions WHERE token_hash = 'wait-expiry'`).Scan(&data, &expiry); err != nil {
		t.Fatal(err)
	}
	if string(data) != "before" || expiry != 200 {
		t.Fatalf("expired row changed: data=%q expiry=%d", data, expiry)
	}
	if _, found, err := sessions.Find(ctx, "wait-expiry", 200); err != nil || found {
		t.Fatalf("expired row found=%v err=%v", found, err)
	}
}
