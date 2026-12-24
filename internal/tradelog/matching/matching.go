// Package matching derives the FIFO flip log, read-time, from a raw GE
// offer ledger. Nothing here is persisted: given the ledger (offer rows
// however the caller sourced them — journal.db's ge_offers table in
// production), MatchOffers pairs completed buy fills to later completed
// sell fills, per item, oldest buy first, producing "matched lots". A
// lot's P/L is the sell revenue net of GE sell tax minus the buy cost, all
// quantity-weighted.
//
// Three invariants shape every function here, and a caller (the web API
// layer) must not work around them:
//
//   - Matching is derived at read time, never stored. There is no schema
//     for a "flip" — it is recomputed from the offer ledger on every call.
//   - FIFO, per item: the oldest still-open buy is always the one a sell
//     consumes from first.
//   - A sell can only consume a buy that finished no later than the sell
//     did — you cannot sell stock you had not yet finished buying. This is
//     enforced by comparing fillSortKey values with <=, not <, so a buy and
//     a sell completing in the same instant still pair (see fillSortKey).
//
// Which offers participate is deliberately narrower than "every row in the
// ledger": only fills with a nonzero filled quantity count, BOUGHT/SOLD
// participate in full, CANCELLED_BUY/CANCELLED_SELL participate at
// whatever quantity filled before the cancel (a partial fill before a
// cancel is still a real trade), and BUYING/SELLING (still in flight)
// never participate — an open order has no price/quantity history yet that
// FIFO can treat as settled.
//
// A fill with no known completion time cannot honor the "sell only matches
// earlier buys" rule, so it is excluded from matching outright and surfaced
// directly as Unmatched with Reason "unknown_completion" — the only
// population MatchOffers excludes by default. ForceFlipUUIDs is the escape
// hatch: re-admitting such a fill only makes sense if it has a posted time
// to order it by (an offer with neither a completion nor a posted time has
// no deterministic place in FIFO and stays excluded even when forced).
// ExcludedUUIDs is a stronger, explicit exclusion (an operator override
// marking an offer "not a flip") and wins over ForceFlipUUIDs if a UUID
// somehow carries both — an excluded fill's value must not vanish, so it
// is surfaced as Unmatched with Reason "not_flip" instead of entering the
// FIFO pool at all.
//
// GE tax arithmetic and its rule set live in one place, internal/taxes;
// TaxRules here wraps it and defaults to those package constants — tax is
// not an operator-configurable knob, so the suggestion engine and this
// package's web-facing P/L always agree.
package matching

import (
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"sort"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/clock"
	"github.com/zachjustice/quality-flipping-algorithm/internal/taxes"
)

// participatingStates are the offer states whose filled quantity is a real,
// completed (or completed-enough) fill. BUYING and SELLING — in-flight
// offers — are deliberately absent: an open order has no settled price or
// quantity history for FIFO to treat as a trade, no matter what its
// qty_filled currently reads.
var participatingStates = map[string]struct{}{
	"BOUGHT":         {},
	"SOLD":           {},
	"CANCELLED_BUY":  {},
	"CANCELLED_SELL": {},
}

// TaxRules holds the GE sell-tax parameters used when computing a matched
// lot's tax. Its zero value is NOT a usable default (ExemptIDs would be
// nil, TaxRate 0) — use DefaultTaxRules, which mirrors the internal/taxes
// package constants that are not operator-configurable.
type TaxRules struct {
	TaxRate       float64
	TaxCapPerItem int
	TaxMinPrice   int
	ExemptIDs     map[int]struct{}
}

// DefaultTaxRules is the TaxRules built from internal/taxes' package
// constants — the rules every production caller should pass unless a test
// needs to override them.
var DefaultTaxRules = TaxRules{
	TaxRate:       taxes.TaxRate,
	TaxCapPerItem: taxes.TaxCapPerItem,
	TaxMinPrice:   taxes.TaxMinPrice,
	ExemptIDs:     taxes.DefaultExemptIDs,
}

// PerUnit returns the floored GE sell tax for one unit of itemID sold at
// price.
func (r TaxRules) PerUnit(price int64, itemID int) int64 {
	return int64(taxes.GeTax(int(price), itemID, r.TaxRate, r.TaxCapPerItem, r.TaxMinPrice, r.ExemptIDs))
}

// SellTaxPerUnit is a convenience for callers that don't need a custom
// TaxRules: the floored GE sell tax for one unit of itemID sold at price,
// using DefaultTaxRules.
func SellTaxPerUnit(price int64, itemID int) int64 {
	return DefaultTaxRules.PerUnit(price, itemID)
}

// OfferRow is one row of the raw ledger MatchOffers consumes — the
// normalized, post-parse shape of a `ge_offers` record. Callers own
// sourcing this (journal.db in production, in-memory fixtures in tests);
// this package only reads it.
//
// Spent is the gold GrandExchangeOffer.getSpent() reports as actually
// moved, distinct from Price (the operator's typed offer price): the GE
// fills a buy at Price or below and refunds the difference, so the real
// cost can be lower than Price*QtyFilled. Nil for a row imported before
// this field existed, or for an offer with no fill yet — see FillPrice.
type OfferRow struct {
	UUID          string `json:"uuid"`
	ItemID        int    `json:"item_id"`
	ItemName      string `json:"item_name"`
	IsBuy         bool   `json:"is_buy"`
	Price         int64  `json:"price"`
	QtyFilled     int64  `json:"qty_filled"`
	State         string `json:"state"`
	CompletedAtMs *int64 `json:"completed_at_ms"`
	PostedAtMs    *int64 `json:"posted_at_ms"`
	Spent         *int64 `json:"spent"`
}

