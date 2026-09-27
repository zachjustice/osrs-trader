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

// Credential-family revocation: the hook every Account lifecycle change
// hangs its "and close everything the old credential opened" on.
//
// A password reset, a password change and a confirmed email change all share
// one requirement (issue #5): the moment the credential or identity moves,
// every access path established under the old one must stop working -- in
// the SAME transaction, so there is no instant at which the new password is
// live and an old session still is. Getting that wrong is not a failing
// test, it is a silent hole: a revoker that "succeeds" without killing
// every session, or a rollback that commits one side, looks exactly like
// success.
//
// Two things make that hard to get wrong here. The families are a REGISTRY
// rather than a list of calls each lifecycle handler remembers to make, so
// adding a credential family changes the lifecycle code not at all -- it
// never names, imports, or knows about an individual family. Browser
// sessions, Plugin refresh lineages, approved device authorizations, and
// approved PKCE codes are all registered below. Every
// revoker writes on a *sql.Conn the caller already has a transaction open
// on, so partial revocation is not representable: either the whole change
// commits or none of it does.

// CredentialFamily names one kind of long-lived credential an Account holds
// -- a set of tokens that one act of revocation ends together.
//
// The vocabulary is deliberately narrow: each durable access path receives
// one constant here, and the registry below is the complete list a lifecycle
// change must end.
type CredentialFamily string

const (
	// FamilyBrowserSession is every durable cookie-backed Browser session.
	FamilyBrowserSession CredentialFamily = "browser_session"
	// FamilyPluginRefresh is every refresh-token lineage rooted at a Plugin
	// session. Access tokens share the session tombstone as their revocation.
	FamilyPluginRefresh CredentialFamily = "plugin_refresh"
	// FamilyDeviceAuthorization is every approved-but-unexchanged
	// device-authorization grant. It is a family in its own right because an
	// approved grant is a bearer credential that has not become a session
	// YET: revoking the sessions an Account holds does not touch the grant
	// still waiting to mint a fresh one.
	FamilyDeviceAuthorization CredentialFamily = "device_authorization"
	FamilyPluginAuthorization CredentialFamily = "plugin_authorization"
)

// credentialFamilyRevoker ends every live credential of ONE family for one
// Account.
//
// Its methods are unexported, which makes the set closed to internal/journal
// exactly as ActionMutation is, and for the same two reasons. A revoker
// writes SQL against a personal table, and the whole owned-journal cutover
// rests on that SQL living here; and revokeAll receives a connection whose
// transaction somebody else opened, which is authority no package outside
// this one should be able to obtain by declaring a type.
//
// That is not a limit on who may ADD a family -- its storage stays in this
// package beside plugin_credentials.go and sessions.go, and registering it
// costs one line in credentialFamilyRevokers. It is a limit on who may hold
// a live journal transaction.
type credentialFamilyRevoker interface {
	// family is the vocabulary entry this revoker ends, used for the
	// security event's metadata and for the duplicate check in the registry
	// test. It is a constant, never derived from data.
	family() CredentialFamily
	// revokeAll tombstones every one of userID's live credentials in this
	// family as of nowMs, on a connection the CALLER has already opened a
	// transaction on. It must not begin, commit, or roll back anything: the
	// surrounding transaction is what makes it atomic with the credential
	// change that triggered it.
	//
	// It is idempotent. A lifecycle change may run against an Account that
	// has no credential of this family at all, and that is a success with
	// nothing to do, not an error.
	revokeAll(ctx context.Context, conn *sql.Conn, userID auth.UserID, nowMs int64) error
}

// credentialFamilyRevokers IS the registry: every credential family a
// lifecycle change closes, in the order it closes them.
//
// A plain ordered slice rather than init()-time self-registration, because
// the security property here is "no family is missing", and a list you can
// read is the only form of that a reviewer can check. A future Plugin family
// declares its type beside its own table's SQL and adds one entry here.
//
// It is a package-level variable so the atomicity tests can substitute a
// failing revoker for it; a test that does must not call t.Parallel and must
// restore it with t.Cleanup, the same rule actionStageHook carries.
var credentialFamilyRevokers = []credentialFamilyRevoker{
	browserSessionFamily{},
	pluginRefreshFamily{},
	deviceAuthorizationFamily{},
	pluginAuthorizationFamily{},
}

