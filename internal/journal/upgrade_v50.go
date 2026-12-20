package journal

import (
	"context"
	"database/sql"
	"fmt"
)

// A refusal recorded after a pending link was redeemed could collapse its
// expiry onto or before the consumption. The row was dead either way, so
// its expiry moves just past the consumption. Redeem never stored a
// consumption before creation, so such a row is refused rather than guessed.
func upgradeV49ToV50(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	var early int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM account_actions
		WHERE consumed_at_ms < created_at_ms`).Scan(&early); err != nil {
		return err
	}
	if early > 0 {
		return fmt.Errorf("journal: %d account_actions rows were consumed before they were created", early)
	}
	if _, err := conn.ExecContext(ctx, `UPDATE account_actions SET expires_at_ms = consumed_at_ms + 1
		WHERE consumed_at_ms >= expires_at_ms`); err != nil {
		return err
	}
	_, err := conn.ExecContext(ctx, actionConsumedInsideInterval)
	return err
}