// perUnitFillPrice computes the effective per-unit fill price: spent / qty
// when spent is known and qty is nonzero, or price otherwise. Shared by
// OfferRow.FillPrice() and Fill.FillPrice() so the two stay in lockstep.
func perUnitFillPrice(price, qty int64, spent *int64) float64 {
	if spent != nil && qty != 0 {
		return float64(*spent) / float64(qty)
	}
	return float64(price)
}

// FillPrice returns the price per unit actually paid or received for this
// offer row: Spent / QtyFilled when Spent is known and QtyFilled is
// nonzero, or Price (the operator's typed offer price) otherwise. Kept
// distinct from Price rather than replacing it at the storage layer: the
// gap between the two is itself a signal that the operator's offer price
// was higher than the market needed.
func (o OfferRow) FillPrice() float64 {
	return perUnitFillPrice(o.Price, o.QtyFilled, o.Spent)
}

// Fill is a completed (or partially-completed) participating fill,
// normalized from an OfferRow. Qty is always > 0 for a Fill produced by
// NormalizeFills/ExcludedFills.
type Fill struct {
	UUID          string
	ItemID        int
	ItemName      string
	IsBuy         bool
	Price         int64
	Qty           int64
	CompletedAtMs *int64
	PostedAtMs    *int64
	Spent         *int64
}

// FillPrice mirrors OfferRow.FillPrice() for a normalized Fill: Spent / Qty
// when Spent is known and Qty is nonzero, or Price otherwise.
func (f Fill) FillPrice() float64 {
	return perUnitFillPrice(f.Price, f.Qty, f.Spent)
}

// RemainingCost prices the unsold tail using the same rounding as matched lots.
func (f Fill) RemainingCost(remaining int64) int64 {
	return allocatedMoney(f, f.Qty-remaining, remaining)
}

// allocatedMoney distributes an observed offer's exact gold over FIFO slices.
// Cumulative integer division assigns every remainder exactly once.
func allocatedMoney(f Fill, offset, qty int64) int64 {
	if f.Spent == nil {
		return f.Price * qty
	}
	at := func(n int64) int64 {
		v := new(big.Int).Mul(big.NewInt(*f.Spent), big.NewInt(n))
		return v.Div(v, big.NewInt(f.Qty)).Int64()
	}
	return at(offset+qty) - at(offset)
}

func isParticipating(o OfferRow) bool {
	if _, ok := participatingStates[o.State]; !ok {
		return false
	}
	return o.QtyFilled > 0
}

func toFill(o OfferRow) Fill {
	return Fill{
		UUID:          o.UUID,
		ItemID:        o.ItemID,
		ItemName:      o.ItemName,
		IsBuy:         o.IsBuy,
		Price:         o.Price,
		Qty:           o.QtyFilled,
		CompletedAtMs: o.CompletedAtMs,
		PostedAtMs:    o.PostedAtMs,
		Spent:         o.Spent,
	}
}

// NormalizeFills filters the raw ledger down to participating fills. It
// drops in-flight states, zero-fill offers, and any UUID present in
// excludedUUIDs (nil is treated as empty).
func NormalizeFills(offers []OfferRow, excludedUUIDs map[string]struct{}) []Fill {
	var fills []Fill
	for _, o := range offers {
		if _, excluded := excludedUUIDs[o.UUID]; excluded {
			continue
		}
		if !isParticipating(o) {
			continue
		}
		fills = append(fills, toFill(o))
	}
	return fills
}

// ExcludedFills returns the participating fills that WERE excluded from
// matching by UUID (the `not_flip` override population): an excluded
// offer's value must not vanish, it flows into non-flip income/spend
// instead of a flip lot. Only genuinely participating fills are returned —
// an override on an in-flight or zero-fill offer is a no-op, same as
// excluding nothing.
func ExcludedFills(offers []OfferRow, excludedUUIDs map[string]struct{}) []Fill {
	if len(excludedUUIDs) == 0 {
		return nil
	}
	var fills []Fill
	for _, o := range offers {
		if _, excluded := excludedUUIDs[o.UUID]; excluded && isParticipating(o) {
			fills = append(fills, toFill(o))
		}
	}
	return fills
}

