package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// LegacyCharacterMapping names who a Portfolio recorded before Characters
// existed belongs to: one Account, the RuneLite account hash of the Character
// that traded it (read from the Plugin's local binding) and that Character's
// display name. The upgrade to version 22 attributes every trading record to
// that Character and to nothing else.
//
// It is an explicit operator input because nothing in a version 21 journal
// says which Character a record came from, and the first login after the
// upgrade is not evidence of it either.
type LegacyCharacterMapping struct {
	userID      auth.UserID
	accountHash AccountHash
	displayName string
}

// ErrInvalidLegacyCharacterMapping rejects a mapping without an Account or
// with a display name that cannot be stored.
var ErrInvalidLegacyCharacterMapping = errors.New("journal: a legacy Character mapping needs an Account id and a display name of at most 64 characters")

// NewLegacyCharacterMapping validates the operator's mapping. The hash is
// already parsed, so -1 and non-canonical spellings never reach it.
func NewLegacyCharacterMapping(userID auth.UserID, accountHash AccountHash, displayName string) (LegacyCharacterMapping, error) {
	name, ok := NormalizeCharacterDisplayName(displayName)
	if strings.TrimSpace(string(userID)) == "" || !ok || name == "" {
		return LegacyCharacterMapping{}, ErrInvalidLegacyCharacterMapping
	}
	return LegacyCharacterMapping{userID: userID, accountHash: accountHash, displayName: name}, nil
}

// WithLegacyCharacterMapping supplies the mapping the upgrade to version 22
// needs when the journal holds trading records. Open refuses it for a journal
// that is not about to take that step, so a mapping is never silently unused.
func WithLegacyCharacterMapping(m LegacyCharacterMapping) Option {
	return func(o *openOptions) error {
		o.legacyCharacter = &m
		return nil
	}
}

// LegacyPortfolioError refuses to upgrade a journal whose trading records
// predate Characters when no mapping names their Character. Nothing about
// the journal has changed when it is returned.
type LegacyPortfolioError struct {
	JournalPath string
	// Owners are the Accounts that own trading records, in id order.
	Owners []auth.UserID
}

func (e *LegacyPortfolioError) Error() string {
	owners := make([]string, len(e.Owners))
	for i, o := range e.Owners {
		owners[i] = string(o)
	}
	return fmt.Sprintf("%s holds trading records from before Characters existed (account %s), and this binary will not guess which Character they belong to. "+
		"Upgrade it once by naming that Character: "+
		"flip journal upgrade --user <account id> --account-hash <RuneLite account hash> --display-name <name>. "+
		"Refusing to change the journal.", e.JournalPath, strings.Join(owners, ", "))
}

// legacyPortfolioTables are the tables whose rows are trading records in every
// schema version an upgrade starts from; runs is the version 15 name of
// recommendations.
var legacyPortfolioTables = []string{"runs", "recommendations", "suggestions", "ge_offers",
	"ge_offer_observations", "decisions", "flip_overrides", "notified_fills"}

// legacyPortfolioOwners returns the Accounts that own trading records in a
// journal from before version 22, in id order.
func legacyPortfolioOwners(ctx context.Context, q rowQuerier) ([]auth.UserID, error) {
	rows, err := q.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		return nil, fmt.Errorf("journal: inspect trading tables: %w", err)
	}
	present := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return nil, fmt.Errorf("journal: inspect trading tables: %w", err)
		}
		present[name] = true
	}
	rows.Close()
	var selects []string
	for _, table := range legacyPortfolioTables {
		if present[table] {
			selects = append(selects, "SELECT user_id FROM "+table)
		}
	}
	if len(selects) == 0 {
		return nil, nil
	}
	rows, err = q.QueryContext(ctx, strings.Join(selects, " UNION ")+" ORDER BY 1")
	if err != nil {
		return nil, fmt.Errorf("journal: find trading record owners: %w", err)
	}
	defer rows.Close()
	var owners []auth.UserID
	for rows.Next() {
		var owner string
		if err := rows.Scan(&owner); err != nil {
			return nil, fmt.Errorf("journal: find trading record owners: %w", err)
		}
		owners = append(owners, auth.UserID(owner))
	}
	return owners, rows.Err()
}

