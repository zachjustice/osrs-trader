package journal

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// PluginAuthorizations owns the request and authorization-code state for the
// fixed public RuneLite client. A pending request has no owner. Approval
// obtains the owner only from the authenticated Browser Principal.
type PluginAuthorizations struct{ db *sql.DB }

func (j *Journal) PluginAuthorizations() *PluginAuthorizations {
	return &PluginAuthorizations{db: j.db}
}

const (
	PluginClientID = "flip-runelite"
	// New builds opt into persistent renewal and one-hour access. The old
	// public ID remains accepted so installed memory-only builds keep 12 hours.
	PluginPersistentClientID = "flip-runelite-persistent"
	PluginDefaultScope       = "recommendations:read trades:read offers:write decisions:write"
	pluginRequestTTL         = int64(30 * 60 * 1000)
	pluginCodeTTL            = int64(2 * 60 * 1000)

	// Installed clients retain their original 12-hour access lifetime.
	pluginAccessTTL           = int64(12 * 60 * 60 * 1000)
	pluginPersistentAccessTTL = int64(60 * 60 * 1000)
	// pluginRefreshIdleTTL and pluginSessionAbsoluteTTL are ADR 0012's
	// product choices: a session ends 30 days after its last rotation and
	// 90 days after Browser approval, whichever is first. expires_at_ms on
	// plugin_sessions is that idle deadline; the absolute limit is derived
	// from created_at_ms.
	pluginRefreshIdleTTL     = int64(30 * 24 * 60 * 60 * 1000)
	pluginSessionAbsoluteTTL = int64(90 * 24 * 60 * 60 * 1000)

	// pluginAuthorizationCleanupBatch bounds how many eligible rows one Create
	// call discards. The endpoint that drives Create takes no credential, so
	// its own caller must never decide how large a single cleanup transaction
	// gets; a backlog beyond this batch drains across later calls instead.
	pluginAuthorizationCleanupBatch = 256
)

func ValidPluginClientID(id string) bool {
	return id == PluginClientID || id == PluginPersistentClientID
}

// The four fixed Plugin scopes, exported so a bearer-authenticated route
// (issue #93's middleware) can name the one it requires without restating
// the literal string CanonicalPluginScope already validates against.
const (
	PluginScopeRecommendationsRead = "recommendations:read"
	PluginScopeTradesRead          = "trades:read"
	PluginScopeOffersWrite         = "offers:write"
	PluginScopeDecisionsWrite      = "decisions:write"
)

var pluginScopes = []string{PluginScopeRecommendationsRead, PluginScopeTradesRead, PluginScopeOffersWrite, PluginScopeDecisionsWrite}

// CanonicalPluginScope validates a subset in the fixed protocol order. An
// empty request uses all four scopes; exchange must present the exact saved
// canonical string.
func CanonicalPluginScope(scope string) (string, error) {
	if scope == "" {
		return PluginDefaultScope, nil
	}
	parts := strings.Split(scope, " ")
	if len(parts) > len(pluginScopes) {
		return "", ErrInvalidPluginAuthorization
	}
	last := -1
	for _, part := range parts {
		found := -1
		for i, allowed := range pluginScopes {
			if part == allowed {
				found = i
				break
			}
		}
		if found <= last {
			return "", ErrInvalidPluginAuthorization
		}
		last = found
	}
	return scope, nil
}

// HasPluginScope reports whether granted -- one of the space-separated
// canonical strings CanonicalPluginScope accepts -- includes required. A
// bearer request's granted scope is always a session's own stored value, so
// this is a plain membership test, not a second parse of untrusted input.
func HasPluginScope(granted, required string) bool {
	return slices.Contains(strings.Split(granted, " "), required)
}

var (
	ErrInvalidPluginAuthorization = errors.New("journal: invalid plugin authorization request")
	ErrPluginAuthorizationClosed  = errors.New("journal: plugin authorization is unavailable")
	ErrInvalidDeviceHint          = errors.New("journal: linked device is unavailable")
	ErrInvalidPluginCode          = errors.New("journal: invalid plugin authorization code")
)

type PluginAuthorizationStatus string

const (
	PluginAuthorizationPending  PluginAuthorizationStatus = "pending"
	PluginAuthorizationApproved PluginAuthorizationStatus = "approved"
	PluginAuthorizationDenied   PluginAuthorizationStatus = "denied"
	PluginAuthorizationConsumed PluginAuthorizationStatus = "consumed"
	PluginAuthorizationRevoked  PluginAuthorizationStatus = "revoked"
)

