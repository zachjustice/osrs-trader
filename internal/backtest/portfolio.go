package backtest

import (
	"fmt"
	"sort"

	"github.com/zachjustice/quality-flipping-algorithm/internal/estimators"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
)

// Portfolio is the pure, in-memory GE resource state behind the canonical
// cross-cycle replay policy recorded in ADR-0010: a buy offer reserves one
// physical slot and its unspent order gold from placement until it is
// collected after it ends (full fill or cancellation); that slot then takes
// the same trade's sell offer, for exactly the units the buy acquired; and
// the sell deadline runs from that placement.
//
// An Offer's end and its Departure are separate transitions. Finish makes
// an Offer terminal, which stops it filling but leaves it in its slot with
// its refund and units; Collect takes those out and, for a terminal Offer,
// clears the slot. A sell's proceeds likewise wait in the Offer until
// collected. The zero-delay policy finishes and collects at the same
// instant; the manual revisit policy collects only at a revisit.
//
// Units a sell offer leaves unsold at its Departure become a Holding: they
// keep their acquisition cost committed, occupy no slot, and release no
// gold until an explicit Offer sells them. Nothing here values a Holding;
// a valuation is a report about one, not a transition of this ledger.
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
	holdings map[int]*Holding               // lot -> units no Offer is working on
	buyFills map[int64][]estimators.BuyFill // itemID -> fills, for the rolling GE buy-limit ledger
	// priorBuys are fills from before the replay (PriorBuy): they consume the
	// Buy limit like buyFills, but bought nothing this Portfolio owns.
	priorBuys map[int64][]estimators.BuyFill
	// nextID numbers Offers in placement order, so a slot's successive
	// Offers are told apart (OfferRef).
	nextID int
}

// OfferRef names one Offer: the slot it holds and the identity it was
// placed with. Every transition takes one and refuses an Offer whose
// identity differs, so a reference kept past its Offer's Departure cannot
// reach whatever Offer later reuses the slot.
type OfferRef struct {
	SlotID int
	ID     int
}

// Holding is one lot of units the operator owns outside the GE: what a sell
// offer failed to clear. Lot identifies the trade that bought them, so a lot
// is never merged with another trade's units of the same item, and UnitCost
// is what each unit cost, still committed.
type Holding struct {
	Lot      int
	ItemID   int64
	Units    int
	UnitCost int64
	// SinceTS is when the units became a Holding: the Departure of the sell
	// offer that left them.
	SinceTS int64
}

// BuyOffer is one buy leg occupying one physical slot. Reserved is the
// gold committed to the offer's UNSPENT remainder; it is credited back only
// when CollectBuy collects the terminal offer. Terminal is set once the
// offer completed or was cancelled, at TerminalTS.
type BuyOffer struct {
	SlotID     int
	ID         int
	ItemID     int64
	Qty        int
	UnitPrice  int64
	Reserved   int64
	Filled     int
	PlacedTS   int64
	DeadlineTS int64
	Terminal   bool
	TerminalTS int64
}

// SellOffer is one sell leg occupying one physical slot -- under the
// sequential policy, a slot its own trade's buy leg just released. Each unit
// sold pays UnitTax of its UnitPrice, and NetUnit, the difference, accumulates
// in Uncollected until CollectSell.
type SellOffer struct {
	SlotID      int
	ID          int
	ItemID      int64
	Qty         int
	UnitPrice   int64
	UnitTax     int64
	NetUnit     int64
	Filled      int
	Uncollected int64
	PlacedTS    int64
	DeadlineTS  int64
	Terminal    bool
	TerminalTS  int64
}

// Ref is the reference that names this Offer.
func (b *BuyOffer) Ref() OfferRef { return OfferRef{SlotID: b.SlotID, ID: b.ID} }

// Ref is the reference that names this Offer.
func (s *SellOffer) Ref() OfferRef { return OfferRef{SlotID: s.SlotID, ID: s.ID} }

// NewPortfolio starts a portfolio with startCash free and nSlots physical
// GE slots, none of them occupied.
func NewPortfolio(startCash int64, nSlots int) *Portfolio {
	return &Portfolio{
		cash:     startCash,
		nSlots:   nSlots,
		buys:     make(map[int]*BuyOffer),
		sells:    make(map[int]*SellOffer),
		holdings: make(map[int]*Holding),
		buyFills: make(map[int64][]estimators.BuyFill),

		priorBuys: make(map[int64][]estimators.BuyFill),
	}
}

// PriorBuy records qty units of itemID filled at ts before the replay began.
// They count against the item's rolling Buy limit and nothing else.
func (p *Portfolio) PriorBuy(itemID int64, ts int64, qty int) {
	p.priorBuys[itemID] = append(p.priorBuys[itemID], estimators.BuyFill{Timestamp: ts, Quantity: qty})
}

// FreeSlots returns the number of physical slots holding no Offer, active
// or terminal: a terminal Offer frees its slot only at Departure.
func (p *Portfolio) FreeSlots() int {
	return p.nSlots - len(p.buys) - len(p.sells)
}

