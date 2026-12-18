package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// MaxActiveSessionsPerAccount caps the active Browser sessions and Plugin
// credential families per Account, so session lists stay bounded. Commit
// enforces it atomically against concurrent logins for the same Account; it
// never evicts an existing session to make room.
const MaxActiveSessionsPerAccount = 20

// ErrSessionLimitReached is Commit's refusal when an Account already holds
// MaxActiveSessionsPerAccount unexpired, unrevoked sessions and a NEW one
// (one attaching an owner to a token this table has never seen) would push
// it over. It is returned only after the caller has already verified
// credentials -- callers must not use it to decide whether an Account
// exists.
var ErrSessionLimitReached = errors.New("journal: account already holds the maximum number of active sessions")

// ErrSessionRevoked is Commit's refusal when tokenHash names a row this
// table has already tombstoned. See Commit's doc comment for why a save can
// never clear that tombstone.
var ErrSessionRevoked = errors.New("journal: session has been revoked")

// ErrSessionExpired is Commit's refusal when tokenHash names an unrevoked
// row whose stored expiry has already passed. Find already treats that row
// as absent, so only a save loaded before expiry and committed after it
// reaches this; the caller starts a fresh token instead.
var ErrSessionExpired = errors.New("journal: session has expired")

// Sessions owns every query against browser_sessions, the durable store
// behind the Browser login. Like Accounts, it is unscoped: a session's
// owner is exactly what a caller is trying to establish by presenting a
// token, so there is no Account to bind it to in advance.
//
// It never returns a token or its hash to a caller; nothing here is a
// generic key-value store. Find, Commit, and Revoke mirror
// github.com/alexedwards/scs/v2's Store interface; ListActive and
// RevokeActiveByID add Account-scoped management without bypassing that
// lifecycle. See internal/tradelog/web/sessions.go for why the split lives
// here: this package owns SQL and transactional invariants, while web owns
// token generation, idle/absolute expiry arithmetic, and cookie writing.
type Sessions struct {
	db    *journalDB
	clock func() int64
}

// BrowserSession is the safe metadata an Account may inspect for one of
// its active Browser sessions. It deliberately has no token, token hash,
// encoded library data, network address, or raw user agent.
type BrowserSession struct {
	ID           string
	CreatedAtMs  int64
	LastSeenAtMs *int64
	ExpiresAtMs  int64
	Current      bool
}

// Sessions returns a fresh repository over browser_sessions.
func (j *Journal) Sessions() *Sessions {
	return &Sessions{db: j.db, clock: func() int64 { return time.Now().UnixMilli() }}
}

// Find returns the stored data blob for tokenHash, or found=false when no
// row matches, the row is revoked, or its stored expiry has already passed
// as of nowMs. All three cases collapse to the same found=false: a caller
// (the session-library adapter) that gets false always starts a fresh
// session, exactly as it would for a token it had never seen.
func (s *Sessions) Find(ctx context.Context, tokenHash string, nowMs int64) (data []byte, found bool, err error) {
	var b []byte
	err = s.db.QueryRowContext(ctx, `SELECT data FROM browser_sessions
		WHERE token_hash = ? AND revoked_at_ms IS NULL AND expires_at_ms > ?`,
		tokenHash, nowMs,
	).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("journal: find session: %w", err)
	}
	return b, true, nil
}

// HasCapacity reports whether userID has room for one more active session
// without yet creating it: a plain, non-transactional read of the same
// count Commit itself re-checks atomically before ever attaching an owner.
//
// It exists so a caller (login) can refuse a request that would obviously
// fail BEFORE taking any destructive action of its own -- specifically,
// before rotating away whatever session the request's cookie already named.
// Session rotation (scs.SessionManager.RenewToken, called from
// internal/tradelog/web's login handler) revokes that prior session
// unconditionally, and that prior session may belong to a different Account
// entirely (a shared browser still signed in as someone else). Calling
// HasCapacity first means a login that will be refused for capacity never
// destroys a session it had no reason to touch. Commit's own atomic check
// remains the authoritative guard against the residual race two concurrent
// logins for the SAME target Account create; this is a cheap, honest
// pre-check, not a replacement for it -- see Commit's doc comment.
func (s *Sessions) HasCapacity(ctx context.Context, userID auth.UserID, nowMs int64) (bool, error) {
	count, err := countSessionCapacity(ctx, s.db, userID, nowMs)
	if err != nil {
		return false, err
	}
	return count < MaxActiveSessionsPerAccount, nil
}

