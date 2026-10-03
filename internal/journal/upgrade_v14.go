package journal

import (
	"context"
	"database/sql"
)

// upgradeV13ToV14 adds ge_offers.first_state and first_qty_filled (issue #133)
// together with the table-level CHECKs and the write-once trigger that go with
// them. ALTER TABLE ... ADD COLUMN cannot add a table CHECK, so the table is
// rebuilt the documented way -- create new, copy, drop old, rename, recreate
// indexes and triggers -- which is safe here because upgrades run with foreign
// keys off (see upgradeStep) and ge_offer_observations references ge_offers by
// name. The DDL below is frozen at version 14: do not edit it to follow later
// schema changes; add a new step instead.
//
// Backfill: an adopted Offer must now carry its establishing progress, but v13
// never recorded it, so the Offer's current state and fill stand in. Pairing
// for an Offer adopted before the upgrade therefore compares against its
// current row, exactly as it did before v14.
func upgradeV13ToV14(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	for _, stmt := range []string{
		`CREATE TABLE ge_offers_v14 (
    user_id         TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    uuid            TEXT NOT NULL,
    device_id       TEXT,
    item_id         INTEGER NOT NULL,
    item_name       TEXT NOT NULL,
    is_buy          INTEGER NOT NULL CHECK (is_buy IN (0, 1)),
    price           INTEGER NOT NULL CHECK (price >= 0),
    qty_filled      INTEGER NOT NULL CHECK (qty_filled >= 0),
    qty_total       INTEGER NOT NULL CHECK (qty_total >= 0),
    slot            INTEGER,
    state           TEXT NOT NULL,
    completed_at_ms INTEGER CHECK (completed_at_ms IS NULL OR completed_at_ms >= 0),
    posted_at_ms    INTEGER CHECK (posted_at_ms IS NULL OR posted_at_ms >= 0),
    imported_at_ms  INTEGER NOT NULL CHECK (imported_at_ms >= 0),
    spent           INTEGER CHECK (spent IS NULL OR spent >= 0),
    origin          TEXT NOT NULL DEFAULT 'imported' CHECK (origin IN ('posted', 'adopted', 'imported')),
    departed        INTEGER NOT NULL DEFAULT 0 CHECK (departed IN (0, 1)),
    pairing         TEXT NOT NULL DEFAULT 'none' CHECK (pairing IN ('none', 'paired', 'ambiguous')),
    duplicate_of    TEXT,
    first_state     TEXT,
    first_qty_filled INTEGER CHECK (first_qty_filled IS NULL OR first_qty_filled >= 0),
    PRIMARY KEY (user_id, uuid),
    FOREIGN KEY (user_id, device_id) REFERENCES plugin_devices (user_id, device_id),
    FOREIGN KEY (user_id, duplicate_of) REFERENCES ge_offers (user_id, uuid),
    CHECK ((pairing = 'paired') = (duplicate_of IS NOT NULL)),
    CHECK ((origin = 'adopted') = (first_state IS NOT NULL AND first_qty_filled IS NOT NULL)),
    CHECK ((first_state IS NULL) = (first_qty_filled IS NULL))
) WITHOUT ROWID`,
		`INSERT INTO ge_offers_v14 (user_id, uuid, device_id, item_id, item_name, is_buy, price, qty_filled, qty_total,
    slot, state, completed_at_ms, posted_at_ms, imported_at_ms, spent, origin, departed, pairing, duplicate_of,
    first_state, first_qty_filled)
SELECT user_id, uuid, device_id, item_id, item_name, is_buy, price, qty_filled, qty_total,
    slot, state, completed_at_ms, posted_at_ms, imported_at_ms, spent, origin, departed, pairing, duplicate_of,
    CASE WHEN origin = 'adopted' THEN state END,
    CASE WHEN origin = 'adopted' THEN qty_filled END
FROM ge_offers`,
		`DROP TABLE ge_offers`,
		`ALTER TABLE ge_offers_v14 RENAME TO ge_offers`,
		`CREATE INDEX offers_user_item
    ON ge_offers (user_id, item_id, completed_at_ms)`,
		`CREATE TRIGGER ge_offers_origin_immutable
    BEFORE UPDATE OF origin ON ge_offers
    WHEN NEW.origin IS NOT OLD.origin
BEGIN
    SELECT RAISE(ABORT, 'ge_offers.origin is immutable');
END`,
		`CREATE TRIGGER ge_offers_departed_one_way
    BEFORE UPDATE OF departed ON ge_offers
    WHEN OLD.departed = 1 AND NEW.departed = 0
BEGIN
    SELECT RAISE(ABORT, 'ge_offers.departed cannot be cleared');
END`,
		`CREATE TRIGGER ge_offers_pairing_set_once
    BEFORE UPDATE OF pairing, duplicate_of ON ge_offers
    WHEN OLD.pairing <> 'none'
     AND (NEW.pairing IS NOT OLD.pairing OR NEW.duplicate_of IS NOT OLD.duplicate_of)
BEGIN
    SELECT RAISE(ABORT, 'ge_offers.pairing is set once');
END`,
		`CREATE TRIGGER ge_offers_first_progress_set_once
    BEFORE UPDATE OF first_state, first_qty_filled ON ge_offers
    WHEN NEW.first_state IS NOT OLD.first_state OR NEW.first_qty_filled IS NOT OLD.first_qty_filled
BEGIN
    SELECT RAISE(ABORT, 'ge_offers.first_progress is set once');
END`,
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}