// FreeCash returns the spendable gold: neither reserved by a buy offer nor
// waiting uncollected in a slot.
func (p *Portfolio) FreeCash() int64 {
	return p.cash
}

// RemainingBuyLimit reports the units of itemID still purchasable at
// decisionTS under the GE's rolling four-hour limit, from this portfolio's
// own fill ledger and its prior buys. It defers to the package's existing
// remainingBuyLimit arithmetic (see replay.go) so the boundary rule has one
// implementation.
func (p *Portfolio) RemainingBuyLimit(itemID int64, limit int64, decisionTS int64) int64 {
	return remainingBuyLimit(limit, p.limitLedger(itemID), decisionTS)
}

// limitLedger is every fill that consumes itemID's Buy limit: prior buys,
// then this portfolio's own.
func (p *Portfolio) limitLedger(itemID int64) []estimators.BuyFill {
	return append(append([]estimators.BuyFill{}, p.priorBuys[itemID]...), p.buyFills[itemID]...)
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

// buy and sell return the Offer ref names, nil when its slot holds none or
// holds another Offer.
func (p *Portfolio) buy(ref OfferRef) *BuyOffer {
	if b := p.buys[ref.SlotID]; b != nil && b.ID == ref.ID {
		return b
	}
	return nil
}

func (p *Portfolio) sell(ref OfferRef) *SellOffer {
	if s := p.sells[ref.SlotID]; s != nil && s.ID == ref.ID {
		return s
	}
	return nil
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
	p.nextID++
	b := &BuyOffer{
		SlotID: slotID, ID: p.nextID, ItemID: itemID, Qty: qty, UnitPrice: unitPrice,
		Reserved: cost, PlacedTS: placedTS, DeadlineTS: deadlineTS,
	}
	p.buys[slotID] = b
	return b, true
}

// ApplyBuyFill records a partial or full fill of ref's active buy at ts
// and appends it to the item's buy-limit ledger. It does NOT free the slot
// or release reserved cash -- only CollectBuy does that, after the offer
// ends: the slot and its unspent gold stay committed for the offer's whole
// life, not just its filled portion.
func (p *Portfolio) ApplyBuyFill(ref OfferRef, ts int64, qty int) bool {
	b := p.buy(ref)
	if b == nil || b.Terminal || qty <= 0 {
		return false
	}
	b.Filled += qty
	p.buyFills[b.ItemID] = append(p.buyFills[b.ItemID], estimators.BuyFill{Timestamp: ts, Quantity: qty})
	return true
}

// FinishBuy ends ref's active buy at ts, completed or cancelled. The
// offer stops filling but keeps its slot, its refund and its units until
// CollectBuy.
func (p *Portfolio) FinishBuy(ref OfferRef, ts int64) bool {
	b := p.buy(ref)
	if b == nil || b.Terminal {
		return false
	}
	b.Terminal, b.TerminalTS = true, ts
	return true
}

// CollectBuy collects ref's terminal buy -- its Departure -- freeing the
// slot and crediting back any reserved gold left unspent by a partial fill.
// It returns the item and the units filled, for the caller to hand to a
// sell offer. An active buy is refused: the sequential policy sells nothing
// until its buy has ended, so there is nothing to collect early.
func (p *Portfolio) CollectBuy(ref OfferRef) (itemID int64, filled int, ok bool) {
	b := p.buy(ref)
	if b == nil || !b.Terminal {
		return 0, 0, false
	}
	spent := int64(b.Filled) * b.UnitPrice
	if unspent := b.Reserved - spent; unspent > 0 {
		p.cash += unspent
	}
	delete(p.buys, ref.SlotID)
	return b.ItemID, b.Filled, true
}

// OpenSell takes one free slot for a sell offer of qty units at unitPrice,
// each paying unitTax, from placedTS to deadlineTS, and refuses when no
// slot is free. It never borrows an open offer's slot. WHEN a sell is placed
// is the caller's rule, not this method's: the replay calls it right after
// collecting the owning buy, so the slot that buy just gave back is free and
// the refusal cannot fire.
func (p *Portfolio) OpenSell(itemID int64, qty int, unitPrice, unitTax int64, placedTS, deadlineTS int64) (*SellOffer, bool) {
	slotID, ok := p.freeSlotID()
	if !ok {
		return nil, false
	}
	p.nextID++
	s := &SellOffer{
		SlotID: slotID, ID: p.nextID, ItemID: itemID, Qty: qty,
		UnitPrice: unitPrice, UnitTax: unitTax, NetUnit: unitPrice - unitTax,
		PlacedTS: placedTS, DeadlineTS: deadlineTS,
	}
	p.sells[slotID] = s
	return s, true
}

// ApplySellFill records a fill of ref's active sell at ts. Its taxed
// proceeds wait in the offer, unspendable, until CollectSell.
func (p *Portfolio) ApplySellFill(ref OfferRef, ts int64, qty int) bool {
	s := p.sell(ref)
	if s == nil || s.Terminal || qty <= 0 {
		return false
	}
	s.Filled += qty
	s.Uncollected += int64(qty) * s.NetUnit
	return true
}

// FinishSell ends ref's active sell at ts, completed or cancelled. The
// offer keeps its slot, its proceeds and its unsold units until
// CollectSell.
func (p *Portfolio) FinishSell(ref OfferRef, ts int64) bool {
	s := p.sell(ref)
	if s == nil || s.Terminal {
		return false
	}
	s.Terminal, s.TerminalTS = true, ts
	return true
}

// CollectSell credits ref's uncollected proceeds to free cash, active or
// terminal, and returns them. A terminal sell also departs, freeing the
// slot, and reports the units left unsold, which the caller then Holds:
// CollectSell neither values nor disposes of them. The offer's Qty is the
// final count of an already-collected buy, so that unsold count is THE
// leftover -- the caller reads it rather than recomputing one.
func (p *Portfolio) CollectSell(ref OfferRef) (gp int64, unsold int, departed, ok bool) {
	s := p.sell(ref)
	if s == nil {
		return 0, 0, false, false
	}
	gp = s.Uncollected
	p.cash += gp
	s.Uncollected = 0
	if !s.Terminal {
		return gp, 0, false, true
	}
	delete(p.sells, ref.SlotID)
	return gp, s.Qty - s.Filled, true, true
}

// Hold records h as a Holding. Its cost stays committed: no gold moves.
// A lot already held is refused, since one trade's units have one place.
func (p *Portfolio) Hold(h Holding) bool {
	if h.Units <= 0 {
		return false
	}
	if _, dup := p.holdings[h.Lot]; dup {
		return false
	}
	p.holdings[h.Lot] = &h
	return true
}

// TakeHolding removes lot from the Holdings and returns it, for an Offer
// that will try to sell its units; whatever that Offer leaves unsold is
// Held again at its Departure.
func (p *Portfolio) TakeHolding(lot int) (Holding, bool) {
	h := p.holdings[lot]
	if h == nil {
		return Holding{}, false
	}
	delete(p.holdings, lot)
	return *h, true
}

// Holdings snapshots every lot, ordered by lot, as copies.
func (p *Portfolio) Holdings() []Holding {
	out := make([]Holding, 0, len(p.holdings))
	for _, h := range p.holdings {
		out = append(out, *h)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Lot < out[j].Lot })
	return out
}

