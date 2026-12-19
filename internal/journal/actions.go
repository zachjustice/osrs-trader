package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// AccountActions owns every query against account_actions: the single-use,
// purpose-scoped credentials behind the Account lifecycle transitions that
// have to be proven through email.
//
// Like Sessions it is unscoped, and for the same reason: an action's owner
// is precisely what a bearer is trying to establish by presenting a token,
// so there is no Account to bind the repository to in advance. Redeem
// therefore takes no owner at all -- the token names one -- and the two
// operations that DO know whose Account they are for (Issue, RevokeAll) take
// it as an explicit argument that is refused when empty. What keeps that
// from becoming a hole is that nothing outside this package reaches the
// table at all: account_actions is a personal table, and consumers_test.go
// fails the moment any package outside internal/journal composes SQL
// against one.
//
// Nothing here returns a stored token or a digest to a caller. Issue mints a
// plaintext, hands it back exactly once for the message that will carry it,
// and persists only auth.ActionToken.Hash(); Redeem takes a presented
// string and returns only the safe Action projection.
type AccountActions struct {
	db *journalDB
}

// AccountActions returns a fresh repository over account_actions.
func (j *Journal) AccountActions() *AccountActions {
	return &AccountActions{db: j.db}
}

// Action is the safe projection of one account_actions row: who it belongs
// to, what it authorizes, which address it is about, and when it lives.
// It deliberately carries no token, no digest, and no consumption timestamp
// -- a caller holding an Action has already been told the redemption
// succeeded, and nothing downstream has a use for the digest.
type Action struct {
	// ID is action_id: a random UUID, opaque, and never published through
	// an API, a log line, or security-event metadata.
	ID      string
	UserID  auth.UserID
	Purpose auth.ActionPurpose
	// Target is the address this action is about, present exactly for the
	// purposes that have one (auth.ActionPurpose.RequiresTarget).
	Target      *auth.NormalizedEmail
	CreatedAtMs int64
	ExpiresAtMs int64
}

// IssuedAction is what Issue returns, and the only place a plaintext action
// token exists in this system: in memory, in the caller that will compose
// the message carrying it. Nothing stores it, and auth.ActionToken refuses
// to render or serialize itself, so it cannot reach a log or a response
// body by accident.
type IssuedAction struct {
	Action
	Token auth.ActionToken
}

// NewAction is one request to mint an action. Expiry is not a field: it
// follows from Purpose (auth.ActionPurpose.Lifetime) and NowMs, so two
// features cannot disagree about how long a verification link lives.
type NewAction struct {
	UserID  auth.UserID
	Purpose auth.ActionPurpose
	// Target is required for the purposes that name an address and refused
	// for those that do not -- see auth.ActionPurpose.RequiresTarget.
	Target *auth.NormalizedEmail
	// NowMs is the caller's clock, as Unix milliseconds: the creation time,
	// and the basis for the expiry this action is born with.
	NowMs int64
}

// ErrInvalidAction is the ONE failure every unusable redemption returns:
// malformed, unknown, wrong-purpose, expired, superseded, revoked, already
// consumed, and "the Account is no longer eligible for what this token
// authorizes" all collapse into it.
//
// That collapse is the contract, not a convenience. A submitter must be
// unable to tell those cases apart, because each
// distinction is a probe: whether an address is registered, whether an
// Account is disabled, whether a link has been used. Callers must map it to
// one generic response and must not branch on anything finer, because there
// is deliberately nothing finer here to branch on.
var ErrInvalidAction = errors.New("journal: invalid account action")

// ErrActionPurposeUnsupported is Issue's and Redeem's refusal of a purpose
// this feature does not mint or redeem: an unknown value, or the reserved
// auth.ActionReactivate the privacy feature will own. Unlike
// ErrInvalidAction it reports a programming mistake at the call site, not a
// bearer's failed attempt, so it is deliberately distinguishable.
var ErrActionPurposeUnsupported = errors.New("journal: unsupported account action purpose")

// ErrActionTargetRequired and ErrActionTargetForbidden are the two halves of
// the purpose/target pairing the schema also enforces. They are checked here
// so the caller gets a legible error instead of a CHECK constraint failure.
var (
	ErrActionTargetRequired  = errors.New("journal: this account action purpose requires a target email")
	ErrActionTargetForbidden = errors.New("journal: this account action purpose takes no target email")
)

// ErrNoSuchAccount is Issue's refusal of an owner this journal has no
// `users` row for. It is the owner foreign key reported as what it means,
// rather than as an opaque storage failure -- the same reason
// Accounts.LookupUser exists for the CLI edge.
var ErrNoSuchAccount = errors.New("journal: no such account")

