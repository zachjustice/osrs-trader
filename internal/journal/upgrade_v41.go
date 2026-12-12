package journal

import (
	"context"
	"database/sql"
	"fmt"
)

// An empty state was what a legacy record with no "st" key flattened to, and
// every reader counted it as open. The triggers check only later writes, so
// each such Offer takes its side's open state first; any later merge would
// otherwise abort on it, and the research export copies into the new schema.
//
// Any other unknown state or overfilled Offer has no faithful repair, so the
// upgrade refuses it and leaves the journal at v40 for the operator to fix.
func upgradeV40ToV41(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	var invalid int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM ge_offers
		WHERE state NOT IN ('', 'BUYING', 'SELLING', 'BOUGHT', 'SOLD', 'CANCELLED_BUY', 'CANCELLED_SELL')
		   OR qty_filled > qty_total`).Scan(&invalid); err != nil {
		return err
	}
	if invalid > 0 {
		return fmt.Errorf("journal: %d ge_offers rows have an unknown state or qty_filled above qty_total", invalid)
	}
	_, err := conn.ExecContext(ctx, `UPDATE ge_offers
	SET state = CASE WHEN is_buy = 1 THEN 'BUYING' ELSE 'SELLING' END
	WHERE state = '';

CREATE TRIGGER ge_offers_insert_valid
    BEFORE INSERT ON ge_offers
    WHEN NEW.state NOT IN ('BUYING', 'SELLING', 'BOUGHT', 'SOLD', 'CANCELLED_BUY', 'CANCELLED_SELL')
      OR NEW.qty_filled > NEW.qty_total
BEGIN
    SELECT RAISE(ABORT, 'ge_offers needs a known state and qty_filled <= qty_total');
END;

CREATE TRIGGER ge_offers_update_valid
    BEFORE UPDATE OF state, qty_filled, qty_total ON ge_offers
    WHEN NEW.state NOT IN ('BUYING', 'SELLING', 'BOUGHT', 'SOLD', 'CANCELLED_BUY', 'CANCELLED_SELL')
      OR NEW.qty_filled > NEW.qty_total
BEGIN
    SELECT RAISE(ABORT, 'ge_offers needs a known state and qty_filled <= qty_total');
END;`)
	return err
}
