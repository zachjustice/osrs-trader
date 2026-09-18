package journal

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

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
		gotColumns := tableColumns(t, j.db, table)
		if !slices.Equal(gotColumns, wantColumns) {
			t.Errorf("%s columns = %+v, want %+v", table, gotColumns, wantColumns)
		}
		gotForeignKeys := tableForeignKeys(t, j.db, table)
		wantForeignKeys := append([]foreignKeySpec(nil), expectedSessionForeignKeys[table]...)
		sortForeignKeys(gotForeignKeys)
		sortForeignKeys(wantForeignKeys)
		if !slices.Equal(gotForeignKeys, wantForeignKeys) {
			t.Errorf("%s foreign keys = %+v, want %+v", table, gotForeignKeys, wantForeignKeys)
		}
	}
	if got := indexColumns(t, j.db, "browser_sessions_user_expiry"); !slices.Equal(got, []string{"user_id", "expires_at_ms"}) {
		t.Errorf("browser_sessions_user_expiry columns = %v, want [user_id expires_at_ms]", got)
	}
	if got := indexColumns(t, j.db, "browser_sessions_expiry"); !slices.Equal(got, []string{"expires_at_ms"}) {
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

	if err := sessions.Commit(ctx, "th-live", []byte("data"), 100, 200, nil, "ua"); err != nil {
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

	if err := sessions.Commit(ctx, "th-revoked", []byte("data"), 100, 200, nil, "ua"); err != nil {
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
	seedUser(t, j, "u1", "attach@example.com", "Owner", "active", "user", 1)
	sessions := j.Sessions()
	ctx := context.Background()

	owner := &SessionOwner{UserID: "u1", AuthenticatedAtMs: 500}
	if err := sessions.Commit(ctx, "th-auth", []byte("data"), 500, 24*3600*1000+500, owner, "ua"); err != nil {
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

func TestSessionCommitRefusesToResurrectARevokedToken(t *testing.T) {
	j := newTestJournal(t)
	sessions := j.Sessions()
	ctx := context.Background()

	if err := sessions.Commit(ctx, "th-race", []byte("v1"), 100, 200, nil, "ua"); err != nil {
		t.Fatalf("initial Commit: %v", err)
	}
	if err := sessions.Revoke(ctx, "th-race", 150); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	// A save loaded before the revocation and committed after it -- the
	// "loaded request racing with logout" scenario -- must not clear the
	// tombstone or write fresh data over it.
	err := sessions.Commit(ctx, "th-race", []byte("v2-post-revoke"), 160, 260, nil, "ua")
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
// closed and reopened (a real process restart, schema.md step 03: "Keep
// revocation tombstones until absolute expiry" and "revocation to survive
// server restart"), must still refuse to authenticate.
func TestSessionRevocationSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	ctx := context.Background()

	j1, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := j1.Sessions().Commit(ctx, "th-reopen", []byte("data"), 100, 999_999_999_999, nil, "ua"); err != nil {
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
	err = j2.Sessions().Commit(ctx, "th-reopen", []byte("resurrected"), 200, 999_999_999_999, nil, "ua")
	if !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("Commit after reopen = %v, want ErrSessionRevoked", err)
	}
}

func TestSessionCommitEnforcesCapacityAtomicallyAndDoesNotEvict(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "capacity@example.com", "Owner", "active", "user", 1)
	sessions := j.Sessions()
	ctx := context.Background()

	for i := 0; i < MaxActiveSessionsPerAccount; i++ {
		owner := &SessionOwner{UserID: "u1", AuthenticatedAtMs: 100}
		tokenHash := "th-" + string(rune('a'+i))
		if err := sessions.Commit(ctx, tokenHash, []byte("d"), 100, 10_000, owner, "ua"); err != nil {
			t.Fatalf("Commit #%d: %v", i, err)
		}
	}

	owner := &SessionOwner{UserID: "u1", AuthenticatedAtMs: 100}
	err := sessions.Commit(ctx, "th-overflow", []byte("d"), 100, 10_000, owner, "ua")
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
	if err := sessions.Commit(ctx, "th-replacement", []byte("d"), 100, 10_000, owner, "ua"); err != nil {
		t.Fatalf("Commit replacement after revoke: %v", err)
	}
}

func TestSessionCommitConcurrentLoginsCannotExceedCapacity(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "concurrent@example.com", "Owner", "active", "user", 1)
	sessions := j.Sessions()
	ctx := context.Background()

	// Pre-fill to one below the cap so the race is over the LAST slot.
	for i := 0; i < MaxActiveSessionsPerAccount-1; i++ {
		owner := &SessionOwner{UserID: "u1", AuthenticatedAtMs: 100}
		tokenHash := "th-pre-" + string(rune('a'+i))
		if err := sessions.Commit(ctx, tokenHash, []byte("d"), 100, 10_000, owner, "ua"); err != nil {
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
			owner := &SessionOwner{UserID: "u1", AuthenticatedAtMs: 100}
			tokenHash := "th-race-" + string(rune('a'+i))
			results[i] = sessions.Commit(ctx, tokenHash, []byte("d"), 100, 10_000, owner, "ua")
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
