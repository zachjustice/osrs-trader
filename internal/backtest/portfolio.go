package backtest

import "github.com/zachjustice/osrs-trader/internal/estimators"

// Portfolio is the pure, in-memory GE resource state behind the canonical
// cross-cycle replay policy recorded in PLAN.md's "Canonical cross-cycle
// resource policy" (§6): a buy offer reserves one physical slot and its
// unspent order gold from placement until it closes (full fill or buy
// deadline); a sell offer needs a physical slot of its own -- even for a
// partially-filled buy still open in another slot, since SimulateFlip can
// hold a live buy and a live sell open on the same trade simultaneously --
// so a sell offer never borrows the still-open buy's slot; the buy's own
// slot frees only when that buy closes, and may then host a waiting sell;
// and the sell deadline runs from the sell offer's own placement time, not
// the buy's.
//
// Portfolio only accounts for these resources. It does not decide which
// candidate gets a slot, does not touch market data, and does not run the
// fill simulation -- that event ordering is replay.go's orchestration, a
// later phase (see plans/test-backtest-persistent-resources.md). Every
// method here is a pure state transition: given the same starting state and
// the same call, the result is always the same.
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

// SellOffer is one open sell leg occupying its own physical slot,
// independent of any still-open buy on the same item. NetUnit is the
// already-taxed proceeds credited per unit sold.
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

// OpenSell reserves its own free slot for a sell offer of qty units at
// netUnit taxed proceeds per unit, from placedTS to deadlineTS. It never
// borrows the slot of a still-open buy on the same item: the caller decides
// when a slot is free (immediately, if a second physical slot is idle; only
// after CloseBuy, otherwise), and OpenSell simply refuses when none is.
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
// the units left unsold, for the caller to carry as marked inventory at the
// replay boundary; CloseSell itself does not mark or value them.
func (p *Portfolio) CloseSell(slotID int, ts int64) (itemID int64, unsold int, ok bool) {
	s := p.sells[slotID]
	if s == nil {
		return 0, 0, false
	}
	unsold = s.Qty - s.Filled
	delete(p.sells, slotID)
	return s.ItemID, unsold, true
}