// MatchedLot is one FIFO-paired buy->sell slice, quantity-weighted across
// buy/sell quantity boundaries. Exact allocated buy cost and sell revenue
// are stored for each slice. BuyCost exposes allocated cost; SellRevenueNet
// subtracts derived Tax from allocated revenue. Profit uses those amounts;
// StandingMs is derived from timestamps. MarshalJSON includes the derived
// fields in the web API response.
//
// BuyPrice/SellPrice are rounded per-unit FillPrice() values, not the raw
// offer Price: GE refunds can change the realized price. SellPrice is also
// the per-unit tax basis. FIFO can split one Fill across several lots, so
// exact gold is allocated to each slice independently of those rounded
// prices; for a fully matched Fill, its slices sum to its observed Spent
// when present.
// ge_offers.price is
// never deleted from the underlying ledger -- see OfferRow.FillPrice's doc
// comment -- only this derived, read-time view prefers the fill price.
type MatchedLot struct {
	ItemID            int
	ItemName          string
	Qty               int64
	BuyPrice          int64
	SellPrice         int64
	BuyPostedAtMs     *int64
	BuyCompletedAtMs  *int64
	SellCompletedAtMs int64
	BuyUUID           string
	SellUUID          string
	TaxRules          TaxRules
	exactBuyCost      int64
	exactSellRevenue  int64
	hasExactMoney     bool
}

// BuyCost is the total (untaxed — buys are never taxed) cost of the lot.
func (l MatchedLot) BuyCost() int64 {
	if l.hasExactMoney {
		return l.exactBuyCost
	}
	return l.BuyPrice * l.Qty
}

// Tax is the lot's total GE sell tax: the per-unit tax (per l.TaxRules) at
// the lot's sell price, times quantity. Computed per unit, never by
// flooring the lot total — see internal/taxes' package doc for why those
// disagree.
func (l MatchedLot) Tax() int64 {
	return l.TaxRules.PerUnit(l.SellPrice, l.ItemID) * l.Qty
}

// SellRevenueNet is the lot's sell revenue after tax.
func (l MatchedLot) SellRevenueNet() int64 {
	if l.hasExactMoney {
		return l.exactSellRevenue - l.Tax()
	}
	return l.SellPrice*l.Qty - l.Tax()
}

// Profit is the lot's net profit: sell revenue net of tax, minus buy cost.
func (l MatchedLot) Profit() int64 { return l.SellRevenueNet() - l.BuyCost() }

// StandingMs is the time the position stood: buy-posted to sell-completed.
// It returns nil when the buy's posted time is unknown (a real fraction of
// offers never have one) or when the delta would be negative (clock skew
// between the buy and sell records) — never a garbage negative value.
func (l MatchedLot) StandingMs() *int64 {
	if l.BuyPostedAtMs == nil {
		return nil
	}
	delta := l.SellCompletedAtMs - *l.BuyPostedAtMs
	if delta < 0 {
		return nil
	}
	return &delta
}

// MarshalJSON flattens MatchedLot's stored fields plus its derived money
// fields into one object, matching flip.tradelog.matching.MatchedLot.to_dict.
func (l MatchedLot) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		ItemID            int    `json:"item_id"`
		ItemName          string `json:"item_name"`
		Qty               int64  `json:"qty"`
		BuyPrice          int64  `json:"buy_price"`
		SellPrice         int64  `json:"sell_price"`
		BuyPostedAtMs     *int64 `json:"buy_posted_at_ms"`
		BuyCompletedAtMs  *int64 `json:"buy_completed_at_ms"`
		SellCompletedAtMs int64  `json:"sell_completed_at_ms"`
		BuyUUID           string `json:"buy_uuid"`
		SellUUID          string `json:"sell_uuid"`
		BuyCost           int64  `json:"buy_cost"`
		Tax               int64  `json:"tax"`
		SellRevenueNet    int64  `json:"sell_revenue_net"`
		Profit            int64  `json:"profit"`
		StandingMs        *int64 `json:"standing_ms"`
	}{
		ItemID: l.ItemID, ItemName: l.ItemName, Qty: l.Qty,
		BuyPrice: l.BuyPrice, SellPrice: l.SellPrice,
		BuyPostedAtMs: l.BuyPostedAtMs, BuyCompletedAtMs: l.BuyCompletedAtMs,
		SellCompletedAtMs: l.SellCompletedAtMs,
		BuyUUID:           l.BuyUUID, SellUUID: l.SellUUID,
		BuyCost: l.BuyCost(), Tax: l.Tax(), SellRevenueNet: l.SellRevenueNet(),
		Profit: l.Profit(), StandingMs: l.StandingMs(),
	})
}

// Unmatched is leftover buy or sell quantity that never paired, exposed
// for overrides/UI (a personal purchase, a collected-item sale, or a fill
// this package could not place in FIFO order at all).
type Unmatched struct {
	UUID          string `json:"uuid"`
	ItemID        int    `json:"item_id"`
	ItemName      string `json:"item_name"`
	IsBuy         bool   `json:"is_buy"`
	Price         int64  `json:"price"`
	Qty           int64  `json:"qty"`
	CompletedAtMs *int64 `json:"completed_at_ms"`
	PostedAtMs    *int64 `json:"posted_at_ms"`
	// Reason explains why this fill didn't pair, e.g. "unknown_completion"
	// or "not_flip". Empty when the fill simply never found a counterpart
	// (a genuine personal buy or collected-item sale).
	Reason string `json:"reason"`
}

