package backtest

import (
	"fmt"
	"sort"

	"github.com/zachjustice/osrs-trader/internal/estimators"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
)

// Portfolio is the pure, in-memory GE resource state behind the canonical
// cross-cycle replay policy recorded in ADR-0010: a buy offer reserves one
// physical slot and its
// unspent order gold from placement until it closes (full fill or buy
// deadline); that slot frees at the close and immediately takes the same
// trade's sell offer, for exactly the units the buy acquired; and the sell
// deadline runs from that placement, which is the buy's close.
//
// So an offer here always occupies a real slot, and one TRADE occupies
// exactly one slot from its buy's placement to its sell's close. Portfolio
// itself does not know about trades and does not enforce that -- it is an
// offer-level ledger, and OpenSell will take any free slot it is offered.
// The pairing is replay_events.go's, which is also where the reason lives:
// selling a partial fill out of a second slot, while the buy was still
// filling, was the policy until 2026-09 and stranded units.
//
// Portfolio only accounts for these resources. It does not decide which
// candidate gets a slot, does not touch market data, and does not run the
// fill simulation -- that event ordering is replay_events.go's
// orchestration. Every method here is a pure state transition: given the
// same starting state and the same call, the result is always the same.
type Portfolio struct {
	cash     int64
	nSlots   int
	buys     map[int]*BuyOffer
	sells    map[int]*SellOffer
	buyFills map[int64][]estimators.BuyFill // itemID -> fills, for the rolling GE buy-limit ledger
}

// BuyOffer is one open buy leg occupying one physical slot. Reserved is the
// gold committed to the offer's UNSPENT remainder; it shrinks only when
// CloseBuy credits back whatever a partial fill left unspent.
type BuyOffer struct {
	SlotID     int
	ItemID     int64
	Qty        int
	UnitPrice  int64
	Reserved   int64
	Filled     int
	PlacedTS   int64
	DeadlineTS int64
}

// SellOffer is one open sell leg occupying one physical slot -- under the
// sequential policy, the slot its own trade's buy leg just released. NetUnit
// is the already-taxed proceeds credited per unit sold.
type SellOffer struct {
	SlotID     int
	ItemID     int64
	Qty        int
	NetUnit    int64
	Filled     int
	PlacedTS   int64
	DeadlineTS int64
}

// NewPortfolio starts a portfolio with startCash free and nSlots physical
// GE slots, none of them occupied.
func NewPortfolio(startCash int64, nSlots int) *Portfolio {
	return &Portfolio{
		cash:     startCash,
		nSlots:   nSlots,
		buys:     make(map[int]*BuyOffer),
		sells:    make(map[int]*SellOffer),
		buyFills: make(map[int64][]estimators.BuyFill),
	}
}

// FreeSlots returns the number of physical slots holding neither an open
// buy nor an open sell.
func (p *Portfolio) FreeSlots() int {
	return p.nSlots - len(p.buys) - len(p.sells)
}

// FreeCash returns the gold not reserved by any open buy offer.
func (p *Portfolio) FreeCash() int64 {
	return p.cash
}

// RemainingBuyLimit reports the units of itemID still purchasable at
// decisionTS under the GE's rolling four-hour limit, from this portfolio's
// own fill ledger. It defers to the package's existing remainingBuyLimit
// arithmetic (see replay.go) so the boundary rule has one implementation.
func (p *Portfolio) RemainingBuyLimit(itemID int64, limit int64, decisionTS int64) int64 {
	return remainingBuyLimit(limit, p.buyFills[itemID], decisionTS)
}

// freeSlotID returns the lowest-numbered slot holding neither an open buy
// nor an open sell. Slot IDs are assigned by the portfolio, not the caller,
// so two portfolios given the same sequence of calls always agree on which
// physical slot a given offer lands in.
func (p *Portfolio) freeSlotID() (int, bool) {
	for i := 0; i < p.nSlots; i++ {
		if _, occ := p.buys[i]; occ {
			continue
		}
		if _, occ := p.sells[i]; occ {
			continue
		}
		return i, true
	}
	return 0, false
}