// PluginAuthorization is the safe request projection. It contains no code,
// verifier, token, or digest. State is retained for the exact redirect after
// a Browser decision and must not be logged by callers.
type PluginAuthorization struct {
	RequestID          string
	ClientID           string
	RedirectURI        string
	CodeChallenge      string
	Scope              string
	State              string
	DeviceName         string
	RequestedDeviceID  *string
	UserID             auth.UserID
	DeviceID           string
	Status             PluginAuthorizationStatus
	CreatedAtMs        int64
	RequestExpiresAtMs int64
	DecidedAtMs        *int64
	CodeExpiresAtMs    *int64
	ConsumedAtMs       *int64
}

type NewPluginAuthorization struct {
	ClientID          string
	RedirectURI       string
	CodeChallenge     string
	Scope             string
	State             string
	DeviceName        string
	RequestedDeviceID *string
	NowMs             int64
}

type ApprovePluginAuthorization struct {
	RequestID string
	Principal auth.Principal
	NowMs     int64
}

type ApprovedPluginAuthorization struct {
	PluginAuthorization
	Code auth.AuthorizationCode
}

type DenyPluginAuthorization struct {
	RequestID string
	Principal auth.Principal
	NowMs     int64
}

// pluginAuthorizationWriteHook is a package-local failure seam. It runs after
// each intended write and never receives a plaintext credential.
var pluginAuthorizationWriteHook = func(string) error { return nil }

func pluginAuthorizationWritten(stage string) error { return pluginAuthorizationWriteHook(stage) }

func validS256Challenge(challenge string) bool {
	if len(challenge) != 43 {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(challenge)
	return err == nil && len(raw) == sha256.Size && base64.RawURLEncoding.EncodeToString(raw) == challenge
}

func validPKCEVerifier(verifier string) bool {
	if len(verifier) < 43 || len(verifier) > 128 {
		return false
	}
	for _, c := range verifier {
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '.' || c == '_' || c == '~') {
			return false
		}
	}
	return true
}

// Recheck the saved callback at decision time, including rows created by a
// non-HTTP caller. The response may use only this exact fixed loopback URI.
func validSavedPluginRedirect(raw string) bool {
	if strings.ContainsAny(raw, "?#") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Opaque != "" || u.EscapedPath() != "/callback" || u.String() != raw {
		return false
	}
	if u.Hostname() != "127.0.0.1" && u.Hostname() != "::1" {
		return false
	}
	port, err := strconv.Atoi(u.Port())
	return err == nil && port > 0 && port <= 65535
}

