package journal

import (
	"context"
	"database/sql"
	"fmt"
)

// pairEstablished only pairs with a distinct counted candidate, so no stored
// row should link to itself or into a chain. A row that does has no faithful
// repair (which UUID is the counted Offer is lost), so the upgrade refuses it
// and leaves the journal at v54 for the operator to fix.
func upgradeV54ToV55(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	if err := validateOfferPairingTargets(ctx, conn); err != nil {
		return err
	}
	_, err := conn.ExecContext(ctx, offerPairingTargetInvariant+offerUpdateReplacePairingGuard)
	return err
}

func validateOfferPairingTargets(ctx context.Context, conn *sql.Conn) error {
	var invalid int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM ge_offers d
        WHERE d.duplicate_of IS NOT NULL
          AND (d.duplicate_of = d.uuid OR EXISTS (SELECT 1 FROM ge_offers t
              WHERE t.user_id = d.user_id AND t.character_id = d.character_id
                AND t.uuid = d.duplicate_of AND t.pairing <> 'none'))`).Scan(&invalid); err != nil {
		return err
	}
	if invalid > 0 {
		return fmt.Errorf("journal: %d ge_offers rows are paired with themselves or an Offer that is not counted", invalid)
	}
	return nil
}
