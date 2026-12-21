package web

import (
	"cmp"
	"slices"

	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/snapshot"
)

// sellGuidance is the only advice a free_exhausted Character receives: how
// to finish one item's allocated buys. Units are allocated units held and not
// already in an active sell Offer of the request's game read;
// active_buy_offers counts allocated buy Offers that read still shows. Sell
// is the market's proposed sell price, null when none is known. It never
// carries a buy price, a buy quantity or a buy plan, so it cannot be used to
// start a new trade.
type sellGuidance struct {
	ItemID          int64  `json:"item_id" binding:"required"`
	Name            string `json:"name" binding:"required"`
	Units           int64  `json:"units" binding:"required"`
	ActiveBuyOffers int    `json:"active_buy_offers" binding:"required"`
	Sell            *int64 `json:"sell" binding:"required" extensions:"x-nullable"`
}

// liveOffers is the request's game read in the journal's terms.
func liveOffers(active []activeOffer) []journal.LiveOffer {
	out := make([]journal.LiveOffer, 0, len(active))
	for _, o := range active {
		out = append(out, journal.LiveOffer{Slot: int64(o.Slot), ItemID: o.ItemID, IsBuy: o.IsBuy})
	}
	return out
}

// needsAction reports whether an allocated Holding still asks the player for
// a sell: units no active sell covers, or a buy still filling.
func needsAction(h journal.AllocatedHolding) bool {
	return h.Units > 0 || h.ActiveBuys > 0
}

func guidanceFor(h journal.AllocatedHolding, sell *int64) sellGuidance {
	return sellGuidance{ItemID: h.ItemID, Name: h.ItemName, Units: h.Units, ActiveBuyOffers: h.ActiveBuys, Sell: sell}
}

// recommendationSellGuidance is an exhausted Recommendation's entries in
// item order, priced from the Snapshot when it holds the item.
func recommendationSellGuidance(holdings map[int64]journal.AllocatedHolding, snap *snapshot.Snapshot) []sellGuidance {
	out := []sellGuidance{}
	for _, h := range holdings {
		if !needsAction(h) {
			continue
		}
		var sell *int64
		if ev, _, ok := snap.Item(h.ItemID); ok && ev.Best != nil {
			price := int64(ev.Best.Sell)
			sell = &price
		}
		out = append(out, guidanceFor(h, sell))
	}
	slices.SortFunc(out, func(a, b sellGuidance) int { return cmp.Compare(a.ItemID, b.ItemID) })
	return out
}
