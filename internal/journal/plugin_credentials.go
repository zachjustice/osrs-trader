package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// PluginCredentials owns the durable credential family a Plugin receives
// after exchanging an approved PKCE code. The v11 device-grant and refresh
// paths remain internal compatibility code. It is unscoped because a
// presented authorization or refresh credential establishes the Account it names;
// callers never supply an owner to look one up.
type PluginCredentials struct{ db *sql.DB }

// PluginCredentials returns the repository over Plugin sessions and their
// refresh/access credentials.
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
// RefreshToken is empty for the first-release PKCE exchange.
type IssuedPluginSession struct {
	Session      PluginSession
	RefreshToken auth.PluginRefreshToken
	AccessToken  auth.PluginAccessToken
}

// legacyExchangeGrant preserves the v11 device-code test fixtures. The
// first-release PKCE path uses RedeemPluginCode and issues no refresh token.
type legacyExchangeGrant struct {
	PresentedDeviceCode string
	NowMs               int64
	SessionExpiresAtMs  int64
	RefreshExpiresAtMs  int64
	AccessExpiresAtMs   int64
	RefreshLibraryData  json.RawMessage
	AccessLibraryData   json.RawMessage
}

// RotateRefresh describes one atomic successor refresh/access pair.
type RotateRefresh struct {
	PresentedRefreshToken string
	NowMs                 int64
	RefreshExpiresAtMs    int64
	AccessExpiresAtMs     int64
	RefreshLibraryData    json.RawMessage
	AccessLibraryData     json.RawMessage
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
	ErrPluginCredentialExpiry    = errors.New("journal: plugin credential expiry must fall within its session lifetime")
	ErrPluginCredentialTime      = errors.New("journal: plugin credential time must be a non-negative unix millisecond value")
	ErrPluginCredentialData      = errors.New("journal: plugin credential library data must be an approved empty JSON object")
	ErrInvalidPluginRefreshToken = errors.New("journal: invalid plugin refresh token")
	ErrNoSuchPluginSession       = errors.New("journal: no such plugin session")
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
// ErrInvalidPluginAccessToken, matching the acceptance criterion that
// malformed, unknown, expired, and revoked credentials are indistinguishable
// from outside this package.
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
	err = p.db.QueryRowContext(ctx, `SELECT u.user_id, u.email, u.display_name, u.status, u.role, u.email_verified_at_ms,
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
	).Scan(&userID, &principal.User.Email, &principal.User.DisplayName, &status, &role, &verifiedAtMs,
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

func validateCredentialTimes(nowMs, sessionExpiresAtMs, refreshExpiresAtMs, accessExpiresAtMs int64) error {
	if nowMs < 0 || sessionExpiresAtMs < 0 || refreshExpiresAtMs < 0 || accessExpiresAtMs < 0 {
		return ErrPluginCredentialTime
	}
	if sessionExpiresAtMs < nowMs || refreshExpiresAtMs < nowMs || accessExpiresAtMs < nowMs ||
		refreshExpiresAtMs > sessionExpiresAtMs || accessExpiresAtMs > sessionExpiresAtMs {
		return ErrPluginCredentialExpiry
	}
	return nil
}

func validateCredentialData(data json.RawMessage) (json.RawMessage, error) {
	normalized, err := normalizeEmptyLibraryData(data)
	if err != nil {
		return nil, ErrPluginCredentialData
	}
	return normalized, nil
}

// exchangeDeviceGrant is retained for v11 compatibility tests only. No
// production caller can issue a refresh credential through this method.
func (p *PluginCredentials) exchangeDeviceGrant(ctx context.Context, req legacyExchangeGrant) (IssuedPluginSession, error) {
	if err := validateCredentialTimes(req.NowMs, req.SessionExpiresAtMs, req.RefreshExpiresAtMs, req.AccessExpiresAtMs); err != nil {
		return IssuedPluginSession{}, err
	}
	refreshData, err := validateCredentialData(req.RefreshLibraryData)
	if err != nil {
		return IssuedPluginSession{}, err
	}
	accessData, err := validateCredentialData(req.AccessLibraryData)
	if err != nil {
		return IssuedPluginSession{}, err
	}
	if _, err := auth.ParseDeviceCode(req.PresentedDeviceCode); err != nil {
		return IssuedPluginSession{}, ErrGrantNotConsumable
	}
	sessionID, err := uuid.NewRandom()
	if err != nil {
		return IssuedPluginSession{}, fmt.Errorf("journal: generate plugin session id: %w", err)
	}
	refresh, err := auth.NewPluginRefreshToken()
	if err != nil {
		return IssuedPluginSession{}, err
	}
	access, err := auth.NewPluginAccessToken()
	if err != nil {
		return IssuedPluginSession{}, err
	}

	var issued IssuedPluginSession
	err = withImmediateTx(ctx, p.db, func(ctx context.Context, conn *sql.Conn) error {
		grant, err := consumeApprovedGrant(ctx, conn, req.PresentedDeviceCode, req.NowMs)
		if err != nil {
			return err
		}
		issued = IssuedPluginSession{
			Session: PluginSession{ID: sessionID.String(), UserID: grant.UserID, DeviceID: grant.DeviceID,
				Scope: grant.Scope, CreatedAtMs: req.NowMs, ExpiresAtMs: req.SessionExpiresAtMs},
			RefreshToken: refresh,
			AccessToken:  access,
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO plugin_sessions
			(session_id, user_id, device_id, scope, created_at_ms, last_seen_at_ms, expires_at_ms, revoked_at_ms, revoke_reason)
			VALUES (?, ?, ?, ?, ?, NULL, ?, NULL, NULL)`,
			issued.Session.ID, string(grant.UserID), grant.DeviceID, grant.Scope, req.NowMs, req.SessionExpiresAtMs,
		); err != nil {
			return fmt.Errorf("journal: insert plugin session: %w", err)
		}
		if err := insertPluginCredentials(ctx, conn, issued.Session, req.NowMs, refresh, "", req.RefreshExpiresAtMs, refreshData,
			access, req.AccessExpiresAtMs, accessData); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return IssuedPluginSession{}, err
	}
	return issued, nil
}

