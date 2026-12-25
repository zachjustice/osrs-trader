package journal

// registration.go is the journal half of the two address-claiming
// routes -- POST /api/auth/register and POST /api/auth/email/verification --
// each one call that turns a submitted address into whatever the current
// state of that address makes it, and commits all of it or none of it.
//
// It is a single named operation rather than a lookup the handler branches on
// because the branch IS the security property. "Is this address already
// registered?" is answerable only under the write lock -- between a SELECT and
// an INSERT, another registration can land -- and the answer must never reach
// the response, which is the same 202 Message for a new or an existing valid
// address. Keeping the decision inside the transaction
// means the handler never holds the answer in the first place, so there is
// nothing for it to leak.
//
// The three outcomes below are what the state of the address makes of an
// otherwise identical request, and two of them deliberately do not create
// anything:
//
//   - nobody holds the address: a pending, user-role Account, its password
//     credential, its first 24-hour verify_email action, and the
//     account.registered event, in one transaction.
//   - a PENDING Account holds it: its password, display name, role, status
//     and authoritative address stay as they are, and it gets a fresh
//     verification action that supersedes its older ones, plus the
//     account.verification_requested event. This is how somebody who lost the
//     first message finishes registering. A retry from the same browser binds
//     its password to the new link. One from any other browser might be a
//     stranger's, before or after the owner's, so from then on activation
//     needs a password chosen by whoever opens the mail.
//   - an active, deactivated, or disabled Account holds it: nothing is
//     written and nothing is sent. A stranger who guessed a registered
//     address gets an Account they cannot touch and a response identical to
//     everyone else's.
//
// A resend requires the signup browser or a pending session for that
// Account. An address alone cannot identify which signup to confirm.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/zachjustice/quality-flipping-algorithm/internal/accounts"
	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// EventTypeAccountRegistered, EventTypeAccountVerificationRequested and
// EventTypeAccountVerified are the allowlisted security_events.event_type
// values the address-claiming routes write: the "registration
// creation" and "verification request/redemption".
//
// EventTypeAccountVerified is written by ActivateVerifiedAccount (actions.go)
// rather than by anything in this file, because the redemption's mutation is
// where the transaction that activates the Account already is. It is declared
// here so the allowlist below stays one readable list.
const (
	EventTypeAccountRegistered            = "account.registered"
	EventTypeAccountVerificationRequested = "account.verification_requested"
	EventTypeAccountVerified              = "account.verified"
)

// registrationEventTypes is the closed set recordRegistrationEvent accepts,
// exactly as lifecycleEventTypes is for recordLifecycleEvent.
var registrationEventTypes = map[string]bool{
	EventTypeAccountRegistered:            true,
	EventTypeAccountVerificationRequested: true,
	EventTypeAccountVerified:              true,
}

// registrationSource is the allowlisted origin recorded in a registration
// event's metadata: which endpoint asked, never who or from where.
//
// It exists because the two events above are each written by more than one
// route -- POST /api/auth/register and POST /api/auth/email/verification both
// issue a verification -- and an audit trail that could not tell them apart
// would lose the one fact worth keeping. It is fixed vocabulary chosen by the
// caller in code, never text from a request.
type registrationSource string

const (
	// SourceRegistration is a first registration or a registration retry.
	SourceRegistration registrationSource = "registration"
	// SourceVerificationRequest is the standalone resend,
	// POST /api/auth/email/verification.
	SourceVerificationRequest registrationSource = "verification_request"
	// SourceVerification is the redemption, POST /api/auth/email/verify.
	SourceVerification registrationSource = "verification"
)

// registrationMetadata IS the allowlist for a registration event's
// security_events.metadata_json, exactly as lifecycleMetadata is for
// its own: a closed struct whose fields are filled
// from this package and the caller's fixed vocabulary, so it never holds raw
// request bodies, email, credentials, IPs, or cookies, by construction rather
// than by review. In particular it records no address:
// the subject_user_id column already identifies whose Account this was, and
// the address is reachable from there without copying it into an audit row.
type registrationMetadata struct {
	Source registrationSource `json:"source"`
	// Role and Status describe the Account state the event established: both
	// for a creation event, and Status alone for the redemption that turns a
	// pending Account active. They are omitted from a verification-request
	// event, which changed nothing about the Account.
	Role            string             `json:"role,omitempty"`
	Status          string             `json:"status,omitempty"`
	RevokedFamilies []CredentialFamily `json:"revoked_families,omitempty"`
}