// ListActive returns only userID's unexpired, unrevoked Browser-session
// metadata. currentTokenHash is compared inside the query so the token hash
// never leaves this repository; exactly the row authenticated by the caller
// is marked Current when it remains active.
func (s *Sessions) ListActive(ctx context.Context, userID auth.UserID, currentTokenHash string, nowMs int64) ([]BrowserSession, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT session_id, created_at_ms,
		last_seen_at_ms, expires_at_ms, token_hash = ?
		FROM browser_sessions
		WHERE user_id = ? AND revoked_at_ms IS NULL AND expires_at_ms > ?
		ORDER BY created_at_ms DESC, session_id`, currentTokenHash, string(userID), nowMs)
	if err != nil {
		return nil, fmt.Errorf("journal: list active sessions: %w", err)
	}
	defer rows.Close()

	result := make([]BrowserSession, 0)
	for rows.Next() {
		var session BrowserSession
		var lastSeenAtMs int64
		if err := rows.Scan(&session.ID, &session.CreatedAtMs, &lastSeenAtMs, &session.ExpiresAtMs, &session.Current); err != nil {
			return nil, fmt.Errorf("journal: list active sessions: %w", err)
		}
		session.LastSeenAtMs = &lastSeenAtMs
		result = append(result, session)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("journal: list active sessions: %w", err)
	}
	return result, nil
}

// SessionOwner is who a session Commit attaches, once login has verified
// credentials for it. AuthenticatedAtMs is required alongside UserID: the
// schema's CHECK constraint (journal.go's sessionSchema) makes a row with
// one but not the other physically unrepresentable.
type SessionOwner struct {
	UserID            auth.UserID
	AuthenticatedAtMs int64
}

// Commit atomically upserts one browser_sessions row: the opaque data blob,
// its refreshed last_seen_at_ms/expires_at_ms, and -- exactly once, the
// moment a token is first attached to an Account -- its owner and
// authenticated_at_ms, all in the same statement, so an authenticated save
// never has an owner without its authentication time.
//
// The transition is decided by what already exists for tokenHash (see
// classifySessionCommit):
//
//   - sessionCommitInsert, no row at all: a plain INSERT. If owner is
//     non-nil this is a brand new authenticated session (normal login always
//     rotates to a fresh token before attaching one -- see web/sessions.go's
//     RenewToken call -- so this is the ordinary path, not the defensive one
//     below), and the capacity cap is enforced first, inside this same
//     transaction, so two concurrent logins for the same Account cannot both
//     slip past a stale count.
//   - A row exists and is revoked: refused with ErrSessionRevoked,
//     unconditionally. This is what makes a save that raced a logout unable
//     to resurrect the session it lost the race to -- the row this
//     transaction sees already carries the tombstone, so there is nothing
//     for it to do but refuse.
//   - A row exists, is not revoked, but its expiry is at or before the
//     repository clock sampled under the write lock:
//     refused with ErrSessionExpired. Find already reports that token as
//     absent, so a save loaded before expiry must not extend it either.
//   - sessionCommitAttachOwner, a live row with no owner yet: attaching one
//     here is the defensive twin of the brand-new-row case (same capacity
//     check), for a token that was somehow committed pre-auth and then
//     authenticated in place rather than rotated. Normal login never takes
//     this branch.
//   - sessionCommitRefresh, otherwise (live row, already owned or
//     intentionally staying unowned): an ordinary idle-timeout refresh --
//     data and the two timestamps are updated, ownership is left untouched.
func (s *Sessions) Commit(ctx context.Context, tokenHash string, data []byte, nowMs, expiresAtMs int64, owner *SessionOwner, userAgentLabel string) error {
	requested := time.Now()
	if err := s.db.writes.join(ctx); err != nil {
		return fmt.Errorf("journal: session commit: %w", err)
	}
	defer s.db.writes.leave()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("journal: session commit: %w", err)
	}
	defer conn.Close()

	// BEGIN IMMEDIATE, as withImmediateTx uses: the capacity count
	// below must be read under the write lock, or two concurrent logins for
	// the same Account can both count 19 and both insert a 20th.
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("journal: session commit: %w", err)
	}
	hold := holdWriteLock(requested)
	committed := false
	defer func() { hold.release(committed) }()
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()

	liveNowMs := s.clock()
	transition, err := classifySessionCommit(ctx, conn, tokenHash, liveNowMs, owner)
	if err != nil {
		return err
	}
	switch transition {
	case sessionCommitInsert:
		if owner != nil {
			if err := requireSessionCapacity(ctx, conn, owner.UserID, nowMs); err != nil {
				return err
			}
		}
		sessionID, err := newSessionID()
		if err != nil {
			return err
		}
		var uid any
		var authAtMs any
		if owner != nil {
			uid, authAtMs = string(owner.UserID), owner.AuthenticatedAtMs
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO browser_sessions
			(session_id, user_id, token_hash, data, created_at_ms, last_seen_at_ms,
			 expires_at_ms, authenticated_at_ms, user_agent_label)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			sessionID, uid, tokenHash, data, nowMs, nowMs, expiresAtMs, authAtMs, userAgentLabel,
		); err != nil {
			return fmt.Errorf("journal: insert session: %w", err)
		}
	case sessionCommitAttachOwner:
		if err := requireSessionCapacity(ctx, conn, owner.UserID, nowMs); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `UPDATE browser_sessions
			SET data = ?, last_seen_at_ms = ?, expires_at_ms = ?, user_id = ?, authenticated_at_ms = ?
			WHERE token_hash = ?`,
			data, nowMs, expiresAtMs, string(owner.UserID), owner.AuthenticatedAtMs, tokenHash,
		); err != nil {
			return fmt.Errorf("journal: attach session owner: %w", err)
		}
	case sessionCommitRefresh:
		if _, err := conn.ExecContext(ctx, `UPDATE browser_sessions
			SET data = ?, last_seen_at_ms = ?, expires_at_ms = ?
			WHERE token_hash = ?`,
			data, nowMs, expiresAtMs, tokenHash,
		); err != nil {
			return fmt.Errorf("journal: refresh session: %w", err)
		}
	}

	hold.commit()
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("journal: commit session: %w", err)
	}
	committed = true
	return nil
}

// sessionCommitTransition names the one write Commit may make for a token.
type sessionCommitTransition int

const (
	sessionCommitInsert sessionCommitTransition = iota
	sessionCommitAttachOwner
	sessionCommitRefresh
)

// classifySessionCommit reads tokenHash's row on Commit's transaction and
// picks its transition, refusing revoked rows before expired ones so a
// tombstone stays the durable answer. Expiry is half-open, matching Find.
func classifySessionCommit(ctx context.Context, conn *sql.Conn, tokenHash string, nowMs int64, owner *SessionOwner) (sessionCommitTransition, error) {
	var revoked sql.NullInt64
	var userID sql.NullString
	var expiresAtMs int64
	err := conn.QueryRowContext(ctx,
		`SELECT revoked_at_ms, user_id, expires_at_ms FROM browser_sessions WHERE token_hash = ?`, tokenHash,
	).Scan(&revoked, &userID, &expiresAtMs)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return sessionCommitInsert, nil
	case err != nil:
		return 0, fmt.Errorf("journal: read session: %w", err)
	case revoked.Valid:
		return 0, ErrSessionRevoked
	case expiresAtMs <= nowMs:
		return 0, ErrSessionExpired
	case owner != nil && !userID.Valid:
		return sessionCommitAttachOwner, nil
	default:
		return sessionCommitRefresh, nil
	}
}

// requireSessionCapacity counts userID's currently active (unexpired,
// unrevoked) sessions and returns ErrSessionLimitReached at the cap. Callers
// run it inside the same transaction/connection as the insert or attach it
// guards, under BEGIN IMMEDIATE's write lock, so the count it reads cannot go
// stale before that write commits.
func requireSessionCapacity(ctx context.Context, conn *sql.Conn, userID auth.UserID, nowMs int64) error {
	count, err := countSessionCapacity(ctx, conn, userID, nowMs)
	if err != nil {
		return err
	}
	if count >= MaxActiveSessionsPerAccount {
		return ErrSessionLimitReached
	}
	return nil
}

type capacityQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// An approved, unexchanged code reserves the slot its eventual Plugin session
// will occupy. All writers use the same count under SQLite's immediate lock.
func countSessionCapacity(ctx context.Context, q capacityQuerier, userID auth.UserID, nowMs int64) (int, error) {
	var count int
	err := q.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM browser_sessions WHERE user_id = ? AND revoked_at_ms IS NULL AND expires_at_ms > ?) +
		(SELECT COUNT(*) FROM plugin_sessions WHERE user_id = ? AND revoked_at_ms IS NULL AND expires_at_ms > ?) +
		(SELECT COUNT(*) FROM plugin_authorizations WHERE user_id = ? AND status = 'approved' AND code_expires_at_ms > ?)`,
		string(userID), nowMs, string(userID), nowMs, string(userID), nowMs).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("journal: count active sessions: %w", err)
	}
	return count, nil
}