// MatchResult is MatchOffers' output: matched lots plus unmatched buy and
// sell remainders. All three slices are initialized non-nil (empty rather
// than nil when there's nothing to report), so JSON callers always see
// "[]", never "null".
type MatchResult struct {
	Lots           []MatchedLot `json:"lots"`
	UnmatchedBuys  []Unmatched  `json:"unmatched_buys"`
	UnmatchedSells []Unmatched  `json:"unmatched_sells"`
}

// fillSortKey is fills' FIFO ordering key: completion time first, then
// posted time (fills with no posted time sort last within a completion
// tie), then UUID as a final deterministic tiebreak. A Fill with a nil
// CompletedAtMs must never reach this — MatchOffers routes those to
// Unmatched (or gives them a synthetic completion via ForceFlipUUIDs)
// before sorting ever happens.
type fillSortKey struct {
	completedMs int64
	postedMs    int64
	uuid        string
}

const sortKeyNoPosted = int64(1) << 62

func keyOf(f Fill) fillSortKey {
	completed := int64(0)
	if f.CompletedAtMs != nil {
		completed = *f.CompletedAtMs
	}
	posted := sortKeyNoPosted
	if f.PostedAtMs != nil {
		posted = *f.PostedAtMs
	}
	return fillSortKey{completedMs: completed, postedMs: posted, uuid: f.UUID}
}

func (a fillSortKey) less(b fillSortKey) bool {
	if a.completedMs != b.completedMs {
		return a.completedMs < b.completedMs
	}
	if a.postedMs != b.postedMs {
		return a.postedMs < b.postedMs
	}
	return a.uuid < b.uuid
}

// le reports a <= b under the same ordering as less. This is the exact
// comparison the FIFO admission loop uses: a buy is only admitted into the
// open pool for a sell whose key is >= the buy's — you cannot sell stock
// you had not yet finished buying, but a buy and a sell completing at the
// same instant (and, on a further tie, the same posted time) still pair.
func (a fillSortKey) le(b fillSortKey) bool {
	return a.less(b) || a == b
}

type openBuy struct {
	fill      Fill
	remaining int64
}

// MatchWithOverrides is MatchOffers under a Portfolio's stored override
// classifications (journal Overrides: uuid -> "not_flip" | "force_flip").
// Every reader of observed money -- the web history routes and
// calibrate-fill -- goes through it, so they agree under the same overrides.
func MatchWithOverrides(offers []OfferRow, overrides map[string]string, taxRules TaxRules) MatchResult {
	notFlip := map[string]struct{}{}
	forceFlip := map[string]struct{}{}
	for uuid, v := range overrides {
		switch v {
		case "not_flip":
			notFlip[uuid] = struct{}{}
		case "force_flip":
			forceFlip[uuid] = struct{}{}
		}
	}
	return MatchOffers(offers, notFlip, forceFlip, taxRules)
}