// RecentBought is the units of itemID FILLED inside the GE's rolling
// four-hour window ending at ts, prior buys included -- the numerator
// RemainingBuyLimit subtracts, exposed on its own because
// evaluate.PersonalContext wants the used quantity rather than the remainder.
func (p *Portfolio) RecentBought(itemID int64, ts int64) int64 {
	used := int64(0)
	cutoff := ts - int64(evaluate.BuyLimitWindowHours*3600)
	for _, f := range p.limitLedger(itemID) {
		if f.Timestamp > cutoff && f.Timestamp <= ts {
			used += int64(f.Quantity)
		}
	}
	return used
}

// ReservedCash is the gold committed to active buy offers' unspent
// remainders -- what would be refunded if every active buy were cancelled
// right now with no further fills.
func (p *Portfolio) ReservedCash() int64 {
	total := int64(0)
	for _, b := range p.buys {
		if !b.Terminal {
			total += b.Reserved - int64(b.Filled)*b.UnitPrice
		}
	}
	return total
}

// UncollectedCash is the gold waiting in slots for a collection: every
// sell's proceeds, and every terminal buy's refund.
func (p *Portfolio) UncollectedCash() int64 {
	return p.UncollectedRefunds() + p.UncollectedProceeds()
}

// UncollectedRefunds is the unspent gold of terminal buys awaiting
// collection.
func (p *Portfolio) UncollectedRefunds() int64 {
	total := int64(0)
	for _, b := range p.buys {
		if b.Terminal {
			total += b.Reserved - int64(b.Filled)*b.UnitPrice
		}
	}
	return total
}

// UncollectedProceeds is the taxed sale proceeds waiting in sell offers.
func (p *Portfolio) UncollectedProceeds() int64 {
	total := int64(0)
	for _, s := range p.sells {
		total += s.Uncollected
	}
	return total
}

// OpenBuyOffers and OpenSellOffers snapshot the offers still holding a slot,
// active or terminal (see Terminal), ordered by slot ID so a report over
// them is deterministic. The returned values are copies: a caller cannot
// mutate portfolio state through them.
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
		if s.UnitTax < 0 || s.UnitTax > s.UnitPrice {
			return fmt.Errorf("portfolio: sell on slot %d pays %d tax on a %d gp unit", slot, s.UnitTax, s.UnitPrice)
		}
	}
	for lot, h := range p.holdings {
		if h.Units <= 0 || h.UnitCost < 0 {
			return fmt.Errorf("portfolio: holding lot %d has %d units at %d gp", lot, h.Units, h.UnitCost)
		}
	}
	return nil
}
