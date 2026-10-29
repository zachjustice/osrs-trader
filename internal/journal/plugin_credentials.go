package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// PluginCredentials owns the Plugin sessions and access credentials a Plugin
// receives after exchanging an approved PKCE code. It is unscoped because a
// presented authorization code or access credential establishes the Account
// it names; callers never supply an owner to look one up.
type PluginCredentials struct{ db *sql.DB }

// PluginCredentials returns the repository over Plugin sessions and their
// access credentials.
func (j *Journal) PluginCredentials() *PluginCredentials { return &PluginCredentials{db: j.db} }

// PluginSession is the safe projection of a plugin_sessions row. It carries
// no bearer material and can therefore cross the repository boundary.
type PluginSession struct {
	ID           string
	UserID       auth.UserID
	DeviceID     string
	Scope        string
	CreatedAtMs  int64
	ExpiresAtMs  int64
	LastSeenAtMs *int64
	RevokedAtMs  *int64
	RevokeReason *string
}

// IssuedPluginSession is returned only while freshly minted bearer values are
// still in the immediate caller's memory. Their digests alone reach disk.
// RefreshToken is empty only for sessions built by tests without one.
//
// Recovered marks the stored result of an earlier rotation returned to a
// retry of that operation. AccessToken and AccessExpiresAtMs are
// then zero when the recovered access credential has under a second left: it
// is never advertised as usable, and the caller rotates RefreshToken again.
type IssuedPluginSession struct {
	Session           PluginSession
	AccessToken       auth.PluginAccessToken
	AccessExpiresAtMs int64
	RefreshToken      auth.PluginRefreshToken
	Recovered         bool
}

// RevokePluginSession describes an explicit request to end one Plugin
// credential family. UserID is required as well as SessionID: a caller that
// already established an Account may revoke one of that Account's families,
// but cannot name a family belonging to another Account.
type RevokePluginSession struct {
	UserID    auth.UserID
	SessionID string
	NowMs     int64
}

var (
	ErrPluginCredentialTime = errors.New("journal: plugin credential time must be a non-negative unix millisecond value")
	ErrNoSuchPluginSession  = errors.New("journal: no such plugin session")
	// ErrInvalidPluginAccessToken is Authenticate's single refusal for a
	// malformed, unknown, or expired token, an expired or revoked session, a
	// revoked Linked device, and an Account that is no longer active and
	// email-verified -- collapsed into one outcome so a presented bearer
	// credential can never be used to probe which of those is true, exactly
	// as ErrInvalidPluginCode collapses ExchangeCode's predicates.
	ErrInvalidPluginAccessToken = errors.New("journal: invalid plugin access token")
)

// PluginPrincipal is what a presented Plugin access token resolves to: the
// current Account, Linked device, Plugin session, and canonical scope a
// bearer middleware needs to construct an authorization decision. It carries
// no digest or family internals -- nothing about it is a secret.
type PluginPrincipal struct {
	User      User
	DeviceID  string
	SessionID string
	Scope     string
}