// Rotate marks one live refresh credential used and inserts its child plus a
// new access credential in one transaction. A known credential that is no
// longer live is a replay attempt: its entire family is revoked and that
// revocation commits before ErrInvalidPluginRefreshToken is returned.
func (p *PluginCredentials) Rotate(ctx context.Context, req RotateRefresh) (IssuedPluginSession, error) {
	if req.NowMs < 0 || req.RefreshExpiresAtMs < 0 || req.AccessExpiresAtMs < 0 {
		return IssuedPluginSession{}, ErrPluginCredentialTime
	}
	refreshData, err := validateCredentialData(req.RefreshLibraryData)
	if err != nil {
		return IssuedPluginSession{}, err
	}
	accessData, err := validateCredentialData(req.AccessLibraryData)
	if err != nil {
		return IssuedPluginSession{}, err
	}
	presented, err := auth.ParsePluginRefreshToken(req.PresentedRefreshToken)
	if err != nil {
		return IssuedPluginSession{}, ErrInvalidPluginRefreshToken
	}
	child, err := auth.NewPluginRefreshToken()
	if err != nil {
		return IssuedPluginSession{}, err
	}
	access, err := auth.NewPluginAccessToken()
	if err != nil {
		return IssuedPluginSession{}, err
	}

	var issued IssuedPluginSession
	invalid := false
	err = withImmediateTx(ctx, p.db, func(ctx context.Context, conn *sql.Conn) error {
		var session PluginSession
		err := conn.QueryRowContext(ctx, `UPDATE plugin_refresh_tokens
			SET used_at_ms = ?
			WHERE token_hash = ? AND used_at_ms IS NULL AND revoked_at_ms IS NULL AND expires_at_ms > ?
			  AND EXISTS (
				SELECT 1 FROM plugin_sessions s
				JOIN plugin_devices d ON d.user_id = s.user_id AND d.device_id = s.device_id
				JOIN users u ON u.user_id = s.user_id
				WHERE s.user_id = plugin_refresh_tokens.user_id AND s.session_id = plugin_refresh_tokens.session_id
				  AND s.revoked_at_ms IS NULL AND s.expires_at_ms > ? AND d.revoked_at_ms IS NULL AND u.status = 'active'
			  )
			RETURNING user_id, session_id`, req.NowMs, string(presented.Hash()), req.NowMs, req.NowMs,
		).Scan(&session.UserID, &session.ID)
		if errors.Is(err, sql.ErrNoRows) {
			var knownUserID auth.UserID
			var knownSessionID string
			err = conn.QueryRowContext(ctx, `SELECT user_id, session_id FROM plugin_refresh_tokens WHERE token_hash = ?`, string(presented.Hash())).Scan(&knownUserID, &knownSessionID)
			if errors.Is(err, sql.ErrNoRows) {
				invalid = true
				return nil
			}
			if err != nil {
				return fmt.Errorf("journal: inspect plugin refresh token: %w", err)
			}
			if err := revokePluginSession(ctx, conn, knownUserID, knownSessionID, req.NowMs, nil); err != nil {
				return err
			}
			invalid = true
			return nil
		}
		if err != nil {
			return fmt.Errorf("journal: consume plugin refresh token: %w", err)
		}
		if err := conn.QueryRowContext(ctx, `SELECT device_id, scope, created_at_ms, expires_at_ms, last_seen_at_ms, revoked_at_ms, revoke_reason
			FROM plugin_sessions WHERE user_id = ? AND session_id = ?`, string(session.UserID), session.ID,
		).Scan(&session.DeviceID, &session.Scope, &session.CreatedAtMs, &session.ExpiresAtMs, &session.LastSeenAtMs, &session.RevokedAtMs, &session.RevokeReason); err != nil {
			return fmt.Errorf("journal: read plugin session after refresh rotation: %w", err)
		}
		if err := validateCredentialTimes(req.NowMs, session.ExpiresAtMs, req.RefreshExpiresAtMs, req.AccessExpiresAtMs); err != nil {
			return err
		}
		issued = IssuedPluginSession{Session: session, RefreshToken: child, AccessToken: access}
		return insertPluginCredentials(ctx, conn, session, req.NowMs, child, string(presented.Hash()), req.RefreshExpiresAtMs, refreshData,
			access, req.AccessExpiresAtMs, accessData)
	})
	if err != nil {
		return IssuedPluginSession{}, err
	}
	if invalid {
		return IssuedPluginSession{}, ErrInvalidPluginRefreshToken
	}
	return issued, nil
}

