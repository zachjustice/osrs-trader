package journal

import (
	"context"
	"database/sql"
)

func upgradeV27ToV28(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	_, err := conn.ExecContext(ctx, `CREATE TABLE billing_increases (
 increase_id TEXT PRIMARY KEY,
 user_id TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
 mutation_key TEXT NOT NULL,
 characters INTEGER NOT NULL CHECK(characters IN (3,5,7)),
 target_character_id TEXT,
 subscription_id TEXT NOT NULL,
 invoice_id TEXT NOT NULL DEFAULT '',
 status TEXT NOT NULL CHECK(status IN ('pending','completed','failed')),
 created_at_ms INTEGER NOT NULL,
 target_superseded INTEGER NOT NULL DEFAULT 0,
 FOREIGN KEY (user_id,target_character_id) REFERENCES characters(user_id,character_id),
 UNIQUE(user_id,mutation_key)
);
CREATE UNIQUE INDEX billing_one_pending_increase ON billing_increases(user_id) WHERE status='pending';`)
	return err
}
