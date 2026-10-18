package journal

import (
	"context"
	"database/sql"
	"fmt"
)

// upgradeV24ToV25 adds the Free tier's Usage windows, ideas, uses and
// allocated buys. No earlier build metered advice, so there is nothing to
// backfill. The statements are frozen at version 25.
func upgradeV24ToV25(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	if _, err := conn.ExecContext(ctx, usageSchemaV25); err != nil {
		return fmt.Errorf("add free usage accounting: %w", err)
	}
	return nil
}

const usageSchemaV25 = `
CREATE TABLE IF NOT EXISTS usage_windows (
    user_id      TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    opened_at_ms INTEGER NOT NULL CHECK (opened_at_ms >= 0),
    ends_at_ms   INTEGER NOT NULL,
    PRIMARY KEY (user_id, opened_at_ms),
    CHECK (ends_at_ms = opened_at_ms + 86400000)
) WITHOUT ROWID;

CREATE TRIGGER IF NOT EXISTS usage_windows_never_overlap
    BEFORE INSERT ON usage_windows
    WHEN EXISTS (SELECT 1 FROM usage_windows w WHERE w.user_id = NEW.user_id
        AND w.opened_at_ms < NEW.ends_at_ms AND NEW.opened_at_ms < w.ends_at_ms)
BEGIN
    SELECT RAISE(ABORT, 'usage windows never overlap');
END;

CREATE TABLE IF NOT EXISTS usage_ideas (
    user_id             TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    window_opened_at_ms INTEGER NOT NULL,
    character_id        TEXT NOT NULL,
    item_id             INTEGER NOT NULL CHECK (item_id > 0),
    first_served_at_ms  INTEGER NOT NULL,
    last_served_at_ms   INTEGER NOT NULL,
    PRIMARY KEY (user_id, window_opened_at_ms, character_id, item_id),
    FOREIGN KEY (user_id, window_opened_at_ms) REFERENCES usage_windows (user_id, opened_at_ms),
    FOREIGN KEY (user_id, character_id) REFERENCES characters (user_id, character_id),
    CHECK (window_opened_at_ms <= first_served_at_ms AND first_served_at_ms <= last_served_at_ms
        AND last_served_at_ms < window_opened_at_ms + 86400000)
) WITHOUT ROWID;

CREATE INDEX IF NOT EXISTS usage_ideas_by_item
    ON usage_ideas (user_id, character_id, item_id, first_served_at_ms);

CREATE TABLE IF NOT EXISTS usage_uses (
    user_id             TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    window_opened_at_ms INTEGER NOT NULL,
    character_id        TEXT NOT NULL,
    item_id             INTEGER NOT NULL,
    recorded_at_ms      INTEGER NOT NULL CHECK (recorded_at_ms >= 0),
    PRIMARY KEY (user_id, window_opened_at_ms, character_id, item_id),
    FOREIGN KEY (user_id, window_opened_at_ms, character_id, item_id)
        REFERENCES usage_ideas (user_id, window_opened_at_ms, character_id, item_id)
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS usage_allocated_buys (
    user_id             TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    character_id        TEXT NOT NULL,
    offer_uuid          TEXT NOT NULL,
    window_opened_at_ms INTEGER NOT NULL,
    item_id             INTEGER NOT NULL,
    allocated_at_ms     INTEGER NOT NULL CHECK (allocated_at_ms >= 0),
    PRIMARY KEY (user_id, character_id, offer_uuid),
    FOREIGN KEY (user_id, character_id, offer_uuid) REFERENCES ge_offers (user_id, character_id, uuid),
    FOREIGN KEY (user_id, window_opened_at_ms, character_id, item_id)
        REFERENCES usage_uses (user_id, window_opened_at_ms, character_id, item_id)
) WITHOUT ROWID;

CREATE TRIGGER IF NOT EXISTS usage_allocated_buys_counted_buy
    BEFORE INSERT ON usage_allocated_buys
    WHEN NOT EXISTS (SELECT 1 FROM ge_offers o WHERE o.user_id = NEW.user_id
        AND o.character_id = NEW.character_id AND o.uuid = NEW.offer_uuid
        AND o.is_buy = 1 AND o.pairing = 'none' AND o.item_id = NEW.item_id)
BEGIN
    SELECT RAISE(ABORT, 'an allocated buy is a counted buy Offer of its use''s item');
END;
`