// RegistrationOutcome is what one registration attempt actually did. A caller
// uses it for one decision only -- whether a verification message follows --
// and must not turn it into a distinguishable response: see this file's doc
// comment.
type RegistrationOutcome int

const (
	// RegistrationCreated means a new pending Account, its credential, its
	// first verification action, and the creation event were committed.
	RegistrationCreated RegistrationOutcome = iota + 1
	// RegistrationResent means an eligible pending Account already held the
	// address and was issued a fresh verification action; its credential and
	// identity did not change.
	RegistrationResent
	// RegistrationIgnored means the address is one no pending Account holds
	// -- an active, deactivated, or disabled Account's, or, for
	// RequestVerification, nobody's at all -- or that a resend came from
	// neither a signup browser nor a session of its pending Account.
	// Nothing was written.
	RegistrationIgnored
)

func (o RegistrationOutcome) String() string {
	switch o {
	case RegistrationCreated:
		return "created"
	case RegistrationResent:
		return "resent"
	case RegistrationIgnored:
		return "ignored"
	default:
		return "unknown"
	}
}

// Registration is everything a committed registration or verification-request
// attempt discloses to the process that made it -- which is deliberately only
// what composing the outgoing message needs.
//
// Verification and Address are set together, exactly on the two outcomes that
// issued an action, and are the only path a plaintext token takes out of this
// package (see IssuedAction). There is no Account id, no status, and no
// indication of which existing Account -- if any -- the submitted address
// belonged to: a handler cannot disclose a fact it was never given.
type Registration struct {
	Outcome RegistrationOutcome
	// Verification is the freshly issued verify_email action, present exactly
	// when Outcome is RegistrationCreated or RegistrationResent, and nil when
	// it is RegistrationIgnored.
	Verification *IssuedAction
	// Address is the display form of the address the verification must be
	// sent to: the AUTHORITATIVE address of the Account the action belongs
	// to, read back out of the same transaction rather than echoed from the
	// request, so a retry can only ever mail the address already on file.
	Address string
}

// ErrRegistrationIncomplete refuses a RegistrationWrite missing something it
// cannot invent. Like ErrActionMutationIncomplete it names a caller bug
// rather than a submitter's attempt: nothing a request can contain produces
// it, because accounts.ValidateRegistration refused those already.
var ErrRegistrationIncomplete = errors.New("journal: registration is missing a required value")

// Register commits one registration attempt: see this file's doc comment for
// the three outcomes and why the choice between them is made here rather than
// by the caller.
//
// write must have come from accounts.ValidatedRegistration.Prepare, which
// applied every shared policy and did the Argon2id work OUTSIDE this
// transaction: holding SQLite's write lock across a password hash would
// turn every concurrent registration's wait into a busy timeout.
//
// BEGIN IMMEDIATE (withImmediateTx) is what makes the address check
// trustworthy. The write lock is taken before `users` is read, so two
// concurrent registrations of the same new address cannot both observe an
// unclaimed address: the loser sees the winner's committed row and takes the
// pending-retry branch, which is the correct answer rather than a collision
// to report. The UNIQUE constraint on email_key stays the backstop behind
// that, so even a future writer reaching this table another way cannot
// produce two Accounts for one address.
func (a *Accounts) Register(ctx context.Context, write accounts.RegistrationWrite) (Registration, error) {
	if write.UserID == "" || write.Email.Key == "" || write.Email.Display == "" ||
		write.DisplayName == "" || write.Hash == "" {
		return Registration{}, ErrRegistrationIncomplete
	}
	if write.NowMS < 0 {
		return Registration{}, ErrActionTimeOutOfRange
	}

	var result Registration
	if err := withImmediateTx(ctx, a.db, func(ctx context.Context, conn *sql.Conn) error {
		var err error
		result, err = registerOnConn(ctx, conn, write)
		return err
	}); err != nil {
		return Registration{}, err
	}
	return result, nil
}

