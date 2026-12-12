package journal

import (
	"context"
	"database/sql"
)

// SQLite cannot widen a CHECK constraint in place. Keep every existing intent,
// including invoice-less pending rows; the billing sweep decides their fate
// only after checking Stripe.
func upgradeV38ToV39(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	_, err := conn.ExecContext(ctx, `ALTER TABLE billing_increases RENAME TO billing_increases_old;
CREATE TABLE billing_increases (
 increase_id TEXT PRIMARY KEY,
 user_id TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
 mutation_key TEXT NOT NULL,
 characters INTEGER NOT NULL CHECK(characters IN (3,5,7)),
 target_character_id TEXT,
 subscription_id TEXT NOT NULL,
 invoice_id TEXT NOT NULL DEFAULT '',
 status TEXT NOT NULL CHECK(status IN ('pending','completed','failed','failed_unsent')),
 created_at_ms INTEGER NOT NULL,
 target_superseded INTEGER NOT NULL DEFAULT 0,
 proration_date INTEGER NOT NULL DEFAULT 0,
 FOREIGN KEY (user_id,target_character_id) REFERENCES characters(user_id,character_id),
 UNIQUE(user_id,mutation_key)
);
INSERT INTO billing_increases(increase_id,user_id,mutation_key,characters,target_character_id,subscription_id,invoice_id,status,created_at_ms,target_superseded,proration_date)
 SELECT increase_id,user_id,mutation_key,characters,target_character_id,subscription_id,invoice_id,status,created_at_ms,target_superseded,proration_date FROM billing_increases_old;
DROP TABLE billing_increases_old;
CREATE UNIQUE INDEX billing_one_pending_increase ON billing_increases(user_id) WHERE status='pending';`)
	return err
}
