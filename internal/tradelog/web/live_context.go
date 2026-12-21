package web

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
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

// slotsFitDetail rejects a request whose free Slots and active Offers
// together claim more Slots than the Grand Exchange has. The Plugin reads
// both from one game-state read, so only a contradictory client sends it.
const slotsFitDetail = "slots plus the number of active_offers must not exceed the usable Slots."

// gameContext is the client's current Character and world snapshot. A free
// world limits advice for this request without changing observed membership.
type gameContext struct {
	Membership journal.CharacterMembership `json:"membership"`
	F2PWorld   bool                        `json:"f2p_world"`
}

func (g gameContext) usableSlots() int {
	if g.Membership == journal.MembershipMember {
		return 8
	}
	return 3
}

func (g gameContext) effectiveMembers() bool {
	return g.Membership == journal.MembershipMember && !g.F2PWorld
}

func parseGameContext(rawMembership, rawF2PWorld json.RawMessage) (gameContext, bool) {
	m, ok := decodeStrictJSONString(rawMembership)
	if !ok || (m != string(journal.MembershipMember) && m != string(journal.MembershipF2P)) {
		return gameContext{}, false
	}
	world, ok := parseExactBool(rawF2PWorld)
	return gameContext{Membership: journal.CharacterMembership(m), F2PWorld: world}, ok
}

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

// slotsFit reports whether free Slots and active Offers describe one
// possible Grand Exchange. Terminal Offers awaiting collection occupy Slots
// without being active, so the sum may be below eight but never above it.
func slotsFit(slots int, active []activeOffer, usable int) bool {
	if slots+len(active) > usable {
		return false
	}
	for _, offer := range active {
		if offer.Slot >= usable {
			return false
		}
	}
	return true
}

// personalContext is what Recommendations and Quotes share about the caller
// beyond the market: unsold holdings by item, the trailing-four-hour buy
// estimate, each item's last buy and sell prices, and the items and count of
// the client's active Offers.
type personalContext struct {
	recentBuys        map[int64]int64
	holding           map[int64]int64
	lastBuy, lastSell map[int64]int64
	openItems         map[int64]struct{}
	openOffers        int
	game              gameContext
}

// readPersonalContext reads only the caller's reconciled, counted history.
// Open Offers and spendable resources come exclusively from the complete live
// request, so a stale journal Offer can neither exclude an item nor count as
// open.
func readPersonalContext(ctx context.Context, offers *journal.Offers, active []activeOffer, game gameContext, nowMs int64) (personalContext, error) {
	history, err := offers.PersonalHistory(ctx, nowMs-int64(evaluate.BuyLimitWindowHours*60*60*1000))
	if err != nil {
		return personalContext{}, err
	}
	p := personalContext{recentBuys: history.BoughtSince, holding: history.Held, lastBuy: history.LastBuy, lastSell: history.LastSell,
		openItems: map[int64]struct{}{}, openOffers: len(active), game: game}
	for _, o := range active {
		p.openItems[o.ItemID] = struct{}{}
	}
	return p, nil
}

// lastPrices is itemID's LastBuyPrice and LastSellPrice.
func (p personalContext) lastPrices(itemID int64) (buy, sell *int64) {
	if price, ok := p.lastBuy[itemID]; ok {
		buy = &price
	}
	if price, ok := p.lastSell[itemID]; ok {
		sell = &price
	}
	return buy, sell
}

// appliedPersonalConfig is the saved configuration plus the effective personal
// context, so a served Recommendation can be explained without replaying
// history that has since advanced.
func appliedPersonalConfig(cfg *config.Config, req recommendationRequest, personal personalContext) map[string]any {
	out := config.ToJSONMap(cfg)
	out["personal_context"] = map[string]any{
		"active_offers": req.activeOffers, "holding_quantities": personal.holding,
		"recent_buys_estimate": personal.recentBuys, "skip": sortedIDs(req.skip), "holding_exclusions": sortedIDs(req.holding),
		"membership": personal.game.Membership, "f2p_world": personal.game.F2PWorld, "usable_slots": personal.game.usableSlots(),
	}
	return out
}