func registerOnConn(ctx context.Context, conn *sql.Conn, write accounts.RegistrationWrite) (Registration, error) {
	var existingID, existingEmail, existingStatus string
	err := conn.QueryRowContext(ctx,
		`SELECT user_id, email, status FROM users WHERE email_key = ?`, write.Email.Key,
	).Scan(&existingID, &existingEmail, &existingStatus)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return createAccount(ctx, conn, write)
	case err != nil:
		return Registration{}, fmt.Errorf("journal: look up registration address: %w", err)
	}

	if existingStatus != string(auth.StatusPending) {
		// Active, deactivated, and disabled all end here, having changed
		// nothing. They are one branch rather than three because the caller
		// must not be able to tell them apart, and the cheapest way to
		// guarantee that is to have nothing to tell apart.
		return Registration{Outcome: RegistrationIgnored}, nil
	}

	// Matching any earlier signup is enough: a different browser set the flag
	// when it arrived, and nothing clears it. A key lost to cleanup or
	// revocation costs its owner one password prompt.
	if _, err := conn.ExecContext(ctx, `UPDATE users SET activation_needs_password = 1
		WHERE user_id = ?1 AND NOT EXISTS (SELECT 1 FROM account_actions
			WHERE user_id = ?1 AND purpose = 'verify_email' AND resend_key = ?2)`,
		existingID, string(write.ResendKey)); err != nil {
		return Registration{}, fmt.Errorf("journal: compare signup browsers: %w", err)
	}
	return resendVerification(ctx, conn, auth.UserID(existingID),
		auth.NormalizedEmail{Display: existingEmail, Key: write.Email.Key},
		write.NowMS, SourceRegistration, signupBinding{hash: write.Hash, resendKey: write.ResendKey})
}

// signupBinding ties a verification link to the signup it confirms. An empty
// hash confirms the Account's stored password; an empty resendKey marks a
// resend, which never extends the browser's window.
type signupBinding struct {
	hash      auth.EncodedHash
	resendKey auth.ActionTokenHash
}

// VerificationRequester identifies the signup browser or the Principal
// whose current pending password can be confirmed.
type VerificationRequester struct {
	ResendKey auth.ActionTokenHash
	UserID    auth.UserID
}

func (a *Accounts) RequestVerification(ctx context.Context, emailKey string, requester VerificationRequester, nowMS int64) (Registration, error) {
	if strings.TrimSpace(emailKey) == "" {
		return Registration{}, ErrRegistrationIncomplete
	}
	if nowMS < 0 {
		return Registration{}, ErrActionTimeOutOfRange
	}

	var result Registration
	if err := withImmediateTx(ctx, a.db, func(ctx context.Context, conn *sql.Conn) error {
		var err error
		result, err = requestVerificationOnConn(ctx, conn, emailKey, requester, nowMS)
		return err
	}); err != nil {
		return Registration{}, err
	}
	return result, nil
}

