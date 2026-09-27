package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// DeviceAuthorizations owns every query against device_authorizations: the
// device-authorization grant a Plugin polls with while an operator approves
// or denies it from a Browser (plans/userlogin/contracts/schema.md step 05,
// issue #87). This file, and plugin_credentials.go beside it, are the whole
// of that issue's scope: durable, transaction-safe storage with no HTTP
// route, OAuth library, or protocol behavior of its own.
//
// Like Sessions and AccountActions it is UNSCOPED: a grant names no Account
// at all until Approve resolves one, so there is nothing to bind a
// ForUser-style repository to in advance. It is additionally constructed
// with userCodeHashKey, the HMAC key auth.UserCode.Hash uses -- see that
// method's doc comment for why every call through one instance must use the
// same key, and this type's whole reason to hold it rather than accept one
// per call.
//
// Every method here that resolves an Account or a Linked device (Approve)
// takes that identity as an already-resolved argument. Deciding WHICH device
// a bare user code's request should attach to -- reusing a hint, minting a
// new device, refusing a foreign one -- is deliberately not this package's
// job; schema.md step 05 states plainly that "Browser approval resolves it
// against the authenticated user's devices before setting user_id/device_id",
// and issue #87 excludes that protocol behavior on purpose. This repository
// only ever writes the pair it is given.
type DeviceAuthorizations struct {
	db              *sql.DB
	userCodeHashKey []byte
}

// ErrNoUserCodeHashKey is DeviceAuthorizations' construction-time refusal of
// an empty key. An empty key is not "no keying"; it is a fixed, guessable
// one, which would make user_code_hash exactly the plain, offline-enumerable
// digest auth.UserCode.Hash exists to avoid -- see that method's doc
// comment.
var ErrNoUserCodeHashKey = errors.New("journal: device authorizations require a non-empty user-code hash key")

// DeviceAuthorizations returns a fresh repository over device_authorizations,
// keyed by userCodeHashKey.
//
// The key is COPIED, not retained. A caller that reuses its buffer for the
// next key, or zeroes it after construction to keep the secret out of its own
// memory, would otherwise silently change what this instance hashes with:
// Create would write user_code_hash under one key and Approve would look it
// up under another, stranding every pending grant as permanently
// unapprovable. Holding the key at all is what makes one instance's hashes
// comparable (see the type's doc comment), so owning the bytes is part of
// that same guarantee.
func (j *Journal) DeviceAuthorizations(userCodeHashKey []byte) (*DeviceAuthorizations, error) {
	if len(userCodeHashKey) == 0 {
		return nil, ErrNoUserCodeHashKey
	}
	key := make([]byte, len(userCodeHashKey))
	copy(key, userCodeHashKey)
	return &DeviceAuthorizations{db: j.db, userCodeHashKey: key}, nil
}

// GrantStatus is device_authorizations.status: the protocol state machine
// this table's CHECK constraint enforces.
type GrantStatus string

const (
	GrantPending  GrantStatus = "pending"
	GrantApproved GrantStatus = "approved"
	GrantDenied   GrantStatus = "denied"
	GrantConsumed GrantStatus = "consumed"
)

// Grant is the safe projection of one device_authorizations row: never a
// device code, a user code, or either of their digests.
type Grant struct {
	AuthorizationID   string
	ClientID          string
	DeviceName        string
	Scope             string
	RequestedDeviceID *string
	// UserID and DeviceID are empty until Approve resolves them; a Pending or
	// Denied grant never carries either.
	UserID              auth.UserID
	DeviceID            string
	Status              GrantStatus
	CreatedAtMs         int64
	ExpiresAtMs         int64
	PollIntervalSeconds int
	LastPolledAtMs      *int64
	ConsumedAtMs        *int64
	LibraryData         json.RawMessage
}

// IssuedGrant is what Create returns: the safe projection, plus the two
// PLAINTEXT credentials that exist nowhere else -- not logged, not stored,
// held only by the immediate caller that will hand DeviceCode to the polling
// Plugin and UserCode to the verification page it directs a person to.
type IssuedGrant struct {
	Grant
	DeviceCode auth.DeviceCode
	UserCode   auth.UserCode
}