// ErrActionTimeOutOfRange refuses a negative NowMs before it reaches the
// schema's own CHECK. Every journal timestamp is Unix milliseconds; a
// negative one is a caller passing something that is not a clock reading.
var ErrActionTimeOutOfRange = errors.New("journal: account action time must be a non-negative unix millisecond value")

// ErrActionMutationUnauthorized is Redeem's refusal when the mutation it was
// asked to commit is not one the presented action's purpose authorizes -- a
// verification token asked to change an address, say. It is a caller bug
// rather than a bearer's attempt, so it is not folded into ErrInvalidAction:
// silently answering "invalid action" would hide a wiring mistake behind the
// same response a stale link produces.
var ErrActionMutationUnauthorized = errors.New("journal: this account action does not authorize that mutation")

// ErrActionMutationIncomplete is Redeem's refusal when a mutation is missing
// a value it cannot invent -- a password replacement with no hash. Like
// ErrActionMutationUnauthorized it names a caller bug.
var ErrActionMutationIncomplete = errors.New("journal: the requested account mutation is missing a required value")

// actionStage names a boundary inside one of this file's transactions, for
// actionStageHook.
type actionStage string

const (
	actionStageAfterSupersede actionStage = "after-supersede"
	actionStageAfterInsert    actionStage = "after-insert"
	actionStageAfterConsume   actionStage = "after-consume"
	actionStageAfterMutation  actionStage = "after-mutation"
)

// issueActionStages and redeemActionStages are the hooked boundaries of this
// file's two transactions, in execution order and listed separately because
// a stage only exists inside the one it belongs to. The atomicity tests
// iterate them, so a step added to either transaction without a stage here
// simply goes untested -- keep each list beside its transaction.
//
// A redemption that wraps its mutation in RevokingEveryCredential reaches
// two further boundaries inside this same transaction; they are declared
// with that wrapper, in revocation.go, and iterated by its own test.
var (
	issueActionStages  = []actionStage{actionStageAfterSupersede, actionStageAfterInsert}
	redeemActionStages = []actionStage{actionStageAfterConsume, actionStageAfterMutation}
)

// actionStageHook is a test seam at each boundary of the action writes. It
// is nil in production; returning an error from one stage proves the
// surrounding transaction rolls every earlier statement back.
//
// It is one mutable package-level variable, so a test that sets it must not
// call t.Parallel and must restore it with t.Cleanup.
var actionStageHook func(actionStage) error

func reachActionStage(s actionStage) error {
	if actionStageHook == nil {
		return nil
	}
	return actionStageHook(s)
}

// Issue mints one action for userID, supersedes every older live action of
// the same purpose, and returns the plaintext token exactly once.
// For a public reset request use Accounts.RequestPasswordReset, which
// establishes the owner and destination under the write lock.
//
// Both halves are in one transaction on purpose. "Resending" a verification
// link is not two operations a caller sequences -- it is one change of which
// link is the live one, and a crash between them would leave an Account with
// either two redeemable links or none. Supersession is by Account and
// purpose only, never by target: resending supersedes older unconsumed
// tokens of the same purpose regardless of target, so a second
// request naming a different address must still kill the first, or a person
// who mistyped an address once could later be talked into confirming it.
//
// When the replacement's mail is definitely refused, WithdrawUndelivered
// reverses this change in one transaction of its own.
//
// The expiry an action is born with comes from its purpose, and the caller's
// NowMs is the only clock involved: there is no time.Now() in this package,
// so a test with a controllable clock exercises the same arithmetic
// production does.
func (a *AccountActions) Issue(ctx context.Context, req NewAction) (IssuedAction, error) {
	return a.issue(ctx, req, nil)
}

// IssueForBrowser issues an action only while the caller's Browser session
// is still live. The check shares Issue's write transaction with supersession
// and insertion, so a sign-out committed after request authentication cannot
// be followed by a newly issued action.
func (a *AccountActions) IssueForBrowser(ctx context.Context, req NewAction, browserSessionHash string) (IssuedAction, error) {
	return a.issue(ctx, req, &browserSessionHash)
}

func (a *AccountActions) issue(ctx context.Context, req NewAction, browserSessionHash *string) (IssuedAction, error) {
	issued, err := mintAction(req)
	if err != nil {
		return IssuedAction{}, err
	}
	if err := withImmediateTx(ctx, a.db, func(ctx context.Context, conn *sql.Conn) error {
		if browserSessionHash != nil {
			if err := requireLiveBrowserSession(ctx, conn, req.UserID, *browserSessionHash, req.NowMs); err != nil {
				return err
			}
		}
		return writeIssuedAction(ctx, conn, issued)
	}); err != nil {
		return IssuedAction{}, err
	}
	return issued, nil
}