// Create persists an unowned request for exactly 30 minutes. The HTTP edge
// validates the loopback URI and input syntax before calling this repository;
// this method also refuses missing or noncanonical security bindings.
//
// Creating a request is also when this table collects its own garbage, in the
// same transaction, under one predicate that covers all five statuses:
// request_expires_at_ms <= now AND (code_expires_at_ms IS NULL OR
// code_expires_at_ms <= now). A pending or denied row never has a code, so it
// is eligible the moment its own 30-minute request window closes -- that is
// exactly the complement of what readPluginAuthorization admits, and by
// construction such a row carries no owner, device, code hash, or (for
// pending) decision, so nothing observable is lost. An approved, consumed, or
// revoked row keeps its code_expires_at_ms and is eligible only once BOTH the
// request and the code have expired, even though the code may have been
// consumed or revoked long before: a code issued just before request expiry
// still keeps its row for its own two-minute lifetime, and a consumed code
// stays identifiable for replay handling across that same window. Approval
// can only happen before request expiry and a code lives two minutes, so
// every row is eligible no later than 32 minutes after it was created.
//
// The delete removes at most pluginAuthorizationCleanupBatch of the oldest
// eligible rows, ordered by request_expires_at_ms -- the column
// `plugin_authorizations_expiry` indexes, and its first reader -- so a
// backlog larger than one batch drains across later calls rather than
// costing one unbounded transaction. That bound matters because the
// authorization endpoint is public and takes no credential, so its own
// caller must never be the one who decides how large a single cleanup gets.
// A cleanup failure rolls back the whole transaction, including the request
// this call is trying to insert.
func (p *PluginAuthorizations) Create(ctx context.Context, req NewPluginAuthorization) (PluginAuthorization, error) {
	scope, err := CanonicalPluginScope(req.Scope)
	if err != nil || !ValidPluginClientID(req.ClientID) || req.RedirectURI == "" || !validS256Challenge(req.CodeChallenge) ||
		req.State == "" || strings.TrimSpace(req.DeviceName) == "" || req.NowMs < 0 || req.NowMs > math.MaxInt64-pluginRequestTTL {
		return PluginAuthorization{}, ErrInvalidPluginAuthorization
	}
	id, err := uuid.NewRandom()
	if err != nil {
		return PluginAuthorization{}, fmt.Errorf("journal: generate plugin authorization request id: %w", err)
	}
	a := PluginAuthorization{
		RequestID: id.String(), ClientID: req.ClientID, RedirectURI: req.RedirectURI,
		CodeChallenge: req.CodeChallenge, Scope: scope, State: req.State,
		DeviceName: req.DeviceName, RequestedDeviceID: req.RequestedDeviceID,
		Status: PluginAuthorizationPending, CreatedAtMs: req.NowMs, RequestExpiresAtMs: req.NowMs + pluginRequestTTL,
	}
	err = withImmediateTx(ctx, p.db, func(ctx context.Context, conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx, `DELETE FROM plugin_authorizations WHERE rowid IN (
			SELECT rowid FROM plugin_authorizations
			WHERE request_expires_at_ms <= ? AND (code_expires_at_ms IS NULL OR code_expires_at_ms <= ?)
			ORDER BY request_expires_at_ms ASC
			LIMIT ?)`, req.NowMs, req.NowMs, pluginAuthorizationCleanupBatch); err != nil {
			return fmt.Errorf("journal: discard expired plugin authorizations: %w", err)
		}
		if err := pluginAuthorizationWritten("expiry"); err != nil {
			return err
		}
		_, err := conn.ExecContext(ctx, `INSERT INTO plugin_authorizations
			(request_id, client_id, redirect_uri, code_challenge, scope, state, device_name, requested_device_id,
			 user_id, device_id, status, created_at_ms, request_expires_at_ms, decided_at_ms, code_hash, code_expires_at_ms, consumed_at_ms)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL, NULL, 'pending', ?, ?, NULL, NULL, NULL, NULL)`,
			a.RequestID, a.ClientID, a.RedirectURI, a.CodeChallenge, a.Scope, a.State,
			a.DeviceName, a.RequestedDeviceID, a.CreatedAtMs, a.RequestExpiresAtMs)
		if err != nil {
			return fmt.Errorf("journal: create plugin authorization: %w", err)
		}
		return pluginAuthorizationWritten("request")
	})
	if err != nil {
		return PluginAuthorization{}, err
	}
	return a, nil
}

// Lookup is a read-only preview. It reveals only a pending, unexpired
// request; it never attaches an Account or resolves a device hint.
func (p *PluginAuthorizations) Lookup(ctx context.Context, requestID string, nowMs int64) (PluginAuthorization, error) {
	if nowMs < 0 {
		return PluginAuthorization{}, ErrPluginAuthorizationClosed
	}
	a, err := readPluginAuthorization(ctx, p.db, requestID, nowMs)
	if errors.Is(err, sql.ErrNoRows) {
		return PluginAuthorization{}, ErrPluginAuthorizationClosed
	}
	return a, err
}

// PluginDeviceHintStatus is what a preview may safely say about a pending
// request's requested_device_id: whether approving it would reauthorize an
// existing device of the PREVIEWING Principal's own Account, restore one
// that Account had revoked, or (an unset hint, an unknown UUID, and a UUID
// belonging to any OTHER Account) nothing distinguishable at all. There is
// deliberately no fourth value for "foreign" or "unknown" -- collapsing
// those into PluginDeviceHintNone is what keeps a preview from being used to
// probe whether a UUID exists, or in whose Account.
type PluginDeviceHintStatus string

const (
	PluginDeviceHintNone            PluginDeviceHintStatus = "none"
	PluginDeviceHintReauthorization PluginDeviceHintStatus = "reauthorization"
	PluginDeviceHintRevoked         PluginDeviceHintStatus = "revoked"
)

// PluginAuthorizationPreview is the safe, read-only projection Browser
// preview (issue #90) serves. It embeds the same PluginAuthorization Lookup
// returns -- so it carries no code, verifier, token, or digest either -- plus
// the one additional fact only a resolved Principal can safely learn: what
// the request's device hint, if any, means for THAT Principal's own Account.
type PluginAuthorizationPreview struct {
	PluginAuthorization
	DeviceHint PluginDeviceHintStatus
}

