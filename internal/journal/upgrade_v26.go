package journal

import (
	"context"
	"database/sql"
)

func upgradeV25ToV26(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	_, err := conn.ExecContext(ctx, billingSchemaV26)
	return err
}

const billingSchemaV26 = `
CREATE TABLE billing_accounts (
 user_id TEXT PRIMARY KEY REFERENCES users(user_id) ON DELETE CASCADE,
 customer_id TEXT UNIQUE,
 subscription_id TEXT UNIQUE,
 subscription_status TEXT,
 interval TEXT CHECK (interval IS NULL OR interval IN ('monthly','annual')),
 capacity INTEGER NOT NULL DEFAULT 0 CHECK (capacity IN (0,1,3,5,7)),
 period_end_ms INTEGER,
 reconciliation_seq INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE billing_purchases (
 purchase_id TEXT PRIMARY KEY,
 user_id TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
 mutation_key TEXT NOT NULL,
 characters INTEGER NOT NULL CHECK (characters IN (1,3,5,7)),
 interval TEXT NOT NULL CHECK (interval IN ('monthly','annual')),
 target_character_id TEXT,
 session_id TEXT UNIQUE,
 checkout_url TEXT,
 status TEXT NOT NULL CHECK (status IN ('pending','completed','abandoned','failed')),
 created_at_ms INTEGER NOT NULL,
 FOREIGN KEY (user_id,target_character_id) REFERENCES characters(user_id,character_id),
 UNIQUE (user_id,mutation_key)
);
CREATE UNIQUE INDEX billing_one_pending_purchase ON billing_purchases(user_id) WHERE status='pending';
CREATE TABLE billing_events (
 event_id TEXT PRIMARY KEY,
 customer_id TEXT,
 applied_at_ms INTEGER NOT NULL
);
CREATE TABLE billing_contexts (
 handle_digest BLOB PRIMARY KEY,
 characters INTEGER NOT NULL CHECK(characters IN (1,3,5,7)),
 interval TEXT NOT NULL CHECK(interval IN ('monthly','annual')),
 target_character_id TEXT,
 expires_at_ms INTEGER NOT NULL
);
`
