package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"github.com/google/uuid"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// This file is ADR 0012's refresh rotation for one Plugin session. The
// session is the credential family: a rotation consumes its live refresh
// digest, leaves one successor and a new access digest, and moves the idle
// deadline, but never creates a session, changes the Account or Linked device,
// or widens the scope. Recovery of an interrupted rotation (returning the
// same successor to a matching retry) arrives with issue #233; until then a
// matching retry is refused without minting anything.

// EventTypePluginTokenRefresh records a rotation and a detected reuse. Its
// metadata names only the session and Linked device; no credential, digest
// or refresh request ID is ever part of it.
const EventTypePluginTokenRefresh = "plugin.token_refresh"

// RevokeReasonRefreshReuse is the plugin_sessions.revoke_reason a detected
// reuse of a consumed refresh credential writes.
const RevokeReasonRefreshReuse = "refresh_reuse"

// ErrInvalidPluginRefresh is Refresh's single refusal for a malformed,
// unknown, consumed or ineligible refresh credential: an expired, revoked or
// capped session, a revoked Linked device, an Account that is no longer active
// and verified, and detected reuse are indistinguishable to the caller, which
// answers them all with one invalid_grant.
var ErrInvalidPluginRefresh = errors.New("journal: invalid plugin refresh grant")

// RefreshPluginSession is what the refresh_token grant submits. Nothing in it
// names an owner, device or scope: all three come from the credential.
type RefreshPluginSession struct {
	RefreshToken string
	RequestID    string
	ClientID     string
	NowMs        int64
}

// pluginIdleDeadline is ADR 0012's idle rule: 30 days from this rotation, but
// never past 90 days from Browser approval.
func pluginIdleDeadline(createdAtMs, nowMs int64) int64 {
	return min(nowMs+pluginRefreshIdleTTL, createdAtMs+pluginSessionAbsoluteTTL)
}

// pluginAccessDeadline keeps an access credential inside its session.
func pluginAccessDeadline(nowMs, sessionExpiresAtMs int64) int64 {
	return min(nowMs+pluginAccessTTL, sessionExpiresAtMs)
}

func insertPluginRefreshDigest(ctx context.Context, conn *sql.Conn, token auth.PluginRefreshToken, userID auth.UserID, sessionID string, nowMs int64) error {
	if _, err := conn.ExecContext(ctx, `INSERT INTO plugin_refresh_tokens
		(token_hash, user_id, session_id, created_at_ms, consumed_at_ms, consumed_request_hash)
		VALUES (?, ?, ?, ?, NULL, NULL)`, string(token.Hash()), string(userID), sessionID, nowMs); err != nil {
		return fmt.Errorf("journal: create plugin refresh digest: %w", err)
	}
	return nil
}

