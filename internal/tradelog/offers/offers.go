// Package offers imports the Flip Copilot RuneLite plugin's own raw GE
// offer ledger into journal.db's ge_offers table, and owns the small
// flip_overrides sidecar table the web UI writes an operator's manual
// flip/not-flip reclassifications into.
//
// The plugin writes its own per-account dump (default
// ~/.runelite/flipcopilot/trades.json, plus a trades.backup.json sibling
// kept for shape parity only -- nothing currently writes it, no pruning is
// implemented here either) in the exact JSON shape a third-party
// "Flipping Utilities" plugin used to write. Flip Copilot fully replaces
// that plugin as the offer-history source, so the shape -- a list of
// per-item "trades", each carrying a nested h.sO[] list of individual
// offer records in an abbreviated, Gson-produced key alphabet (uuid, b, p,
// t, cQIT, tQIT, s, st, tradeStartedAt) -- was never redesigned; offers are
// still upserted by their uuid, a stable id Flip Copilot assigns per offer
// lifecycle and keeps for the life of that GE slot's offer.
//
// journal.db is the irreplaceable operator record, not a re-derivable
// cache (see internal/journal's doc comment), and this package's import
// path is called on every server startup and on every operator-triggered
// Refresh -- so every write here upserts by uuid rather than appending, and
// re-running an import twice must never duplicate a row or clobber an
// override an operator already set. ge_offers/flip_overrides/notified_fills
// are schema owned by internal/journal (Open applies them); this package
// only ever runs journal.Open to guarantee that schema exists (and to
// surface a *journal.SchemaVersionError the same way every other caller
// of journal.Open does) before opening its own connection to run its own
// queries against those tables.
//
// "sp" (Spent) is an optional/nullable addition to that key alphabet: the
// gold GrandExchangeOffer.getSpent() reports as actually moved, distinct
// from "p" (Price, the operator's typed offer price) -- the GE fills a buy
// at Price or below and refunds the difference, so the real cost can be
// lower. A record with no "sp" key (every record written before the
// plugin started sending it) parses with Spent == nil; FlattenOfferRecord
// never rejects a record for lacking it.
//
// A missing offer-history file is not an error: a fresh RuneLite install,
// or an operator who just added the plugin, has neither trades.json nor
// trades.backup.json yet, and the server must still start and serve an
// empty ledger.
package offers

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	_ "modernc.org/sqlite"

	"github.com/zachjustice/osrs-trader/internal/clock"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

// DefaultLivePath and DefaultBackupPath are the Flip Copilot plugin's own
// default output locations for the offer-history file and its
// shape-parity-only backup sibling.
const (
	DefaultLivePath   = "~/.runelite/flipcopilot/trades.json"
	DefaultBackupPath = "~/.runelite/flipcopilot/trades.backup.json"
)

// DefaultJournalPath is where the operator ledger lives: journal.db
// (irreplaceable), never market.db (re-derivable).
const DefaultJournalPath = "data/journal.db"

// ValidOverrides are the only override values flip_overrides.override may
// hold (also enforced by a CHECK constraint in the schema itself).
var ValidOverrides = []string{"not_flip", "force_flip"}

func isValidOverride(v string) bool {
	for _, o := range ValidOverrides {
		if v == o {
			return true
		}
	}
	return false
}

// BuyLimitWindowHours is OSRS's own GE buy-limit reset window -- a fixed
// game mechanic, NOT the tool's own buy-fill horizon setting (which can be
// a different length). Units bought roll back off the limit 4h after
// purchase.
const BuyLimitWindowHours = evaluate.BuyLimitWindowHours

// ImportError is returned when the plugin JSON can't be read or parsed.
type ImportError struct {
	msg string
}

func (e *ImportError) Error() string { return e.msg }

// OfferRecord is one flattened ge_offers row, prior to being assigned an
// imported_at stamp by UpsertOffers.
//
// Spent mirrors ge_offers.spent: the gold GrandExchangeOffer.getSpent()
// reports as actually moved, nil for a record with no "sp" key (every
// record written before the plugin started sending it, or an offer with no
// fill yet). See matching.OfferRow.FillPrice for how it's used downstream.
type OfferRecord struct {
	UUID          string
	ItemID        int64
	ItemName      string
	IsBuy         bool
	Price         int64
	QtyFilled     int64
	QtyTotal      int64
	Slot          *int64
	State         string
	CompletedAtMs *int64
	PostedAtMs    *int64
	Spent         *int64
}

