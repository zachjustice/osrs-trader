package journal

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// EmailProposal names the authenticated Browser and the address to prove.
type EmailProposal struct {
	UserID             auth.UserID
	BrowserSessionHash string
	Target             auth.NormalizedEmail
	NowMs              int64
}

// RequestEmailChange rechecks the Browser under the same lock for every
// target. A claimed address issues nothing but still ends earlier proposals.
// Otherwise a surviving link would reveal that the address was taken.
func (a *AccountActions) RequestEmailChange(ctx context.Context, req EmailProposal) (*IssuedAction, error) {
	target := req.Target // The queued action must not retain the session hash.
	issued, err := mintAction(NewAction{
		UserID: req.UserID, Purpose: auth.ActionChangeEmail, Target: &target, NowMs: req.NowMs,
	})
	if err != nil {
		return nil, err
	}
	var delivery *IssuedAction
	err = withImmediateTx(ctx, a.db, func(ctx context.Context, conn *sql.Conn) error {
		if err := requireLiveBrowserSession(ctx, conn, req.UserID, req.BrowserSessionHash, req.NowMs); err != nil {
			return err
		}
		if err := retireActions(ctx, conn, req.UserID, &issued.Purpose); err != nil {
			return err
		}
		var claimed bool
		if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE email_key = ?)`, target.Key).Scan(&claimed); err != nil {
			return fmt.Errorf("journal: check proposed address: %w", err)
		}
		if claimed {
			return nil
		}
		delivery = &issued
		return insertIssuedAction(ctx, conn, issued)
	})
	if err != nil {
		return nil, err
	}
	return delivery, nil
}

// EmailChange is what a confirmed change actually did: whose Account moved,
// and between which two addresses.
//
// FormerAddress is here for exactly one reason -- the advisory a committed
// change sends to the address it replaced. That address stops existing in
// the database the moment this commits, so it has to come back out of the
// same transaction that overwrote it or it is simply gone.
type EmailChange struct {
	UserID auth.UserID
	// FormerAddress is the display form of the address this change
	// replaced, as it was stored at the instant of the change.
	FormerAddress string
	// NewAddress is the proven target that is now authoritative.
	NewAddress auth.NormalizedEmail
}

// ConfirmEmailChange redeems presented as a change_email action and, in ONE
// transaction, replaces the Account's authoritative address with the
// action's proven target, revokes every credential family and every
// outstanding action of every purpose, and appends the success security
// event.
//
// It is a named operation rather than a Redeem call each caller composes
// because the composition IS the contract: an HTTP handler that forgot the
// RevokingEveryCredential wrapper would leave every session established
// under the former identity alive, and that failure looks exactly like
// success from outside. There is one way to confirm an email change in this
// codebase, and it is this function.
//
// Every unusable token -- malformed, unknown, expired, superseded, already
// consumed, wrong purpose, an Account no longer eligible, or a target some
// other Account claimed first -- returns ErrInvalidAction and commits
// nothing, including the consumption itself. A caller must map all of them
// to one generic response (see ErrInvalidAction's doc comment).
func (a *AccountActions) ConfirmEmailChange(ctx context.Context, presented string, nowMs int64) (EmailChange, error) {
	var former string
	action, err := a.Redeem(ctx, auth.ActionChangeEmail, presented, nowMs, RevokingEveryCredential{
		Mutation: ReplaceEmailWithTarget{former: &former},
		Event:    EventTypeAccountEmailChanged,
	})
	if err != nil {
		return EmailChange{}, err
	}
	// Redeem guarantees a target for this purpose (the schema's own
	// purpose/target CHECK does, and ReplaceEmailWithTarget refuses a null
	// one before writing anything), so this is a state that cannot occur
	// rather than one to branch on.
	return EmailChange{
		UserID:        action.UserID,
		FormerAddress: former,
		NewAddress:    *action.Target,
	}, nil
}