// OpenBuy reserves one free slot and qty*unitPrice of cash for a new buy
// offer, from placedTS until deadlineTS. Reservation is atomic: if no slot
// or insufficient cash is free, it returns (nil, false) and mutates
// nothing.
func (p *Portfolio) OpenBuy(itemID int64, qty int, unitPrice int64, placedTS, deadlineTS int64) (*BuyOffer, bool) {
	slotID, ok := p.freeSlotID()
	if !ok {
		return nil, false
	}
	cost := int64(qty) * unitPrice
	if cost > p.cash {
		return nil, false
	}
	p.cash -= cost
	b := &BuyOffer{
		SlotID: slotID, ItemID: itemID, Qty: qty, UnitPrice: unitPrice,
		Reserved: cost, PlacedTS: placedTS, DeadlineTS: deadlineTS,
	}
	p.buys[slotID] = b
	return b, true
}

// ApplyBuyFill records a partial or full fill of slotID's open buy at ts
// and appends it to the item's buy-limit ledger. It does NOT free the slot
// or release reserved cash -- only CloseBuy does that, at completion or
// deadline, per the canonical policy: the slot and its unspent gold stay
// committed for the offer's whole life, not just its filled portion.
func (p *Portfolio) ApplyBuyFill(slotID int, ts int64, qty int) bool {
	b := p.buys[slotID]
	if b == nil || qty <= 0 {
		return false
	}
	b.Filled += qty
	p.buyFills[b.ItemID] = append(p.buyFills[b.ItemID], estimators.BuyFill{Timestamp: ts, Quantity: qty})
	return true
}

// CloseBuy closes slotID's open buy at ts -- called once it either fully
// fills or hits its deadline -- freeing the slot and crediting back any
// reserved gold left unspent by a partial fill. It returns the item and the
// units filled, for the caller to carry into inventory or hand to a sell
// offer.
func (p *Portfolio) CloseBuy(slotID int, ts int64) (itemID int64, filled int, ok bool) {
	b := p.buys[slotID]
	if b == nil {
		return 0, 0, false
	}
	spent := int64(b.Filled) * b.UnitPrice
	if unspent := b.Reserved - spent; unspent > 0 {
		p.cash += unspent
	}
	delete(p.buys, slotID)
	return b.ItemID, b.Filled, true
}

// OpenSell takes one free slot for a sell offer of qty units at netUnit
// taxed proceeds per unit, from placedTS to deadlineTS, and refuses when no
// slot is free. It never borrows an open offer's slot. WHEN a sell is placed
// is the caller's rule, not this method's: the replay calls it from inside
// the owning buy's close, so the slot that buy just gave back is free and
// the refusal cannot fire.
func (p *Portfolio) OpenSell(itemID int64, qty int, netUnit int64, placedTS, deadlineTS int64) (*SellOffer, bool) {
	slotID, ok := p.freeSlotID()
	if !ok {
		return nil, false
	}
	s := &SellOffer{
		SlotID: slotID, ItemID: itemID, Qty: qty, NetUnit: netUnit,
		PlacedTS: placedTS, DeadlineTS: deadlineTS,
	}
	p.sells[slotID] = s
	return s, true
}

// ApplySellFill records a fill of slotID's open sell at ts and credits its
// taxed proceeds immediately. Unlike a buy, a sell's proceeds are not
// reserved ahead of a fill, so there is nothing to hold back until close.
func (p *Portfolio) ApplySellFill(slotID int, ts int64, qty int) bool {
	s := p.sells[slotID]
	if s == nil || qty <= 0 {
		return false
	}
	s.Filled += qty
	p.cash += int64(qty) * s.NetUnit
	return true
}

// CloseSell closes slotID's open sell at ts -- called once it either fully
// fills or hits its deadline -- freeing the slot. It returns the item and
// the units left unsold, which is the position the caller must then mark out
// or report as unresolved; CloseSell itself does not mark or value them.
// Under the sequential policy the offer's Qty is the final acquired count of
// an already-closed buy, so this unsold count is THE leftover -- the caller
// reads it rather than recomputing one (see replay_events.go, evSellClose).
func (p *Portfolio) CloseSell(slotID int, ts int64) (itemID int64, unsold int, ok bool) {
	s := p.sells[slotID]
	if s == nil {
		return 0, 0, false
	}
	unsold = s.Qty - s.Filled
	delete(p.sells, slotID)
	return s.ItemID, unsold, true
}