// mintAction prepares a token for writeIssuedAction. A reset only learns
// its owner after acquiring the journal write lock.
func mintAction(req NewAction) (IssuedAction, error) {
	if strings.TrimSpace(string(req.UserID)) == "" {
		return IssuedAction{}, ErrNoOwner
	}
	if !req.Purpose.Issuable() {
		return IssuedAction{}, fmt.Errorf("%w: %q", ErrActionPurposeUnsupported, req.Purpose)
	}
	if req.Purpose.RequiresTarget() && req.Target == nil {
		return IssuedAction{}, fmt.Errorf("%w: %q", ErrActionTargetRequired, req.Purpose)
	}
	if !req.Purpose.RequiresTarget() && req.Target != nil {
		return IssuedAction{}, fmt.Errorf("%w: %q", ErrActionTargetForbidden, req.Purpose)
	}
	if req.NowMs < 0 {
		return IssuedAction{}, ErrActionTimeOutOfRange
	}

	actionID, err := uuid.NewRandom()
	if err != nil {
		return IssuedAction{}, fmt.Errorf("journal: generate action id: %w", err)
	}
	token, err := auth.NewActionToken()
	if err != nil {
		return IssuedAction{}, err
	}
	return IssuedAction{
		Action: Action{
			ID:          actionID.String(),
			UserID:      req.UserID,
			Purpose:     req.Purpose,
			Target:      req.Target,
			CreatedAtMs: req.NowMs,
			ExpiresAtMs: req.NowMs + req.Purpose.Lifetime().Milliseconds(),
		},
		Token: token,
	}, nil
}

