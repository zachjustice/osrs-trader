package journal

import (
	"context"
	"database/sql"
)

// The weekly allowance starts empty, including allocations tied to daily uses.
func upgradeV57ToV58(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	_, err := conn.ExecContext(ctx, `
DROP TABLE usage_allocated_buys;
DROP TABLE usage_uses;
DROP TABLE usage_ideas;
DROP TABLE usage_windows;
`+usageSchemaV58)
	return err
}