func requestVerificationOnConn(ctx context.Context, conn *sql.Conn, emailKey string, requester VerificationRequester, nowMS int64) (Registration, error) {
	var existingID, existingEmail, existingStatus string
	err := conn.QueryRowContext(ctx,
		`SELECT user_id, email, status FROM users WHERE email_key = ?`, emailKey,
	).Scan(&existingID, &existingEmail, &existingStatus)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// Nobody holds this address. Unlike Register there is nothing to
		// create: a verification proves control of an address an Account
		// already claimed, and there is no Account.
		return Registration{Outcome: RegistrationIgnored}, nil
	case err != nil:
		return Registration{}, fmt.Errorf("journal: look up verification address: %w", err)
	}
	if existingStatus != string(auth.StatusPending) {
		// Active, deactivated, and disabled again end here having changed
		// nothing, and are indistinguishable from the absent address above --
		// including for an administrator, which reaches these branches with
		// no privilege of any kind.
		return Registration{Outcome: RegistrationIgnored}, nil
	}
	// Delivery failure, expiry and supersession disable the link, but the
	// original browser can still request a fresh one for its own password.
	// Account-wide revocation clears the resend key itself.
	var hash auth.EncodedHash
	// A matching Principal confirms the current pending password even
	// when the browser also carries a later signup attempt.
	if string(requester.UserID) != existingID {
		if requester.ResendKey == "" {
			return Registration{Outcome: RegistrationIgnored}, nil
		}
		// Use the browser's latest signup, breaking ties by insertion order.
		err = conn.QueryRowContext(ctx, `SELECT COALESCE(registration_hash, '') FROM account_actions
			WHERE user_id = ? AND purpose = 'verify_email' AND target_email_key = ?
			AND resend_key = ? AND consumed_at_ms IS NULL
			AND created_at_ms > ? AND created_at_ms <= ?
			ORDER BY created_at_ms DESC, rowid DESC LIMIT 1`,
			existingID, emailKey, string(requester.ResendKey),
			nowMS-accounts.SignupResendWindow.Milliseconds(), nowMS).Scan(&hash)
		if errors.Is(err, sql.ErrNoRows) {
			return Registration{Outcome: RegistrationIgnored}, nil
		}
		if err != nil {
			return Registration{}, fmt.Errorf("journal: find registration credential: %w", err)
		}
	}
	return resendVerification(ctx, conn, auth.UserID(existingID),
		auth.NormalizedEmail{Display: existingEmail, Key: emailKey}, nowMS, SourceVerificationRequest, signupBinding{hash: hash})
}

// resendVerification issues a fresh verification for an existing pending
// Account on the caller's open transaction, and is the one write both routes
// share. Nothing about the Account changes: the only rows are the new action
// -- which supersedes that Account's older verifications -- and the event
// recording which endpoint asked.
//
// target is the Account's STORED address, never one echoed from the request.
// They share a lookup key by definition, so the identity is the same; using
// the stored display form means no resend can re-case or re-spell the address
// a verification is mailed to.
func resendVerification(
	ctx context.Context,
	conn *sql.Conn,
	userID auth.UserID,
	target auth.NormalizedEmail,
	nowMS int64,
	source registrationSource,
	signup signupBinding,
) (Registration, error) {
	issued, err := issueVerification(ctx, conn, userID, target, nowMS, signup)
	if err != nil {
		return Registration{}, err
	}
	if err := recordRegistrationEvent(ctx, conn, EventTypeAccountVerificationRequested,
		userID, nowMS, registrationMetadata{Source: source},
	); err != nil {
		return Registration{}, err
	}
	return Registration{Outcome: RegistrationResent, Verification: &issued, Address: target.Display}, nil
}