// MatchOffers FIFO-matches buy fills to later sell fills, per item. Pure
// and read-only: it derives its result entirely from offers plus the three
// override inputs, never mutating offers or touching storage.
//
// excludedUUIDs is the `not_flip` override population (see package doc);
// nil is treated as empty. forceFlipUUIDs is the `force_flip` override
// population, re-admitting an unknown-completion fill when it has a posted
// time to order it by; nil is treated as empty. If a UUID is in both,
// excludedUUIDs wins.
func MatchOffers(offers []OfferRow, excludedUUIDs, forceFlipUUIDs map[string]struct{}, taxRules TaxRules) MatchResult {
	fills := NormalizeFills(offers, excludedUUIDs)

	result := MatchResult{
		Lots:           []MatchedLot{},
		UnmatchedBuys:  []Unmatched{},
		UnmatchedSells: []Unmatched{},
	}

	for _, f := range ExcludedFills(offers, excludedUUIDs) {
		u := Unmatched{
			UUID: f.UUID, ItemID: f.ItemID, ItemName: f.ItemName, IsBuy: f.IsBuy,
			Price: f.Price, Qty: f.Qty, CompletedAtMs: f.CompletedAtMs, PostedAtMs: f.PostedAtMs,
			Reason: "not_flip",
		}
		if f.IsBuy {
			result.UnmatchedBuys = append(result.UnmatchedBuys, u)
		} else {
			result.UnmatchedSells = append(result.UnmatchedSells, u)
		}
	}

	byItemBuys := map[int][]Fill{}
	byItemSells := map[int][]Fill{}

	for _, f := range fills {
		if f.CompletedAtMs == nil {
			if _, forced := forceFlipUUIDs[f.UUID]; forced && f.PostedAtMs != nil {
				f.CompletedAtMs = f.PostedAtMs
				if f.IsBuy {
					byItemBuys[f.ItemID] = append(byItemBuys[f.ItemID], f)
				} else {
					byItemSells[f.ItemID] = append(byItemSells[f.ItemID], f)
				}
				continue
			}
			u := Unmatched{
				UUID: f.UUID, ItemID: f.ItemID, ItemName: f.ItemName, IsBuy: f.IsBuy,
				Price: f.Price, Qty: f.Qty, CompletedAtMs: nil, PostedAtMs: f.PostedAtMs,
				Reason: "unknown_completion",
			}
			if f.IsBuy {
				result.UnmatchedBuys = append(result.UnmatchedBuys, u)
			} else {
				result.UnmatchedSells = append(result.UnmatchedSells, u)
			}
			continue
		}
		if f.IsBuy {
			byItemBuys[f.ItemID] = append(byItemBuys[f.ItemID], f)
		} else {
			byItemSells[f.ItemID] = append(byItemSells[f.ItemID], f)
		}
	}

	// Iterate items in a deterministic (sorted) order. Go map iteration
	// order is randomized, and nothing here actually depends on cross-item
	// ordering — result.Lots/UnmatchedBuys/UnmatchedSells are always
	// grouped or sorted downstream (Summarize sorts by profit, FilterLots
	// doesn't care about order). Sorting here just removes the
	// nondeterminism at the source instead of relying on every downstream
	// consumer to mask it.
	itemIDSet := make(map[int]struct{}, len(byItemBuys)+len(byItemSells))
	for id := range byItemBuys {
		itemIDSet[id] = struct{}{}
	}
	for id := range byItemSells {
		itemIDSet[id] = struct{}{}
	}
	itemIDs := make([]int, 0, len(itemIDSet))
	for id := range itemIDSet {
		itemIDs = append(itemIDs, id)
	}
	sort.Ints(itemIDs)

	for _, itemID := range itemIDs {
		buys := byItemBuys[itemID]
		sells := byItemSells[itemID]
		sort.SliceStable(buys, func(i, j int) bool { return keyOf(buys[i]).less(keyOf(buys[j])) })
		sort.SliceStable(sells, func(i, j int) bool { return keyOf(sells[i]).less(keyOf(sells[j])) })

		var openBuys []openBuy
		buyIdx := 0

		for _, sell := range sells {
			sellKey := keyOf(sell)
			// Admit every buy that completed at or before this sell's
			// completion (fillSortKey.le, not less: a same-instant tie
			// still pairs — see fillSortKey doc).
			for buyIdx < len(buys) && keyOf(buys[buyIdx]).le(sellKey) {
				b := buys[buyIdx]
				openBuys = append(openBuys, openBuy{fill: b, remaining: b.Qty})
				buyIdx++
			}

			sellRemaining := sell.Qty
			for sellRemaining > 0 && len(openBuys) > 0 {
				head := &openBuys[0]
				take := head.remaining
				if sellRemaining < take {
					take = sellRemaining
				}
				itemName := sell.ItemName
				if itemName == "" {
					itemName = head.fill.ItemName
				}
				result.Lots = append(result.Lots, MatchedLot{
					ItemID:            itemID,
					ItemName:          itemName,
					Qty:               take,
					BuyPrice:          int64(math.Round(head.fill.FillPrice())),
					SellPrice:         int64(math.Round(sell.FillPrice())),
					BuyPostedAtMs:     head.fill.PostedAtMs,
					BuyCompletedAtMs:  head.fill.CompletedAtMs,
					SellCompletedAtMs: *sell.CompletedAtMs,
					BuyUUID:           head.fill.UUID,
					SellUUID:          sell.UUID,
					TaxRules:          taxRules,
					exactBuyCost:      allocatedMoney(head.fill, head.fill.Qty-head.remaining, take),
					exactSellRevenue:  allocatedMoney(sell, sell.Qty-sellRemaining, take),
					hasExactMoney:     true,
				})
				head.remaining -= take
				sellRemaining -= take
				if head.remaining == 0 {
					openBuys = openBuys[1:]
				}
			}

			if sellRemaining > 0 {
				// Sold more than we had bought (by this time): the
				// remainder is a collected-item / unmatched sell.
				result.UnmatchedSells = append(result.UnmatchedSells, Unmatched{
					UUID: sell.UUID, ItemID: itemID, ItemName: sell.ItemName, IsBuy: false,
					Price: sell.Price, Qty: sellRemaining,
					CompletedAtMs: sell.CompletedAtMs, PostedAtMs: sell.PostedAtMs,
				})
			}
		}

		// Any buys still open (fully or partially) never sold: personal buys.
		for _, ob := range openBuys {
			result.UnmatchedBuys = append(result.UnmatchedBuys, Unmatched{
				UUID: ob.fill.UUID, ItemID: itemID, ItemName: ob.fill.ItemName, IsBuy: true,
				Price: ob.fill.Price, Qty: ob.remaining,
				CompletedAtMs: ob.fill.CompletedAtMs, PostedAtMs: ob.fill.PostedAtMs,
			})
		}
		// And any buys not yet admitted (completed after the last sell).
		for ; buyIdx < len(buys); buyIdx++ {
			b := buys[buyIdx]
			result.UnmatchedBuys = append(result.UnmatchedBuys, Unmatched{
				UUID: b.UUID, ItemID: itemID, ItemName: b.ItemName, IsBuy: true,
				Price: b.Price, Qty: b.Qty,
				CompletedAtMs: b.CompletedAtMs, PostedAtMs: b.PostedAtMs,
			})
		}
	}

	return result
}