// Revoke tombstones one Plugin session and every refresh credential in its
// family. The rows are retained so a later refresh-token replay remains
// detectable; access credentials are rejected through the session tombstone.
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
// Plugin session -- and every refresh credential in its family -- only when
// id belongs to userID, exactly mirroring Sessions.RevokeActiveByID's
// Browser-session contract: missing, foreign, expired, and already-revoked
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
		if _, err := conn.ExecContext(ctx, `UPDATE plugin_refresh_tokens
			SET revoked_at_ms = COALESCE(revoked_at_ms, ?)
			WHERE user_id = ? AND session_id = ?`, nowMs, string(userID), sessionID); err != nil {
			return fmt.Errorf("journal: revoke active plugin refresh family: %w", err)
		}
		if err := pluginCredentialWritten("refresh"); err != nil {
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
// last_seen_at_ms: issue #95's acceptance criterion that "last-seen updates
// are bounded" so ordinary Plugin polling cannot turn every authenticated
// request into a write. A session or device touched within the last minute
// is left alone.
const pluginLastSeenThrottleMs = int64(60_000)

// TouchLastSeen records that sessionID (and its Linked device) was just used
// successfully, at most once per pluginLastSeenThrottleMs. It never extends
// expires_at_ms or clears revoked_at_ms -- the WHERE clauses below only ever
// touch an unrevoked row, so a request racing a revocation can, at worst,
// write a last-seen timestamp that a concurrent revoke's own predicate
// already excludes from every future Authenticate call.
func (p *PluginCredentials) TouchLastSeen(ctx context.Context, userID auth.UserID, sessionID, deviceID string, nowMs int64) error {
	if userID == "" || sessionID == "" || deviceID == "" || nowMs < 0 {
		return nil
	}
	threshold := nowMs - pluginLastSeenThrottleMs
	if _, err := p.db.ExecContext(ctx, `UPDATE plugin_sessions
		SET last_seen_at_ms = ?
		WHERE user_id = ? AND session_id = ? AND revoked_at_ms IS NULL
		  AND (last_seen_at_ms IS NULL OR last_seen_at_ms <= ?)`,
		nowMs, string(userID), sessionID, threshold); err != nil {
		return fmt.Errorf("journal: touch plugin session last seen: %w", err)
	}
	if _, err := p.db.ExecContext(ctx, `UPDATE plugin_devices
		SET last_seen_at_ms = ?
		WHERE user_id = ? AND device_id = ? AND revoked_at_ms IS NULL
		  AND (last_seen_at_ms IS NULL OR last_seen_at_ms <= ?)`,
		nowMs, string(userID), deviceID, threshold); err != nil {
		return fmt.Errorf("journal: touch linked device last seen: %w", err)
	}
	return nil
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

func insertPluginCredentials(ctx context.Context, conn *sql.Conn, session PluginSession, createdAtMs int64, refresh auth.PluginRefreshToken,
	parentHash string, refreshExpiresAtMs int64, refreshData json.RawMessage, access auth.PluginAccessToken, accessExpiresAtMs int64, accessData json.RawMessage,
) error {
	var parent any
	if parentHash != "" {
		parent = parentHash
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO plugin_refresh_tokens
		(token_hash, user_id, session_id, parent_token_hash, created_at_ms, expires_at_ms, used_at_ms, revoked_at_ms, library_data_json)
		VALUES (?, ?, ?, ?, ?, ?, NULL, NULL, ?)`,
		string(refresh.Hash()), string(session.UserID), session.ID, parent, createdAtMs, refreshExpiresAtMs, string(refreshData),
	); err != nil {
		return fmt.Errorf("journal: insert plugin refresh token: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO plugin_access_tokens
		(token_hash, user_id, session_id, created_at_ms, expires_at_ms, library_data_json)
		VALUES (?, ?, ?, ?, ?, ?)`,
		string(access.Hash()), string(session.UserID), session.ID, createdAtMs, accessExpiresAtMs, string(accessData),
	); err != nil {
		return fmt.Errorf("journal: insert plugin access token: %w", err)
	}
	return nil
}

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
	if err := pluginCredentialWritten("session"); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `UPDATE plugin_refresh_tokens
		SET revoked_at_ms = COALESCE(revoked_at_ms, ?)
		WHERE user_id = ? AND session_id = ?`, nowMs, string(userID), sessionID); err != nil {
		return fmt.Errorf("journal: revoke plugin refresh family: %w", err)
	}
	return pluginCredentialWritten("refresh")
}

// pluginRefreshFamily joins the Account-lifecycle revocation registry. A
// password or identity change closes the session tombstones and keeps each
// refresh digest as evidence through its original absolute session lifetime.
type pluginRefreshFamily struct{}

func (pluginRefreshFamily) family() CredentialFamily { return FamilyPluginRefresh }

func (pluginRefreshFamily) revokeAll(ctx context.Context, conn *sql.Conn, userID auth.UserID, nowMs int64) error {
	if _, err := conn.ExecContext(ctx, `UPDATE plugin_sessions
		SET revoked_at_ms = COALESCE(revoked_at_ms, ?)
		WHERE user_id = ?`, nowMs, string(userID)); err != nil {
		return fmt.Errorf("journal: revoke plugin sessions: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `UPDATE plugin_refresh_tokens
		SET revoked_at_ms = COALESCE(revoked_at_ms, ?)
		WHERE user_id = ?`, nowMs, string(userID)); err != nil {
		return fmt.Errorf("journal: revoke plugin refresh tokens: %w", err)
	}
	return nil
}
