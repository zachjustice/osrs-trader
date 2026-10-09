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
// or widens the scope.
//
// Issue #233 adds recovery of an interrupted rotation. Every rotation also
// stores its issued pair, encrypted (auth.SealPluginRecovery), so a retry of
// the SAME operation -- the consumed credential with its original request ID
// -- gets the same pair back while its successor is unused, the family is
// eligible and the result is under 24 hours old. Recovery mints nothing and
// moves no deadline. A retry outside those limits revokes the family.

// EventTypePluginTokenRefresh records a rotation, a recovery, a detected
// reuse and a refused stale or tampered recovery. Its metadata names only the
// session and Linked device; no credential, digest or refresh request ID is
// ever part of it.
const EventTypePluginTokenRefresh = "plugin.token_refresh"

// The plugin_sessions.revoke_reason values a refresh writes.
const (
	// RevokeReasonRefreshReuse: a consumed refresh credential was presented
	// with a request ID other than the one that consumed it.
	RevokeReasonRefreshReuse = "refresh_reuse"
	// RevokeReasonRefreshStaleRecovery: the original operation was retried
	// after its 24-hour recovery window, after its successor was consumed, or
	// with no stored result. Recovering that old state is unsafe.
	RevokeReasonRefreshStaleRecovery = "refresh_stale_recovery"
	// RevokeReasonRefreshRecoveryInvalid: the stored result failed
	// authentication under the right key, so it was tampered with.
	RevokeReasonRefreshRecoveryInvalid = "refresh_recovery_invalid"
)

// pluginRefreshRecoveryTTL is ADR 0012's recovery window: how long after a
// rotation commits a retry of it can still recover its result. It is a
// product choice distinct from the 30-day idle window.
const pluginRefreshRecoveryTTL = int64(24 * 60 * 60 * 1000)

// pluginRecoveryCleanupBatch bounds how many unusable recovery results one
// refresh transaction deletes.
const pluginRecoveryCleanupBatch = 64

// ErrInvalidPluginRefresh is Refresh's single refusal for a malformed,
// unknown, consumed or ineligible refresh credential: an expired, revoked or
// capped session, a revoked Linked device, an Account that is no longer active
// and verified, detected reuse and a stale or tampered recovery are
// indistinguishable to the caller, which answers them all with one
// invalid_grant.
var ErrInvalidPluginRefresh = errors.New("journal: invalid plugin refresh grant")

// ErrPluginRefreshUnavailable means the refresh could not be decided now
// because the deployment recovery key is unavailable. Nothing was written:
// the presented credential and any pending operation stay exactly as they
// were, so the caller may retry. It is never an invalid_grant.
var ErrPluginRefreshUnavailable = errors.New("journal: plugin refresh temporarily unavailable")

// RefreshPluginSession is what the refresh_token grant submits. Nothing in it
// names an owner, device or scope: all three come from the credential. Keys
// is the deployment's recovery keyring; without one a rotation or recovery
// is ErrPluginRefreshUnavailable.
type RefreshPluginSession struct {
	RefreshToken string
	RequestID    string
	ClientID     string
	NowMs        int64
	Keys         auth.RecoveryKeys
}

// pluginIdleDeadline is ADR 0012's idle rule: 30 days from this rotation, but
// never past 90 days from Browser approval.
func pluginIdleDeadline(createdAtMs, nowMs int64) int64 {
	return min(nowMs+pluginRefreshIdleTTL, createdAtMs+pluginSessionAbsoluteTTL)
}

// pluginAccessDeadline keeps an access credential inside its session.
func pluginAccessDeadline(nowMs, sessionExpiresAtMs int64, clientID string) int64 {
	ttl := pluginAccessTTL
	if clientID == PluginPersistentClientID {
		ttl = pluginPersistentAccessTTL
	}
	return min(nowMs+ttl, sessionExpiresAtMs)
}

