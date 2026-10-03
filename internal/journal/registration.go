package journal

// registration.go is the journal half of issue #77's two address-claiming
// routes -- POST /api/auth/register and POST /api/auth/email/verification --
// each one call that turns a submitted address into whatever the current
// state of that address makes it, and commits all of it or none of it.
//
// It is a single named operation rather than a lookup the handler branches on
// because the branch IS the security property. "Is this address already
// registered?" is answerable only under the write lock -- between a SELECT and
// an INSERT, another registration can land -- and the answer must never reach
// the response (api.md step 04: registration returns "202 Message, same for a
// new or existing valid address"). Keeping the decision inside the transaction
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
//   - a PENDING Account holds it: nothing about that Account changes -- not
//     its password, display name, role, status, or authoritative address --
//     and it gets a fresh verification action that supersedes its older ones,
//     plus the account.verification_requested event. This is how somebody who
//     lost the first message finishes registering, and it is the one branch
//     that hands a prepared registration's minted id and hash to nothing at
//     all.
//   - an active, deactivated, or disabled Account holds it: nothing is
//     written and nothing is sent. A stranger who guessed a registered
//     address gets an Account they cannot touch and a response identical to
//     everyone else's.
//
// RequestVerification is the standalone resend, and is deliberately the SAME
// two latter outcomes reached the same way: somebody who never received the
// first message, or whose link expired, submits only an address, and a
// pending Account holding it is issued a fresh action while every other state
// of that address -- including one nobody holds at all -- writes nothing. It
// has no creating branch, because an address nobody registered is not a
// registration.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/zachjustice/osrs-trader/internal/accounts"
	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/preferences"
)

// EventTypeAccountRegistered, EventTypeAccountVerificationRequested and
// EventTypeAccountVerified are the allowlisted security_events.event_type
// values the address-claiming routes write: issue #5's "registration
// creation" and "verification request/redemption".
//
// They are NOT LifecycleEventTypes and do not go through
// recordLifecycleEvent: that writer is for the transitions that close every
// existing credential, and records which families they closed (see
// revocation.go). None of these closes anything -- they create an Account,
// re-send a verification to one that already exists, or activate one whose
// bearer proved control of its address -- so they record their own event with
// their own metadata rather than claiming an empty revocation.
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
// route once issue #77 is complete -- POST /api/auth/register and
// POST /api/auth/email/verification both issue a verification -- and an audit
// trail that could not tell them apart would lose the one fact worth keeping.
// It is fixed vocabulary chosen by the caller in code, never text from a
// request.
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
// security_events.metadata_json, exactly as bootstrapMetadata and
// lifecycleMetadata are for theirs: a closed struct whose fields are filled
// from this package and the caller's fixed vocabulary, so "never raw request
// bodies, email, credentials, IPs, or cookies" (schema.md step 01) holds by
// construction rather than by review. In particular it records no address:
// the subject_user_id column already identifies whose Account this was, and
// the address is reachable from there without copying it into an audit row.
type registrationMetadata struct {
	Source registrationSource `json:"source"`
	// Role and Status describe the Account state the event established: both
	// for a creation event, and Status alone for the redemption that turns a
	// pending Account active. They are omitted from a verification-request
	// event, which changed nothing about the Account.
	Role   string `json:"role,omitempty"`
	Status string `json:"status,omitempty"`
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
	// address and was issued a fresh verification action; nothing about that
	// Account changed.
	RegistrationResent
	// RegistrationIgnored means the address is one no pending Account holds
	// -- an active, deactivated, or disabled Account's, or, for
	// RequestVerification, nobody's at all. Nothing was written.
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
// transaction -- the same division BootstrapWrite exists for, and for the
// same reason: holding SQLite's write lock across a password hash would turn
// every concurrent registration's wait into a busy timeout.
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
		result, err = registerOnConn(ctx, conn, write, a.prefTemplate)
		return err
	}); err != nil {
		return Registration{}, err
	}
	return result, nil
}