// NewGrant is one request to create a device-authorization grant. Every
// timing and protocol decision -- how long a grant lives, how often a
// Plugin may poll -- is the CALLER's; this package stores what it is given
// and invents no policy of its own, matching issue #87's "no protocol
// behavior" scope.
type NewGrant struct {
	ClientID   string
	DeviceName string
	Scope      string
	// RequestedDeviceID is copied verbatim and never validated or joined
	// against plugin_devices here -- see deviceSchema's doc comment: it is an
	// untrusted hint the LATER approval feature resolves, not an identity
	// this package may assume exists.
	RequestedDeviceID   *string
	PollIntervalSeconds int
	// LibraryData has no approved fields in this storage-only step. It is
	// accepted only as an empty object and stored canonically as "{}"; a
	// later library adapter must add its reviewed, non-secret fields through
	// an explicit migration before this type can carry them.
	LibraryData json.RawMessage
	NowMs       int64
	ExpiresAtMs int64
}

var (
	ErrGrantClientIDRequired     = errors.New("journal: device authorization requires a client id")
	ErrGrantDeviceNameRequired   = errors.New("journal: device authorization requires a device name")
	ErrGrantScopeRequired        = errors.New("journal: device authorization requires a scope")
	ErrGrantPollIntervalInvalid  = errors.New("journal: device authorization poll interval must be positive")
	ErrGrantTimeOutOfRange       = errors.New("journal: device authorization time must be a non-negative unix millisecond value")
	ErrGrantExpiryBeforeCreation = errors.New("journal: device authorization must not expire before it is created")
	ErrGrantLibraryDataInvalid   = errors.New("journal: device authorization library data must be an approved empty JSON object")
	ErrGrantDeviceRequired       = errors.New("journal: approving a device authorization requires a resolved device id")
)

// ErrGrantCodeCollision is Create's refusal after maxGrantCreateAttempts
// independent draws each collided with an existing unique digest. At 256
// bits of device-code entropy this is not expected to happen from chance;
// it exists as a bound so a broken entropy source fails loudly and finitely
// rather than looping forever.
var ErrGrantCodeCollision = errors.New("journal: could not mint a unique device authorization after repeated attempts")

// maxGrantCreateAttempts bounds Create's retry loop -- see ErrGrantCodeCollision.
const maxGrantCreateAttempts = 5

// Create mints one device-authorization grant: a fresh device code and user
// code, their digests persisted, the plaintexts returned exactly once.
//
// Unlike the 256-bit device code, the user code is deliberately short (see
// auth.UserCode's doc comment), so a retry loop -- rather than a single
// attempt -- is what keeps a rare digest collision between two
// simultaneously live grants from failing a legitimate request outright.
func (d *DeviceAuthorizations) Create(ctx context.Context, req NewGrant) (IssuedGrant, error) {
	if strings.TrimSpace(req.ClientID) == "" {
		return IssuedGrant{}, ErrGrantClientIDRequired
	}
	if strings.TrimSpace(req.DeviceName) == "" {
		return IssuedGrant{}, ErrGrantDeviceNameRequired
	}
	if strings.TrimSpace(req.Scope) == "" {
		return IssuedGrant{}, ErrGrantScopeRequired
	}
	if req.PollIntervalSeconds <= 0 {
		return IssuedGrant{}, ErrGrantPollIntervalInvalid
	}
	if req.NowMs < 0 {
		return IssuedGrant{}, ErrGrantTimeOutOfRange
	}
	if req.ExpiresAtMs < req.NowMs {
		return IssuedGrant{}, ErrGrantExpiryBeforeCreation
	}
	library, err := normalizeEmptyLibraryData(req.LibraryData)
	if err != nil {
		return IssuedGrant{}, ErrGrantLibraryDataInvalid
	}

	for attempt := 0; attempt < maxGrantCreateAttempts; attempt++ {
		authorizationID, err := uuid.NewRandom()
		if err != nil {
			return IssuedGrant{}, fmt.Errorf("journal: generate device authorization id: %w", err)
		}
		deviceCode, err := auth.NewDeviceCode()
		if err != nil {
			return IssuedGrant{}, err
		}
		userCode, err := auth.NewUserCode()
		if err != nil {
			return IssuedGrant{}, err
		}

		grant := Grant{
			AuthorizationID:     authorizationID.String(),
			ClientID:            req.ClientID,
			DeviceName:          req.DeviceName,
			Scope:               req.Scope,
			RequestedDeviceID:   req.RequestedDeviceID,
			Status:              GrantPending,
			CreatedAtMs:         req.NowMs,
			ExpiresAtMs:         req.ExpiresAtMs,
			PollIntervalSeconds: req.PollIntervalSeconds,
			LibraryData:         library,
		}

		err = withImmediateTx(ctx, d.db, func(ctx context.Context, conn *sql.Conn) error {
			_, err := conn.ExecContext(ctx, `INSERT INTO device_authorizations
				(authorization_id, device_code_hash, user_code_hash, client_id, device_name, scope,
				 requested_device_id, user_id, device_id, status, created_at_ms, expires_at_ms,
				 poll_interval_seconds, last_polled_at_ms, consumed_at_ms, library_data_json)
				VALUES (?, ?, ?, ?, ?, ?, ?, NULL, NULL, ?, ?, ?, ?, NULL, NULL, ?)`,
				grant.AuthorizationID, string(deviceCode.Hash()), string(userCode.Hash(d.userCodeHashKey)),
				grant.ClientID, grant.DeviceName, grant.Scope, grant.RequestedDeviceID,
				string(grant.Status), grant.CreatedAtMs, grant.ExpiresAtMs, grant.PollIntervalSeconds,
				string(grant.LibraryData),
			)
			return err
		})
		if err == nil {
			return IssuedGrant{Grant: grant, DeviceCode: deviceCode, UserCode: userCode}, nil
		}
		if constraintViolationIs(err, sqliteConstraintUnique) {
			continue
		}
		return IssuedGrant{}, fmt.Errorf("journal: insert device authorization: %w", err)
	}
	return IssuedGrant{}, ErrGrantCodeCollision
}