// InInterval reports whether t lies in the half-open interval
// [startMs, endMs). A nil bound is unbounded on that side, so equal non-nil
// bounds are the empty interval. Every dated filter in this package -- lots
// by sell completion, unmatched cashflow by its completion -- goes through
// it, so the flip log, the top-items view and the daily series always agree
// about an event sitting exactly on a boundary.
func InInterval(t int64, startMs, endMs *int64) bool {
	if startMs != nil && t < *startMs {
		return false
	}
	if endMs != nil && t >= *endMs {
		return false
	}
	return true
}

// FilterLots filters matched lots by exact item name and/or the half-open
// sell-completion interval [startMs, endMs). The range applies to
// SellCompletedAtMs (the profit-recognition anchor); matching itself always
// runs over full history so FIFO cost basis is stable -- only the resulting
// lots are filtered here, so a sell inside the range keeps the cost of a buy
// outside it. item nil means no item filter; a non-nil item selects only
// lots whose ItemName equals it byte for byte (no case folding, trimming,
// substring or item-id lookup). startMs/endMs nil means unbounded on that
// side.
func FilterLots(lots []MatchedLot, item *string, startMs, endMs *int64) []MatchedLot {
	out := make([]MatchedLot, 0, len(lots))
	for _, lot := range lots {
		if !InInterval(lot.SellCompletedAtMs, startMs, endMs) {
			continue
		}
		if item != nil && lot.ItemName != *item {
			continue
		}
		out = append(out, lot)
	}
	return out
}

// ItemSummary is one item's aggregate over a set of matched lots.
type ItemSummary struct {
	ItemID   int          `json:"item_id"`
	ItemName string       `json:"item_name"`
	Qty      int64        `json:"qty"`
	Profit   int64        `json:"profit"`
	BuyCost  int64        `json:"buy_cost"`
	Tax      int64        `json:"tax"`
	Lots     []MatchedLot `json:"lots"`
	LotCount int          `json:"lot_count"`
}

// Totals is the grand total across every ItemSummary in a SummaryResult.
type Totals struct {
	Qty      int64 `json:"qty"`
	Profit   int64 `json:"profit"`
	BuyCost  int64 `json:"buy_cost"`
	Tax      int64 `json:"tax"`
	LotCount int   `json:"lot_count"`
}

// SummaryResult is Summarize's output: per-item groups plus a grand total,
// exactly the shape GET /api/flips returns.
type SummaryResult struct {
	Items  []ItemSummary `json:"items"`
	Totals Totals        `json:"totals"`
}

// Summarize groups lots by item with per-item and grand totals, for the
// API/UI. Items are ordered by total profit descending; ties preserve each
// item's first-appearance order in lots (sort.SliceStable).
func Summarize(lots []MatchedLot) SummaryResult {
	byItem := map[int]*ItemSummary{}
	order := make([]int, 0)
	for _, lot := range lots {
		grp, ok := byItem[lot.ItemID]
		if !ok {
			grp = &ItemSummary{ItemID: lot.ItemID, ItemName: lot.ItemName}
			byItem[lot.ItemID] = grp
			order = append(order, lot.ItemID)
		}
		grp.Qty += lot.Qty
		grp.Profit += lot.Profit()
		grp.BuyCost += lot.BuyCost()
		grp.Tax += lot.Tax()
		grp.Lots = append(grp.Lots, lot)
	}

	items := make([]ItemSummary, 0, len(order))
	for _, id := range order {
		g := byItem[id]
		g.LotCount = len(g.Lots)
		items = append(items, *g)
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].Profit > items[j].Profit })

	var totals Totals
	for _, g := range items {
		totals.Qty += g.Qty
		totals.Profit += g.Profit
		totals.BuyCost += g.BuyCost
		totals.Tax += g.Tax
		totals.LotCount += g.LotCount
	}

	return SummaryResult{Items: items, Totals: totals}
}

// TopItemMetrics lists the metrics /api/top-items can sort by — a
// documentation constant, not consumed by RankItems itself (sorting is a
// presentation concern owned by the caller).
var TopItemMetrics = []string{"profit", "roi", "profit_per_unit", "qty", "lot_count"}

// TopItem is one item's aggregate for the Top Earners view: ItemSummary's
// fields (minus the per-lot detail) plus two derived ratios.
type TopItem struct {
	ItemID   int    `json:"item_id"`
	ItemName string `json:"item_name"`
	Qty      int64  `json:"qty"`
	Profit   int64  `json:"profit"`
	BuyCost  int64  `json:"buy_cost"`
	Tax      int64  `json:"tax"`
	LotCount int    `json:"lot_count"`
	// ROI is Profit/BuyCost. nil (not 0 or +Inf, either of which would
	// misleadingly rank as "worst" or "best") when BuyCost is 0 — every
	// matched lot of the item had a zero buy price.
	ROI *float64 `json:"roi"`
	// ProfitPerUnit is Profit/Qty. Qty is always > 0 for any item with at
	// least one lot, but guarded anyway for safety.
	ProfitPerUnit *float64 `json:"profit_per_unit"`
}