func registerOnConn(ctx context.Context, conn *sql.Conn, write accounts.RegistrationWrite, template preferences.Preferences) (Registration, error) {
	var existingID, existingEmail, existingStatus string
	err := conn.QueryRowContext(ctx,
		`SELECT user_id, email, status FROM users WHERE email_key = ?`, write.Email.Key,
	).Scan(&existingID, &existingEmail, &existingStatus)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return createAccount(ctx, conn, write, template)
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

	// A pending Account keeps everything it already has: the prepared hash,
	// display name, and minted id are all discarded here, because somebody
	// who does not control the mailbox must not be able to change the
	// credential of an Account that address belongs to.
	return resendVerification(ctx, conn, auth.UserID(existingID),
		auth.NormalizedEmail{Display: existingEmail, Key: write.Email.Key},
		write.NowMS, SourceRegistration)
}

// RequestVerification commits one standalone resend for emailKey -- issue
// #77's POST /api/auth/email/verification -- and is the two non-creating
// outcomes of Register, reached for the same reason and through the same
// write.
//
// emailKey is auth.NormalizedEmail.Key: the caller has already applied the
// shared address policy, and passing the lookup key alone makes it impossible
// for a submitted display spelling to reach storage. Nothing about the
// Account is read back out except the authoritative address the message must
// go to.
//
// Like Register it decides inside the transaction, and for the same reason:
// "is this address one a pending Account holds?" is exactly the question the
// response must not answer, so the caller is told only whether a message
// follows. An address nobody holds and an address an active, deactivated, or
// disabled Account holds are one branch, not four.
//
// BEGIN IMMEDIATE is what keeps that answer from being stale. Taking the
// write lock before `users` is read means a registration committing
// concurrently is either wholly visible here -- in which case this request
// resends for it -- or wholly absent, never half-created.
func (a *Accounts) RequestVerification(ctx context.Context, emailKey string, nowMS int64) (Registration, error) {
	if strings.TrimSpace(emailKey) == "" {
		return Registration{}, ErrRegistrationIncomplete
	}
	if nowMS < 0 {
		return Registration{}, ErrActionTimeOutOfRange
	}

	var result Registration
	if err := withImmediateTx(ctx, a.db, func(ctx context.Context, conn *sql.Conn) error {
		var err error
		result, err = requestVerificationOnConn(ctx, conn, emailKey, nowMS)
		return err
	}); err != nil {
		return Registration{}, err
	}
	return result, nil
}

func requestVerificationOnConn(ctx context.Context, conn *sql.Conn, emailKey string, nowMS int64) (Registration, error) {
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
		// including for the administrator `flip accounts bootstrap` created,
		// which reaches these branches with no privilege of any kind.
		return Registration{Outcome: RegistrationIgnored}, nil
	}
	return resendVerification(ctx, conn, auth.UserID(existingID),
		auth.NormalizedEmail{Display: existingEmail, Key: emailKey}, nowMS, SourceVerificationRequest)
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
) (Registration, error) {
	issued, err := issueVerification(ctx, conn, userID, target, nowMS)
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
// request field, and no combination of them, that could ask for `admin`; the
// one administrator this journal has is created by `flip accounts bootstrap`
// (see Bootstrap) and by nothing else.
func createAccount(ctx context.Context, conn *sql.Conn, write accounts.RegistrationWrite, template preferences.Preferences) (Registration, error) {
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
	if err := insertPreferences(ctx, conn, write.UserID, template, write.NowMS); err != nil {
		return Registration{}, &StorageError{Op: StorageOpCreatePreferences}
	}
	issued, err := issueVerification(ctx, conn, write.UserID, write.Email, write.NowMS)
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
	return issued, nil
}

// recordRegistrationEvent appends one registration security event on the
// caller's open transaction.
//
// actor_user_id is the Account itself, not NULL: unlike `flip accounts
// bootstrap`, whose actor is a local operator running a CLI rather than an
// authenticated principal, a registration is an anonymous HTTP request acting
// on the Account it is about. Naming the subject as its own actor is the
// honest reading of "whoever submitted this claimed to be this Account", and
// it keeps the column populated for the self-service events an operator
// reviewing the trail will compare it against.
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
