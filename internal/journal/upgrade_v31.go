package journal

import (
	"context"
	"database/sql"
)

func upgradeV30ToV31(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	_, err := conn.ExecContext(ctx, `CREATE TABLE billing_interval_mutations (user_id TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE, mutation_key TEXT NOT NULL, revision INTEGER NOT NULL, interval TEXT NOT NULL CHECK(interval IN ('monthly','annual')), result_revision INTEGER NOT NULL, PRIMARY KEY(user_id,mutation_key));`)
	return err
}