// normalizeEmptyLibraryData reserves library_data_json without making it an
// escape hatch for credentials. Step 05 has no reviewed library fields, so
// the only legal persisted representation is {}. Keeping that decision in
// the repository means a future protocol adapter cannot accidentally write
// a bearer credential into a convenient generic JSON column.
func normalizeEmptyLibraryData(data json.RawMessage) (json.RawMessage, error) {
	if len(data) == 0 {
		return json.RawMessage("{}"), nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil || object == nil || len(object) != 0 {
		return nil, errors.New("not an approved empty object")
	}
	return json.RawMessage("{}"), nil
}

// ErrGrantNotDecidable is Approve's and Deny's refusal when presented does
// not name exactly one grant that is still pending and unexpired: a
// malformed code, an unknown one, one already approved or denied, and an
// expired one all collapse into this single result, so a caller cannot use
// the difference to probe another operator's pending grants.
var ErrGrantNotDecidable = errors.New("journal: no pending, unexpired device authorization matches that user code")

// ErrNoSuchDevice reports an approval whose already-resolved Account/device
// pair is not a Linked device in this journal. It names a caller error: this
// repository never interprets requested_device_id as authority.
var ErrNoSuchDevice = errors.New("journal: no such linked device")

// ApproveGrant is one request to approve a pending grant. UserID and
// DeviceID are the identity the caller has ALREADY resolved (see this file's
// doc comment); Approve writes exactly that pair and nothing it derives
// itself.
type ApproveGrant struct {
	PresentedUserCode string
	UserID            auth.UserID
	DeviceID          string
	NowMs             int64
}

// Approve transitions exactly one pending, unexpired grant to approved,
// attaching the caller-resolved (UserID, DeviceID) pair. Two concurrent
// callers presenting the same user code race on the single UPDATE below;
// SQLite's writer serializes them, so exactly one succeeds and the other
// sees zero rows matched (ErrGrantNotDecidable) rather than both attaching
// an owner.
func (d *DeviceAuthorizations) Approve(ctx context.Context, req ApproveGrant) (Grant, error) {
	if strings.TrimSpace(string(req.UserID)) == "" {
		return Grant{}, ErrNoOwner
	}
	if strings.TrimSpace(req.DeviceID) == "" {
		return Grant{}, ErrGrantDeviceRequired
	}
	if req.NowMs < 0 {
		return Grant{}, ErrGrantTimeOutOfRange
	}
	userID, deviceID := req.UserID, req.DeviceID
	return d.decide(ctx, req.PresentedUserCode, req.NowMs, GrantApproved, &userID, &deviceID)
}

// DenyGrant is one request to deny a pending grant. Denial resolves no
// identity: user_id and device_id stay NULL, exactly as they were when the
// grant was created.
type DenyGrant struct {
	PresentedUserCode string
	NowMs             int64
}

// Deny transitions exactly one pending, unexpired grant to denied, under the
// same single-UPDATE race resolution as Approve.
func (d *DeviceAuthorizations) Deny(ctx context.Context, req DenyGrant) (Grant, error) {
	if req.NowMs < 0 {
		return Grant{}, ErrGrantTimeOutOfRange
	}
	return d.decide(ctx, req.PresentedUserCode, req.NowMs, GrantDenied, nil, nil)
}

// decide is Approve's and Deny's shared transaction body.
func (d *DeviceAuthorizations) decide(
	ctx context.Context, presented string, nowMs int64, status GrantStatus, userID *auth.UserID, deviceID *string,
) (Grant, error) {
	code, err := auth.ParseUserCode(presented)
	if err != nil {
		return Grant{}, ErrGrantNotDecidable
	}
	hash := string(code.Hash(d.userCodeHashKey))

	var grant Grant
	err = withImmediateTx(ctx, d.db, func(ctx context.Context, conn *sql.Conn) error {
		var uid, did any
		if userID != nil {
			uid = string(*userID)
		}
		if deviceID != nil {
			did = *deviceID
		}
		var authorizationID, clientID, deviceName, scope, libraryData string
		var requestedDeviceID sql.NullString
		var createdAtMs, expiresAtMs int64
		var pollIntervalSeconds int
		err := conn.QueryRowContext(ctx, `UPDATE device_authorizations
			SET status = ?, user_id = ?, device_id = ?
			WHERE user_code_hash = ? AND status = 'pending' AND expires_at_ms > ?
			RETURNING authorization_id, client_id, device_name, scope, requested_device_id,
				created_at_ms, expires_at_ms, poll_interval_seconds, library_data_json`,
			string(status), uid, did, hash, nowMs,
		).Scan(&authorizationID, &clientID, &deviceName, &scope, &requestedDeviceID,
			&createdAtMs, &expiresAtMs, &pollIntervalSeconds, &libraryData)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrGrantNotDecidable
		}
		if err != nil {
			if constraintViolationIs(err, sqliteConstraintForeignKey) {
				return fmt.Errorf("%w: %s/%s", ErrNoSuchDevice, stringOrEmpty(userID), stringPtrOrEmpty(deviceID))
			}
			return fmt.Errorf("journal: decide device authorization: %w", err)
		}
		grant = Grant{
			AuthorizationID:     authorizationID,
			ClientID:            clientID,
			DeviceName:          deviceName,
			Scope:               scope,
			Status:              status,
			CreatedAtMs:         createdAtMs,
			ExpiresAtMs:         expiresAtMs,
			PollIntervalSeconds: pollIntervalSeconds,
			LibraryData:         json.RawMessage(libraryData),
		}
		if requestedDeviceID.Valid {
			v := requestedDeviceID.String
			grant.RequestedDeviceID = &v
		}
		if userID != nil {
			grant.UserID = *userID
		}
		if deviceID != nil {
			grant.DeviceID = *deviceID
		}
		return nil
	})
	if err != nil {
		return Grant{}, err
	}
	return grant, nil
}