// Refresh rotates one Plugin session's refresh credential.
//
// Everything is one BEGIN IMMEDIATE transaction, so a rotation, a reuse
// check and every revocation path (logout, device revocation, the Account
// lifecycle registry) serialize: a revocation that commits first makes the
// rotation refuse, and one that commits after ends the successor with the
// rest of the family.
//
//   - A live credential is consumed only if its session is unrevoked and
//     before both deadlines, its device is unrevoked and its Account is active
//     and verified. The successor and new access digest are written in the
//     same transaction, and the partial unique index allows one live refresh
//     digest per session, so concurrent rotations cannot leave two.
//   - A consumed credential with a DIFFERENT request ID is reuse: the family is
//     revoked with refresh_reuse and that revocation commits even though the
//     caller is refused. With the SAME request ID it is a retry of the
//     operation that consumed it; nothing is minted or changed.
//   - An unknown credential matches no row, so it reveals nothing and can
//     revoke nothing.
//
// Earlier access credentials are left alone: they stay usable until their own
// expiry or the family's revocation.
func (p *PluginCredentials) Refresh(ctx context.Context, req RefreshPluginSession) (IssuedPluginSession, error) {
	token, err := auth.ParsePluginRefreshToken(req.RefreshToken)
	if err != nil {
		return IssuedPluginSession{}, ErrInvalidPluginRefresh
	}
	requestID, err := auth.ParseRefreshRequestID(req.RequestID)
	if err != nil || req.ClientID != PluginClientID ||
		req.NowMs < 0 || req.NowMs > math.MaxInt64-pluginSessionAbsoluteTTL {
		return IssuedPluginSession{}, ErrInvalidPluginRefresh
	}
	access, err := auth.NewPluginAccessToken()
	if err != nil {
		return IssuedPluginSession{}, err
	}
	successor, err := auth.NewPluginRefreshToken()
	if err != nil {
		return IssuedPluginSession{}, err
	}

	var issued IssuedPluginSession
	// reused is set when the transaction must COMMIT a revocation and still
	// refuse the caller; withImmediateTx rolls back on any returned error.
	reused := false
	err = withImmediateTx(ctx, p.db, func(ctx context.Context, conn *sql.Conn) error {
		var s PluginSession
		var consumedAt, sessionRevokedAt, deviceRevokedAt, verifiedAt sql.NullInt64
		var consumedRequestHash sql.NullString
		var userID, status string
		err := conn.QueryRowContext(ctx, `SELECT r.user_id, r.session_id, r.consumed_at_ms, r.consumed_request_hash,
				s.device_id, s.scope, s.created_at_ms, s.expires_at_ms, s.revoked_at_ms,
				d.revoked_at_ms, u.status, u.email_verified_at_ms
			FROM plugin_refresh_tokens r
			JOIN plugin_sessions s ON s.user_id = r.user_id AND s.session_id = r.session_id
			JOIN plugin_devices d ON d.user_id = s.user_id AND d.device_id = s.device_id
			JOIN users u ON u.user_id = r.user_id
			WHERE r.token_hash = ?`, string(token.Hash())).Scan(
			&userID, &s.ID, &consumedAt, &consumedRequestHash,
			&s.DeviceID, &s.Scope, &s.CreatedAtMs, &s.ExpiresAtMs, &sessionRevokedAt,
			&deviceRevokedAt, &status, &verifiedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrInvalidPluginRefresh
		}
		if err != nil {
			return fmt.Errorf("journal: read plugin refresh credential: %w", err)
		}
		s.UserID = auth.UserID(userID)

		if consumedAt.Valid {
			if sessionRevokedAt.Valid || consumedRequestHash.String == requestID.Hash() {
				return ErrInvalidPluginRefresh
			}
			reason := RevokeReasonRefreshReuse
			if err := revokePluginSession(ctx, conn, s.UserID, s.ID, req.NowMs, &reason); err != nil {
				return err
			}
			if err := recordPluginRefreshEvent(ctx, conn, s, "reuse_revoked", req.NowMs); err != nil {
				return err
			}
			if err := pluginCredentialWritten("refresh_reuse"); err != nil {
				return err
			}
			reused = true
			return nil
		}

		canonical, scopeErr := CanonicalPluginScope(s.Scope)
		if sessionRevokedAt.Valid || deviceRevokedAt.Valid || status != string(auth.StatusActive) || !verifiedAt.Valid ||
			s.ExpiresAtMs <= req.NowMs || s.CreatedAtMs+pluginSessionAbsoluteTTL <= req.NowMs || req.NowMs < s.CreatedAtMs ||
			scopeErr != nil || canonical != s.Scope {
			return ErrInvalidPluginRefresh
		}

		result, err := conn.ExecContext(ctx, `UPDATE plugin_refresh_tokens
			SET consumed_at_ms = ?, consumed_request_hash = ?
			WHERE token_hash = ? AND consumed_at_ms IS NULL`, req.NowMs, requestID.Hash(), string(token.Hash()))
		if err != nil {
			return fmt.Errorf("journal: consume plugin refresh credential: %w", err)
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return ErrInvalidPluginRefresh
		}
		if err := pluginCredentialWritten("refresh_consume"); err != nil {
			return err
		}
		s.ExpiresAtMs = pluginIdleDeadline(s.CreatedAtMs, req.NowMs)
		result, err = conn.ExecContext(ctx, `UPDATE plugin_sessions SET expires_at_ms = ?
			WHERE user_id = ? AND session_id = ? AND revoked_at_ms IS NULL`, s.ExpiresAtMs, userID, s.ID)
		if err != nil {
			return fmt.Errorf("journal: extend plugin session: %w", err)
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return ErrInvalidPluginRefresh
		}
		if err := pluginCredentialWritten("refresh_session"); err != nil {
			return err
		}
		accessExpiresAtMs := pluginAccessDeadline(req.NowMs, s.ExpiresAtMs)
		if _, err := conn.ExecContext(ctx, `INSERT INTO plugin_access_tokens
			(token_hash, user_id, session_id, created_at_ms, expires_at_ms)
			VALUES (?, ?, ?, ?, ?)`, string(access.Hash()), userID, s.ID, req.NowMs, accessExpiresAtMs); err != nil {
			return fmt.Errorf("journal: create refreshed plugin access digest: %w", err)
		}
		if err := pluginCredentialWritten("refresh_access"); err != nil {
			return err
		}
		if err := insertPluginRefreshDigest(ctx, conn, successor, s.UserID, s.ID, req.NowMs); err != nil {
			return err
		}
		if err := pluginCredentialWritten("refresh_successor"); err != nil {
			return err
		}
		if err := recordPluginRefreshEvent(ctx, conn, s, "rotated", req.NowMs); err != nil {
			return err
		}
		if err := pluginCredentialWritten("refresh_event"); err != nil {
			return err
		}
		issued = IssuedPluginSession{Session: s, AccessToken: access, AccessExpiresAtMs: accessExpiresAtMs, RefreshToken: successor}
		return nil
	})
	if err != nil {
		return IssuedPluginSession{}, err
	}
	if reused {
		return IssuedPluginSession{}, ErrInvalidPluginRefresh
	}
	return issued, nil
}

func recordPluginRefreshEvent(ctx context.Context, conn *sql.Conn, s PluginSession, outcome string, nowMs int64) error {
	id, err := uuid.NewRandom()
	if err != nil {
		return errors.New("journal: create plugin refresh event")
	}
	metadata, err := json.Marshal(struct {
		SessionID string `json:"session_id"`
		DeviceID  string `json:"device_id"`
	}{s.ID, s.DeviceID})
	if err != nil {
		return errors.New("journal: encode plugin refresh event")
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO security_events
		(event_id, occurred_at_ms, actor_user_id, subject_user_id, event_type, outcome, metadata_json)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, id.String(), nowMs, string(s.UserID), string(s.UserID),
		EventTypePluginTokenRefresh, outcome, string(metadata)); err != nil {
		return errors.New("journal: record plugin refresh event")
	}
	return nil
}
