package journal

import (
	"context"
	"database/sql"
	"fmt"
)

// The triggers check only later writes. An open assignment on a retired slot
// has no faithful repair -- ending it would drop a Character's access the
// operator may mean to keep -- so the upgrade refuses it and leaves the
// journal at v42 for the operator to fix.
func upgradeV42ToV43(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	var invalid int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM character_assignments a
		JOIN character_slots s ON s.user_id = a.user_id AND s.slot_id = a.slot_id
		WHERE a.ended_at_ms IS NULL AND s.retired_at_ms IS NOT NULL`).Scan(&invalid); err != nil {
		return err
	}
	if invalid > 0 {
		return fmt.Errorf("journal: %d character_assignments rows are open on a retired slot", invalid)
	}
	_, err := conn.ExecContext(ctx, retiredSlotInvariant)
	return err
}