func stringOrEmpty(id *auth.UserID) string {
	if id == nil {
		return ""
	}
	return string(*id)
}

func stringPtrOrEmpty(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// ErrGrantNotConsumable is Consume's refusal when presented does not name a
// LIVE, approved, unexpired grant that has not already been consumed: a
// malformed code, an unknown one, one still pending or denied, an expired
// one, one already consumed, one whose Account is no longer active, and one
// whose Linked device has been revoked all collapse into this single result.
//
// The last two matter because approval and exchange are separate moments. A
// grant approved while both were live can be presented afterwards, and
// without the liveness test a disabled Account or a revoked device would
// still mint a fresh Plugin credential family -- re-establishing exactly the
// access the disable or revoke was meant to end. The predicate is the one
// refresh rotation already uses (plugin_credentials.go's Rotate), so a
// credential family cannot be created through a door that rotation would
// have closed.
var ErrGrantNotConsumable = errors.New("journal: no approved, unexpired device authorization matches that device code")

// Consume transitions exactly one approved, unexpired grant to consumed,
// returning the (UserID, DeviceID, Scope) it authorizes. It is the STANDALONE
// form; plugin_credentials.go's Exchange calls consumeApprovedGrant directly
// on its own connection so that consuming the grant and creating the Plugin
// session it authorizes commit or roll back together.
func (d *DeviceAuthorizations) Consume(ctx context.Context, presentedDeviceCode string, nowMs int64) (Grant, error) {
	if nowMs < 0 {
		return Grant{}, ErrGrantTimeOutOfRange
	}
	var grant Grant
	err := withImmediateTx(ctx, d.db, func(ctx context.Context, conn *sql.Conn) error {
		g, err := consumeApprovedGrant(ctx, conn, presentedDeviceCode, nowMs)
		if err != nil {
			return err
		}
		grant = g
		return nil
	})
	if err != nil {
		return Grant{}, err
	}
	return grant, nil
}

// consumeApprovedGrant is Consume's transaction body, on a connection the
// CALLER has already opened a transaction on -- see Consume's doc comment.
func consumeApprovedGrant(ctx context.Context, conn *sql.Conn, presentedDeviceCode string, nowMs int64) (Grant, error) {
	code, err := auth.ParseDeviceCode(presentedDeviceCode)
	if err != nil {
		return Grant{}, ErrGrantNotConsumable
	}
	hash := string(code.Hash())

	var (
		authorizationID, clientID, deviceName, scope, userID, deviceID, libraryData string
		requestedDeviceID                                                           sql.NullString
		createdAtMs, expiresAtMs                                                    int64
		pollIntervalSeconds                                                         int
	)
	err = conn.QueryRowContext(ctx, `UPDATE device_authorizations
		SET status = 'consumed', consumed_at_ms = ?
		WHERE device_code_hash = ? AND status = 'approved' AND expires_at_ms > ?
		  AND EXISTS (
			SELECT 1 FROM plugin_devices d
			JOIN users u ON u.user_id = d.user_id
			WHERE d.user_id = device_authorizations.user_id
			  AND d.device_id = device_authorizations.device_id
			  AND d.revoked_at_ms IS NULL AND u.status = 'active'
		  )
		RETURNING authorization_id, client_id, device_name, scope, requested_device_id,
			user_id, device_id, created_at_ms, expires_at_ms, poll_interval_seconds, library_data_json`,
		nowMs, hash, nowMs,
	).Scan(&authorizationID, &clientID, &deviceName, &scope, &requestedDeviceID,
		&userID, &deviceID, &createdAtMs, &expiresAtMs, &pollIntervalSeconds, &libraryData)
	if errors.Is(err, sql.ErrNoRows) {
		return Grant{}, ErrGrantNotConsumable
	}
	if err != nil {
		return Grant{}, fmt.Errorf("journal: consume device authorization: %w", err)
	}

	grant := Grant{
		AuthorizationID:     authorizationID,
		ClientID:            clientID,
		DeviceName:          deviceName,
		Scope:               scope,
		UserID:              auth.UserID(userID),
		DeviceID:            deviceID,
		Status:              GrantConsumed,
		CreatedAtMs:         createdAtMs,
		ExpiresAtMs:         expiresAtMs,
		ConsumedAtMs:        &nowMs,
		PollIntervalSeconds: pollIntervalSeconds,
		LibraryData:         json.RawMessage(libraryData),
	}
	if requestedDeviceID.Valid {
		v := requestedDeviceID.String
		grant.RequestedDeviceID = &v
	}
	return grant, nil
}

// deviceAuthorizationFamily is device_authorizations' entry in revocation.go's
// credential-family registry. It sits here rather than in revocation.go
// because this file owns every statement against the table, and the
// registry's whole point is that a family's SQL stays with its table while
// lifecycle code names neither.
//
// An approved grant is the one Plugin credential a lifecycle change would
// otherwise miss. Revoking the Account's sessions and refresh lineages ends
// every family that EXISTS, but an approved-and-unexchanged grant is a
// bearer credential holding the right to mint a brand new one -- and it
// survives a password reset untouched, because the Account stays active and
// the linked device stays unrevoked, so consumeApprovedGrant's liveness test
// still passes. Somebody holding that device code after a reset could
// exchange it into a fresh session, which is exactly the access the reset
// was meant to end.
//
// The terminal status is 'denied' because that is what this state machine
// already spells "approved once, never consumable now"; the table carries no
// revoked_at_ms, and inventing one would be a schema change this issue's
// storage-only scope excludes. consumeApprovedGrant refuses it for free, by
// the `status = 'approved'` predicate it already had.
//
// Only approved grants are in scope, and the owner predicate is what makes
// that precise rather than a choice: a pending grant has no user_id at all
// (the schema's CHECK ties user_id and device_id together, both NULL until
// Browser approval resolves them), so `WHERE user_id = ?` cannot reach one.
// A grant nobody has approved yet is not an access path this Account
// established.
type deviceAuthorizationFamily struct{}

func (deviceAuthorizationFamily) family() CredentialFamily { return FamilyDeviceAuthorization }

func (deviceAuthorizationFamily) revokeAll(ctx context.Context, conn *sql.Conn, userID auth.UserID, nowMs int64) error {
	if _, err := conn.ExecContext(ctx, `UPDATE device_authorizations
		SET status = 'denied'
		WHERE user_id = ? AND status = 'approved'`, string(userID)); err != nil {
		return fmt.Errorf("journal: revoke approved device authorizations: %w", err)
	}
	return nil
}
