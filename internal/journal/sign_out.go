package journal

import (
	"context"
	"database/sql"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// SignOut is the input to Accounts.SignOutEverywhere. BrowserSessionHash
// names the Browser session asking; the Account is the one that session
// belongs to, never a value a request chose.
type SignOut struct {
	UserID             auth.UserID
	BrowserSessionHash string
	NowMs              int64
}

// SignOutEverywhere ends every access path the Account holds in one
// transaction: every credential family in the revocation registry and every
// outstanding Account action, then the allowlisted lifecycle event. The
// caller's own Browser session is one of the sessions it ends.
//
// The asking session must still be live under the write lock, so a request
// admitted before another revocation (a password change, an earlier
// sign-out) cannot end the sessions created since. A refused or failed call
// changes nothing. Linked devices, tombstoned sessions, consumed refresh
// digests and every personal record stay, so history and provenance outlive
// the sign-out.
func (a *Accounts) SignOutEverywhere(ctx context.Context, req SignOut) error {
	if req.NowMs < 0 {
		return ErrSessionRevoked
	}
	return withImmediateTx(ctx, a.db, func(ctx context.Context, conn *sql.Conn) error {
		if err := requireLiveAccount(ctx, conn, req.UserID); err != nil {
			return err
		}
		if err := requireLiveBrowserSession(ctx, conn, req.UserID, req.BrowserSessionHash, req.NowMs); err != nil {
			return err
		}
		revoked, err := revokeAccountAccess(ctx, conn, req.UserID, req.NowMs)
		if err != nil {
			return err
		}
		return recordLifecycleEvent(ctx, conn, EventTypeAccountSignedOut, req.UserID, req.NowMs, revoked)
	})
}