// OfferRow is one ge_offers row as read back from the database: an
// OfferRecord plus the imported_at stamp it was written with.
type OfferRow struct {
	OfferRecord
	ImportedAt int64
}

// -- store plumbing ---------------------------------------------------------

// openJournalDB opens dbPath, applying journal.db's full schema (which owns
// ge_offers/flip_overrides/notified_fills) via internal/journal -- so this
// package never redeclares that DDL -- then hands back a plain *sql.DB
// connected with the same foreign-keys-on/WAL pragmas for this package's
// own queries.
func openJournalDB(dbPath string) (*sql.DB, error) {
	j, err := journal.Open(dbPath)
	if err != nil {
		return nil, err
	}
	if err := j.Close(); err != nil {
		return nil, fmt.Errorf("offers: close schema-priming connection: %w", err)
	}
	// _busy_timeout=5000 matters more here than anywhere: this pool shares
	// journal.db with internal/journal's, so an offer import and a run
	// write can contend.
	db, err := sql.Open("sqlite", dbPath+"?_foreign_keys=on&_journal_mode=WAL&_busy_timeout=5000")
	if err != nil {
		return nil, fmt.Errorf("offers: open %s: %w", dbPath, err)
	}
	return db, nil
}

// OfferStore owns the ge_offers table (and its notified_fills sidecar,
// used by the not-yet-ported desktop-notification dedup) in journal.db.
type OfferStore struct {
	db *sql.DB
}

// NewOfferStore opens (creating if absent) dbPath's journal.db and returns
// a store over its ge_offers table. The caller must Close it.
func NewOfferStore(dbPath string) (*OfferStore, error) {
	db, err := openJournalDB(dbPath)
	if err != nil {
		return nil, err
	}
	return &OfferStore{db: db}, nil
}

// Close closes the underlying connection.
func (s *OfferStore) Close() error { return s.db.Close() }

// openStateSQL is the SQL predicate for "this offer is still open" -- the
// exact set cmd/flip's openOfferStates holds, plus ” for the state
// FlattenOfferRecord defaults to when the plugin record carries no "st"
// key at all. Kept as one string so the upsert's two halves can never
// drift apart.
const openStateSQL = `IN ('BUYING', 'SELLING', '')`

