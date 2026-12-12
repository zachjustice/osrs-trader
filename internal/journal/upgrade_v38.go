package journal

import (
	"context"
	"database/sql"
)

// Every Character starts at revision 0; from here on each change to its
// Offers or their Observations moves it, whichever process makes the change.
// The new index serves each item's last buy and sell price.
func upgradeV37ToV38(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	for _, stmt := range []string{
		`CREATE INDEX offers_character_item_last_move
    ON ge_offers (user_id, character_id, item_id, is_buy, COALESCE(completed_at_ms, posted_at_ms, 0))
    WHERE pairing = 'none'`,
		`ALTER TABLE characters ADD COLUMN offer_revision INTEGER NOT NULL DEFAULT 0 CHECK (offer_revision >= 0)`,
		`CREATE TRIGGER ge_offers_insert_revision
    AFTER INSERT ON ge_offers
BEGIN
    UPDATE characters SET offer_revision = offer_revision + 1
    WHERE user_id = NEW.user_id AND character_id = NEW.character_id;
END`,
		`CREATE TRIGGER ge_offers_update_revision
    AFTER UPDATE ON ge_offers
BEGIN
    UPDATE characters SET offer_revision = offer_revision + 1
    WHERE (user_id = NEW.user_id AND character_id = NEW.character_id)
       OR (user_id = OLD.user_id AND character_id = OLD.character_id);
END`,
		`CREATE TRIGGER ge_offers_delete_revision
    AFTER DELETE ON ge_offers
BEGIN
    UPDATE characters SET offer_revision = offer_revision + 1
    WHERE user_id = OLD.user_id AND character_id = OLD.character_id;
END`,
		`CREATE TRIGGER ge_offer_observations_insert_revision
    AFTER INSERT ON ge_offer_observations
BEGIN
    UPDATE characters SET offer_revision = offer_revision + 1
    WHERE user_id = NEW.user_id AND character_id = NEW.character_id;
END`,
		`CREATE TRIGGER ge_offer_observations_delete_revision
    AFTER DELETE ON ge_offer_observations
BEGIN
    UPDATE characters SET offer_revision = offer_revision + 1
    WHERE user_id = OLD.user_id AND character_id = OLD.character_id;
END`,
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}