// revokeAccountAccess ends every access path userID established before
// nowMs: every registered credential family, and -- separately, because an
// action is a single-use credential rather than a family -- every one of
// the Account's outstanding actions, of EVERY purpose.
//
// "Every purpose" is the point of doing this here rather than in each
// lifecycle handler. The action that authorized this change is already
// consumed and therefore untouched by this sweep; what the sweep is for is
// the OTHER live links -- a pending email-change confirmation, a
// simultaneously requested password reset -- which were issued to whoever
// controlled the Account before the credential moved and must not outlive
// it.
//
// It returns the families it closed, in registry order, for the security
// event's allowlisted metadata.
//
// The empty-owner refusal is not defensive noise. Every revoker's predicate
// is `WHERE user_id = ?`, so an empty owner is a statement that matches
// nothing -- which is indistinguishable, to a caller checking only the
// error, from having revoked everything.
//
// This and recordLifecycleEvent are the seam a lifecycle change authorized
// by something OTHER than a token uses: the Browser-session password change
// of issue #76 proves a current password rather than redeeming one, so it
// will open its own transaction in this package and call these two directly
// rather than going through RevokingEveryCredential.
func revokeAccountAccess(ctx context.Context, conn *sql.Conn, userID auth.UserID, nowMs int64) ([]CredentialFamily, error) {
	if strings.TrimSpace(string(userID)) == "" {
		return nil, ErrNoOwner
	}
	revoked := make([]CredentialFamily, 0, len(credentialFamilyRevokers))
	for _, revoker := range credentialFamilyRevokers {
		if err := revoker.revokeAll(ctx, conn, userID, nowMs); err != nil {
			return nil, err
		}
		revoked = append(revoked, revoker.family())
	}
	if err := expireLiveActions(ctx, conn, userID, nil, nowMs); err != nil {
		return nil, err
	}
	return revoked, nil
}

// -- the security event a revoking change records ---------------------------

// LifecycleEventType is the allowlisted security_events.event_type for an
// Account lifecycle change that closes every existing credential. It is
// fixed vocabulary, never caller-supplied text, and the three values are
// exactly the three transitions issue #5 defines as revoking ones: the
// password reset (#78), the password change (#76), and the confirmed email
// change (#75).
//
// The Browser-session password change (#76) redeems no action, but uses the
// same event writer inside its own journal-owned transaction, so its event is
// declared alongside the two redemption events rather than using an ad-hoc
// audit path.
//
// Email verification is deliberately absent for a different reason.
// Activating a pending Account (#77) establishes no new credential and
// invalidates none, so it records its own event without coming through here.
type LifecycleEventType string

const (
	EventTypeAccountPasswordReset   LifecycleEventType = "account.password_reset"
	EventTypeAccountPasswordChanged LifecycleEventType = "account.password_changed"
	EventTypeAccountEmailChanged    LifecycleEventType = "account.email_changed"
)

// lifecycleEventTypes is the closed set recordLifecycleEvent accepts.
var lifecycleEventTypes = map[LifecycleEventType]bool{
	EventTypeAccountPasswordReset:   true,
	EventTypeAccountPasswordChanged: true,
	EventTypeAccountEmailChanged:    true,
}

// ErrUnknownLifecycleEvent refuses an event_type outside that set. Like
// ErrActionMutationUnauthorized it names a caller bug rather than a bearer's
// failed attempt: nothing a submitter can send chooses this value.
var ErrUnknownLifecycleEvent = errors.New("journal: unknown account lifecycle event type")

// lifecycleMetadata IS the allowlist for a lifecycle event's
// security_events.metadata_json, in the same way bootstrapMetadata is for
// the bootstrap event: a closed struct whose only field is filled from the
// registry rather than from a caller, so "never raw request bodies, email,
// credentials, IPs, or cookies" (schema.md step 01) holds by construction
// and not by review.
type lifecycleMetadata struct {
	// RevokedFamilies is which credential families this change closed, so
	// an audit trail records the fact rather than implying it from the
	// event type. It is never empty in production and never contains an
	// identifier.
	RevokedFamilies []CredentialFamily `json:"revoked_families"`
}