// Authenticate resolves a presented bearer access token to its PluginPrincipal,
// reloaded from CURRENT journal state on every call: nothing about
// eligibility is cached in or inferred from the token itself. It checks the
// access token's own expiry, the session's expiry and revocation, the Linked
// device's revocation, and that the Account is currently active and
// email-verified, all in one read -- there is nothing to roll back, so this
// is a query, not a transaction.
//
// Route scope is deliberately NOT checked here: it is a property of the
// endpoint being called, not of the token, so the caller (the web bearer
// middleware) compares the returned Scope against what its own route
// requires and answers 403 itself. Every other refusal collapses into
// ErrInvalidPluginAccessToken, so malformed, unknown, expired, and revoked
// credentials are indistinguishable from outside this package.
func (p *PluginCredentials) Authenticate(ctx context.Context, presented string, nowMs int64) (PluginPrincipal, error) {
	if nowMs < 0 {
		return PluginPrincipal{}, ErrPluginCredentialTime
	}
	token, err := auth.ParsePluginAccessToken(presented)
	if err != nil {
		return PluginPrincipal{}, ErrInvalidPluginAccessToken
	}
	var principal PluginPrincipal
	var userID, status, role string
	var verifiedAtMs sql.NullInt64
	err = p.db.QueryRowContext(ctx, `SELECT u.user_id, u.email, u.display_name, u.status, u.role, u.email_verified_at_ms, u.live_mode,
			s.session_id, s.device_id, s.scope
		FROM plugin_access_tokens a
		JOIN plugin_sessions s ON s.user_id = a.user_id AND s.session_id = a.session_id
		JOIN plugin_devices d ON d.user_id = s.user_id AND d.device_id = s.device_id
		JOIN users u ON u.user_id = a.user_id
		WHERE a.token_hash = ? AND a.expires_at_ms > ?
		  AND s.revoked_at_ms IS NULL AND s.expires_at_ms > ?
		  AND d.revoked_at_ms IS NULL
		  AND u.status = 'active' AND u.email_verified_at_ms IS NOT NULL`,
		string(token.Hash()), nowMs, nowMs,
	).Scan(&userID, &principal.User.Email, &principal.User.DisplayName, &status, &role, &verifiedAtMs, &principal.User.LiveMode,
		&principal.SessionID, &principal.DeviceID, &principal.Scope)
	if errors.Is(err, sql.ErrNoRows) {
		return PluginPrincipal{}, ErrInvalidPluginAccessToken
	}
	if err != nil {
		return PluginPrincipal{}, fmt.Errorf("journal: authenticate plugin access token: %w", err)
	}
	principal.User.UserID = auth.UserID(userID)
	principal.User.Status = auth.Status(status)
	principal.User.Role = auth.Role(role)
	principal.User.EmailVerified = verifiedAtMs.Valid
	canonicalScope, err := CanonicalPluginScope(principal.Scope)
	if err != nil || canonicalScope != principal.Scope {
		return PluginPrincipal{}, ErrInvalidPluginAccessToken
	}
	return principal, nil
}

// Revoke tombstones one Plugin session; its access credentials are rejected
// through that tombstone.
//
// A missing session and a session owned by another Account return the same
// error. This keeps the repository boundary from turning a session identifier
// into a cross-Account existence oracle. An empty owner is a malformed caller
// input and returns ErrNoOwner before the lookup.
func (p *PluginCredentials) Revoke(ctx context.Context, req RevokePluginSession) error {
	if req.NowMs < 0 {
		return ErrPluginCredentialTime
	}
	if req.UserID == "" {
		return ErrNoOwner
	}
	if req.SessionID == "" {
		return ErrNoSuchPluginSession
	}
	return withImmediateTx(ctx, p.db, func(ctx context.Context, conn *sql.Conn) error {
		var alreadyRevoked sql.NullInt64
		if err := conn.QueryRowContext(ctx, `SELECT revoked_at_ms FROM plugin_sessions
			WHERE user_id = ? AND session_id = ?`, string(req.UserID), req.SessionID).Scan(&alreadyRevoked); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNoSuchPluginSession
			}
			return fmt.Errorf("journal: read plugin session for revocation: %w", err)
		}
		if err := revokePluginSession(ctx, conn, req.UserID, req.SessionID, req.NowMs, nil); err != nil {
			return err
		}
		if alreadyRevoked.Valid {
			return nil
		}
		return recordAccessRevocationEvent(ctx, conn, EventTypePluginSessionRevoked, req.UserID, req.SessionID, req.NowMs)
	})
}

// RevokeActiveByID tombstones one currently active (unexpired, unrevoked)
// Plugin session only when id belongs to userID, exactly mirroring
// Sessions.RevokeActiveByID's Browser-session contract: missing, foreign, expired, and already-revoked
// identifiers all return revoked=false, so DELETE /api/sessions/{id} can
// answer a foreign and a missing id with the same 404. The Linked device is
// never touched.
func (p *PluginCredentials) RevokeActiveByID(ctx context.Context, userID auth.UserID, sessionID string, nowMs int64) (revoked bool, err error) {
	if userID == "" {
		return false, ErrNoOwner
	}
	if sessionID == "" {
		return false, nil
	}
	err = withImmediateTx(ctx, p.db, func(ctx context.Context, conn *sql.Conn) error {
		result, err := conn.ExecContext(ctx, `UPDATE plugin_sessions
			SET revoked_at_ms = ?
			WHERE user_id = ? AND session_id = ? AND revoked_at_ms IS NULL AND expires_at_ms > ?`,
			nowMs, string(userID), sessionID, nowMs)
		if err != nil {
			return fmt.Errorf("journal: revoke active plugin session: %w", err)
		}
		n, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("journal: count revoked active plugin session: %w", err)
		}
		if n == 0 {
			return nil
		}
		revoked = true
		if err := pluginCredentialWritten("session"); err != nil {
			return err
		}
		return recordAccessRevocationEvent(ctx, conn, EventTypePluginSessionRevoked, userID, sessionID, nowMs)
	})
	if err != nil {
		return false, err
	}
	return revoked, nil
}