func insertPluginRefreshDigest(ctx context.Context, conn *sql.Conn, token auth.PluginRefreshToken, userID auth.UserID, sessionID string, nowMs int64) error {
	if _, err := conn.ExecContext(ctx, `INSERT INTO plugin_refresh_tokens
		(token_hash, user_id, session_id, created_at_ms, consumed_at_ms, consumed_request_hash)
		VALUES (?, ?, ?, ?, NULL, NULL)`, string(token.Hash()), string(userID), sessionID, nowMs); err != nil {
		return fmt.Errorf("journal: create plugin refresh digest: %w", err)
	}
	return nil
}

// Refresh rotates one Plugin session's refresh credential, or recovers the
// result of a rotation the caller never received.
//
// Everything is one BEGIN IMMEDIATE transaction, so a rotation, a recovery, a
// reuse check and every revocation path (logout, device revocation, the
// Account lifecycle registry) serialize: a revocation that commits first makes
// the refresh refuse, and one that commits after ends the successor with the
// rest of the family.
//
//   - A live credential is consumed only if its session is unrevoked and
//     before both deadlines, its device is unrevoked and its Account is active
//     and verified. The request ID digest, successor, new access digest, idle
//     deadline and encrypted recovery result are written in the same
//     transaction, and the partial unique index allows one live refresh
//     digest per session, so concurrent rotations cannot leave two. No
//     sealing key means nothing is consumed.
//   - A consumed credential with a DIFFERENT request ID is reuse: the family is
//     revoked with refresh_reuse and that revocation commits even though the
//     caller is refused.
//   - A consumed credential with the SAME request ID is a retry. Inside the
//     recovery window, with the successor unconsumed and the family eligible,
//     it returns the stored pair unchanged; an access credential with under a
//     second left is not returned at all. Outside the window, after the
//     successor was used, or with no stored result, it revokes the family with
//     refresh_stale_recovery. A result the right key cannot authenticate
//     revokes with refresh_recovery_invalid. An unavailable key changes
//     nothing and is ErrPluginRefreshUnavailable.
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
	if err != nil || !ValidPluginClientID(req.ClientID) ||
		req.NowMs < 0 || req.NowMs > math.MaxInt64-pluginSessionAbsoluteTTL {
		return IssuedPluginSession{}, ErrInvalidPluginRefresh
	}
	keys := req.Keys
	if keys == nil {
		// An empty keyring: whatever needs a key below is unavailable, and
		// everything that needs none (refusals, reuse) still decides.
		keys = auth.StaticRecoveryKeys(nil)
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
	// revoked is set when the transaction must COMMIT a revocation and still
	// refuse the caller; withImmediateTx rolls back on any returned error.
	revoked := false
	err = withImmediateTx(ctx, p.db, func(ctx context.Context, conn *sql.Conn) error {
		if err := cleanupPluginRecoveries(ctx, conn, req.NowMs); err != nil {
			return err
		}
		var s PluginSession
		var consumedAt, sessionRevokedAt, deviceRevokedAt, verifiedAt sql.NullInt64
		var consumedRequestHash sql.NullString
		var userID, status string
		err := conn.QueryRowContext(ctx, `SELECT r.user_id, r.session_id, r.consumed_at_ms, r.consumed_request_hash,
				s.device_id, s.client_id, s.scope, s.created_at_ms, s.expires_at_ms, s.revoked_at_ms,
				d.revoked_at_ms, u.status, u.email_verified_at_ms
			FROM plugin_refresh_tokens r
			JOIN plugin_sessions s ON s.user_id = r.user_id AND s.session_id = r.session_id
			JOIN plugin_devices d ON d.user_id = s.user_id AND d.device_id = s.device_id
			JOIN users u ON u.user_id = r.user_id
			WHERE r.token_hash = ?`, string(token.Hash())).Scan(
			&userID, &s.ID, &consumedAt, &consumedRequestHash,
			&s.DeviceID, &s.ClientID, &s.Scope, &s.CreatedAtMs, &s.ExpiresAtMs, &sessionRevokedAt,
			&deviceRevokedAt, &status, &verifiedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrInvalidPluginRefresh
		}
		if err != nil {
			return fmt.Errorf("journal: read plugin refresh credential: %w", err)
		}
		s.UserID = auth.UserID(userID)
		canonical, scopeErr := CanonicalPluginScope(s.Scope)
		eligible := !sessionRevokedAt.Valid && !deviceRevokedAt.Valid && status == string(auth.StatusActive) && verifiedAt.Valid &&
			s.ExpiresAtMs > req.NowMs && s.CreatedAtMs+pluginSessionAbsoluteTTL > req.NowMs && req.NowMs >= s.CreatedAtMs &&
			scopeErr == nil && canonical == s.Scope

		if consumedAt.Valid {
			if sessionRevokedAt.Valid {
				return ErrInvalidPluginRefresh
			}
			if consumedRequestHash.String != requestID.Hash() {
				if err := revokeForRefresh(ctx, conn, s, RevokeReasonRefreshReuse, "reuse_revoked", "refresh_reuse", req.NowMs); err != nil {
					return err
				}
				revoked = true
				return nil
			}
			var stale bool
			issued, stale, err = recoverPluginRefresh(ctx, conn, keys, s, token, requestID, eligible, req.NowMs)
			switch {
			case errors.Is(err, auth.ErrRecoveryResultInvalid):
				if err := revokeForRefresh(ctx, conn, s, RevokeReasonRefreshRecoveryInvalid, "recovery_invalid_revoked", "refresh_tampered", req.NowMs); err != nil {
					return err
				}
				revoked = true
				return nil
			case err != nil:
				return err
			case stale:
				if err := revokeForRefresh(ctx, conn, s, RevokeReasonRefreshStaleRecovery, "stale_recovery_revoked", "refresh_stale", req.NowMs); err != nil {
					return err
				}
				revoked = true
				return nil
			}
			if err := recordPluginRefreshEvent(ctx, conn, s, "recovered", req.NowMs); err != nil {
				return err
			}
			return pluginCredentialWritten("refresh_recovered")
		}

		if !eligible {
			return ErrInvalidPluginRefresh
		}
		key, err := keys.Current()
		if err != nil {
			return ErrPluginRefreshUnavailable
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
		// The presented credential was its predecessor's successor: that
		// predecessor's result can never be recovered again.
		if _, err := conn.ExecContext(ctx, `DELETE FROM plugin_refresh_recoveries WHERE successor_hash = ?`,
			string(token.Hash())); err != nil {
			return fmt.Errorf("journal: discard superseded plugin refresh recovery: %w", err)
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
		accessExpiresAtMs := pluginAccessDeadline(req.NowMs, s.ExpiresAtMs, s.ClientID)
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
		sealed, err := auth.SealPluginRecovery(key, auth.RecoveryBinding{
			UserID: s.UserID, SessionID: s.ID, Consumed: token, RequestID: requestID, Successor: successor.Hash(),
		}, access, successor)
		if errors.Is(err, auth.ErrRecoveryKeyUnavailable) {
			return ErrPluginRefreshUnavailable
		}
		if err != nil {
			return fmt.Errorf("journal: seal plugin refresh recovery: %w", err)
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO plugin_refresh_recoveries
			(consumed_hash, user_id, session_id, successor_hash, access_expires_at_ms, created_at_ms, expires_at_ms, key_version, key_check, ciphertext)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			string(token.Hash()), userID, s.ID, string(successor.Hash()), accessExpiresAtMs,
			req.NowMs, req.NowMs+pluginRefreshRecoveryTTL, sealed.KeyVersion, sealed.KeyCheck, sealed.Ciphertext); err != nil {
			return fmt.Errorf("journal: save plugin refresh recovery: %w", err)
		}
		if err := pluginCredentialWritten("refresh_recovery"); err != nil {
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
	if revoked {
		return IssuedPluginSession{}, ErrInvalidPluginRefresh
	}
	return issued, nil
}

// recoverPluginRefresh returns the stored result of the rotation that
// consumed token under requestID. stale reports a retry the caller must
// answer by revoking the family: no stored result, an ended window or a
// consumed successor. An ineligible family is refused first and without
// revocation, exactly as a live credential would be: it cannot be used either
// way, and revoking it would outlast a reactivated Account.
func recoverPluginRefresh(ctx context.Context, conn *sql.Conn, keys auth.RecoveryKeys, s PluginSession,
	token auth.PluginRefreshToken, requestID auth.RefreshRequestID, eligible bool, nowMs int64) (IssuedPluginSession, bool, error) {
	if !eligible {
		return IssuedPluginSession{}, false, ErrInvalidPluginRefresh
	}
	var successorHash, keyCheck string
	var accessExpiresAtMs, expiresAtMs int64
	var keyVersion int64
	var ciphertext []byte
	var successorConsumed sql.NullInt64
	var successorExists bool
	err := conn.QueryRowContext(ctx, `SELECT rec.successor_hash, rec.access_expires_at_ms, rec.expires_at_ms,
			rec.key_version, rec.key_check, rec.ciphertext, t.token_hash IS NOT NULL, t.consumed_at_ms
		FROM plugin_refresh_recoveries rec
		LEFT JOIN plugin_refresh_tokens t ON t.token_hash = rec.successor_hash
			AND t.user_id = rec.user_id AND t.session_id = rec.session_id
		WHERE rec.consumed_hash = ? AND rec.user_id = ? AND rec.session_id = ?`,
		string(token.Hash()), string(s.UserID), s.ID).Scan(
		&successorHash, &accessExpiresAtMs, &expiresAtMs, &keyVersion, &keyCheck, &ciphertext, &successorExists, &successorConsumed)
	if errors.Is(err, sql.ErrNoRows) {
		return IssuedPluginSession{}, true, nil
	}
	if err != nil {
		return IssuedPluginSession{}, false, fmt.Errorf("journal: read plugin refresh recovery: %w", err)
	}
	if expiresAtMs <= nowMs || !successorExists || successorConsumed.Valid {
		return IssuedPluginSession{}, true, nil
	}
	if keyVersion <= 0 || keyVersion > math.MaxUint32 {
		return IssuedPluginSession{}, false, auth.ErrRecoveryResultInvalid
	}
	key, err := keys.Version(uint32(keyVersion))
	if err != nil {
		return IssuedPluginSession{}, false, ErrPluginRefreshUnavailable
	}
	access, successor, err := auth.OpenPluginRecovery(key, auth.RecoveryBinding{
		UserID: s.UserID, SessionID: s.ID, Consumed: token, RequestID: requestID, Successor: auth.PluginRefreshHash(successorHash),
	}, auth.SealedRecovery{KeyVersion: uint32(keyVersion), KeyCheck: keyCheck, Ciphertext: ciphertext})
	switch {
	case errors.Is(err, auth.ErrRecoveryKeyUnavailable):
		return IssuedPluginSession{}, false, ErrPluginRefreshUnavailable
	case err != nil:
		return IssuedPluginSession{}, false, auth.ErrRecoveryResultInvalid
	}
	issued := IssuedPluginSession{Session: s, RefreshToken: successor, Recovered: true}
	// The remaining lifetime is recalculated, never extended: an access
	// credential with under one whole second left is not advertised.
	if remaining := min(accessExpiresAtMs, s.ExpiresAtMs) - nowMs; remaining >= 1000 {
		issued.AccessToken = access
		issued.AccessExpiresAtMs = min(accessExpiresAtMs, s.ExpiresAtMs)
	}
	return issued, false, nil
}

// revokeForRefresh ends a family a refresh found unsafe, inside the refresh
// transaction, and records why. The caller still commits and refuses.
func revokeForRefresh(ctx context.Context, conn *sql.Conn, s PluginSession, reason, outcome, stage string, nowMs int64) error {
	if err := revokePluginSession(ctx, conn, s.UserID, s.ID, nowMs, &reason); err != nil {
		return err
	}
	if err := recordPluginRefreshEvent(ctx, conn, s, outcome, nowMs); err != nil {
		return err
	}
	return pluginCredentialWritten(stage)
}

// cleanupPluginRecoveries deletes at most pluginRecoveryCleanupBatch recovery
// results that can never be used again: past their window, superseded by a
// consumed successor, or belonging to an ended family. Recovery checks the
// same conditions on read, so a result cleanup has not reached is still
// never used. Consumed refresh digests are never deleted here.
func cleanupPluginRecoveries(ctx context.Context, conn *sql.Conn, nowMs int64) error {
	if _, err := conn.ExecContext(ctx, `DELETE FROM plugin_refresh_recoveries WHERE rowid IN (
		SELECT rec.rowid FROM plugin_refresh_recoveries rec
		JOIN plugin_sessions s ON s.user_id = rec.user_id AND s.session_id = rec.session_id
		LEFT JOIN plugin_refresh_tokens t ON t.token_hash = rec.successor_hash
		WHERE rec.expires_at_ms <= ? OR s.revoked_at_ms IS NOT NULL OR s.expires_at_ms <= ?
		   OR t.token_hash IS NULL OR t.consumed_at_ms IS NOT NULL
		ORDER BY rec.expires_at_ms
		LIMIT ?)`, nowMs, nowMs, pluginRecoveryCleanupBatch); err != nil {
		return fmt.Errorf("journal: discard unusable plugin refresh recoveries: %w", err)
	}
	return pluginCredentialWritten("refresh_cleanup")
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

// RevokeReasonRefreshLogout: the Plugin logged out by presenting a refresh
// credential of the family, current or consumed (issue #236).
const RevokeReasonRefreshLogout = "refresh_logout"

// RevokePluginRefreshFamily is what POST /api/auth/revoke submits: a refresh
// credential and the client it was issued to. Like RefreshPluginSession it
// names no owner, device or session; the credential's own row does.
type RevokePluginRefreshFamily struct {
	RefreshToken string
	ClientID     string
	NowMs        int64
}

// RevokeByRefresh ends the one credential family a refresh credential belongs
// to, so a Plugin can log out with no live access credential (issue #236).
// The credential may be the family's current one or any consumed
// predecessor, including one whose rotation committed but never reached the
// Plugin: consumed digests are kept for the family's lifetime for reuse
// detection, so they identify the family just as well. Presenting one revokes
// nothing but that family; it never checks or extends eligibility, issues
// nothing and leaves the Linked device alone.
//
// It runs in one BEGIN IMMEDIATE transaction, so it serializes with Refresh,
// recovery and every other revocation: a rotation that commits first is ended
// with its family, and one that commits after finds the family revoked. The
// family's recovery results are deleted with it.
//
// A malformed, unknown or foreign-client credential, an access credential and
// an already revoked family all return nil without writing, exactly like a
// revocation, so the answer reveals nothing about the credential (RFC 7009
// section 2.2). Only a storage failure is an error.
func (p *PluginCredentials) RevokeByRefresh(ctx context.Context, req RevokePluginRefreshFamily) error {
	token, err := auth.ParsePluginRefreshToken(req.RefreshToken)
	if err != nil || !ValidPluginClientID(req.ClientID) {
		return nil
	}
	if req.NowMs < 0 {
		return ErrPluginCredentialTime
	}
	return withImmediateTx(ctx, p.db, func(ctx context.Context, conn *sql.Conn) error {
		var userID, sessionID string
		var revokedAt sql.NullInt64
		err := conn.QueryRowContext(ctx, `SELECT r.user_id, r.session_id, s.revoked_at_ms
			FROM plugin_refresh_tokens r
			JOIN plugin_sessions s ON s.user_id = r.user_id AND s.session_id = r.session_id
			WHERE r.token_hash = ?`, string(token.Hash())).Scan(&userID, &sessionID, &revokedAt)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && revokedAt.Valid) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("journal: read plugin refresh credential for logout: %w", err)
		}
		reason := RevokeReasonRefreshLogout
		if err := revokePluginSession(ctx, conn, auth.UserID(userID), sessionID, req.NowMs, &reason); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `DELETE FROM plugin_refresh_recoveries WHERE user_id = ? AND session_id = ?`,
			userID, sessionID); err != nil {
			return fmt.Errorf("journal: discard ended plugin refresh recoveries: %w", err)
		}
		if err := pluginCredentialWritten("refresh_logout_recoveries"); err != nil {
			return err
		}
		return recordAccessRevocationEvent(ctx, conn, EventTypePluginSessionRevoked, auth.UserID(userID), sessionID, req.NowMs)
	})
}
