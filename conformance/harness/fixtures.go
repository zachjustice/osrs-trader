package harness

import "encoding/json"

// Fixture builders ported verbatim (in shape) from tests/conftest.py's
// plugin_offer / plugin_json / offer_row, so the Python white-box suite and
// this black-box suite can't drift on the wire shape. Field names are
// cross-checked against
// runelite-plugin/src/main/java/com/flipcopilot/offers/OfferHistoryFile.java's
// OfferRecord (the plugin's own writer of this exact file):
//
//	uuid, id, b(buy), p(price), t(completedAtMs), cQIT(qtyFilled),
//	tQIT(qtyTotal), s(slot), st(state), tradeStartedAt
//
// which matches plugin_offer's `b, p, cQIT, tQIT, s, st, t` 1:1.

// PluginOfferOpts are the optional fields on one sO[] record. Zero values
// (nil) omit the key entirely, matching plugin_offer's `if x is not None`.
type PluginOfferOpts struct {
	ItemID  *int   // "id" -- only set on some historical entries (Java: OfferRecord.id)
	Started *int64 // "tradeStartedAt"
	TQIT    *int64 // "tQIT" (qty total); defaults to CQIT when nil
}

// PluginOffer builds one Flipping-Utilities-shaped `sO[]` offer record:
// {"uuid","b","p","cQIT","tQIT","s","st","t"[,"id"][,"tradeStartedAt"]}.
// b=buy flag, p=price, cqit=qty filled, st=state, t=completion ms (may be
// nil for an in-flight offer with no completion yet), s=slot (default 0).
func PluginOffer(uuid string, b bool, p int64, cqit int64, st string, t *int64, opts PluginOfferOpts) map[string]any {
	tqit := cqit
	if opts.TQIT != nil {
		tqit = *opts.TQIT
	}
	o := map[string]any{
		"uuid": uuid,
		"b":    b,
		"p":    p,
		"cQIT": cqit,
		"tQIT": tqit,
		"s":    0,
		"st":   st,
		"t":    t,
	}
	if opts.ItemID != nil {
		o["id"] = *opts.ItemID
	}
	if opts.Started != nil {
		o["tradeStartedAt"] = *opts.Started
	}
	return o
}

// TradeOffers is one item's {(id,name): [offers...]} input to PluginJSON.
type TradeOffers struct {
	ItemID int
	Name   string // defaults to "Item <id>" if empty, matching plugin_json
	Offers []map[string]any
}

// PluginJSON builds a Flipping-Utilities-shaped dump:
// {"trades": [{"id","name","h":{"sO":[...]}}]} -- the exact shape
// OfferHistoryFile.java's PluginJson/TradeEntry/History/OfferRecord
// serialize to, and parse_plugin_json / import_offers consume.
func PluginJSON(items []TradeOffers) []byte {
	trades := make([]map[string]any, 0, len(items))
	for _, it := range items {
		name := it.Name
		if name == "" {
			name = itemDefaultName(it.ItemID)
		}
		trades = append(trades, map[string]any{
			"id":   it.ItemID,
			"name": name,
			"h":    map[string]any{"sO": it.Offers},
		})
	}
	body := map[string]any{"trades": trades}
	b, err := json.MarshalIndent(body, "", "  ")
	if err != nil {
		panic(err) // fixture construction; a marshal failure here is a programming error
	}
	return b
}

func itemDefaultName(id int) string {
	return "Item " + itoa(id)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// OfferRowOpts are the optional fields on OfferRow.
type OfferRowOpts struct {
	ItemID     int    // default 1
	ItemName   string // default "Item"
	PostedAtMs *int64
	QtyTotal   *int64 // defaults to qtyFilled
}

// OfferRow builds a normalized `ge_offers`-shaped dict (post-parse), as
// match_offers / build_timeseries in flip/tradelog/matching.py consume
// directly -- and as the columns SeedOffers writes into journal.db's
// ge_offers table.
func OfferRow(uuid string, isBuy bool, price int64, qtyFilled int64, state string, completedAtMs *int64, opts OfferRowOpts) GEOffer {
	itemID := opts.ItemID
	if itemID == 0 {
		itemID = 1
	}
	itemName := opts.ItemName
	if itemName == "" {
		itemName = "Item"
	}
	qtyTotal := qtyFilled
	if opts.QtyTotal != nil {
		qtyTotal = *opts.QtyTotal
	}
	slot := 0
	return GEOffer{
		UUID:          uuid,
		ItemID:        itemID,
		ItemName:      itemName,
		IsBuy:         isBuy,
		Price:         price,
		QtyFilled:     qtyFilled,
		QtyTotal:      qtyTotal,
		Slot:          &slot,
		State:         state,
		CompletedAtMs: completedAtMs,
		PostedAtMs:    opts.PostedAtMs,
		// ImportedAt is left 0 -- callers that care about it set it after
		// construction; most matching/override tests don't.
	}
}
