package journal

import (
	"context"
	"database/sql"
)

func upgradeV30ToV31(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	_, err := conn.ExecContext(ctx, `ALTER TABLE billing_futures ADD COLUMN kept_character_ids TEXT NOT NULL DEFAULT '[]';
 ALTER TABLE billing_futures ADD COLUMN reduction INTEGER NOT NULL DEFAULT 0 CHECK(reduction IN (0,1));
 CREATE TABLE billing_reduction_mutations (user_id TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE, mutation_key TEXT NOT NULL, revision INTEGER NOT NULL, quantity INTEGER NOT NULL, kept_character_ids TEXT NOT NULL, result_revision INTEGER NOT NULL, PRIMARY KEY(user_id,mutation_key));`)
	return err
}
