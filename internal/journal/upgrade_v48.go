package journal

import (
	"context"
	"database/sql"
	"fmt"
)

// The slot side of the v43 invariant: a slot with an open assignment refuses
// retirement. A journal already holding an open assignment on a retired slot
// has no faithful repair, as at v43, so the upgrade refuses it and leaves the
// journal at v47 for the operator to fix.
func upgradeV47ToV48(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	var invalid int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM character_assignments a
		JOIN character_slots s ON s.user_id = a.user_id AND s.slot_id = a.slot_id
		WHERE a.ended_at_ms IS NULL AND s.retired_at_ms IS NOT NULL`).Scan(&invalid); err != nil {
		return err
	}
	if invalid > 0 {
		return fmt.Errorf("journal: %d character_assignments rows are open on a retired slot", invalid)
	}
	_, err := conn.ExecContext(ctx, retiringSlotInvariant)
	return err
}
