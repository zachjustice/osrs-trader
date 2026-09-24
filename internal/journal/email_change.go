package journal

// email_change.go is the journal half of issue #75's confirmed email
// change: one call that redeems a change_email token and commits
// everything that change implies, so no caller has to assemble the pieces
// (and no caller can assemble them wrongly).

import (
	"context"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// EmailChange is what a confirmed change actually did: whose Account moved,
// and between which two addresses.
//
// FormerAddress is here for exactly one reason -- the advisory issue #5
// requires a committed change to send to the address it replaced ("On
// successful email change revoke all sessions and notify the old address").
// That address stops existing in the database the moment this commits, so
// it has to come back out of the same transaction that overwrote it or it
// is simply gone.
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