// UpsertOffers upserts records by uuid, stamping every row with importedAt.
// Returns the number of records PROCESSED, not the number written: the
// upsert below deliberately skips rows that would move an offer backwards,
// and a caller reporting "accepted"/"offers_processed" means "I read and
// considered this many", not "I changed this many".
//
// The upsert is MONOTONIC, and that is load-bearing rather than defensive.
// Two writers feed ge_offers with the same uuids at different freshness:
// the RuneLite plugin's OfferPusher POSTs an offer to /api/offers the
// moment it reaches a terminal state, while ImportOffers re-reads the
// plugin's trades.json snapshot -- which the plugin only rewrites every
// OfferTracker.COMPACT_EVERY_N_EVENTS (20) events, and which is therefore
// routinely BEHIND what was already pushed. An unconditional
// "SET col = excluded.col" would let that stale snapshot revert a
// completed offer to its last-compacted state: the flip would vanish from
// /api/flips, its gold would stay counted as committed, and its units
// would stop counting against the 4h buy limit, all silently until the
// next compaction healed it.
//
// So a conflicting row only wins if it is at least as advanced as the row
// already stored, ordered by (still-open? 0 : 1, qty_filled) as a row
// value. qty_filled never decreases within one offer's lifecycle, and an
// offer only ever moves open -> terminal, so that pair is monotonic by
// construction. The comparison is >= rather than > so a same-progress
// re-observation still refreshes the mutable columns (price, item_name,
// imported_at) -- and so BUYING(5) -> CANCELLED_BUY(5), a real transition
// that leaves qty_filled untouched, still applies.
func (s *OfferStore) UpsertOffers(records []OfferRecord, importedAt int64) (int, error) {
	if len(records) == 0 {
		return 0, nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("offers: begin upsert tx: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed

	stmt, err := tx.Prepare(`INSERT INTO ge_offers
		(uuid, item_id, item_name, is_buy, price, qty_filled, qty_total,
		 slot, state, completed_at_ms, posted_at_ms, imported_at, spent)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(uuid) DO UPDATE SET
		  item_id = excluded.item_id,
		  item_name = excluded.item_name,
		  is_buy = excluded.is_buy,
		  price = excluded.price,
		  qty_filled = excluded.qty_filled,
		  qty_total = excluded.qty_total,
		  slot = excluded.slot,
		  state = excluded.state,
		  completed_at_ms = excluded.completed_at_ms,
		  posted_at_ms = excluded.posted_at_ms,
		  imported_at = excluded.imported_at,
		  spent = excluded.spent
		WHERE (CASE WHEN excluded.state ` + openStateSQL + ` THEN 0 ELSE 1 END,
		       excluded.qty_filled)
		   >= (CASE WHEN ge_offers.state ` + openStateSQL + ` THEN 0 ELSE 1 END,
		       ge_offers.qty_filled)`)
	if err != nil {
		return 0, fmt.Errorf("offers: prepare upsert: %w", err)
	}
	defer stmt.Close()

	for _, o := range records {
		if _, err := stmt.Exec(
			o.UUID, o.ItemID, o.ItemName, boolToInt(o.IsBuy), o.Price, o.QtyFilled,
			o.QtyTotal, o.Slot, o.State, o.CompletedAtMs, o.PostedAtMs, importedAt, o.Spent,
		); err != nil {
			return 0, fmt.Errorf("offers: upsert uuid=%s: %w", o.UUID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("offers: commit upsert tx: %w", err)
	}
	return len(records), nil
}

const offerColumns = `uuid, item_id, item_name, is_buy, price, qty_filled, qty_total,
                      slot, state, completed_at_ms, posted_at_ms, imported_at, spent`

func scanOfferRow(rows *sql.Rows) (OfferRow, error) {
	var o OfferRow
	var isBuy int64
	if err := rows.Scan(
		&o.UUID, &o.ItemID, &o.ItemName, &isBuy, &o.Price, &o.QtyFilled, &o.QtyTotal,
		&o.Slot, &o.State, &o.CompletedAtMs, &o.PostedAtMs, &o.ImportedAt, &o.Spent,
	); err != nil {
		return OfferRow{}, err
	}
	o.IsBuy = isBuy != 0
	return o, nil
}

// AllOffers returns every ge_offers row, ordered by
// COALESCE(completed_at_ms, posted_at_ms, 0) descending (most recently
// observed first).
func (s *OfferStore) AllOffers() ([]OfferRow, error) {
	rows, err := s.db.Query(`SELECT ` + offerColumns + `
		FROM ge_offers
		ORDER BY COALESCE(completed_at_ms, posted_at_ms, 0) DESC`)
	if err != nil {
		return nil, fmt.Errorf("offers: all_offers: %w", err)
	}
	defer rows.Close()
	var out []OfferRow
	for rows.Next() {
		o, err := scanOfferRow(rows)
		if err != nil {
			return nil, fmt.Errorf("offers: scan offer row: %w", err)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// OpenOffers returns offers whose last-observed state is non-terminal
// (BUYING/SELLING) -- i.e. still open as of the last event the plugin
// actually saw. If the client logged out while the offer was live, this
// row never gets updated to its terminal state, so this is the "still
// open, last we knew" set a probable-fill notifier would poll for a
// realized-price/volume check.
func (s *OfferStore) OpenOffers() ([]OfferRow, error) {
	rows, err := s.db.Query(`SELECT ` + offerColumns + `
		FROM ge_offers WHERE state IN ('BUYING', 'SELLING')`)
	if err != nil {
		return nil, fmt.Errorf("offers: open_offers: %w", err)
	}
	defer rows.Close()
	var out []OfferRow
	for rows.Next() {
		o, err := scanOfferRow(rows)
		if err != nil {
			return nil, fmt.Errorf("offers: scan offer row: %w", err)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// AlreadyNotified returns the subset of uuids a probable-fill notification
// has already fired for -- a guard against re-notifying the same offer
// every scheduler tick until its terminal state actually lands.
func (s *OfferStore) AlreadyNotified(uuids []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(uuids) == 0 {
		return out, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(uuids)), ",")
	args := make([]any, len(uuids))
	for i, u := range uuids {
		args[i] = u
	}
	rows, err := s.db.Query(
		"SELECT uuid FROM notified_fills WHERE uuid IN ("+placeholders+")", args...,
	)
	if err != nil {
		return nil, fmt.Errorf("offers: already_notified: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var uuid string
		if err := rows.Scan(&uuid); err != nil {
			return nil, fmt.Errorf("offers: scan notified uuid: %w", err)
		}
		out[uuid] = true
	}
	return out, rows.Err()
}

// MarkNotified records that a probable-fill notification has fired for
// uuid. A second call for the same uuid is a no-op.
func (s *OfferStore) MarkNotified(uuid string, notifiedAt int64) error {
	_, err := s.db.Exec(
		"INSERT OR IGNORE INTO notified_fills (uuid, notified_at) VALUES (?, ?)",
		uuid, notifiedAt,
	)
	if err != nil {
		return fmt.Errorf("offers: mark_notified uuid=%s: %w", uuid, err)
	}
	return nil
}

// RecentBuyQtyByItem returns units actually bought (qty_filled) per item
// since sinceMs (epoch ms) -- the real consumption against OSRS's rolling
// GE buy limit (BuyLimitWindowHours).
//
// Includes every buy offer with a nonzero fill, regardless of state: an
// in-flight BUYING offer's already-filled portion has genuinely been
// bought and already counts against the limit right now, same as a
// terminal BOUGHT/CANCELLED_BUY row's filled portion. Uses the same
// COALESCE(completed_at_ms, posted_at_ms) recency convention as
// AllOffers.
func (s *OfferStore) RecentBuyQtyByItem(sinceMs int64) (map[int64]int64, error) {
	rows, err := s.db.Query(
		`SELECT item_id, SUM(qty_filled) FROM ge_offers
		 WHERE is_buy = 1 AND qty_filled > 0
		   AND COALESCE(completed_at_ms, posted_at_ms, 0) >= ?
		 GROUP BY item_id`,
		sinceMs,
	)
	if err != nil {
		return nil, fmt.Errorf("offers: recent_buy_qty_by_item: %w", err)
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var itemID, qty int64
		if err := rows.Scan(&itemID, &qty); err != nil {
			return nil, fmt.Errorf("offers: scan recent buy qty row: %w", err)
		}
		out[itemID] = qty
	}
	return out, rows.Err()
}

// OfferExists reports whether a ge_offers row with this uuid exists.
func (s *OfferStore) OfferExists(uuid string) (bool, error) {
	var one int
	err := s.db.QueryRow("SELECT 1 FROM ge_offers WHERE uuid = ? LIMIT 1", uuid).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("offers: offer_exists uuid=%s: %w", uuid, err)
	}
	return true, nil
}

// LastBuyPrice returns the price of the most recent buy offer row for
// itemID, or nil if there isn't one. Deliberately the raw last-buy price,
// not fuller FIFO lot-matching -- the RuneLite plugin's sell-screen
// highlight wants "what did I last pay", not an averaged cost basis.
func (s *OfferStore) LastBuyPrice(itemID int64) (*int64, error) {
	return s.lastOfferPrice(itemID, true)
}

// LastSellPrice returns the price of the most recent sell offer row for
// itemID, or nil if there isn't one. Same raw-price semantics as
// LastBuyPrice (pre-tax -- ge_offers.price is the offer's own set price;
// tax only ever applies at sale-completion time downstream).
func (s *OfferStore) LastSellPrice(itemID int64) (*int64, error) {
	return s.lastOfferPrice(itemID, false)
}

// lastOfferPrice orders by the same COALESCE(completed_at_ms,
// posted_at_ms, 0) recency convention AllOffers uses, and that agreement
// is deliberate: ordering by a bare completed_at_ms would rank every
// still-open offer below every finished one (its completed_at_ms is NULL,
// which SQLite sorts last under DESC), so a buy the operator placed
// minutes ago and is halfway through filling could never be their "last
// buy price". That row is exactly what the plugin's break-even highlight
// means by "what did I last pay" -- the gold has already left the
// inventory whether or not the offer has closed.
func (s *OfferStore) lastOfferPrice(itemID int64, isBuy bool) (*int64, error) {
	var price int64
	err := s.db.QueryRow(
		`SELECT price FROM ge_offers
		 WHERE item_id = ? AND is_buy = ?
		 ORDER BY COALESCE(completed_at_ms, posted_at_ms, 0) DESC
		 LIMIT 1`,
		itemID, boolToInt(isBuy),
	).Scan(&price)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("offers: last_offer_price item_id=%d is_buy=%v: %w", itemID, isBuy, err)
	}
	return &price, nil
}

// OverrideStore owns the flip_overrides table in journal.db. Kept separate
// from OfferStore so that import code (OfferStore-only) can never touch
// overrides -- they persist across re-imports and server restarts.
type OverrideStore struct {
	db *sql.DB
}

// NewOverrideStore opens (creating if absent) dbPath's journal.db and
// returns a store over its flip_overrides table. The caller must Close it.
func NewOverrideStore(dbPath string) (*OverrideStore, error) {
	db, err := openJournalDB(dbPath)
	if err != nil {
		return nil, err
	}
	return &OverrideStore{db: db}, nil
}

// Close closes the underlying connection.
func (s *OverrideStore) Close() error { return s.db.Close() }

// SetOverride sets or clears an override. override == nil deletes the row
// (restores the default heuristic classification). A non-nil value not in
// ValidOverrides is rejected.
func (s *OverrideStore) SetOverride(uuid string, override *string, updatedAt int64) error {
	if override == nil {
		if _, err := s.db.Exec("DELETE FROM flip_overrides WHERE uuid = ?", uuid); err != nil {
			return fmt.Errorf("offers: clear override uuid=%s: %w", uuid, err)
		}
		return nil
	}
	if !isValidOverride(*override) {
		return fmt.Errorf("offers: invalid override %q; expected one of %v or null", *override, ValidOverrides)
	}
	_, err := s.db.Exec(
		`INSERT INTO flip_overrides (uuid, override, updated_at)
		 VALUES (?, ?, ?)
		 ON CONFLICT(uuid) DO UPDATE SET
		   override = excluded.override,
		   updated_at = excluded.updated_at`,
		uuid, *override, updatedAt,
	)
	if err != nil {
		return fmt.Errorf("offers: set override uuid=%s: %w", uuid, err)
	}
	return nil
}

// AllOverrides returns {uuid: override} for every stored override.
func (s *OverrideStore) AllOverrides() (map[string]string, error) {
	rows, err := s.db.Query("SELECT uuid, override FROM flip_overrides")
	if err != nil {
		return nil, fmt.Errorf("offers: all_overrides: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var uuid, override string
		if err := rows.Scan(&uuid, &override); err != nil {
			return nil, fmt.Errorf("offers: scan override row: %w", err)
		}
		out[uuid] = override
	}
	return out, rows.Err()
}

// NotFlipUUIDs returns the uuids marked not_flip -- the exclusion set for
// FIFO matching.
func (s *OverrideStore) NotFlipUUIDs() (map[string]bool, error) {
	rows, err := s.db.Query("SELECT uuid FROM flip_overrides WHERE override = 'not_flip'")
	if err != nil {
		return nil, fmt.Errorf("offers: not_flip_uuids: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var uuid string
		if err := rows.Scan(&uuid); err != nil {
			return nil, fmt.Errorf("offers: scan not_flip uuid: %w", err)
		}
		out[uuid] = true
	}
	return out, rows.Err()
}

func boolToInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// -- plugin JSON parsing -----------------------------------------------------

// FlattenOfferRecord turns one sO[] offer record (see parsePluginJSON) into
// a ge_offers-shaped OfferRecord, or (nil, false) if it can't be used.
//
// offer uses the plugin's compact key names: uuid (stable id), b (bool,
// true=buy), p (price), t (completion/last-update ms), cQIT (qty filled in
// this transaction), tQIT (total qty for the trade), s (slot), st (state),
// tradeStartedAt (posted ms; sometimes absent), sp (spent; optional --
// absent on every record written before this field existed). itemID is the
// trade-level id (any JSON-decoded type, or nil), used only as a fallback
// when the offer itself doesn't carry an "id".
//
// Go's encoding/json is strict about numeric types, but the plugin's own
// JSON is not always strictly typed: the numeric fields (p, cQIT, tQIT, s,
// id) are read here as `any` off a generic map, then coerced leniently -- a
// JSON number, numeric string, or bool all coerce; a missing key falls back
// to a default (0, or nil for slot); an explicit null or an uncoercible
// value drops the whole record rather than erroring the batch. sp (spent)
// follows the same optional/strict rule as s (slot): a missing key or an
// explicit null both yield nil, but a present, uncoercible value drops the
// whole record -- unlike t/tradeStartedAt below, spent feeds directly into
// profit math (matching.OfferRow.FillPrice), so a garbled value must never
// silently become nil and fall back to the offer price without at least
// dropping the record that carried it. t and tradeStartedAt are NOT
// validated this way -- they pass through raw with no coercion attempted --
// so a present-but-uncoercible value there is dropped to nil rather than
// rejecting the record, a deliberate (and, on real plugin data,
// unreachable) choice to keep the ge_offers columns typed in Go's stricter
// database/sql binding.
func FlattenOfferRecord(itemID any, itemName string, offer map[string]any) (*OfferRecord, bool) {
	uuid, ok := offer["uuid"].(string)
	if !ok || uuid == "" {
		// A malformed/incomplete offer with no stable id can't be
		// upserted (uuid is the primary key); skip it rather than crash
		// the batch.
		return nil, false
	}

	var offerItemIDRaw any
	if v, present := offer["id"]; present {
		offerItemIDRaw = v
	} else {
		offerItemIDRaw = itemID
	}
	if offerItemIDRaw == nil {
		// ge_offers.item_id is NOT NULL; a record with neither an
		// offer-level nor trade-level id would fail that constraint.
		// Skip it instead, same as the uuid case above.
		return nil, false
	}
	offerItemID, ok := coerceToInt64(offerItemIDRaw)
	if !ok {
		return nil, false
	}

	price, ok := getIntDefault(offer, "p", 0)
	if !ok {
		return nil, false
	}
	qtyFilled, ok := getIntDefault(offer, "cQIT", 0)
	if !ok {
		return nil, false
	}
	qtyTotal, ok := getIntDefault(offer, "tQIT", 0)
	if !ok {
		return nil, false
	}
	slot, ok := getOptionalInt(offer, "s")
	if !ok {
		return nil, false
	}
	spent, ok := getOptionalInt(offer, "sp")
	if !ok {
		return nil, false
	}

	state, _ := offer["st"].(string) // default "" when missing or non-string

	return &OfferRecord{
		UUID:          uuid,
		ItemID:        offerItemID,
		ItemName:      itemName,
		IsBuy:         truthy(offer["b"]),
		Price:         price,
		QtyFilled:     qtyFilled,
		QtyTotal:      qtyTotal,
		Slot:          slot,
		State:         state,
		CompletedAtMs: getOptionalIntLenient(offer, "t"),
		PostedAtMs:    getOptionalIntLenient(offer, "tradeStartedAt"),
		Spent:         spent,
	}, true
}

// ParsePluginJSON flattens a plugin JSON dump's "trades" into offer
// records. trades is a list of per-item entries; each carries "id" (item
// id), "name", and "h.sO" (a list of individual offer records, see
// FlattenOfferRecord).
func ParsePluginJSON(raw map[string]any) []OfferRecord {
	var out []OfferRecord
	trades, _ := raw["trades"].([]any)
	for _, tv := range trades {
		trade, ok := tv.(map[string]any)
		if !ok {
			continue
		}
		itemID := trade["id"] // any (possibly nil); coerced inside FlattenOfferRecord
		itemName, _ := trade["name"].(string)
		var sO []any
		if h, ok := trade["h"].(map[string]any); ok {
			sO, _ = h["sO"].([]any)
		}
		for _, ov := range sO {
			offer, ok := ov.(map[string]any)
			if !ok {
				continue
			}
			if rec, ok := FlattenOfferRecord(itemID, itemName, offer); ok {
				out = append(out, *rec)
			}
		}
	}
	return out
}

// LoadPluginFile reads and JSON-decodes the plugin file at path, expanding
// a leading "~". Returns an *ImportError if the file is missing, unreadable,
// or not valid JSON.
func LoadPluginFile(path string) (map[string]any, error) {
	expanded := ExpandUser(path)
	data, err := os.ReadFile(expanded)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, &ImportError{msg: fmt.Sprintf("Plugin file not found: %s", expanded)}
		}
		return nil, &ImportError{msg: fmt.Sprintf("Plugin file could not be read: %s (%v)", expanded, err)}
	}
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, &ImportError{msg: fmt.Sprintf("Plugin file is not valid JSON: %s (%v)", expanded, err)}
	}
	m, ok := v.(map[string]any)
	if !ok {
		// The plugin's own writer always emits a JSON object at the top
		// level; treat anything else as an empty trades dump rather than
		// crash, same spirit as the missing-file case below.
		m = map[string]any{}
	}
	return m, nil
}

// ImportResult is the summary import_offers/ImportOffers returns.
type ImportResult struct {
	ImportedAt      int64 `json:"imported_at"`
	OffersProcessed int   `json:"offers_processed"`
	LiveOfferCount  int   `json:"live_offer_count"`
}

// ImportOffers imports backup then live plugin JSON (live wins on
// conflicting uuids). Both paths are optional and silently skipped if
// missing -- a fresh install (no trades yet, or a player who just added
// the plugin) has neither file, and that must not be an error. Pass
// importedAt to pin the stamp (used by tests); nil uses clock.Now().
func ImportOffers(store *OfferStore, livePath, backupPath string, importedAt *int64) (ImportResult, error) {
	ts := int64(clock.Now())
	if importedAt != nil {
		ts = *importedAt
	}

	total := 0
	if backupPath != "" {
		if _, err := os.Stat(ExpandUser(backupPath)); err == nil {
			backupRaw, err := LoadPluginFile(backupPath)
			if err != nil {
				return ImportResult{}, err
			}
			n, err := store.UpsertOffers(ParsePluginJSON(backupRaw), ts)
			if err != nil {
				return ImportResult{}, err
			}
			total += n
		}
	}

	var liveOffers []OfferRecord
	if _, err := os.Stat(ExpandUser(livePath)); err == nil {
		liveRaw, err := LoadPluginFile(livePath)
		if err != nil {
			return ImportResult{}, err
		}
		liveOffers = ParsePluginJSON(liveRaw)
		n, err := store.UpsertOffers(liveOffers, ts)
		if err != nil {
			return ImportResult{}, err
		}
		total += n
	}

	return ImportResult{ImportedAt: ts, OffersProcessed: total, LiveOfferCount: len(liveOffers)}, nil
}

// -- value coercion for lenient key lookups with a default -----------------

// coerceToInt64 coerces the JSON-decoded value shapes this module can see
// into an int64: a float64 (JSON number, truncated toward zero), a numeric
// string (ParseInt, rejecting anything non-integer), or a bool (true/false
// -> 1/0). Any other shape, including nil, returns ok=false.
func coerceToInt64(v any) (int64, bool) {
	switch t := v.(type) {
	case float64:
		return int64(t), true
	case int64:
		return t, true
	case int:
		return int64(t), true
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(t), 10, 64)
		if err != nil {
			return 0, false
		}
		return n, true
	case bool:
		if t {
			return 1, true
		}
		return 0, true
	default:
		return 0, false
	}
}

// getIntDefault reads m[key] and coerces it to int64, or returns def if the
// key is missing: a missing key uses def (already an int, no coercion
// needed); a present key -- including an explicit null -- goes through
// coerceToInt64, so a present null fails coercion rather than silently
// falling back to def.
func getIntDefault(m map[string]any, key string, def int64) (int64, bool) {
	v, present := m[key]
	if !present {
		return def, true
	}
	return coerceToInt64(v)
}

// getOptionalInt reads an optional, nullable int64 field: a missing key or
// an explicit null both yield (nil, true); a present non-null value must
// coerce or the whole record is dropped.
func getOptionalInt(m map[string]any, key string) (*int64, bool) {
	v, present := m[key]
	if !present || v == nil {
		return nil, true
	}
	n, ok := coerceToInt64(v)
	if !ok {
		return nil, false
	}
	return &n, true
}

// getOptionalIntLenient reads a field that is never validated strictly (t,
// tradeStartedAt). A missing key, an explicit null, or an uncoercible value
// all yield nil rather than dropping the record -- see FlattenOfferRecord's
// doc comment for why this one field's coercion deliberately isn't strict.
func getOptionalIntLenient(m map[string]any, key string) *int64 {
	v, present := m[key]
	if !present || v == nil {
		return nil
	}
	n, ok := coerceToInt64(v)
	if !ok {
		return nil
	}
	return &n
}

// truthy converts the JSON-decoded value shapes the "b" (is_buy) field can
// hold to a bool.
func truthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case float64:
		return t != 0
	case string:
		return t != ""
	default:
		return true
	}
}

// ExpandUser expands a leading "~" to the current user's home directory.
// Exported because DefaultLivePath/DefaultBackupPath are tilde-prefixed,
// and a caller that wants to stat those same files -- cmd/flip's
// importGate -- has to resolve them exactly the way LoadPluginFile and
// ImportOffers do. Stat the unexpanded path instead and it reads as
// missing forever, which in a change-detection gate reads as "never
// changes".
func ExpandUser(p string) string {
	if p == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			return home
		}
		return p
	}
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}