// createAccount writes the rows a first registration produces, on the
// caller's open transaction.
//
// email_verified_at_ms is NULL and status is pending: a registration proves
// nothing about the address it names, which is the entire reason a
// verification action exists. role is `user` unconditionally -- there is no
// request field, and no combination of them, that could ask for `admin`.
// No code path in this build creates an administrator.
func createAccount(ctx context.Context, conn *sql.Conn, write accounts.RegistrationWrite) (Registration, error) {
	if _, err := conn.ExecContext(ctx, `INSERT INTO users
		(user_id, email, email_key, display_name, status, role,
		 email_verified_at_ms, created_at_ms, updated_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, NULL, ?, ?)`,
		string(write.UserID), write.Email.Display, write.Email.Key, write.DisplayName,
		string(auth.StatusPending), string(auth.RoleUser), write.NowMS, write.NowMS,
	); err != nil {
		// email_key's UNIQUE constraint is unreachable here under BEGIN
		// IMMEDIATE, which already serialized the address read above against
		// every other writer -- so it needs no branch of its own, and would
		// be reported as the storage fault it would be rather than folded
		// into a success. A caller must never be told a registration landed
		// when it did not.
		return Registration{}, &StorageError{Op: StorageOpCreateAccount}
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO password_credentials
		(user_id, password_hash, changed_at_ms) VALUES (?, ?, ?)`,
		string(write.UserID), string(write.Hash), write.NowMS,
	); err != nil {
		return Registration{}, &StorageError{Op: StorageOpStoreCredential}
	}
	issued, err := issueVerification(ctx, conn, write.UserID, write.Email, write.NowMS, signupBinding{resendKey: write.ResendKey})
	if err != nil {
		return Registration{}, err
	}
	if err := recordRegistrationEvent(ctx, conn, EventTypeAccountRegistered,
		write.UserID, write.NowMS, registrationMetadata{
			Source: SourceRegistration,
			Role:   string(auth.RoleUser),
			Status: string(auth.StatusPending),
		},
	); err != nil {
		return Registration{}, err
	}
	return Registration{
		Outcome:      RegistrationCreated,
		Verification: &issued,
		Address:      write.Email.Display,
	}, nil
}

// issueVerification mints one 24-hour verify_email action for userID on the
// caller's open transaction, superseding that Account's older live
// verifications.
//
// It goes through writeIssuedAction rather than AccountActions.Issue for the
// reason that seam exists (see its doc comment): Issue opens a transaction of
// its own, and a registration's Account, credential, and first verification
// must land together or not at all. The expiry and the target requirement
// still come from auth.ActionVerifyEmail's own policy, so this path cannot
// disagree with the standalone one about how long a link lives.
func issueVerification(
	ctx context.Context,
	conn *sql.Conn,
	userID auth.UserID,
	target auth.NormalizedEmail,
	nowMs int64,
	signup signupBinding,
) (IssuedAction, error) {
	actionID, err := uuid.NewRandom()
	if err != nil {
		return IssuedAction{}, fmt.Errorf("journal: generate action id: %w", err)
	}
	token, err := auth.NewActionToken()
	if err != nil {
		return IssuedAction{}, err
	}
	issued := IssuedAction{
		Action: Action{
			ID:          actionID.String(),
			UserID:      userID,
			Purpose:     auth.ActionVerifyEmail,
			Target:      &target,
			CreatedAtMs: nowMs,
			ExpiresAtMs: nowMs + auth.ActionVerifyEmail.Lifetime().Milliseconds(),
		},
		Token: token,
	}
	if err := writeIssuedAction(ctx, conn, issued); err != nil {
		return IssuedAction{}, err
	}
	if signup != (signupBinding{}) {
		if _, err := conn.ExecContext(ctx, `UPDATE account_actions SET registration_hash = NULLIF(?, ''), resend_key = NULLIF(?, '') WHERE action_id = ?`, string(signup.hash), string(signup.resendKey), issued.ID); err != nil {
			return IssuedAction{}, fmt.Errorf("journal: bind signup to verification: %w", err)
		}
	}
	return issued, nil
}

// recordRegistrationEvent appends one registration security event on the
// caller's open transaction.
//
// actor_user_id is the Account itself, not NULL: a registration is an
// anonymous HTTP request acting on the Account it is about. Naming the
// subject as its own actor is the honest reading of "whoever submitted this
// claimed to be this Account", and it keeps the column populated for the
// self-service events an operator reviewing the trail will compare it
// against.
//
// request_id stays NULL, exactly as every other event writer in this package
// leaves it: nothing in this build correlates a durable write with an HTTP
// request, and inventing a value would assert a correlation that does not
// exist.
func recordRegistrationEvent(
	ctx context.Context,
	conn *sql.Conn,
	eventType string,
	userID auth.UserID,
	nowMs int64,
	metadata registrationMetadata,
) error {
	if !registrationEventTypes[eventType] {
		return fmt.Errorf("%w: %q", ErrUnknownLifecycleEvent, eventType)
	}
	encoded, err := json.Marshal(metadata)
	if err != nil {
		return fmt.Errorf("journal: encode registration event metadata: %w", err)
	}
	eventID, err := uuid.NewRandom()
	if err != nil {
		return fmt.Errorf("journal: generate security event id: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO security_events
		(event_id, occurred_at_ms, actor_user_id, subject_user_id,
		 event_type, outcome, request_id, metadata_json)
		VALUES (?, ?, ?, ?, ?, ?, NULL, ?)`,
		eventID.String(), nowMs, string(userID), string(userID),
		eventType, OutcomeSuccess, string(encoded),
	); err != nil {
		return fmt.Errorf("journal: record registration security event: %w", err)
	}
	return nil
}
