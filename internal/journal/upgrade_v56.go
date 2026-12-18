package journal

import (
	"context"
	"database/sql"
)

// v55 allowed UPDATE OR REPLACE of another Offer's key to replace a pairing
// target or an established pair without running the INSERT guards.
func upgradeV55ToV56(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	if err := validateOfferPairingTargets(ctx, conn); err != nil {
		return err
	}
	_, err := conn.ExecContext(ctx, offerUpdateReplacePairingGuard)
	return err
}