// Revoke tombstones tokenHash: revoked_at_ms is set to nowMs if and only if
// it was not already set, so revoking an already-revoked or nonexistent
// token is a no-op success -- matching scs.Store.Delete's documented
// contract ("If the token does not exist then Delete should be a no-op").
// The row and its data are retained (a tombstone, not a delete) through
// absolute expiry, so a revoked token stays refused until it would have
// expired anyway. Nothing reclaims these rows yet.
func (s *Sessions) Revoke(ctx context.Context, tokenHash string, nowMs int64) error {
	if _, err := s.db.ExecContext(ctx,
		`UPDATE browser_sessions SET revoked_at_ms = COALESCE(revoked_at_ms, ?) WHERE token_hash = ?`,
		nowMs, tokenHash,
	); err != nil {
		return fmt.Errorf("journal: revoke session: %w", err)
	}
	return nil
}

// RevokeActiveByID tombstones one active Browser session only when id belongs
// to userID. Missing, foreign, expired, and already-revoked identifiers all
// return revoked=false, keeping the ownership boundary indistinguishable to
// callers. currentTokenHash is compared in SQLite and is never returned.
func (s *Sessions) RevokeActiveByID(ctx context.Context, userID auth.UserID, id, currentTokenHash string, nowMs int64) (revoked, current bool, err error) {
	err = withImmediateTx(ctx, s.db, func(ctx context.Context, conn *sql.Conn) error {
		err := conn.QueryRowContext(ctx, `UPDATE browser_sessions
			SET revoked_at_ms = ?
			WHERE session_id = ? AND user_id = ? AND revoked_at_ms IS NULL AND expires_at_ms > ?
			RETURNING token_hash = ?`, nowMs, id, string(userID), nowMs, currentTokenHash).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("journal: revoke active session: %w", err)
		}
		revoked = true
		return recordAccessRevocationEvent(ctx, conn, EventTypeBrowserSessionRevoked, userID, id, nowMs)
	})
	if err != nil {
		return false, false, fmt.Errorf("journal: revoke active session: %w", err)
	}
	return revoked, current, nil
}