// characterUpgradeVersion is the schema version that first keeps a Portfolio
// per Character.
const characterUpgradeVersion = 22

// checkLegacyCharacterMapping runs before Open backs up or changes a journal:
// a populated journal crossing version 22 needs a mapping, and a mapping
// needs a journal about to cross it.
func checkLegacyCharacterMapping(journalPath string, stored, target int, mapping *LegacyCharacterMapping) error {
	crossing := stored > 0 && stored < characterUpgradeVersion && target >= characterUpgradeVersion
	if mapping != nil && !crossing {
		return fmt.Errorf("journal: a legacy Character mapping applies only to upgrading a journal from before schema version %d; %s is at version %d, so it was not applied",
			characterUpgradeVersion, journalPath, stored)
	}
	if !crossing || mapping != nil {
		return nil
	}
	db, err := sql.Open("sqlite", journalPath+"?_busy_timeout=5000")
	if err != nil {
		return fmt.Errorf("journal: inspect %s: %w", journalPath, err)
	}
	defer db.Close()
	owners, err := legacyPortfolioOwners(context.Background(), db)
	if err != nil {
		return err
	}
	if len(owners) > 0 {
		return &LegacyPortfolioError{JournalPath: journalPath, Owners: owners}
	}
	return nil
}

// upgradeV21ToV22 keeps each Character's Portfolio separate: every trading
// table gains character_id, and every key, uniqueness constraint and
// relationship between trading rows gains it beside user_id. SQLite cannot
// change a key in place, so each table is rebuilt (create, copy, drop,
// rename), which is safe because upgrades run with foreign keys off.
//
// A journal without trading records needs no mapping, and its Accounts stay
// without a Character. Otherwise every record must belong to the Account the
// mapping names; that Account's mapped Character is linked (or found by its
// hash), made the Primary character and given the free slot, and its observed
// membership starts as the old membership preference. Identifiers, timestamps,
// duplicate relationships and AUTOINCREMENT counters are kept. Stored replay
// responses and the idempotency keys that would replay them are retired: they
// were rendered without a Character and are never sent again, while the
// Recommendations and their effective inputs stay. The statements are frozen
// at version 22.
func upgradeV21ToV22(ctx context.Context, conn *sql.Conn, env upgradeEnv) error {
	owners, err := legacyPortfolioOwners(ctx, conn)
	if err != nil {
		return err
	}
	characterID := ""
	switch mapping := env.legacyCharacter; {
	case mapping == nil && len(owners) > 0:
		return &LegacyPortfolioError{JournalPath: "the journal", Owners: owners}
	case mapping == nil:
	case len(owners) == 0:
		return errors.New("the legacy Character mapping names an Account, but the journal holds no trading records to map")
	case len(owners) > 1 || owners[0] != mapping.userID:
		return errors.New("the journal holds trading records of an Account the legacy Character mapping does not name")
	default:
		if characterID, err = linkLegacyCharacter(ctx, conn, *mapping, upgradeClock().UnixMilli()); err != nil {
			return err
		}
	}

	for _, stmt := range []string{
		`CREATE TABLE recommendations_v22 (
    recommendation_id                INTEGER PRIMARY KEY AUTOINCREMENT
                          CHECK (recommendation_id > 0 AND recommendation_id <= 9007199254740991),
    user_id               TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    character_id          TEXT NOT NULL,
    created_at_ms         INTEGER NOT NULL CHECK (created_at_ms >= 0),
    score_generated_at_ms INTEGER CHECK (score_generated_at_ms IS NULL OR score_generated_at_ms >= 0),
    source                TEXT NOT NULL CHECK (source IN ('import', 'cli', 'recommendation')),
    git_sha               TEXT NOT NULL,
    semantics             INTEGER NOT NULL,
    config_json           TEXT NOT NULL CHECK (json_valid(config_json)),
    request_key           TEXT,
    request_hash          TEXT,
    response_json         TEXT CHECK (response_json IS NULL OR json_valid(response_json)),
    preferences_version   INTEGER,
    UNIQUE (user_id, character_id, recommendation_id),
    FOREIGN KEY (user_id, character_id) REFERENCES characters (user_id, character_id)
)`,
		`CREATE TABLE suggestions_v22 (
    user_id       TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    character_id  TEXT NOT NULL,
    recommendation_id        INTEGER NOT NULL,
    item_id       INTEGER NOT NULL,
    name          TEXT NOT NULL,
    buy_price     INTEGER NOT NULL CHECK (buy_price >= 0),
    sell_price    INTEGER NOT NULL CHECK (sell_price >= 0),
    qty           INTEGER NOT NULL CHECK (qty >= 0),
    net_unit      REAL NOT NULL,
    e_profit      REAL NOT NULL,
    p_buy         REAL NOT NULL CHECK (p_buy BETWEEN 0 AND 1),
    p_sell        REAL NOT NULL CHECK (p_sell BETWEEN 0 AND 1),
    p_buy_lcb     REAL CHECK (p_buy_lcb IS NULL OR p_buy_lcb BETWEEN 0 AND 1),
    p_sell_lcb    REAL CHECK (p_sell_lcb IS NULL OR p_sell_lcb BETWEEN 0 AND 1),
    ess_buy       REAL CHECK (ess_buy IS NULL OR ess_buy >= 0),
    ess_sell      REAL CHECK (ess_sell IS NULL OR ess_sell >= 0),
    q             REAL NOT NULL,
    horizon_hours REAL NOT NULL CHECK (horizon_hours > 0),
    sell_window_hours   REAL CHECK (sell_window_hours IS NULL OR sell_window_hours > 0),
    expected_hold_h     REAL CHECK (expected_hold_h IS NULL OR expected_hold_h >= 0),
    expected_buy_wait_h REAL CHECK (expected_buy_wait_h IS NULL OR expected_buy_wait_h >= 0),
    PRIMARY KEY (user_id, character_id, recommendation_id, item_id),
    FOREIGN KEY (user_id, character_id, recommendation_id)
        REFERENCES recommendations (user_id, character_id, recommendation_id) ON DELETE CASCADE
) WITHOUT ROWID`,
		`CREATE TABLE ge_offers_v22 (
    user_id         TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    character_id    TEXT NOT NULL,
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
    PRIMARY KEY (user_id, character_id, uuid),
    FOREIGN KEY (user_id, character_id) REFERENCES characters (user_id, character_id),
    FOREIGN KEY (user_id, device_id) REFERENCES plugin_devices (user_id, device_id),
    FOREIGN KEY (user_id, character_id, duplicate_of) REFERENCES ge_offers (user_id, character_id, uuid),
    CHECK ((pairing = 'paired') = (duplicate_of IS NOT NULL)),
    CHECK ((origin = 'adopted') = (first_state IS NOT NULL AND first_qty_filled IS NOT NULL)),
    CHECK ((first_state IS NULL) = (first_qty_filled IS NULL))
) WITHOUT ROWID`,
		`CREATE TABLE ge_offer_observations_v22 (
    user_id           TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    character_id      TEXT NOT NULL,
    event_id          TEXT NOT NULL,
    device_id         TEXT,
    offer_uuid        TEXT NOT NULL,
    offer_seq         INTEGER NOT NULL CHECK (offer_seq >= 0),
    observed_at_ms    INTEGER NOT NULL CHECK (observed_at_ms >= 0),
    qty_filled        INTEGER CHECK (qty_filled IS NULL OR qty_filled >= 0),
    spent             INTEGER CHECK (spent IS NULL OR spent >= 0),
    state             TEXT NOT NULL,
    kind              TEXT NOT NULL CHECK (kind IN ('posted', 'fill_change', 'snapshot', 'terminal', 'departed')),
    unresolved_reason TEXT CHECK (unresolved_reason IS NULL
                           OR unresolved_reason IN ('identity_mismatch', 'inconsistent_progress', 'ambiguous_duplicate')),
    submitted_parent  TEXT CHECK (submitted_parent IS NULL
                           OR (json_valid(submitted_parent) AND length(submitted_parent) <= 4096)),
    received_at_ms    INTEGER NOT NULL CHECK (received_at_ms >= 0),
    PRIMARY KEY (user_id, character_id, event_id),
    CHECK (kind = 'departed' OR qty_filled IS NOT NULL),
    CHECK (submitted_parent IS NULL OR unresolved_reason IS NOT NULL),
    FOREIGN KEY (user_id, character_id, offer_uuid) REFERENCES ge_offers (user_id, character_id, uuid) ON DELETE CASCADE,
    FOREIGN KEY (user_id, device_id) REFERENCES plugin_devices (user_id, device_id)
) WITHOUT ROWID`,
		`CREATE TABLE decisions_v22 (
    row_id        INTEGER PRIMARY KEY AUTOINCREMENT
                  CHECK (row_id > 0 AND row_id <= 9007199254740991),
    user_id       TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    character_id  TEXT NOT NULL,
    device_id     TEXT,
    decided_at_ms INTEGER NOT NULL CHECK (decided_at_ms >= 0),
    recommendation_id        INTEGER NOT NULL,
    item_id       INTEGER NOT NULL,
    action        TEXT NOT NULL CHECK (action IN ('accept', 'skip')),
    buy           INTEGER NOT NULL CHECK (buy >= 0),
    sell          INTEGER NOT NULL CHECK (sell >= 0),
    qty           INTEGER NOT NULL CHECK (qty >= 0),
    net_unit      REAL NOT NULL,
    offer_uuid    TEXT,
    decision_id   TEXT NOT NULL CHECK (length(decision_id) BETWEEN 1 AND 128),
    FOREIGN KEY (user_id, character_id, recommendation_id)
        REFERENCES recommendations (user_id, character_id, recommendation_id) ON DELETE CASCADE,
    FOREIGN KEY (user_id, character_id, offer_uuid) REFERENCES ge_offers (user_id, character_id, uuid),
    FOREIGN KEY (user_id, device_id) REFERENCES plugin_devices (user_id, device_id)
)`,
		`CREATE TABLE flip_overrides_v22 (
    user_id       TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    character_id  TEXT NOT NULL,
    uuid          TEXT NOT NULL,
    override      TEXT NOT NULL CHECK (override IN ('not_flip', 'force_flip')),
    updated_at_ms INTEGER NOT NULL CHECK (updated_at_ms >= 0),
    PRIMARY KEY (user_id, character_id, uuid),
    FOREIGN KEY (user_id, character_id, uuid) REFERENCES ge_offers (user_id, character_id, uuid) ON DELETE CASCADE
) WITHOUT ROWID`,
		`CREATE TABLE notified_fills_v22 (
    user_id        TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    character_id   TEXT NOT NULL,
    uuid           TEXT NOT NULL,
    notified_at_ms INTEGER NOT NULL CHECK (notified_at_ms >= 0),
    PRIMARY KEY (user_id, character_id, uuid),
    FOREIGN KEY (user_id, character_id, uuid) REFERENCES ge_offers (user_id, character_id, uuid) ON DELETE CASCADE
) WITHOUT ROWID`,
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("create character-scoped trading tables: %w", err)
		}
	}
	for _, stmt := range []string{
		`INSERT INTO recommendations_v22 (recommendation_id, user_id, character_id, created_at_ms, score_generated_at_ms, source, git_sha, semantics, config_json, request_key, request_hash, response_json, preferences_version)
    SELECT recommendation_id, user_id, ?1, created_at_ms, score_generated_at_ms, source, git_sha, semantics, config_json, NULL, request_hash, NULL, preferences_version FROM recommendations`,
		`INSERT INTO suggestions_v22 (user_id, character_id, recommendation_id, item_id, name, buy_price, sell_price, qty, net_unit, e_profit, p_buy, p_sell, p_buy_lcb, p_sell_lcb, ess_buy, ess_sell, q, horizon_hours, sell_window_hours, expected_hold_h, expected_buy_wait_h)
    SELECT user_id, ?1, recommendation_id, item_id, name, buy_price, sell_price, qty, net_unit, e_profit, p_buy, p_sell, p_buy_lcb, p_sell_lcb, ess_buy, ess_sell, q, horizon_hours, sell_window_hours, expected_hold_h, expected_buy_wait_h FROM suggestions`,
		`INSERT INTO ge_offers_v22 (user_id, character_id, uuid, device_id, item_id, item_name, is_buy, price, qty_filled, qty_total, slot, state, completed_at_ms, posted_at_ms, imported_at_ms, spent, origin, departed, pairing, duplicate_of, first_state, first_qty_filled)
    SELECT user_id, ?1, uuid, device_id, item_id, item_name, is_buy, price, qty_filled, qty_total, slot, state, completed_at_ms, posted_at_ms, imported_at_ms, spent, origin, departed, pairing, duplicate_of, first_state, first_qty_filled FROM ge_offers`,
		`INSERT INTO ge_offer_observations_v22 (user_id, character_id, event_id, device_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, spent, state, kind, unresolved_reason, submitted_parent, received_at_ms)
    SELECT user_id, ?1, event_id, device_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, spent, state, kind, unresolved_reason, submitted_parent, received_at_ms FROM ge_offer_observations`,
		`INSERT INTO decisions_v22 (row_id, user_id, character_id, device_id, decided_at_ms, recommendation_id, item_id, action, buy, sell, qty, net_unit, offer_uuid, decision_id)
    SELECT row_id, user_id, ?1, device_id, decided_at_ms, recommendation_id, item_id, action, buy, sell, qty, net_unit, offer_uuid, decision_id FROM decisions`,
		`INSERT INTO flip_overrides_v22 (user_id, character_id, uuid, override, updated_at_ms)
    SELECT user_id, ?1, uuid, override, updated_at_ms FROM flip_overrides`,
		`INSERT INTO notified_fills_v22 (user_id, character_id, uuid, notified_at_ms)
    SELECT user_id, ?1, uuid, notified_at_ms FROM notified_fills`,
	} {
		if _, err := conn.ExecContext(ctx, stmt, characterID); err != nil {
			return fmt.Errorf("copy trading records: %w", err)
		}
	}
	for _, table := range []string{"recommendations", "decisions"} {
		if _, err := conn.ExecContext(ctx, `DELETE FROM sqlite_sequence WHERE name = ?`, table+"_v22"); err != nil {
			return fmt.Errorf("carry %s identity counter: %w", table, err)
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO sqlite_sequence (name, seq)
			SELECT ?, seq FROM sqlite_sequence WHERE name = ?`, table+"_v22", table); err != nil {
			return fmt.Errorf("carry %s identity counter: %w", table, err)
		}
	}
	for _, table := range []string{"notified_fills", "flip_overrides", "decisions", "ge_offer_observations",
		"ge_offers", "suggestions", "recommendations"} {
		if _, err := conn.ExecContext(ctx, `DROP TABLE `+table); err != nil {
			return fmt.Errorf("drop %s: %w", table, err)
		}
		if _, err := conn.ExecContext(ctx, `ALTER TABLE `+table+`_v22 RENAME TO `+table); err != nil {
			return fmt.Errorf("rename %s: %w", table, err)
		}
	}
	for _, stmt := range []string{
		`CREATE INDEX recommendations_character_time
    ON recommendations (user_id, character_id, created_at_ms, recommendation_id)`,
		`CREATE UNIQUE INDEX recommendations_character_request
    ON recommendations (user_id, character_id, request_key) WHERE request_key IS NOT NULL`,
		`CREATE INDEX offers_character_item
    ON ge_offers (user_id, character_id, item_id, completed_at_ms)`,
		`CREATE UNIQUE INDEX observations_character_device_offer_seq
    ON ge_offer_observations (user_id, character_id, device_id, offer_uuid, offer_seq) WHERE device_id IS NOT NULL`,
		`CREATE UNIQUE INDEX observations_character_offer_seq_no_device
    ON ge_offer_observations (user_id, character_id, offer_uuid, offer_seq) WHERE device_id IS NULL`,
		`CREATE INDEX observations_character_offer_time
    ON ge_offer_observations (user_id, character_id, offer_uuid, observed_at_ms, offer_seq)`,
		`CREATE UNIQUE INDEX decisions_character_decision
    ON decisions (user_id, character_id, decision_id)`,
		`CREATE INDEX decisions_character_recommendation
    ON decisions (user_id, character_id, recommendation_id)`,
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
		`CREATE TRIGGER ge_offer_observations_immutable
    BEFORE UPDATE ON ge_offer_observations
BEGIN
    SELECT RAISE(ABORT, 'ge_offer_observations rows are immutable');
END`,
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("recreate trading indexes and triggers: %w", err)
		}
	}
	return nil
}

// linkLegacyCharacter links the mapped Character on the version 21 tables,
// or finds the one detection already linked for that hash, then makes it the
// Primary character and gives it the Account's free slot. It returns the
// Character's id.
func linkLegacyCharacter(ctx context.Context, conn *sql.Conn, m LegacyCharacterMapping, nowMs int64) (string, error) {
	var exists int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM users WHERE user_id = ?`,
		string(m.userID)).Scan(&exists); err != nil {
		return "", fmt.Errorf("find mapped account: %w", err)
	}
	if exists == 0 {
		return "", errors.New("the legacy Character mapping names an Account this journal does not have")
	}
	membership, observedAt := MembershipUnknown, any(nil)
	var members sql.NullInt64
	err := conn.QueryRowContext(ctx, `SELECT members FROM user_preferences WHERE user_id = ?`,
		string(m.userID)).Scan(&members)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return "", fmt.Errorf("read membership preference: %w", err)
	case members.Int64 == 1:
		membership, observedAt = MembershipMember, nowMs
	default:
		membership, observedAt = MembershipF2P, nowMs
	}

	var characterID string
	err = conn.QueryRowContext(ctx, `SELECT character_id FROM characters WHERE user_id = ? AND account_hash = ?`,
		string(m.userID), m.accountHash.value).Scan(&characterID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		id, err := uuid.NewRandom()
		if err != nil {
			return "", fmt.Errorf("character id: %w", err)
		}
		characterID = id.String()
		if _, err := conn.ExecContext(ctx, `INSERT INTO characters
			(character_id, user_id, account_hash, display_name, membership, membership_observed_at_ms, linked_at_ms)
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			characterID, string(m.userID), m.accountHash.value, m.displayName, string(membership), observedAt, nowMs); err != nil {
			return "", fmt.Errorf("link mapped character: %w", err)
		}
	case err != nil:
		return "", fmt.Errorf("find mapped character: %w", err)
	default:
		// Detection already linked this identity; its observed membership, if
		// any, is newer than the preference.
		if _, err := conn.ExecContext(ctx, `UPDATE characters SET display_name = ?,
				membership = CASE membership WHEN 'unknown' THEN ? ELSE membership END,
				membership_observed_at_ms = CASE membership WHEN 'unknown' THEN ? ELSE membership_observed_at_ms END
			WHERE user_id = ? AND character_id = ?`,
			m.displayName, string(membership), observedAt, string(m.userID), characterID); err != nil {
			return "", fmt.Errorf("refresh mapped character: %w", err)
		}
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO primary_characters (user_id, character_id) VALUES (?, ?)
		ON CONFLICT (user_id) DO UPDATE SET character_id = excluded.character_id`,
		string(m.userID), characterID); err != nil {
		return "", fmt.Errorf("make mapped character primary: %w", err)
	}
	slotID, err := freeSlot(ctx, conn, m.userID, nowMs)
	if err != nil {
		return "", err
	}
	var holder string
	err = conn.QueryRowContext(ctx, `SELECT character_id FROM character_assignments
		WHERE user_id = ? AND slot_id = ? AND ended_at_ms IS NULL`, string(m.userID), slotID).Scan(&holder)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("read free slot assignment: %w", err)
	}
	if holder == characterID {
		return characterID, nil
	}
	if _, err := conn.ExecContext(ctx, `UPDATE character_assignments SET ended_at_ms = max(assigned_at_ms, ?)
		WHERE user_id = ? AND ended_at_ms IS NULL AND (slot_id = ? OR character_id = ?)`,
		nowMs, string(m.userID), slotID, characterID); err != nil {
		return "", fmt.Errorf("end assignments the mapping replaces: %w", err)
	}
	assignmentID, err := uuid.NewRandom()
	if err != nil {
		return "", fmt.Errorf("assignment id: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO character_assignments
		(assignment_id, user_id, slot_id, character_id, assigned_at_ms) VALUES (?, ?, ?, ?, ?)`,
		assignmentID.String(), string(m.userID), slotID, characterID, nowMs); err != nil {
		return "", fmt.Errorf("assign mapped character: %w", err)
	}
	return characterID, nil
}