// RankItems computes per-item aggregates for the Top Earners view: a thin
// wrapper over Summarize(lots).Items that adds ROI and ProfitPerUnit and
// drops the per-lot detail (top-items is an aggregate view, not the trade
// log). Does not itself filter by range — callers should FilterLots first,
// exactly like /api/timeseries filters lots before BuildTimeseries. Not
// sorted here; returned in Summarize's default profit-descending order.
func RankItems(lots []MatchedLot) []TopItem {
	items := Summarize(lots).Items
	ranked := make([]TopItem, 0, len(items))
	for _, g := range items {
		var roi, profitPerUnit *float64
		if g.BuyCost != 0 {
			v := float64(g.Profit) / float64(g.BuyCost)
			roi = &v
		}
		if g.Qty != 0 {
			v := float64(g.Profit) / float64(g.Qty)
			profitPerUnit = &v
		}
		ranked = append(ranked, TopItem{
			ItemID: g.ItemID, ItemName: g.ItemName, Qty: g.Qty, Profit: g.Profit,
			BuyCost: g.BuyCost, Tax: g.Tax, LotCount: g.LotCount,
			ROI: roi, ProfitPerUnit: profitPerUnit,
		})
	}
	return ranked
}

// dayKey buckets an epoch-ms timestamp into its calendar day in loc
// ("2006-01-02"). The zone is always the caller's (a request's tz): the
// process's own time.Local never decides what a day is, because the machine
// running `flip web` serves Accounts in every zone.
func dayKey(ms int64, loc *time.Location) string {
	return time.UnixMilli(ms).In(loc).Format("2006-01-02")
}

// nowMs is epoch ms for the current moment, routed through clock.Now() (not
// time.Now()) so FLIP_NOW freezes it for the e2e suite. The caller's zone
// then decides which calendar day that instant is.
func nowMs() int64 {
	return int64(clock.Now() * 1000)
}

