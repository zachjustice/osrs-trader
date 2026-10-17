package journal

import (
	"context"
	"database/sql"
	"fmt"
)

// upgradeV23ToV24 gives Character slots their Reassignment cooldown and
// retirement. No build before this version granted a purchased slot, so no
// slot has a clock or a retirement to backfill. The statements are frozen at
// version 24.
func upgradeV23ToV24(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	for _, stmt := range []string{
		`ALTER TABLE character_slots ADD COLUMN cooldown_ends_at_ms INTEGER CHECK (cooldown_ends_at_ms IS NULL OR (kind = 'purchased' AND cooldown_ends_at_ms > created_at_ms))`,
		`ALTER TABLE character_slots ADD COLUMN retired_at_ms INTEGER CHECK (retired_at_ms IS NULL OR (kind = 'purchased' AND retired_at_ms >= created_at_ms))`,
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("add character slot clocks: %w", err)
		}
	}
	return nil
}
