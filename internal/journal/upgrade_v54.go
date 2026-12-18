package journal

import (
	"context"
	"database/sql"
	"fmt"
)

// v53 allowed a paired Offer to move to a Character where its target was not
// counted. Refuse that journal until the operator repairs the pairing.
func upgradeV53ToV54(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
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
	_, err := conn.ExecContext(ctx, `DROP TRIGGER ge_offers_update_pairing_target;`+offerPairingTargetInvariant)
	return err
}