// pluginLastSeenThrottleMs bounds how often a live bearer request updates
// last_seen_at_ms, so ordinary Plugin polling cannot turn every authenticated
// request into a write. A session or device touched within the last minute
// is left alone.
const pluginLastSeenThrottleMs = int64(60_000)

// TouchLastSeen records that sessionID (and its Linked device) was just used
// successfully, at most once per pluginLastSeenThrottleMs. It never extends
// expires_at_ms or clears revoked_at_ms -- the WHERE clauses below only ever
// touch an unrevoked row, so a request racing a revocation can, at worst,
// write a last-seen timestamp that a concurrent revoke's own predicate
// already excludes from every future Authenticate call.
//
// Every Plugin request calls this before its handler runs, so it must never
// queue for the journal write lock. SQLite takes that lock when a write
// statement starts, matched row or not, so the throttle is checked by a read
// first and a fresh touch writes nothing. A due touch tries the lock without
// waiting: if another connection holds it, the touch is skipped and nil is
// returned, and the next request after the lock frees lands it instead.
func (p *PluginCredentials) TouchLastSeen(ctx context.Context, userID auth.UserID, sessionID, deviceID string, nowMs int64) error {
	if userID == "" || sessionID == "" || deviceID == "" || nowMs < 0 {
		return nil
	}
	threshold := nowMs - pluginLastSeenThrottleMs
	var sessionDue, deviceDue bool
	if err := p.db.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM plugin_sessions
			WHERE user_id = ? AND session_id = ? AND revoked_at_ms IS NULL
			  AND (last_seen_at_ms IS NULL OR last_seen_at_ms <= ?)),
		EXISTS(SELECT 1 FROM plugin_devices
			WHERE user_id = ? AND device_id = ? AND revoked_at_ms IS NULL
			  AND (last_seen_at_ms IS NULL OR last_seen_at_ms <= ?))`,
		string(userID), sessionID, threshold, string(userID), deviceID, threshold,
	).Scan(&sessionDue, &deviceDue); err != nil {
		return fmt.Errorf("journal: read plugin last seen: %w", err)
	}
	if !sessionDue && !deviceDue {
		return nil
	}
	err := withImmediateTxNoWait(ctx, p.db, func(ctx context.Context, conn *sql.Conn) error {
		if sessionDue {
			if _, err := conn.ExecContext(ctx, `UPDATE plugin_sessions
				SET last_seen_at_ms = ?
				WHERE user_id = ? AND session_id = ? AND revoked_at_ms IS NULL
				  AND (last_seen_at_ms IS NULL OR last_seen_at_ms <= ?)`,
				nowMs, string(userID), sessionID, threshold); err != nil {
				return fmt.Errorf("journal: touch plugin session last seen: %w", err)
			}
		}
		if deviceDue {
			if _, err := conn.ExecContext(ctx, `UPDATE plugin_devices
				SET last_seen_at_ms = ?
				WHERE user_id = ? AND device_id = ? AND revoked_at_ms IS NULL
				  AND (last_seen_at_ms IS NULL OR last_seen_at_ms <= ?)`,
				nowMs, string(userID), deviceID, threshold); err != nil {
				return fmt.Errorf("journal: touch linked device last seen: %w", err)
			}
		}
		return nil
	})
	if busyError(err) {
		return nil
	}
	return err
}

// PluginSessionSummary is the safe projection GET /api/sessions serves for
// one active Plugin entry: device label/id and timestamps, never a
// credential or digest.
type PluginSessionSummary struct {
	ID           string
	DeviceID     string
	DeviceLabel  string
	CreatedAtMs  int64
	LastSeenAtMs *int64
	ExpiresAtMs  int64
}

// ListActive returns only userID's unexpired, unrevoked Plugin sessions,
// joined to their Linked device's display name, in a deterministic order
// shared with Sessions.ListActive's Browser rows (newest first, then id) so
// the two lists interleave predictably once merged.
func (p *PluginCredentials) ListActive(ctx context.Context, userID auth.UserID, nowMs int64) ([]PluginSessionSummary, error) {
	if userID == "" {
		return nil, ErrNoOwner
	}
	rows, err := p.db.QueryContext(ctx, `SELECT s.session_id, s.device_id, d.name,
			s.created_at_ms, s.last_seen_at_ms, s.expires_at_ms
		FROM plugin_sessions s
		JOIN plugin_devices d ON d.user_id = s.user_id AND d.device_id = s.device_id
		WHERE s.user_id = ? AND s.revoked_at_ms IS NULL AND s.expires_at_ms > ?
		ORDER BY s.created_at_ms DESC, s.session_id`, string(userID), nowMs)
	if err != nil {
		return nil, fmt.Errorf("journal: list active plugin sessions: %w", err)
	}
	defer rows.Close()
	result := make([]PluginSessionSummary, 0)
	for rows.Next() {
		var summary PluginSessionSummary
		var lastSeen sql.NullInt64
		if err := rows.Scan(&summary.ID, &summary.DeviceID, &summary.DeviceLabel,
			&summary.CreatedAtMs, &lastSeen, &summary.ExpiresAtMs); err != nil {
			return nil, fmt.Errorf("journal: list active plugin sessions: %w", err)
		}
		if lastSeen.Valid {
			summary.LastSeenAtMs = &lastSeen.Int64
		}
		result = append(result, summary)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("journal: list active plugin sessions: %w", err)
	}
	return result, nil
}

// pluginCredentialWriteHook is a package-local failure seam mirroring
// pluginAuthorizationWriteHook: it runs after each intended write inside
// RevokeActiveByID and never receives a plaintext credential.
var pluginCredentialWriteHook = func(string) error { return nil }

func pluginCredentialWritten(stage string) error { return pluginCredentialWriteHook(stage) }

func revokePluginSession(ctx context.Context, conn *sql.Conn, userID auth.UserID, sessionID string, nowMs int64, reason *string) error {
	result, err := conn.ExecContext(ctx, `UPDATE plugin_sessions
		SET revoked_at_ms = COALESCE(revoked_at_ms, ?), revoke_reason = COALESCE(revoke_reason, ?)
		WHERE user_id = ? AND session_id = ?`, nowMs, reason, string(userID), sessionID)
	if err != nil {
		return fmt.Errorf("journal: revoke plugin session: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("journal: count revoked plugin session: %w", err)
	}
	if n == 0 {
		return ErrNoSuchPluginSession
	}
	return pluginCredentialWritten("session")
}

// pluginSessionFamily joins the Account-lifecycle revocation registry. A
// password or identity change, or signing out everywhere, tombstones every
// Plugin session; access and refresh credentials are rejected through those
// tombstones.
type pluginSessionFamily struct{}

func (pluginSessionFamily) family() CredentialFamily { return FamilyPluginSession }

func (pluginSessionFamily) revokeAll(ctx context.Context, conn *sql.Conn, userID auth.UserID, nowMs int64) error {
	if _, err := conn.ExecContext(ctx, `UPDATE plugin_sessions
		SET revoked_at_ms = COALESCE(revoked_at_ms, ?)
		WHERE user_id = ?`, nowMs, string(userID)); err != nil {
		return fmt.Errorf("journal: revoke plugin sessions: %w", err)
	}
	// Refresh already refuses recovery for an ended family; deleting the
	// sealed results as well leaves no recoverable credential behind for any
	// later key or code path to reach.
	if _, err := conn.ExecContext(ctx, `DELETE FROM plugin_refresh_recoveries WHERE user_id = ?`, string(userID)); err != nil {
		return fmt.Errorf("journal: discard plugin refresh recoveries: %w", err)
	}
	return nil
}