// Preview is Lookup plus one Principal-scoped read: whether the pending
// request's requested_device_id (if any) names a device already owned by
// principalID. It performs no write of any kind, unlike Approve, which
// performs the equivalent lookup only as the first step of a decision that
// then creates or restores a device -- Preview never reaches that far. A
// hint that does not resolve inside principalID's own Account (unset,
// unknown, or belonging to a different Account entirely) is
// PluginDeviceHintNone, the same value in every one of those cases, so nothing
// about another Account's devices is observable through this method.
func (p *PluginAuthorizations) Preview(ctx context.Context, requestID string, principalID auth.UserID, nowMs int64) (PluginAuthorizationPreview, error) {
	if principalID == "" || nowMs < 0 {
		return PluginAuthorizationPreview{}, ErrPluginAuthorizationClosed
	}
	a, err := readPluginAuthorization(ctx, p.db, requestID, nowMs)
	if errors.Is(err, sql.ErrNoRows) {
		return PluginAuthorizationPreview{}, ErrPluginAuthorizationClosed
	}
	if err != nil {
		return PluginAuthorizationPreview{}, fmt.Errorf("journal: read plugin authorization: %w", err)
	}
	preview := PluginAuthorizationPreview{PluginAuthorization: a, DeviceHint: PluginDeviceHintNone}
	if a.RequestedDeviceID != nil {
		var revokedAtMs sql.NullInt64
		err := p.db.QueryRowContext(ctx, `SELECT revoked_at_ms FROM plugin_devices WHERE user_id = ? AND device_id = ?`,
			string(principalID), *a.RequestedDeviceID).Scan(&revokedAtMs)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			// Not found in THIS Account: identical to no hint at all.
		case err != nil:
			return PluginAuthorizationPreview{}, fmt.Errorf("journal: resolve plugin device hint: %w", err)
		case revokedAtMs.Valid:
			preview.DeviceHint = PluginDeviceHintRevoked
		default:
			preview.DeviceHint = PluginDeviceHintReauthorization
		}
	}
	return preview, nil
}

type pluginAuthorizationQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readPluginAuthorization(ctx context.Context, q pluginAuthorizationQuerier, requestID string, nowMs int64) (PluginAuthorization, error) {
	var a PluginAuthorization
	var hint, userID, deviceID sql.NullString
	var status string
	err := q.QueryRowContext(ctx, `SELECT request_id, client_id, redirect_uri, code_challenge, scope, state,
		device_name, requested_device_id, user_id, device_id, status, created_at_ms, request_expires_at_ms
		FROM plugin_authorizations WHERE request_id = ? AND status = 'pending' AND request_expires_at_ms > ?`,
		requestID, nowMs).Scan(&a.RequestID, &a.ClientID, &a.RedirectURI, &a.CodeChallenge, &a.Scope,
		&a.State, &a.DeviceName, &hint, &userID, &deviceID, &status, &a.CreatedAtMs, &a.RequestExpiresAtMs)
	if err != nil {
		return PluginAuthorization{}, err
	}
	a.Status = PluginAuthorizationStatus(status)
	if hint.Valid {
		a.RequestedDeviceID = &hint.String
	}
	if userID.Valid {
		a.UserID = auth.UserID(userID.String)
	}
	if deviceID.Valid {
		a.DeviceID = deviceID.String
	}
	return a, nil
}