// zoneDate is ms's calendar date in loc, held at midnight UTC. The fill
// window needs dates, not instants: a zone that skips midnight at a daylight
// saving change has no 00:00 to build in loc, and time.Date would normalize
// it back into the previous day.
func zoneDate(ms int64, loc *time.Location) time.Time {
	y, m, d := time.UnixMilli(ms).In(loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// civilDay numbers a calendar date (its year, month and day only) as days
// since 1970-01-01. Two dates' difference is then the number of
// calendar days between them, whatever the zone's DST transitions made
// those days' lengths -- computed in O(1), with no per-day iteration.
func civilDay(t time.Time) int64 {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix() / 86400
}

// daterangeKeys returns every calendar day key from first to last,
// inclusive, both zoneDate values. Callers bound the span (see
// BuildTimeseries) before calling it.
func daterangeKeys(first, last time.Time) []string {
	keys := make([]string, 0, civilDay(last)-civilDay(first)+1)
	for d := first; !d.After(last); d = d.AddDate(0, 0, 1) {
		keys = append(keys, d.Format("2006-01-02"))
	}
	return keys
}

// lastRepresentableYear is the last year a "YYYY-MM-DD" day key can spell.
const lastRepresentableYear = 9999

// ErrTimeseriesTooLarge is BuildTimeseries' refusal when the complete dense
// series would hold more days than the caller's budget, or a day past
// lastRepresentableYear. It is returned before any per-day work, never as a
// truncated series.
var ErrTimeseriesTooLarge = errors.New("matching: the dense timeseries exceeds the response budget")

// Day is one calendar day's slice of the timeseries.
type Day struct {
	Date          string `json:"date"`
	FlipProfit    int64  `json:"flip_profit"`
	NonFlipIncome int64  `json:"non_flip_income"`
	NonFlipSpend  int64  `json:"non_flip_spend"`
}

// Timeseries is BuildTimeseries' output.
type Timeseries struct {
	Days []Day `json:"days"`
	// UnrecognizedIncome/UnrecognizedSpend are unmatched sells/buys with no
	// completion timestamp: they can't be placed in any day bucket, so they
	// are NOT range-filtered -- all-time totals regardless of startMs/endMs.
	// In practice every observed record carries a completion time, so this
	// is a defensive edge, not a common case.
	UnrecognizedIncome int64 `json:"unrecognized_income"`
	UnrecognizedSpend  int64 `json:"unrecognized_spend"`
}

type dayBucket struct {
	flipProfit, nonFlipIncome, nonFlipSpend int64
}

// BuildTimeseries computes a per-calendar-day series: flip profit, non-flip
// income, non-flip spend. A day is a calendar day in loc, the caller's zone
// (a request's tz), never the process's own. It reuses MatchOffers' own
// outputs -- no tax/pairing re-derivation:
//
//   - flip_profit sums MatchedLot.Profit() (already net of tax), bucketed
//     by SellCompletedAtMs (the profit-recognition anchor, consistent with
//     FilterLots/GET /api/flips).
//   - non_flip_income sums Unmatched SELL revenue net of tax, bucketed by
//     CompletedAtMs.
//   - non_flip_spend sums Unmatched BUY cost (buys are never taxed),
//     bucketed by CompletedAtMs.
//
// Dated events are filtered to the half-open [startMs, endMs) (InInterval);
// a nil bound is unbounded, and a caller must not pass startMs > endMs.
// Unmatched cashflow with no completion time is never dated: it is summed
// into UnrecognizedIncome/UnrecognizedSpend over all history.
//
// Days with zero activity are zero-filled, not omitted. The fill window is
// presentation only -- it never narrows the event filter above -- and is:
//
//   - both bounds, equal: the empty interval, so no days at all.
//   - both bounds: every day from startMs's day through the day holding
//     endMs-1, so an exclusive end exactly at midnight in loc does not
//     introduce the day it begins.
//   - only startMs (an open-ended "since N days ago" range): from startMs's
//     day through "today" (the current instant's day in loc), so a quiet day
//     inside the window plots as zero rather than collapsing the gap.
//   - only endMs: from the first active day through the day holding
//     endMs-1.
//   - neither bound: from the first active day to the last active day.
//
// An active day outside the window (only possible past "today" with an open
// end) is still listed, and a window whose first day falls after its last
// is just the active days.
//
// maxDays bounds the complete response: the window's length is computed
// from its two endpoints, before anything is iterated or allocated per day,
// and a response that would hold more than maxDays days (or a day past year
// 9999) is ErrTimeseriesTooLarge instead of a truncated series.
func BuildTimeseries(lots []MatchedLot, unmatchedBuys, unmatchedSells []Unmatched, startMs, endMs *int64, loc *time.Location, taxRules TaxRules, maxDays int) (Timeseries, error) {
	byDay := map[string]*dayBucket{}
	var firstMs, lastMs int64
	dated := false
	bucket := func(ms int64) *dayBucket {
		if !dated || ms < firstMs {
			firstMs = ms
		}
		if !dated || ms > lastMs {
			lastMs = ms
		}
		dated = true
		key := dayKey(ms, loc)
		b, ok := byDay[key]
		if !ok {
			b = &dayBucket{}
			byDay[key] = b
		}
		return b
	}

	for _, lot := range lots {
		if t := lot.SellCompletedAtMs; InInterval(t, startMs, endMs) {
			bucket(t).flipProfit += lot.Profit()
		}
	}

	var unrecognizedIncome int64
	for _, u := range unmatchedSells {
		net := u.Price*u.Qty - taxRules.PerUnit(u.Price, u.ItemID)*u.Qty
		if u.CompletedAtMs == nil {
			unrecognizedIncome += net
			continue
		}
		if t := *u.CompletedAtMs; InInterval(t, startMs, endMs) {
			bucket(t).nonFlipIncome += net
		}
	}

	var unrecognizedSpend int64
	for _, u := range unmatchedBuys {
		if u.CompletedAtMs == nil {
			unrecognizedSpend += u.Price * u.Qty
			continue
		}
		if t := *u.CompletedAtMs; InInterval(t, startMs, endMs) {
			bucket(t).nonFlipSpend += u.Price * u.Qty
		}
	}

	out := Timeseries{Days: []Day{}, UnrecognizedIncome: unrecognizedIncome, UnrecognizedSpend: unrecognizedSpend}
	if startMs != nil && endMs != nil && *startMs == *endMs {
		return out, nil
	}

	// The window, as the two instants whose days in loc it spans inclusively.
	var fillFirst, fillLast *int64
	switch {
	case startMs != nil && endMs != nil:
		last := *endMs - 1
		fillFirst, fillLast = startMs, &last
	case startMs != nil:
		today := nowMs()
		fillFirst, fillLast = startMs, &today
	case endMs != nil && dated:
		last := *endMs - 1
		fillFirst, fillLast = &firstMs, &last
	case dated:
		fillFirst, fillLast = &firstMs, &lastMs
	}

	dataKeys := make([]string, 0, len(byDay))
	for k := range byDay {
		dataKeys = append(dataKeys, k)
	}
	sort.Strings(dataKeys)

	dayKeys := dataKeys
	if fillFirst != nil {
		first, last := zoneDate(*fillFirst, loc), zoneDate(*fillLast, loc)
		if span := civilDay(last) - civilDay(first) + 1; span > 0 {
			if span > int64(maxDays) || last.Year() > lastRepresentableYear {
				return Timeseries{}, ErrTimeseriesTooLarge
			}
			dayKeys = daterangeKeys(first, last)
			present := make(map[string]struct{}, len(dayKeys))
			for _, k := range dayKeys {
				present[k] = struct{}{}
			}
			// Activity past the window (an open end beyond "today") is
			// listed on its own day rather than dropped: the window is
			// presentation and never narrows the event filter.
			for _, k := range dataKeys {
				if _, ok := present[k]; !ok {
					dayKeys = append(dayKeys, k)
				}
			}
			sort.Strings(dayKeys)
		}
	}
	if len(dayKeys) > maxDays || (dated && time.UnixMilli(lastMs).In(loc).Year() > lastRepresentableYear) {
		return Timeseries{}, ErrTimeseriesTooLarge
	}

	days := make([]Day, 0, len(dayKeys))
	for _, k := range dayKeys {
		b := byDay[k]
		if b == nil {
			b = &dayBucket{}
		}
		days = append(days, Day{
			Date: k, FlipProfit: b.flipProfit,
			NonFlipIncome: b.nonFlipIncome, NonFlipSpend: b.nonFlipSpend,
		})
	}
	out.Days = days
	return out, nil
}