// Credit adds gp to free cash outside any sell offer -- the terminal
// mark-out of a position a sell offer failed to clear, which is proceeds
// the operator realises by dumping at the bid rather than at the quote.
// Nothing was reserved against it, so like a sell fill it lands directly.
func (p *Portfolio) Credit(gp int64) {
	p.cash += gp
}

// RecentBought is the units of itemID this portfolio actually FILLED inside
// the GE's rolling four-hour window ending at ts -- the numerator
// RemainingBuyLimit subtracts, exposed on its own because
// evaluate.AllocateLive wants the used quantity rather than the remainder.
func (p *Portfolio) RecentBought(itemID int64, ts int64) int64 {
	used := int64(0)
	cutoff := ts - int64(evaluate.BuyLimitWindowHours*3600)
	for _, f := range p.buyFills[itemID] {
		if f.Timestamp > cutoff && f.Timestamp <= ts {
			used += int64(f.Quantity)
		}
	}
	return used
}

// OpenBuyRemaining is the units of itemID still unfilled on its open buy
// offers. The replay adds it to RecentBought when sizing a new order: on the
// legacy grid a buy always closes by the next decision, so it is zero there,
// but a controlled schedule may decide again while an earlier buy is still
// filling, and those units will land inside the same rolling buy-limit
// window as the new order's.
func (p *Portfolio) OpenBuyRemaining(itemID int64) int64 {
	remaining := int64(0)
	for _, b := range p.buys {
		if b.ItemID == itemID {
			remaining += int64(b.Qty - b.Filled)
		}
	}
	return remaining
}

// ReservedCash is the gold committed to open buy offers' unspent
// remainders -- what CloseBuy would credit back if every open buy expired
// right now with no further fills.
func (p *Portfolio) ReservedCash() int64 {
	total := int64(0)
	for _, b := range p.buys {
		total += b.Reserved - int64(b.Filled)*b.UnitPrice
	}
	return total
}

// OpenBuyOffers and OpenSellOffers snapshot the offers still holding a slot,
// ordered by slot ID so a report over them is deterministic. The returned
// values are copies: a caller cannot mutate portfolio state through them.
func (p *Portfolio) OpenBuyOffers() []BuyOffer {
	out := make([]BuyOffer, 0, len(p.buys))
	for _, b := range p.buys {
		out = append(out, *b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SlotID < out[j].SlotID })
	return out
}

func (p *Portfolio) OpenSellOffers() []SellOffer {
	out := make([]SellOffer, 0, len(p.sells))
	for _, s := range p.sells {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SlotID < out[j].SlotID })
	return out
}

// Check is the portfolio's own consistency assertion, meant to run after
// EVERY applied event rather than only at the end: the failure mode a
// cross-cycle resource model has is a slow leak (cash refunded twice, a
// slot freed that was never taken, an offer filled past its own order), and
// a leak found at the end of a replay cannot be attributed to the event
// that caused it. It reports a programming error in the event
// orchestration, never an ordinary "not enough data" outcome.
func (p *Portfolio) Check() error {
	if p.cash < 0 {
		return fmt.Errorf("portfolio: free cash went negative (%d)", p.cash)
	}
	used := len(p.buys) + len(p.sells)
	if used > p.nSlots {
		return fmt.Errorf("portfolio: %d offers occupy %d slots", used, p.nSlots)
	}
	for slot, b := range p.buys {
		if slot < 0 || slot >= p.nSlots {
			return fmt.Errorf("portfolio: buy offer on out-of-range slot %d", slot)
		}
		if _, clash := p.sells[slot]; clash {
			return fmt.Errorf("portfolio: slot %d holds both a buy and a sell", slot)
		}
		if b.Filled < 0 || b.Filled > b.Qty {
			return fmt.Errorf("portfolio: buy on slot %d filled %d of %d", slot, b.Filled, b.Qty)
		}
		if spent := int64(b.Filled) * b.UnitPrice; spent > b.Reserved {
			return fmt.Errorf("portfolio: buy on slot %d spent %d of %d reserved", slot, spent, b.Reserved)
		}
	}
	for slot, s := range p.sells {
		if slot < 0 || slot >= p.nSlots {
			return fmt.Errorf("portfolio: sell offer on out-of-range slot %d", slot)
		}
		if s.Filled < 0 || s.Filled > s.Qty {
			return fmt.Errorf("portfolio: sell on slot %d filled %d of %d", slot, s.Filled, s.Qty)
		}
	}
	return nil
}