// requireLiveBrowserSession refuses with ErrSessionRevoked unless tokenHash
// names userID's unrevoked, unexpired Browser session, read on the caller's
// transaction.
//
// A write that a Browser session alone authorizes calls this under its own
// write lock. The handler authenticated the session before the write began,
// and an Account-wide revocation may have committed in between; checking
// again here means a request admitted before that revocation cannot mint
// access after it.
func requireLiveBrowserSession(ctx context.Context, conn *sql.Conn, userID auth.UserID, tokenHash string, nowMs int64) error {
	var live int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM browser_sessions
		WHERE token_hash = ? AND user_id = ? AND revoked_at_ms IS NULL AND expires_at_ms > ?`,
		tokenHash, string(userID), nowMs).Scan(&live); err != nil {
		return fmt.Errorf("journal: check browser session: %w", err)
	}
	if live != 1 {
		return ErrSessionRevoked
	}
	return nil
}

// newSessionID mints the safe-to-display identifier the session-listing
// endpoint exposes -- never the token or its hash.
func newSessionID() (string, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return "", fmt.Errorf("journal: generate session id: %w", err)
	}
	return id.String(), nil
}

// -- the Browser-session credential family ----------------------------------

// browserSessionFamily is browser_sessions' entry in revocation.go's
// credential-family registry: the one concrete family an Account lifecycle
// change closes in this build.
//
// It sits here rather than in revocation.go because this file owns every
// statement against browser_sessions, and the registry's whole point is that
// a family's SQL stays with its table while lifecycle code names neither.
type browserSessionFamily struct{}

func (browserSessionFamily) family() CredentialFamily { return FamilyBrowserSession }

// revokeAll tombstones every one of userID's untombstoned Browser sessions
// as of nowMs -- including the one the caller is using, which is the
// requirement rather than an accident: a password that just changed must not
// leave the browser that changed it authenticated under the old credential.
//
// Two predicates are deliberately absent. There is no expiry comparison: a
// revocation must not decide a credential is already dead by comparing two
// clocks, so it tombstones every unrevoked row regardless of how its expiry
// reads. And there is no token-hash exclusion, because there is no session
// this spares.
//
// Sessions with no owner are left alone. A pre-auth row belongs to nobody
// yet, so it is not one of this Account's credentials; login rotates it away
// on its own.
func (browserSessionFamily) revokeAll(ctx context.Context, conn *sql.Conn, userID auth.UserID, nowMs int64) error {
	if _, err := conn.ExecContext(ctx, `UPDATE browser_sessions
		SET revoked_at_ms = ?
		WHERE user_id = ? AND revoked_at_ms IS NULL`,
		nowMs, string(userID),
	); err != nil {
		return fmt.Errorf("journal: revoke account browser sessions: %w", err)
	}
	return nil
}