// recordLifecycleEvent appends the success security event for one revoking
// lifecycle change, on the caller's open transaction.
//
// actor and subject are both the Account itself: every transition that comes
// through here is self-service, proven by a token the Account received or a
// session it holds. The administrator-actor transitions of api.md step 12
// are a different event with a different actor, and will say so explicitly
// rather than reusing this.
//
// request_id stays NULL, exactly as the bootstrap event's does. Nothing in
// this build correlates a durable write with an HTTP request, and inventing
// a value for the column would assert a correlation that does not exist.
func recordLifecycleEvent(
	ctx context.Context,
	conn *sql.Conn,
	eventType LifecycleEventType,
	userID auth.UserID,
	nowMs int64,
	revoked []CredentialFamily,
) error {
	if !lifecycleEventTypes[eventType] {
		return fmt.Errorf("%w: %q", ErrUnknownLifecycleEvent, eventType)
	}
	metadata, err := json.Marshal(lifecycleMetadata{RevokedFamilies: revoked})
	if err != nil {
		return fmt.Errorf("journal: encode lifecycle event metadata: %w", err)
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
		string(eventType), OutcomeSuccess, string(metadata),
	); err != nil {
		return fmt.Errorf("journal: record lifecycle security event: %w", err)
	}
	return nil
}

// -- the mutation wrapper lifecycle redemptions use --------------------------

// actionStageAfterRevocation and actionStageAfterLifecycleEvent are the two
// boundaries RevokingEveryCredential adds INSIDE Redeem's transaction, after
// the wrapped mutation's own actionStageAfterMutation. They live here rather
// than in actions.go because they belong beside the code that reaches them;
// revokingActionStages is the list the atomicity test iterates, and the same
// rule applies as to redeemActionStages -- a step added here and not listed
// there simply goes untested.
const (
	actionStageAfterRevocation     actionStage = "after-revocation"
	actionStageAfterLifecycleEvent actionStage = "after-lifecycle-event"
)

var revokingActionStages = []actionStage{actionStageAfterRevocation, actionStageAfterLifecycleEvent}

// RevokingEveryCredential is the ActionMutation wrapper a credential or
// identity change redeems through when success must also close every access
// path the Account already had.
//
// It is a wrapper rather than a fourth concrete mutation because "and revoke
// everything" is orthogonal to what changed: a reset replaces a password, a
// confirmation replaces an address, and both owe the same revocation. It is
// a wrapper rather than a second call the handler makes after Redeem because
// a second call would be a second transaction, which is precisely the gap
// this exists to close.
//
// Order inside the transaction is mutation, then revocation, then the event.
// The event is last because it records a change that has already happened;
// the revocation is after the mutation because a mutation that refuses its
// own preconditions (ReplacePasswordHash on a disabled Account, say) must
// leave the Account's sessions alone rather than log it out on the way to
// failing.
//
// A zero value wraps nothing, so it is authorized by no purpose and Redeem
// refuses it with ErrActionMutationUnauthorized before opening a
// transaction. apply repeats that answer rather than reporting an
// incompleteness of its own: the two must agree, or a caller would see one
// error from the checked path and another from the guard behind it.
type RevokingEveryCredential struct {
	// Mutation is the change the redeemed token authorizes. Its own
	// authorizedBy still decides which purposes may commit it -- wrapping
	// does not widen authority.
	Mutation ActionMutation
	// Event classifies the success security event this change appends. It
	// must be one of the LifecycleEventType constants.
	Event LifecycleEventType
}

func (m RevokingEveryCredential) authorizedBy(purpose auth.ActionPurpose) bool {
	return m.Mutation != nil && m.Mutation.authorizedBy(purpose)
}

func (m RevokingEveryCredential) apply(ctx context.Context, conn *sql.Conn, action Action, nowMs int64) error {
	if m.Mutation == nil {
		return fmt.Errorf("%w: nothing wrapped", ErrActionMutationUnauthorized)
	}
	if !lifecycleEventTypes[m.Event] {
		return fmt.Errorf("%w: %q", ErrUnknownLifecycleEvent, m.Event)
	}
	if err := m.Mutation.apply(ctx, conn, action, nowMs); err != nil {
		return err
	}
	revoked, err := revokeAccountAccess(ctx, conn, action.UserID, nowMs)
	if err != nil {
		return err
	}
	if err := reachActionStage(actionStageAfterRevocation); err != nil {
		return err
	}
	if err := recordLifecycleEvent(ctx, conn, m.Event, action.UserID, nowMs, revoked); err != nil {
		return err
	}
	return reachActionStage(actionStageAfterLifecycleEvent)
}
