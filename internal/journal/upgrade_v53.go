package journal

import (
	"context"
	"database/sql"
	"fmt"
)

// Backfill links only accepts, so no stored skip should name an Offer. One
// that does has no faithful repair (dropping the link or the skip would each
// rewrite what was recorded), so the upgrade refuses it and leaves the
// journal at v52 for the operator to fix.
func upgradeV52ToV53(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	var invalid int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM decisions
		WHERE offer_uuid IS NOT NULL AND action <> 'accept'`).Scan(&invalid); err != nil {
		return err
	}
	if invalid > 0 {
		return fmt.Errorf("journal: %d skipped decisions rows link an offer", invalid)
	}
	_, err := conn.ExecContext(ctx, decisionOfferNeedsAccept)
	return err
}