// writeIssuedAction supersedes and inserts on a connection the CALLER has
// already opened a transaction on. Registration and reset requests need
// this write to share their transaction with the address lookup.
func writeIssuedAction(ctx context.Context, conn *sql.Conn, issued IssuedAction) error {
	// Preserve each supersession edge so a refused send can be settled
	// even after a newer issue has superseded it.
	if _, err := conn.ExecContext(ctx, `UPDATE account_actions
		SET superseded_by_action_id = ?
		WHERE user_id = ? AND purpose = ? AND consumed_at_ms IS NULL
			AND superseded_by_action_id IS NULL AND expires_at_ms > ?`,
		issued.ID, string(issued.UserID), string(issued.Purpose), issued.CreatedAtMs,
	); err != nil {
		return fmt.Errorf("journal: supersede account actions: %w", err)
	}
	if err := reachActionStage(actionStageAfterSupersede); err != nil {
		return err
	}
	var targetEmail, targetKey any
	if issued.Target != nil {
		targetEmail, targetKey = issued.Target.Display, issued.Target.Key
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO account_actions
		(action_id, user_id, token_hash, purpose, target_email, target_email_key,
		 created_at_ms, expires_at_ms, consumed_at_ms, delivery_state)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL, 'pending')`,
		issued.ID, string(issued.UserID), string(issued.Token.Hash()), string(issued.Purpose),
		targetEmail, targetKey, issued.CreatedAtMs, issued.ExpiresAtMs,
	); err != nil {
		if constraintViolationIs(err, sqliteConstraintForeignKey) {
			// The owner foreign key is the only one a caller can trip here:
			// action_id and token_hash are freshly minted from 122 and 256
			// random bits respectively. Say which, rather than reporting a
			// storage fault for an Account that simply is not there.
			return fmt.Errorf("%w: %s", ErrNoSuchAccount, issued.UserID)
		}
		return fmt.Errorf("journal: insert account action: %w", err)
	}
	return reachActionStage(actionStageAfterInsert)
}

// Redeem consumes the action named by presented, for the expected purpose,
// and commits mutation in the SAME transaction as that consumption.
//
// The expected purpose is a parameter rather than something read back out of
// the row because it is an authorization check, not a lookup detail: a
// verification link submitted to the password-reset endpoint must match
// nothing, and the way to guarantee that is to make purpose part of what
// identifies the row. Every way this can fail for a bearer -- a typo, an
// unknown token, the wrong endpoint, a stale link, a used one, a superseded
// one, an Account that has since been disabled -- returns ErrInvalidAction
// with no other observable difference.
//
// Locating and consuming are one UPDATE ... RETURNING rather than a SELECT
// followed by an UPDATE, so there is no window between "this token is live"
// and "this token is now mine" for a second bearer to occupy. The
// surrounding BEGIN IMMEDIATE serializes concurrent redemptions from the
// first statement; whichever one arrives second finds consumed_at_ms
// already set and is refused like any other used token.
//
// mutation is the authorized Account or credential change. It runs after the
// consumption and before the commit, so the two are inseparable in both
// directions: a mutation that fails its own preconditions rolls the
// consumption back (the token is not burned by a refusal), and a commit that
// fails leaves neither. That is the whole reason this is one method rather
// than a "consume" a caller composes with a write of its own.
func (a *AccountActions) Redeem(
	ctx context.Context,
	purpose auth.ActionPurpose,
	presented string,
	nowMs int64,
	mutation ActionMutation,
) (Action, error) {
	if !purpose.Issuable() {
		return Action{}, fmt.Errorf("%w: %q", ErrActionPurposeUnsupported, purpose)
	}
	if mutation == nil {
		return Action{}, fmt.Errorf("%w: no mutation", ErrActionMutationIncomplete)
	}
	if !mutation.authorizedBy(purpose) {
		return Action{}, fmt.Errorf("%w: %q", ErrActionMutationUnauthorized, purpose)
	}
	if nowMs < 0 {
		return Action{}, ErrActionTimeOutOfRange
	}
	// A token that is not even this system's spelling never reaches the
	// database. It is still exactly as invalid as one that does.
	token, err := auth.ParseActionToken(presented)
	if err != nil {
		return Action{}, ErrInvalidAction
	}

	var action Action
	if err := withImmediateTx(ctx, a.db, func(ctx context.Context, conn *sql.Conn) error {
		var id, userID string
		var target, targetKey sql.NullString
		var createdAtMs, expiresAtMs int64
		err := conn.QueryRowContext(ctx, `UPDATE account_actions
			SET consumed_at_ms = ?
			WHERE token_hash = ? AND purpose = ? AND consumed_at_ms IS NULL
				AND superseded_by_action_id IS NULL
				AND created_at_ms <= ? AND expires_at_ms > ?
			RETURNING action_id, user_id, target_email, target_email_key, created_at_ms, expires_at_ms`,
			nowMs, string(token.Hash()), string(purpose), nowMs, nowMs,
		).Scan(&id, &userID, &target, &targetKey, &createdAtMs, &expiresAtMs)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrInvalidAction
		}
		if err != nil {
			return fmt.Errorf("journal: consume account action: %w", err)
		}
		action = Action{
			ID:          id,
			UserID:      auth.UserID(userID),
			Purpose:     purpose,
			CreatedAtMs: createdAtMs,
			ExpiresAtMs: expiresAtMs,
		}
		if target.Valid {
			action.Target = &auth.NormalizedEmail{Display: target.String, Key: targetKey.String}
		}
		if err := reachActionStage(actionStageAfterConsume); err != nil {
			return err
		}
		if err := mutation.apply(ctx, conn, action, nowMs); err != nil {
			return err
		}
		return reachActionStage(actionStageAfterMutation)
	}); err != nil {
		return Action{}, err
	}
	return action, nil
}

// CanDeliver checks the committed action, Account and intended mailbox in
// one snapshot after queueing. Never hold a transaction across SMTP.
func (a *AccountActions) CanDeliver(ctx context.Context, issued IssuedAction, to string, nowMs int64) (bool, error) {
	email, err := auth.NormalizeEmail(to)
	if err != nil {
		return false, nil
	}
	var status auth.Status
	var current, target, available bool
	err = a.db.QueryRowContext(ctx, `SELECT u.status,
		u.email_key = ?1 AND u.email = ?2,
		COALESCE(a.target_email_key = ?1 AND a.target_email = ?2, 0),
		NOT EXISTS(SELECT 1 FROM users WHERE email_key = ?1)
		FROM account_actions a JOIN users u ON u.user_id = a.user_id
		WHERE a.action_id = ?3 AND a.user_id = ?4 AND a.purpose = ?5 AND a.token_hash = ?6
		AND a.consumed_at_ms IS NULL AND a.superseded_by_action_id IS NULL
		AND a.delivery_state = 'pending' AND a.created_at_ms <= ?7 AND a.expires_at_ms > ?7`,
		email.Key, email.Display, issued.ID, issued.UserID, issued.Purpose, issued.Token.Hash(), nowMs,
	).Scan(&status, &current, &target, &available)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("journal: check pending delivery: %w", err)
	}
	switch issued.Purpose {
	case auth.ActionVerifyEmail:
		return status == auth.StatusPending && current && target, nil
	case auth.ActionResetPassword:
		return liveAccountStatus(status) && current, nil
	case auth.ActionChangeEmail:
		return liveAccountStatus(status) && available && target, nil
	default:
		return false, ErrActionPurposeUnsupported
	}
}

// MarkDelivered records acceptance or an uncertain transport result. Both
// leave the link usable; uncertainty must be treated as potential delivery.
func (a *AccountActions) MarkDelivered(ctx context.Context, action Action) error {
	if strings.TrimSpace(string(action.UserID)) == "" {
		return ErrNoOwner
	}
	_, err := a.db.ExecContext(ctx, `UPDATE account_actions SET delivery_state = 'accepted'
        WHERE action_id = ? AND user_id = ? AND delivery_state = 'pending'`, action.ID, string(action.UserID))
	if err != nil {
		return fmt.Errorf("journal: mark account action delivered: %w", err)
	}
	return nil
}

// WithdrawUndelivered records a definite refusal even when a newer issue has
// superseded this action. If the refused action is the active end of a chain,
// walk backward through refused predecessors until a usable one is exposed.
func (a *AccountActions) WithdrawUndelivered(ctx context.Context, replacement Action, nowMs int64) error {
	if strings.TrimSpace(string(replacement.UserID)) == "" {
		return ErrNoOwner
	}
	if nowMs < 0 {
		return ErrActionTimeOutOfRange
	}
	return withImmediateTx(ctx, a.db, func(ctx context.Context, conn *sql.Conn) error {
		var successor sql.NullString
		var state string
		var purpose auth.ActionPurpose
		err := conn.QueryRowContext(ctx, `SELECT superseded_by_action_id, delivery_state, purpose FROM account_actions
            WHERE action_id = ? AND user_id = ?`, replacement.ID, string(replacement.UserID)).Scan(&successor, &state, &purpose)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("journal: find account action: %w", err)
		}
		if state != "pending" {
			return nil
		}
		if _, err := conn.ExecContext(ctx, `UPDATE account_actions
            SET delivery_state = 'refused', expires_at_ms = CASE WHEN consumed_at_ms IS NULL
                THEN created_at_ms ELSE expires_at_ms END
            WHERE action_id = ? AND user_id = ?`, replacement.ID, string(replacement.UserID)); err != nil {
			return fmt.Errorf("journal: withdraw account action: %w", err)
		}
		// A corrected proposal must never revive a link to an earlier,
		// possibly mistyped address. Claimed targets supersede it too.
		if successor.Valid || purpose == auth.ActionChangeEmail {
			return nil
		}
		current := replacement.ID
		for {
			rows, err := conn.QueryContext(ctx, `SELECT action_id, delivery_state FROM account_actions
                WHERE superseded_by_action_id = ? AND user_id = ?`, current, string(replacement.UserID))
			if err != nil {
				return fmt.Errorf("journal: find superseded account actions: %w", err)
			}
			type predecessor struct{ id, state string }
			var previous []predecessor
			for rows.Next() {
				var p predecessor
				if err := rows.Scan(&p.id, &p.state); err != nil {
					rows.Close()
					return err
				}
				previous = append(previous, p)
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return err
			}
			if len(previous) == 0 {
				return nil
			}
			if _, err := conn.ExecContext(ctx, `UPDATE account_actions SET superseded_by_action_id = NULL
                WHERE superseded_by_action_id = ? AND user_id = ?`, current, string(replacement.UserID)); err != nil {
				return fmt.Errorf("journal: restore superseded account actions: %w", err)
			}
			// Normal issuance has one predecessor. Retain the same behavior
			// for any additional legacy links while following failed chains.
			if len(previous) != 1 || previous[0].state != "refused" {
				return nil
			}
			current = previous[0].id
		}
	})
}

// RevokeAll makes every one of userID's outstanding actions unusable, of
// every purpose, as of nowMs.
//
// It runs after a password change, a password reset, and a confirmed email
// change, so an identity link issued before a credential moved cannot be
// redeemed after it. Revoking is not consuming -- nobody redeemed these --
// so consumed_at_ms is left null and the expiry is collapsed instead; see
// actionSchema's doc comment for why that is the representation.
//
// This is the STANDALONE form, and it takes a transaction of its own. The
// lifecycle mutations that must revoke as part of one atomic credential
// change (the revoker registry, and the resets and confirmations
// built on it) call retireActions directly on the redemption's
// connection instead, which is why that helper takes a *sql.Conn rather
// than opening anything.
func (a *AccountActions) RevokeAll(ctx context.Context, userID auth.UserID, nowMs int64) error {
	if strings.TrimSpace(string(userID)) == "" {
		return ErrNoOwner
	}
	if nowMs < 0 {
		return ErrActionTimeOutOfRange
	}
	return withImmediateTx(ctx, a.db, func(ctx context.Context, conn *sql.Conn) error {
		return retireActions(ctx, conn, userID, nil)
	})
}

// Supersede ends userID's live actions of ONE purpose without issuing a
// replacement, as of nowMs.
//
// Issue already supersedes as half of minting, and that is the usual way an
// older link dies. This is the other half of the same rule, for the request
// that legitimately declines to mint: the email change answers an
// already-claimed target with the same generic 202 it answers a free one
// with, and sends nothing. Leaving the caller's outstanding change action
// alive across that answer would make the action itself the oracle the
// generic response exists to deny -- a caller holding a live link for one
// address could learn whether a second address is registered by proposing
// it and then re-testing the first link, since only a free target would
// have superseded it. Both answers therefore end every earlier
// change_email action: a newer request supersedes prior ones regardless of
// target.
//
// Scoped to one purpose, unlike RevokeAll: declining to mint a new email
// link is no reason to invalidate a verification or password-reset link the
// same Account is holding.
func (a *AccountActions) Supersede(ctx context.Context, userID auth.UserID, purpose auth.ActionPurpose, nowMs int64) error {
	if strings.TrimSpace(string(userID)) == "" {
		return ErrNoOwner
	}
	if !purpose.Issuable() {
		return fmt.Errorf("%w: %q", ErrActionPurposeUnsupported, purpose)
	}
	if nowMs < 0 {
		return ErrActionTimeOutOfRange
	}
	return withImmediateTx(ctx, a.db, func(ctx context.Context, conn *sql.Conn) error {
		return retireActions(ctx, conn, userID, &purpose)
	})
}

// Give every unconsumed link an empty validity interval. A competing
// redemption can sample its clock before this transaction and acquire the
// write lock afterward. Expiring links at the current time would let that
// stale request through. Include superseded links so a refused delivery
// cannot later restore one.
func retireActions(ctx context.Context, conn *sql.Conn, userID auth.UserID, purpose *auth.ActionPurpose) error {
	query := `UPDATE account_actions
		SET expires_at_ms = created_at_ms
		WHERE user_id = ? AND consumed_at_ms IS NULL AND expires_at_ms > created_at_ms`
	args := []any{string(userID)}
	if purpose != nil {
		query += ` AND purpose = ?`
		args = append(args, string(*purpose))
	}
	if _, err := conn.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("journal: expire account actions: %w", err)
	}
	return nil
}

// -- the mutations a redemption may commit ----------------------------------

// ActionMutation is the Account or credential change one redemption commits
// together with its token.
//
// It is a CLOSED set -- the interface's methods are unexported, so only this
// package can implement one -- rather than a callback a caller supplies.
// That is the difference between a repository that owns its SQL and one that
// lends out a transaction: a `func(*sql.Tx) error` parameter would put
// hand-written statements against users and password_credentials back into
// whichever HTTP handler called it, which is exactly the arrangement the
// owned-journal cutover removed. A caller here names WHAT the token
// authorizes; this package decides how that is written.
//
// Each implementation re-checks its own preconditions inside the redemption
// transaction and returns ErrInvalidAction when they no longer hold. That
// placement is the point: an Account's status can change between the moment
// a link is issued and the moment it is redeemed, and only a check under the
// same write lock as the consumption can refuse the stale case without
// burning the token.
type ActionMutation interface {
	// authorizedBy reports whether an action of this purpose may commit
	// this mutation.
	authorizedBy(purpose auth.ActionPurpose) bool
	// apply writes the mutation on the redemption's connection, inside its
	// transaction.
	apply(ctx context.Context, conn *sql.Conn, action Action, nowMs int64) error
}

// ConsumeOnly redeems a token and changes nothing else.
//
// It is not a placeholder: a purpose whose effect is entirely outside this
// table still has to consume its token exactly once, and a caller that only
// needs the proof ("this bearer controls the Account this action belongs
// to") should not have to name a mutation it does not want. It is
// authorized by every purpose precisely because it asserts nothing.
//
// Asserting nothing includes asserting nothing about the Account: unlike
// the mutations below it does not re-check status, so a redemption whose
// outcome must depend on the Account still being eligible belongs in a
// mutation rather than in a ConsumeOnly redemption followed by a separate
// write, which would not be the same transaction.
type ConsumeOnly struct{}

func (ConsumeOnly) authorizedBy(auth.ActionPurpose) bool { return true }

func (ConsumeOnly) apply(context.Context, *sql.Conn, Action, int64) error { return nil }

// ActivateVerifiedAccount establishes the password the mailbox owner chose
// with their proof. The initial registrant may be a different person, so no
// pending credential or recovery link can survive this transition.
type ActivateVerifiedAccount struct {
	Hash auth.EncodedHash
}

func (ActivateVerifiedAccount) authorizedBy(purpose auth.ActionPurpose) bool {
	return purpose == auth.ActionVerifyEmail
}

func (m ActivateVerifiedAccount) apply(ctx context.Context, conn *sql.Conn, action Action, nowMs int64) error {
	if action.Target == nil {
		return fmt.Errorf("%w: no verified address", ErrActionMutationIncomplete)
	}
	if m.Hash == "" {
		return fmt.Errorf("%w: no activation password hash", ErrActionMutationIncomplete)
	}
	result, err := conn.ExecContext(ctx, `UPDATE users
		SET status = ?, email_verified_at_ms = ?, updated_at_ms = ?
		WHERE user_id = ? AND status = ? AND email_key = ?`,
		string(auth.StatusActive), nowMs, nowMs,
		string(action.UserID), string(auth.StatusPending), action.Target.Key,
	)
	if err != nil {
		return fmt.Errorf("journal: activate verified account: %w", err)
	}
	if err := requireOneRow(result, "journal: activate verified account"); err != nil {
		return err
	}
	if err := storeActionPassword(ctx, conn, action.UserID, m.Hash, nowMs); err != nil {
		return err
	}
	revoked, err := revokeAccountAccess(ctx, conn, action.UserID, nowMs)
	if err != nil {
		return err
	}
	return recordRegistrationEvent(ctx, conn, EventTypeAccountVerified,
		action.UserID, nowMs, registrationMetadata{
			Source:          SourceVerification,
			Status:          string(auth.StatusActive),
			RevokedFamilies: revoked,
		})
}

// ReplacePasswordHash is what a reset_password token authorizes: the
// Account's stored credential becomes Hash.
//
// Hash is an already-encoded auth.EncodedHash because Argon2id at this
// product's profile costs tens of milliseconds and 64 MiB, and holding
// SQLite's write lock across that would turn every concurrent contender's
// wait into a busy timeout -- the same reason registration hashes before its
// transaction opens. The caller hashes first, then redeems.
//
// The write is an upsert because an Account may legitimately have no
// credential row yet, and a reset that failed for that reason would be a
// permanently unrecoverable Account.
type ReplacePasswordHash struct {
	Hash auth.EncodedHash
}

func (ReplacePasswordHash) authorizedBy(purpose auth.ActionPurpose) bool {
	return purpose == auth.ActionResetPassword
}

func (m ReplacePasswordHash) apply(ctx context.Context, conn *sql.Conn, action Action, nowMs int64) error {
	if m.Hash == "" {
		return fmt.Errorf("%w: no password hash", ErrActionMutationIncomplete)
	}
	if err := requireLiveAccount(ctx, conn, action.UserID); err != nil {
		return err
	}
	return storeActionPassword(ctx, conn, action.UserID, m.Hash, nowMs)
}

func storeActionPassword(ctx context.Context, conn *sql.Conn, userID auth.UserID, hash auth.EncodedHash, nowMs int64) error {
	if _, err := conn.ExecContext(ctx, `INSERT INTO password_credentials
		(user_id, password_hash, changed_at_ms) VALUES (?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET
			password_hash = excluded.password_hash,
			changed_at_ms = excluded.changed_at_ms`,
		string(userID), string(hash), nowMs,
	); err != nil {
		return fmt.Errorf("journal: replace password credential: %w", err)
	}
	return nil
}

// ReplaceEmailWithTarget is what a change_email token authorizes: the
// address the action names becomes the Account's authoritative identity.
//
// It takes no address of its own, and that is the safety property: the only
// address it can install is the one the redeemed action carries, so no
// caller can commit an email the bearer did not prove control of.
//
// users.email_key's UNIQUE constraint is the authority on a contested
// address, not a lookup this code performs first. Two Accounts confirming
// the same free address at the same moment are resolved by the database;
// the loser's statement fails, which rolls its whole redemption back --
// old identity intact, token unconsumed -- and reports the same
// ErrInvalidAction every other unusable action gets, so a submitter learns
// nothing about who holds the address.
//
// Status and verification state are deliberately untouched: proving a new
// address is not a verification of the Account's registration, and the
// lifecycle feature that adopts this decides what else a change implies.
type ReplaceEmailWithTarget struct {
	// former, when non-nil, receives the address this change replaced --
	// read inside the same transaction as the write, so it is the address
	// that was actually authoritative at the instant of the change rather
	// than one a separate read could have caught before or after it.
	//
	// It is unexported, and so settable only from inside this package,
	// because an out-parameter is a sharp tool: ConfirmEmailChange
	// (email_change.go) is the one caller, and it exists precisely so that
	// no HTTP handler has to hold one. Nothing outside this package can
	// construct a capturing mutation, and nothing needs to.
	former *string
}

func (ReplaceEmailWithTarget) authorizedBy(purpose auth.ActionPurpose) bool {
	return purpose == auth.ActionChangeEmail
}

func (m ReplaceEmailWithTarget) apply(ctx context.Context, conn *sql.Conn, action Action, nowMs int64) error {
	if action.Target == nil {
		return fmt.Errorf("%w: no target address", ErrActionMutationIncomplete)
	}
	// The stored target is re-validated here, against the same policy that
	// admitted it, rather than trusted because it was checked when the
	// action was issued. A pair that no longer normalizes to itself cannot
	// become an Account's login identity: email_key is what every lookup
	// compares, so a display form and a key that disagree would be an
	// address nobody -- including its owner -- could sign in with.
	// Refusing it as ErrInvalidAction keeps that impossible without telling
	// a submitter which of the many unusable-action cases they hit.
	normalized, err := auth.NormalizeEmail(action.Target.Display)
	if err != nil || normalized.Key != action.Target.Key {
		return ErrInvalidAction
	}
	former, err := requireLiveAccountEmail(ctx, conn, action.UserID)
	if err != nil {
		return err
	}
	result, err := conn.ExecContext(ctx, `UPDATE users
		SET email = ?, email_key = ?, updated_at_ms = ?
		WHERE user_id = ?`,
		normalized.Display, normalized.Key, nowMs, string(action.UserID),
	)
	if err != nil {
		if constraintViolationIs(err, sqliteConstraintUnique) {
			// Somebody else holds this address. Indistinguishable, by
			// contract, from every other unusable action. Only the UNIQUE
			// failure means that: any other constraint refusing this write
			// is a bug here, and must not be reported as a stale link.
			return ErrInvalidAction
		}
		return fmt.Errorf("journal: replace account email: %w", err)
	}
	if err := requireOneRow(result, "journal: replace account email"); err != nil {
		return err
	}
	// Filled last, so a caller's out-parameter only ever reflects a change
	// that actually happened: every refusal above leaves it untouched.
	if m.former != nil {
		*m.former = former
	}
	return nil
}

// requireLiveAccount refuses a mutation whose Account is no longer one a
// lifecycle action may act on.
//
// Pending and active are the two eligible states, and the exclusions are
// deliberate in both directions: a deactivated Account must not be able to
// walk back in through a link issued before it left, and an
// administrator-disabled one must not be able to at all. Redemption checks
// the status again because it may have changed since the link was sent.
func requireLiveAccount(ctx context.Context, conn *sql.Conn, userID auth.UserID) error {
	_, err := requireLiveAccountEmail(ctx, conn, userID)
	return err
}

// requireLiveAccountEmail is requireLiveAccount plus the Account's current
// authoritative address, for the one mutation that replaces it and has to
// report what it replaced. Reading both in one statement, on the
// redemption's own connection, is what makes the returned address the one
// that was authoritative at the instant of the change rather than one a
// separate read could have caught before or after it.
func requireLiveAccountEmail(ctx context.Context, conn *sql.Conn, userID auth.UserID) (string, error) {
	var status, email string
	err := conn.QueryRowContext(ctx,
		`SELECT status, email FROM users WHERE user_id = ?`, string(userID)).Scan(&status, &email)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrInvalidAction
	}
	if err != nil {
		return "", fmt.Errorf("journal: read account status: %w", err)
	}
	if !liveAccountStatus(auth.Status(status)) {
		return "", ErrInvalidAction
	}
	return email, nil
}

func liveAccountStatus(status auth.Status) bool {
	return status == auth.StatusPending || status == auth.StatusActive
}

// requireOneRow turns "the WHERE clause matched nothing" into
// ErrInvalidAction. Every precondition this file expresses as a WHERE clause
// -- rather than as a separate read -- reports its failure this way, so a
// changed precondition and a stale token are the same answer.
func requireOneRow(result sql.Result, op string) error {
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	if affected != 1 {
		return ErrInvalidAction
	}
	return nil
}
