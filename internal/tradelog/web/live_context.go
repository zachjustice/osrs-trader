package web

import (
	"encoding/json"
	"slices"

	"github.com/zachjustice/osrs-trader/internal/journal"
)

// activeOffer is one active BUYING or SELLING Offer in the client's complete
// snapshot. Slot identifies physical Offers even when their item ids repeat.
// Terminal Offers awaiting collection consume the separately reported free
// Slots but must not appear here. This snapshot never writes journal history.
type activeOffer struct {
	Slot   int   `json:"slot" binding:"required,min=0,max=7"`
	ItemID int64 `json:"item_id" binding:"required,min=1"`
	IsBuy  bool  `json:"is_buy" binding:"required"`
}

const activeOffersDetail = "active_offers is required: an array of at most 8 active Offers, each exactly slot (0-7), item_id (positive safe integer) and is_buy (boolean), with distinct Slots."

func parseActiveOffers(raw json.RawMessage) ([]activeOffer, bool) {
	var entries []json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &entries) != nil || entries == nil || len(entries) > maxFreeSlots {
		return nil, false
	}
	out := make([]activeOffer, 0, len(entries))
	seen := map[int64]bool{}
	for _, entry := range entries {
		var slot, item, buy json.RawMessage
		if decodeClosedObject(entry, map[string]*json.RawMessage{"slot": &slot, "item_id": &item, "is_buy": &buy}) != nil {
			return nil, false
		}
		sn, ok := parseExactInt(slot)
		if !ok || sn < 0 || sn >= maxFreeSlots || seen[sn] {
			return nil, false
		}
		id, ok := parseExactInt(item)
		if !ok || id < 1 || id > journal.MaxSafeInteger || (string(buy) != "true" && string(buy) != "false") {
			return nil, false
		}
		seen[sn] = true
		out = append(out, activeOffer{Slot: int(sn), ItemID: id, IsBuy: string(buy) == "true"})
	}
	slices.SortFunc(out, func(a, b activeOffer) int { return a.Slot - b.Slot })
	return out, true
}
