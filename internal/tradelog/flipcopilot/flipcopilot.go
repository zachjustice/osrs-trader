// Package flipcopilot reads the Flip Copilot RuneLite plugin's offer-history
// files: flattening one plugin offer record, parsing the plugin JSON,
// loading the file, and orchestrating a backup+live import. It holds no SQL
// and no database handle -- callers supply the repository their parsed
// records are upserted through.
package flipcopilot

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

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

// BuyLimitWindowHours is OSRS's fixed GE buy-limit reset window.
const BuyLimitWindowHours = evaluate.BuyLimitWindowHours

// ImportError is returned when the plugin JSON can't be read or parsed.
type ImportError struct {
	msg string
}

func (e *ImportError) Error() string { return e.msg }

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
func FlattenOfferRecord(itemID any, itemName string, offer map[string]any) (*journal.OfferRecord, bool) {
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

	return &journal.OfferRecord{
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
func ParsePluginJSON(raw map[string]any) []journal.OfferRecord {
	var out []journal.OfferRecord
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

type offerRepository interface {
	UpsertOffers(records []journal.OfferRecord, importedAtMs int64) (int, error)
}

// ImportOffers imports backup then live plugin JSON (live wins on
// conflicting uuids). Both paths are optional and silently skipped if
// missing -- a fresh install (no trades yet, or a player who just added
// the plugin) has neither file, and that must not be an error. Pass
// importedAtMs to pin the stamp (used by tests); nil uses clock.Now().
//
// The stamp is Unix MILLISECONDS, matching ge_offers.imported_at_ms and
// every other time column in the owned schema; the proof-of-concept
// journal's seconds-based imported_at is a conversion input, not a unit this
// path still writes.
func ImportOffers(repository offerRepository, livePath, backupPath string, importedAtMs *int64) (journal.ImportResult, error) {
	ts := int64(clock.Now() * 1000)
	if importedAtMs != nil {
		ts = *importedAtMs
	}

	total := 0
	if backupPath != "" {
		if _, err := os.Stat(ExpandUser(backupPath)); err == nil {
			backupRaw, err := LoadPluginFile(backupPath)
			if err != nil {
				return journal.ImportResult{}, err
			}
			n, err := repository.UpsertOffers(ParsePluginJSON(backupRaw), ts)
			if err != nil {
				return journal.ImportResult{}, err
			}
			total += n
		}
	}

	var liveOffers []journal.OfferRecord
	if _, err := os.Stat(ExpandUser(livePath)); err == nil {
		liveRaw, err := LoadPluginFile(livePath)
		if err != nil {
			return journal.ImportResult{}, err
		}
		liveOffers = ParsePluginJSON(liveRaw)
		n, err := repository.UpsertOffers(liveOffers, ts)
		if err != nil {
			return journal.ImportResult{}, err
		}
		total += n
	}

	return journal.ImportResult{ImportedAtMs: ts, OffersProcessed: total, LiveOfferCount: len(liveOffers)}, nil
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
