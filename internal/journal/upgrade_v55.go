package journal

import (
	"context"
	"database/sql"
)

// v54 UPDATE triggers did not cover INSERT OR REPLACE of an existing Offer.
func upgradeV54ToV55(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	if err := validateOfferPairingTargets(ctx, conn); err != nil {
		return err
	}
	_, err := conn.ExecContext(ctx, offerPairingTargetInvariant)
	return err
}
