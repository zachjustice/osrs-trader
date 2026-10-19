package journal

import (
	"context"
	"database/sql"
)

func upgradeV29ToV30(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	_, err := conn.ExecContext(ctx, `ALTER TABLE billing_accounts ADD COLUMN future_revision INTEGER NOT NULL DEFAULT 0;
CREATE TABLE billing_futures (user_id TEXT PRIMARY KEY REFERENCES users(user_id) ON DELETE CASCADE, subscription_id TEXT NOT NULL, quantity INTEGER NOT NULL CHECK(quantity BETWEEN 1 AND 4), interval TEXT NOT NULL CHECK(interval IN ('monthly','annual')), renew INTEGER NOT NULL CHECK(renew IN (0,1)), effective_at_ms INTEGER NOT NULL);
CREATE TABLE billing_future_mutations (user_id TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE, mutation_key TEXT NOT NULL, revision INTEGER NOT NULL, renew INTEGER NOT NULL CHECK(renew IN (0,1)), result_revision INTEGER NOT NULL, PRIMARY KEY(user_id,mutation_key));`)
	return err
}