// Approve checks the currently verified Account in the same transaction as
// device creation/restoration and code issuance. A foreign or unknown hint
// has the same result and changes no row.
func (p *PluginAuthorizations) Approve(ctx context.Context, req ApprovePluginAuthorization) (ApprovedPluginAuthorization, error) {
	if req.Principal.UserID == "" || req.NowMs < 0 || req.NowMs > math.MaxInt64-pluginCodeTTL {
		return ApprovedPluginAuthorization{}, ErrPluginAuthorizationClosed
	}
	code, err := auth.NewAuthorizationCode()
	if err != nil {
		return ApprovedPluginAuthorization{}, err
	}
	var approved ApprovedPluginAuthorization
	err = withImmediateTx(ctx, p.db, func(ctx context.Context, conn *sql.Conn) error {
		a, err := readPluginAuthorization(ctx, conn, req.RequestID, req.NowMs)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrPluginAuthorizationClosed
		}
		if err != nil {
			return fmt.Errorf("journal: read plugin authorization: %w", err)
		}
		canonical, scopeErr := CanonicalPluginScope(a.Scope)
		if !ValidPluginClientID(a.ClientID) || !validSavedPluginRedirect(a.RedirectURI) || !validS256Challenge(a.CodeChallenge) || scopeErr != nil || canonical != a.Scope {
			return ErrPluginAuthorizationClosed
		}
		var eligible int
		if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM users
			WHERE user_id = ? AND status = 'active' AND email_verified_at_ms IS NOT NULL`, string(req.Principal.UserID)).Scan(&eligible); err != nil {
			return fmt.Errorf("journal: check plugin approval account: %w", err)
		}
		if eligible != 1 {
			return ErrPluginAuthorizationClosed
		}
		if a.RequestedDeviceID != nil {
			var deviceID string
			err := conn.QueryRowContext(ctx, `SELECT device_id FROM plugin_devices WHERE user_id = ? AND device_id = ?`,
				string(req.Principal.UserID), *a.RequestedDeviceID).Scan(&deviceID)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrInvalidDeviceHint
			}
			if err != nil {
				return fmt.Errorf("journal: resolve plugin device hint: %w", err)
			}
			a.DeviceID = deviceID
			// Clearing the device tombstone must not make an earlier approved
			// code redeemable again. Close those codes before restoring it.
			if _, err := conn.ExecContext(ctx, `UPDATE plugin_authorizations SET status = 'revoked'
				WHERE user_id = ? AND device_id = ? AND status = 'approved'`,
				string(req.Principal.UserID), deviceID); err != nil {
				return fmt.Errorf("journal: close earlier plugin authorization codes: %w", err)
			}
			if err := pluginAuthorizationWritten("old_codes"); err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, `UPDATE plugin_devices SET revoked_at_ms = NULL WHERE user_id = ? AND device_id = ?`,
				string(req.Principal.UserID), deviceID); err != nil {
				return fmt.Errorf("journal: restore linked device: %w", err)
			}
			if err := pluginAuthorizationWritten("device"); err != nil {
				return err
			}
			// A device tombstone alone may have made an old session inert.
			// Restoring the device must never revive that session, even if the
			// original revocation path did not tombstone it explicitly.
			if _, err := conn.ExecContext(ctx, `UPDATE plugin_sessions
				SET revoked_at_ms = ?, revoke_reason = 'device_reauthorized'
				WHERE user_id = ? AND device_id = ? AND revoked_at_ms IS NULL`,
				req.NowMs, string(req.Principal.UserID), deviceID); err != nil {
				return fmt.Errorf("journal: close earlier plugin sessions: %w", err)
			}
			if err := pluginAuthorizationWritten("old_sessions"); err != nil {
				return err
			}
		} else {
			id, err := uuid.NewRandom()
			if err != nil {
				return fmt.Errorf("journal: generate linked device id: %w", err)
			}
			a.DeviceID = id.String()
			if _, err := conn.ExecContext(ctx, `INSERT INTO plugin_devices (device_id, user_id, name, created_at_ms)
				VALUES (?, ?, ?, ?)`, a.DeviceID, string(req.Principal.UserID), a.DeviceName, req.NowMs); err != nil {
				return fmt.Errorf("journal: create linked device: %w", err)
			}
			if err := pluginAuthorizationWritten("device"); err != nil {
				return err
			}
		}
		if err := requireSessionCapacity(ctx, conn, req.Principal.UserID, req.NowMs); err != nil {
			return err
		}
		a.UserID = req.Principal.UserID
		a.Status = PluginAuthorizationApproved
		a.DecidedAtMs = &req.NowMs
		expires := req.NowMs + pluginCodeTTL
		a.CodeExpiresAtMs = &expires
		result, err := conn.ExecContext(ctx, `UPDATE plugin_authorizations
			SET user_id = ?, device_id = ?, status = 'approved', decided_at_ms = ?, code_hash = ?, code_expires_at_ms = ?
			WHERE request_id = ? AND status = 'pending' AND request_expires_at_ms > ?`,
			string(a.UserID), a.DeviceID, req.NowMs, code.Hash(), expires, req.RequestID, req.NowMs)
		if err != nil {
			return fmt.Errorf("journal: approve plugin authorization: %w", err)
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return ErrPluginAuthorizationClosed
		}
		if err := pluginAuthorizationWritten("approval"); err != nil {
			return err
		}
		if err := recordPluginDecisionEvent(ctx, conn, a.RequestID, req.Principal.UserID, a.DeviceID, "approved", req.NowMs); err != nil {
			return err
		}
		if err := pluginAuthorizationWritten("event"); err != nil {
			return err
		}
		approved = ApprovedPluginAuthorization{PluginAuthorization: a, Code: code}
		return nil
	})
	if err != nil {
		return ApprovedPluginAuthorization{}, err
	}
	return approved, nil
}

func (p *PluginAuthorizations) Deny(ctx context.Context, req DenyPluginAuthorization) error {
	_, err := p.DenyWithRedirect(ctx, req)
	return err
}

// DenyWithRedirect returns the saved callback only after the terminal denial
// and its audit event commit. Callers may append only access_denied and state.
func (p *PluginAuthorizations) DenyWithRedirect(ctx context.Context, req DenyPluginAuthorization) (PluginAuthorization, error) {
	if req.Principal.UserID == "" || req.NowMs < 0 {
		return PluginAuthorization{}, ErrPluginAuthorizationClosed
	}
	var denied PluginAuthorization
	err := withImmediateTx(ctx, p.db, func(ctx context.Context, conn *sql.Conn) error {
		a, err := readPluginAuthorization(ctx, conn, req.RequestID, req.NowMs)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrPluginAuthorizationClosed
		}
		if err != nil {
			return fmt.Errorf("journal: read plugin authorization: %w", err)
		}
		if !validSavedPluginRedirect(a.RedirectURI) {
			return ErrPluginAuthorizationClosed
		}
		result, err := conn.ExecContext(ctx, `UPDATE plugin_authorizations SET status = 'denied', decided_at_ms = ?
			WHERE request_id = ? AND status = 'pending' AND request_expires_at_ms > ?`, req.NowMs, req.RequestID, req.NowMs)
		if err != nil {
			return fmt.Errorf("journal: deny plugin authorization: %w", err)
		}
		n, err := result.RowsAffected()
		if err != nil || n != 1 {
			return ErrPluginAuthorizationClosed
		}
		if err := pluginAuthorizationWritten("denial"); err != nil {
			return err
		}
		if err := recordPluginDecisionEvent(ctx, conn, a.RequestID, req.Principal.UserID, "", "denied", req.NowMs); err != nil {
			return err
		}
		if err := pluginAuthorizationWritten("event"); err != nil {
			return err
		}
		denied = a
		return nil
	})
	if err != nil {
		return PluginAuthorization{}, err
	}
	return denied, nil
}

// EventTypePluginAuthorizationDecision and EventTypePluginTokenExchange are
// the two allowlisted security_events.event_type values this file writes: a
// Browser decision (issue #91) and a Plugin code exchange (issue #92). They
// are deliberately separate values even though they share one metadata
// shape, because they are different acts by different callers -- an operator
// consenting in a browser, and a Plugin redeeming what that consent
// produced -- and an audit reader must be able to select either alone.
const (
	EventTypePluginAuthorizationDecision = "plugin.authorization_decision"
	EventTypePluginTokenExchange         = "plugin.token_exchange"
)

// The metadata shape is closed: no state, callback query, label, code,
// verifier, access token, session id, or library error can reach this event.
// Only the request and device identifiers already allowlisted for this
// family, plus a coarse outcome word, are recorded.
func recordPluginAuthorizationEvent(ctx context.Context, conn *sql.Conn, eventType, requestID string, userID auth.UserID, deviceID, outcome string, nowMs int64) error {
	id, err := uuid.NewRandom()
	if err != nil {
		return errors.New("journal: create plugin authorization event")
	}
	metadata, err := json.Marshal(struct {
		RequestID string `json:"request_id"`
		DeviceID  string `json:"device_id,omitempty"`
	}{requestID, deviceID})
	if err != nil {
		return errors.New("journal: encode plugin authorization event")
	}
	_, err = conn.ExecContext(ctx, `INSERT INTO security_events
		(event_id, occurred_at_ms, actor_user_id, subject_user_id, event_type, outcome, request_id, metadata_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, id.String(), nowMs, string(userID), string(userID), eventType, outcome, requestID, string(metadata))
	if err != nil {
		return errors.New("journal: record plugin authorization event")
	}
	return nil
}

func recordPluginDecisionEvent(ctx context.Context, conn *sql.Conn, requestID string, userID auth.UserID, deviceID, outcome string, nowMs int64) error {
	return recordPluginAuthorizationEvent(ctx, conn, EventTypePluginAuthorizationDecision, requestID, userID, deviceID, outcome, nowMs)
}

// PluginAccessTTLSeconds is the new persistent Plugin's access lifetime. The
// token endpoint reports the actual family lifetime, capped by session expiry.
const PluginAccessTTLSeconds = pluginPersistentAccessTTL / 1000

// RedeemPluginCode is the exact saved binding the token endpoint submits.
// The verifier is never persisted and must be supplied by the Plugin.
//
// Scope is an OPTIONAL extra binding, and the HTTP token endpoint leaves it
// empty on purpose. An authorization-code exchange may not restate, narrow,
// or widen what the operator already consented to (RFC 6749 has no `scope`
// parameter for this grant), so the granted scope is read back out of the
// code's own row rather than resubmitted -- and the endpoint rejects a
// `scope` form parameter outright rather than comparing one. A non-HTTP
// caller that already knows the exact canonical string may still pass it, in
// which case it must match the stored value exactly; either way the stored
// scope is revalidated against the fixed allowlist inside the transaction,
// so a row whose scope is no longer canonical mints nothing.
type RedeemPluginCode struct {
	Code         string
	ClientID     string
	RedirectURI  string
	Scope        string
	CodeVerifier string
	NowMs        int64
}

// ExchangeCode consumes one live authorization code and creates a session
// with one access digest.
//
// Everything happens in one BEGIN IMMEDIATE transaction, and the conditional
// UPDATE that consumes the code is also every recheck that can be expressed
// as a predicate: the code digest, the fixed client, the complete redirect
// URI byte for byte, the S256 challenge recomputed from the presented
// verifier, `status = 'approved'` (so a replayed, denied, or revoked code
// matches nothing), the code's own two-minute deadline, and -- through the
// EXISTS subquery -- an active, email-verified Account with an unrevoked
// Linked device. Because those are one statement under SQLite's write lock,
// concurrent exchanges of the same code have exactly one winner by
// construction rather than by retry.
//
// The code's deadline, not the REQUEST's, is what bounds an exchange. Those
// are separate lifetimes on purpose: the request's 30 minutes bound how long
// an operator has to decide, and approval near that deadline still grants a
// full two minutes to redeem (see TestPKCEExpiryAndExactBindings). A request
// that expired undecided is unreachable for approval, so it can never reach
// `status = 'approved'` at all -- the request lifetime is enforced where it
// means something.
//
// Capacity is rechecked AFTER the consumption, which is the only ordering
// that can be right: an approved, unexchanged code already reserves one slot
// in the shared per-Account session cap (countSessionCapacity), so counting
// before the row became `consumed` would count this exchange's own
// reservation against itself and refuse every exchange at the cap.
//
// The session is the credential family ADR 0012 rotates: it starts with one
// live refresh digest, its idle deadline (expires_at_ms) 30 days out, and an
// access digest that cannot outlive it.
//
// Nothing plaintext leaves this method before its transaction commits:
// `issued` is populated inside the closure, and withImmediateTx's error path
// discards it -- a failure at any stage returns the zero value, so no
// credential-bearing result can describe a rolled-back write.
func (p *PluginCredentials) ExchangeCode(ctx context.Context, req RedeemPluginCode) (IssuedPluginSession, error) {
	code, err := auth.ParseAuthorizationCode(req.Code)
	if err != nil || !ValidPluginClientID(req.ClientID) || req.RedirectURI == "" || !validPKCEVerifier(req.CodeVerifier) ||
		req.NowMs < 0 || req.NowMs > math.MaxInt64-pluginSessionAbsoluteTTL {
		return IssuedPluginSession{}, ErrInvalidPluginCode
	}
	if req.Scope != "" {
		if canonical, err := CanonicalPluginScope(req.Scope); err != nil || canonical != req.Scope {
			return IssuedPluginSession{}, ErrInvalidPluginCode
		}
	}
	challengeBytes := sha256.Sum256([]byte(req.CodeVerifier))
	challenge := base64.RawURLEncoding.EncodeToString(challengeBytes[:])
	id, err := uuid.NewRandom()
	if err != nil {
		return IssuedPluginSession{}, fmt.Errorf("journal: generate plugin session id: %w", err)
	}
	access, err := auth.NewPluginAccessToken()
	if err != nil {
		return IssuedPluginSession{}, err
	}
	refresh, err := auth.NewPluginRefreshToken()
	if err != nil {
		return IssuedPluginSession{}, err
	}
	var issued IssuedPluginSession
	err = withImmediateTx(ctx, p.db, func(ctx context.Context, conn *sql.Conn) error {
		var requestID, userID, deviceID, scope string
		err := conn.QueryRowContext(ctx, `UPDATE plugin_authorizations
			SET status = 'consumed', consumed_at_ms = ?
			WHERE code_hash = ? AND client_id = ? AND redirect_uri = ? AND (? = '' OR scope = ?) AND code_challenge = ?
			  AND status = 'approved' AND code_expires_at_ms > ?
			  AND EXISTS (SELECT 1 FROM users u JOIN plugin_devices d ON d.user_id = u.user_id
				WHERE u.user_id = plugin_authorizations.user_id AND d.device_id = plugin_authorizations.device_id
				AND u.status = 'active' AND u.email_verified_at_ms IS NOT NULL AND d.revoked_at_ms IS NULL)
			RETURNING request_id, user_id, device_id, scope`,
			req.NowMs, code.Hash(), req.ClientID, req.RedirectURI, req.Scope, req.Scope, challenge, req.NowMs,
		).Scan(&requestID, &userID, &deviceID, &scope)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrInvalidPluginCode
		}
		if err != nil {
			return fmt.Errorf("journal: consume plugin authorization code: %w", err)
		}
		if err := pluginAuthorizationWritten("consumption"); err != nil {
			return err
		}
		// The stored scope is what the session inherits, so it is validated
		// here rather than trusted: a row whose scope is no longer a
		// canonical subset of the fixed allowlist mints nothing, and the
		// rollback leaves the code exactly as unusable as it already was.
		if canonical, err := CanonicalPluginScope(scope); err != nil || canonical != scope {
			return ErrInvalidPluginCode
		}
		if err := requireSessionCapacity(ctx, conn, auth.UserID(userID), req.NowMs); err != nil {
			return err
		}
		issued.Session = PluginSession{ID: id.String(), UserID: auth.UserID(userID), DeviceID: deviceID,
			ClientID: req.ClientID, Scope: scope, CreatedAtMs: req.NowMs, ExpiresAtMs: pluginIdleDeadline(req.NowMs, req.NowMs)}
		issued.AccessToken = access
		issued.AccessExpiresAtMs = pluginAccessDeadline(req.NowMs, issued.Session.ExpiresAtMs, req.ClientID)
		issued.RefreshToken = refresh
		if _, err := conn.ExecContext(ctx, `INSERT INTO plugin_sessions
			(session_id, user_id, device_id, client_id, scope, created_at_ms, last_seen_at_ms, expires_at_ms, revoked_at_ms, revoke_reason)
			VALUES (?, ?, ?, ?, ?, ?, NULL, ?, NULL, NULL)`, issued.Session.ID, userID, deviceID, req.ClientID, scope,
			req.NowMs, issued.Session.ExpiresAtMs); err != nil {
			return fmt.Errorf("journal: create PKCE plugin session: %w", err)
		}
		if err := pluginAuthorizationWritten("session"); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO plugin_access_tokens
			(token_hash, user_id, session_id, created_at_ms, expires_at_ms)
			VALUES (?, ?, ?, ?, ?)`, string(access.Hash()), userID, issued.Session.ID, req.NowMs, issued.AccessExpiresAtMs); err != nil {
			return fmt.Errorf("journal: create PKCE plugin access digest: %w", err)
		}
		if err := pluginAuthorizationWritten("access"); err != nil {
			return err
		}
		if err := insertPluginRefreshDigest(ctx, conn, refresh, auth.UserID(userID), issued.Session.ID, req.NowMs); err != nil {
			return err
		}
		if err := pluginAuthorizationWritten("refresh"); err != nil {
			return err
		}
		if err := recordPluginAuthorizationEvent(ctx, conn, EventTypePluginTokenExchange, requestID,
			auth.UserID(userID), deviceID, "issued", req.NowMs); err != nil {
			return err
		}
		return pluginAuthorizationWritten("exchange_event")
	})
	if err != nil {
		return IssuedPluginSession{}, err
	}
	return issued, nil
}

// pluginAuthorizationFamily closes approved but unredeemed PKCE codes when
// Account credentials change. A pending request has no owner to revoke.
type pluginAuthorizationFamily struct{}

func (pluginAuthorizationFamily) family() CredentialFamily { return FamilyPluginAuthorization }

func (pluginAuthorizationFamily) revokeAll(ctx context.Context, conn *sql.Conn, userID auth.UserID, _ int64) error {
	if _, err := conn.ExecContext(ctx, `UPDATE plugin_authorizations SET status = 'revoked'
		WHERE user_id = ? AND status = 'approved'`, string(userID)); err != nil {
		return fmt.Errorf("journal: revoke plugin authorization codes: %w", err)
	}
	return nil
}
