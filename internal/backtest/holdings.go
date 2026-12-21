package backtest

import (
	"fmt"
	"math"
	"sort"

	"github.com/zachjustice/quality-flipping-algorithm/internal/estimators"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
	"github.com/zachjustice/quality-flipping-algorithm/internal/taxes"
)

// Holdings, their valuation, explicit liquidation, and the conservation
// trace that reconciles all of it.
//
// A sell's deadline used to credit every unit it left unsold to free cash at
// the window's last raw bid: an instantaneous exit that consumed no volume
// and took no time. Now those units become a Holding (Portfolio.Hold). They
// stay owned, their cost stays committed, and the gold they might fetch is
// not spendable. Two separate things may happen to a Holding afterwards:
//
//   - a valuation marks it for the boundary report. It changes reported
//     equity only; it moves no unit and no gold.
//   - a liquidation, if the schedule declares one, is an execution action: a
//     sell Offer at its own price, in a free slot, walked over its own window
//     by the same fill walker as any sell, paying Tax through internal/taxes.
//     Whatever it fails to sell is Held again at its Departure.

// HoldingMark is the boundary valuation rule for units the replay still
// owns: the last raw bid or ask the item showed, or no valuation at all.
type HoldingMark string

const (
	// MarkBid values each unit at the last raw bid observed between the
	// decision that bought it and the boundary, net of the Tax a sale there
	// would pay. It is the default, and the price the old deadline mark-out
	// credited.
	MarkBid HoldingMark = "bid"
	// MarkAsk is the same at the last raw ask.
	MarkAsk HoldingMark = "ask"
	// MarkNone values nothing, so equity is unknown whenever a unit is owned.
	MarkNone HoldingMark = "none"
)

// Valuation statuses, and the reasons an observation-based mark is absent.
// The reasons keep apart what the collection record can tell apart: an item
// known to have been quiet, a window the collector did not fully cover, and
// an item that traded but never on the mark's side.
const (
	ValuationMarked    = "marked"
	ValuationAbsent    = "absent"
	ValuationNotValued = "not-valued"

	// MarkInactive: every timestamp in the window was collected and the item
	// had no row in any of them.
	MarkInactive = "inactive"
	// MarkNoCoverage: some timestamp in the window was never collected, and
	// what was collected held no mark.
	MarkNoCoverage = "no-coverage"
	// MarkNoTradeOnSide: the item traded in the window, never on the mark's
	// side.
	MarkNoTradeOnSide = "no-trade-on-side"
	// MarkUnobserved: no mark, on a replay without a collection record (the
	// API source), so the window's coverage is unknown.
	MarkUnobserved = "unobserved"
)

// Valuation is one position's mark at the boundary. UnitGP and ValueGP are
// null, never zero, when no mark exists.
type Valuation struct {
	Mark   HoldingMark `json:"mark"`
	Status string      `json:"status"`
	Reason string      `json:"reason,omitempty"`
	// UnitGP is the observed price, at MarkTS; TaxUnitGP the Tax one unit
	// sold there would pay; ValueGP the units at UnitGP minus TaxUnitGP.
	UnitGP    *int64 `json:"unit_gp"`
	MarkTS    int64  `json:"mark_ts,omitempty"`
	TaxUnitGP int64  `json:"tax_unit_gp,omitempty"`
	ValueGP   *int64 `json:"value_gp"`
	// Window is the span searched for the mark, (decision, boundary], with
	// its collection evidence; absent on a replay without a collection
	// record.
	Window *WindowCoverage `json:"window,omitempty"`
}

// BoundaryHolding is one lot of Holdings at the boundary.
type BoundaryHolding struct {
	ItemID   int64  `json:"item_id"`
	ItemName string `json:"item_name"`
	// CycleTS is the decision that bought the lot, SinceTS when it became a
	// Holding.
	CycleTS    int64     `json:"cycle_ts"`
	SinceTS    int64     `json:"since_ts"`
	Units      int       `json:"units"`
	UnitCostGP int64     `json:"unit_cost_gp"`
	CostGP     int64     `json:"cost_gp"`
	Valuation  Valuation `json:"valuation"`
}

// BoundaryOffer is one Offer still holding a slot at the boundary.
type BoundaryOffer struct {
	ItemID   int64  `json:"item_id"`
	ItemName string `json:"item_name"`
	// Side is "buy" or "sell"; Liquidation marks a liquidation's sell.
	Side        string `json:"side"`
	Liquidation bool   `json:"liquidation,omitempty"`
	// State is "active", or "awaiting-collection" for an Offer that ended
	// and has not departed.
	State      string `json:"state"`
	CycleTS    int64  `json:"cycle_ts"`
	PlacedTS   int64  `json:"placed_ts"`
	DeadlineTS int64  `json:"deadline_ts"`
	Qty        int    `json:"qty"`
	Filled     int    `json:"filled"`
	// Units is the acquired units still inside the Offer: a buy's fills, or
	// a sell's unsold remainder.
	Units      int   `json:"units"`
	UnitCostGP int64 `json:"unit_cost_gp"`
	// ReservedGP is an active buy's unspent order gold; UncollectedGP a
	// terminal buy's refund or a sell's taxed proceeds.
	ReservedGP    int64 `json:"reserved_gp,omitempty"`
	UncollectedGP int64 `json:"uncollected_gp,omitempty"`
	// Window is the span the Offer was walked over, (placement, end], with
	// its collection evidence: a buy with no fills over a complete window is
	// known inactivity, over a partial one missing coverage.
	Window    *WindowCoverage `json:"window,omitempty"`
	Valuation *Valuation      `json:"valuation,omitempty"`
}

// Equity is the valuation-inclusive account at the boundary. CashGP is
// every gp the account holds, spendable or not: free, reserved and
// uncollected. EquityGP adds the marked units, and is null while any owned
// unit has no mark: an unknown is not a zero.
type Equity struct {
	Mark             HoldingMark `json:"mark"`
	CashGP           int64       `json:"cash_gp"`
	MarkedUnits      int         `json:"marked_units"`
	InventoryValueGP int64       `json:"inventory_value_gp"`
	UnvaluedUnits    int         `json:"unvalued_units"`
	EquityGP         *int64      `json:"equity_gp"`
}

// LiquidationSchedule declares one liquidation on the controlled clock: at
// AtTS every Holding is offered for sale at its item's last raw bid, for
// WindowSeconds. Under manual revisits AtTS must be a revisit, where it runs
// after place-sell.
type LiquidationSchedule struct {
	AtTS          int64
	WindowSeconds int64
}

// LiquidationPrice is the only price rule a liquidation has.
const LiquidationPrice = "last-bid"

// LiquidationPolicy is the reported liquidation.
type LiquidationPolicy struct {
	AtTS          int64  `json:"at_ts"`
	WindowSeconds int64  `json:"window_seconds"`
	Price         string `json:"price"`
}

func (l LiquidationSchedule) validate(decisions []int64, cutoffTS int64, revisits []int64) error {
	if l.WindowSeconds <= 0 {
		return fmt.Errorf("liquidation: window must be greater than zero, got %ds", l.WindowSeconds)
	}
	if l.AtTS < decisions[0] || l.AtTS >= cutoffTS {
		return fmt.Errorf("liquidation: %d is outside the replay; it must be at or after the first decision %d and before the accounting cutoff %d",
			l.AtTS, decisions[0], cutoffTS)
	}
	if revisits != nil {
		i := sort.Search(len(revisits), func(i int) bool { return revisits[i] >= l.AtTS })
		if i == len(revisits) || revisits[i] != l.AtTS {
			return fmt.Errorf("liquidation: %d is not a revisit; under manual revisits the operator acts only at a revisit", l.AtTS)
		}
	}
	return nil
}

// Liquidation statuses beyond the trade statuses its Offer shares.
const (
	// LiquidationNoPrice: the item showed no bid between the lot's decision
	// and the liquidation, so there is no price to offer at.
	LiquidationNoPrice = "no-price"
	// LiquidationNoSlot: every slot was occupied.
	LiquidationNoSlot = "no-slot"
)

// LiquidationRecord is what a liquidation did with one lot.
type LiquidationRecord struct {
	ItemID     int64  `json:"item_id"`
	ItemName   string `json:"item_name"`
	CycleTS    int64  `json:"cycle_ts"`
	AtTS       int64  `json:"at_ts"`
	Units      int    `json:"units"`
	UnitCostGP int64  `json:"unit_cost_gp"`
	// PriceGP is the bid observed at PriceTS that the Offer was placed at,
	// and UnitTaxGP the Tax each unit sold there paid.
	PriceGP     int64   `json:"price_gp,omitempty"`
	PriceTS     int64   `json:"price_ts,omitempty"`
	UnitTaxGP   int64   `json:"unit_tax_gp,omitempty"`
	DeadlineTS  int64   `json:"deadline_ts,omitempty"`
	Sold        int     `json:"sold"`
	GrossGP     int64   `json:"gross_gp"`
	TaxGP       int64   `json:"tax_gp"`
	PnL         float64 `json:"pnl"`
	CompletedTS int64   `json:"completed_ts,omitempty"`
	CancelledTS int64   `json:"cancelled_ts,omitempty"`
	DepartedTS  int64   `json:"departed_ts,omitempty"`
	// Status is "sold", "held" (its unsold units are Holdings again),
	// "open-sell" or "unsold" at the boundary, LiquidationNoPrice or
	// LiquidationNoSlot.
	Status string          `json:"status"`
	Window *WindowCoverage `json:"window,omitempty"`
}

// ConservationPoint reconciles the account at one instant: after a
// decision's Offers are placed, and at the boundary. Every field is read
// from the Portfolio or from the trades' own fills, two ledgers kept
// separately, and the replay checks after every event that they agree:
//
//	StartGP - SpentGP + SoldGrossGP - TaxGP
//	    == SpendableGP + ReservedGP + UncollectedProceedsGP + UncollectedRefundsGP
//	UnitsBought == UnitsSold + UnitsHeld + UnitsInActiveOffers + UnitsAwaitingCollection
//	SlotsActive + SlotsAwaitingCollection <= Slots
type ConservationPoint struct {
	TS   int64  `json:"ts"`
	Kind string `json:"kind"` // "decision" or "boundary"

	StartGP     int64 `json:"start_gp"`
	SpentGP     int64 `json:"spent_gp"`
	SoldGrossGP int64 `json:"sold_gross_gp"`
	TaxGP       int64 `json:"tax_gp"`

	SpendableGP           int64 `json:"spendable_gp"`
	ReservedGP            int64 `json:"reserved_gp"`
	UncollectedProceedsGP int64 `json:"uncollected_proceeds_gp"`
	UncollectedRefundsGP  int64 `json:"uncollected_refunds_gp"`

	UnitsBought int `json:"units_bought"`
	UnitsSold   int `json:"units_sold"`
	UnitsHeld   int `json:"units_held"`
	// UnitsInActiveOffers are acquired units in an Active Offer: a buy's
	// fills, or a sell's unsold remainder. UnitsAwaitingCollection are the
	// same in an Offer that ended and has not departed.
	UnitsInActiveOffers     int   `json:"units_in_active_offers"`
	UnitsAwaitingCollection int   `json:"units_awaiting_collection"`
	HoldingsCostGP          int64 `json:"holdings_cost_gp"`

	Slots                   int `json:"slots"`
	SlotsActive             int `json:"slots_active"`
	SlotsAwaitingCollection int `json:"slots_awaiting_collection"`
}

const (
	pointDecision = "decision"
	pointBoundary = "boundary"
)

func (c ConservationPoint) check() error {
	flow := c.StartGP - c.SpentGP + c.SoldGrossGP - c.TaxGP
	held := c.SpendableGP + c.ReservedGP + c.UncollectedProceedsGP + c.UncollectedRefundsGP
	if flow != held {
		return fmt.Errorf("gold does not conserve: start %d - spent %d + sold %d - tax %d = %d, but spendable %d + reserved %d + uncollected proceeds %d + refunds %d = %d",
			c.StartGP, c.SpentGP, c.SoldGrossGP, c.TaxGP, flow,
			c.SpendableGP, c.ReservedGP, c.UncollectedProceedsGP, c.UncollectedRefundsGP, held)
	}
	if placed := c.UnitsSold + c.UnitsHeld + c.UnitsInActiveOffers + c.UnitsAwaitingCollection; placed != c.UnitsBought {
		return fmt.Errorf("units do not conserve: bought %d, but sold %d + held %d + in active offers %d + awaiting collection %d = %d",
			c.UnitsBought, c.UnitsSold, c.UnitsHeld, c.UnitsInActiveOffers, c.UnitsAwaitingCollection, placed)
	}
	if c.SlotsActive+c.SlotsAwaitingCollection > c.Slots {
		return fmt.Errorf("slots do not conserve: %d active + %d awaiting collection exceed %d", c.SlotsActive, c.SlotsAwaitingCollection, c.Slots)
	}
	return nil
}

// conservation reads the point at ts from the Portfolio and the trades.
func (r *replayState) conservation(ts int64, kind string) ConservationPoint {
	c := ConservationPoint{
		TS: ts, Kind: kind, StartGP: r.cfg.AvailableGold, Slots: r.cfg.NSlots,
		SpendableGP: r.pf.FreeCash(), ReservedGP: r.pf.ReservedCash(),
		UncollectedProceedsGP: r.pf.UncollectedProceeds(), UncollectedRefundsGP: r.pf.UncollectedRefunds(),
	}
	legs := func(tr *replayTrade) {
		c.UnitsSold += tr.sold
		c.SoldGrossGP += int64(tr.sold) * int64(tr.quote.Sell)
		c.TaxGP += int64(tr.sold) * tr.unitTax()
		units, active, ok := tr.offerUnits()
		switch {
		case !ok:
		case active:
			c.UnitsInActiveOffers += units
		default:
			c.UnitsAwaitingCollection += units
		}
	}
	for _, tr := range r.trades {
		c.UnitsBought += tr.bought
		c.SpentGP += int64(tr.bought) * int64(tr.quote.Buy)
		legs(tr)
	}
	for _, leg := range r.liquidations {
		legs(leg)
	}
	for _, h := range r.pf.Holdings() {
		c.UnitsHeld += h.Units
		c.HoldingsCostGP += int64(h.Units) * h.UnitCost
	}
	for _, b := range r.pf.OpenBuyOffers() {
		if b.Terminal {
			c.SlotsAwaitingCollection++
		} else {
			c.SlotsActive++
		}
	}
	for _, s := range r.pf.OpenSellOffers() {
		if s.Terminal {
			c.SlotsAwaitingCollection++
		} else {
			c.SlotsActive++
		}
	}
	return c
}

// unitTax is the Tax each unit this trade's sell (or liquidation) sells
// pays, fixed when the trade was opened.
func (tr *replayTrade) unitTax() int64 { return int64(tr.quote.Sell) - tr.netUnit }

// lot is the trade whose units this one carries: a liquidation's origin, or
// the trade itself.
func (tr *replayTrade) lot() *replayTrade {
	if tr.origin != nil {
		return tr.origin
	}
	return tr
}

// offerUnits is the acquired units this trade has inside an Offer still in
// its slot, and whether that Offer is active; ok is false when it has none.
func (tr *replayTrade) offerUnits() (units int, active bool, ok bool) {
	switch {
	case tr.origin == nil && tr.buyDepartTS == 0:
		return tr.bought, !tr.buyClosed, true
	case tr.sellPlaced && tr.sellDepartTS == 0:
		return tr.finalBought - tr.sold, !tr.sellClosed, true
	}
	return 0, false, false
}

// lastObserved returns the last raw price on side ("bid" is the low price,
// "ask" the high) with at least one unit of volume in (from, to].
func lastObserved(rows []series.Row, from, to int64, mark HoldingMark) (int64, int64, bool) {
	window := sliceLoIncHiExc(rows, from+1, to+1)
	for i := len(window) - 1; i >= 0; i-- {
		row := window[i]
		price, vol := row.AvgLowPrice, row.LowPriceVolume
		if mark == MarkAsk {
			price, vol = row.AvgHighPrice, row.HighPriceVolume
		}
		if price != nil && vol != nil && *vol >= 1 && !math.IsNaN(*price) {
			return int64(math.Round(*price)), row.Timestamp, true
		}
	}
	return 0, 0, false
}

// value marks units of tr's lot at the boundary under r.mark.
func (r *replayState) value(tr *replayTrade, units int) Valuation {
	v := Valuation{Mark: r.mark}
	if r.mark == MarkNone {
		v.Status = ValuationNotValued
		return v
	}
	from := tr.lot().cycleTS
	var w *WindowCoverage
	if r.collected != nil {
		cov := r.windowCoverage(tr.item, from, r.boundaryTS)
		w = &cov
		v.Window = w
	}
	price, ts, ok := lastObserved(tr.item.Buckets5m, from, r.boundaryTS, r.mark)
	if !ok {
		v.Status = ValuationAbsent
		switch {
		case w == nil:
			v.Reason = MarkUnobserved
		case w.ItemRows > 0:
			v.Reason = MarkNoTradeOnSide
		case w.complete():
			v.Reason = MarkInactive
		default:
			v.Reason = MarkNoCoverage
		}
		return v
	}
	tax := int64(taxes.GeTaxDefault(int(price), int(tr.item.Meta.ID)))
	value := int64(units) * (price - tax)
	v.Status, v.UnitGP, v.MarkTS, v.TaxUnitGP, v.ValueGP = ValuationMarked, &price, ts, tax, &value
	return v
}

// liquidate offers every Holding for sale at ts, in lot order. A lot with
// no bid to price it, or no free slot for its Offer, stays held, and the
// record says which.
func (r *replayState) liquidate(ts int64) error {
	l := r.liquidation
	for _, h := range r.pf.Holdings() {
		origin := r.trades[h.Lot]
		rec := LiquidationRecord{ItemID: h.ItemID, ItemName: origin.item.Meta.Name, CycleTS: origin.cycleTS,
			AtTS: ts, Units: h.Units, UnitCostGP: h.UnitCost}
		price, priceTS, ok := lastObserved(origin.item.Buckets5m, origin.cycleTS, ts, MarkBid)
		if !ok {
			rec.Status = LiquidationNoPrice
			r.liqRecords = append(r.liqRecords, liquidationEntry{rec: rec})
			continue
		}
		if r.pf.FreeSlots() == 0 {
			rec.Status = LiquidationNoSlot
			r.liqRecords = append(r.liqRecords, liquidationEntry{rec: rec})
			continue
		}
		if _, ok := r.pf.TakeHolding(h.Lot); !ok {
			return fmt.Errorf("backtest replay at ts %d: liquidating lot %d, which is not held", ts, h.Lot)
		}
		tax := int64(taxes.GeTaxDefault(int(price), int(h.ItemID)))
		leg := &replayTrade{
			seq: liquidationSeq + len(r.liquidations), cycleTS: origin.cycleTS, item: origin.item,
			quote: evaluate.Quote{Buy: int(h.UnitCost), Sell: int(price), Qty: h.Units},
			qty:   h.Units, finalBought: h.Units, netUnit: price - tax, origin: origin,
			buyFills: []estimators.BuyFill{{Timestamp: ts, Quantity: h.Units}},
		}
		r.liquidations = append(r.liquidations, leg)
		rec.PriceGP, rec.PriceTS, rec.UnitTaxGP = price, priceTS, tax
		r.liqRecords = append(r.liqRecords, liquidationEntry{rec: rec, leg: leg})
		if r.manual() {
			r.held = append(r.held, leg)
		}
		if err := r.placeSellFor(leg, ts, l.WindowSeconds); err != nil {
			return err
		}
	}
	return nil
}

// liquidationSeq offsets a liquidation's event sequence past every trade's,
// so a tie between the two is broken the same way in every run.
const liquidationSeq = 1 << 30

// liquidationEntry is one lot a liquidation acted on, with its Offer when
// one was placed.
type liquidationEntry struct {
	rec LiquidationRecord
	leg *replayTrade
}

// liquidationRecords finishes each record from its Offer once the replay
// has finished with it.
func (r *replayState) liquidationRecords() []LiquidationRecord {
	if len(r.liqRecords) == 0 {
		return nil
	}
	out := make([]LiquidationRecord, 0, len(r.liqRecords))
	for _, e := range r.liqRecords {
		rec := e.rec
		if leg := e.leg; leg != nil {
			rec.DeadlineTS = leg.sellDeadline
			rec.Sold = leg.sold
			rec.GrossGP = int64(leg.sold) * int64(leg.quote.Sell)
			rec.TaxGP = int64(leg.sold) * leg.unitTax()
			rec.PnL = float64(leg.sold) * float64(leg.netUnit-int64(leg.quote.Buy))
			if leg.sellClosed {
				if leg.sellCompleted {
					rec.CompletedTS = leg.sellCloseTS
				} else {
					rec.CancelledTS = leg.sellCloseTS
				}
			}
			rec.DepartedTS = leg.sellDepartTS
			rec.Status = leg.status
			rec.Window = leg.sellWindow
		}
		out = append(out, rec)
	}
	return out
}

// boundaryPositions lists every Offer still in a slot and every Holding at
// the boundary, each with its valuation, and sets each trade's held and
// unresolved units.
func (r *replayState) boundaryPositions(bs *BoundaryState) {
	byLot := map[int]*replayTrade{}
	offer := func(tr *replayTrade) {
		units, active, ok := tr.offerUnits()
		if !ok {
			return
		}
		o := BoundaryOffer{ItemID: tr.item.Meta.ID, ItemName: tr.item.Meta.Name, CycleTS: tr.lot().cycleTS,
			Units: units, UnitCostGP: int64(tr.quote.Buy), State: "active", Liquidation: tr.origin != nil}
		if !active {
			o.State = "awaiting-collection"
		}
		if tr.origin == nil && tr.buyDepartTS == 0 {
			o.Side, o.PlacedTS, o.DeadlineTS, o.Qty, o.Filled = "buy", tr.cycleTS, tr.buyDeadline, tr.qty, tr.bought
			unspent := int64(tr.qty-tr.bought) * int64(tr.quote.Buy)
			if active {
				o.ReservedGP = unspent
			} else {
				o.UncollectedGP = unspent
			}
			bs.OpenBuys += b2i(active)
			if r.collected != nil {
				to := r.boundaryTS
				if tr.buyClosed {
					to = tr.buyCloseTS
				}
				w := r.windowCoverage(tr.item, tr.cycleTS, to)
				o.Window = &w
			}
		} else {
			o.Side, o.PlacedTS, o.DeadlineTS, o.Qty, o.Filled = "sell", tr.sellPlacedTS, tr.sellDeadline, tr.finalBought, tr.sold
			for _, s := range r.pf.OpenSellOffers() {
				if s.Ref() == tr.sellOffer {
					o.UncollectedGP = s.Uncollected
				}
			}
			bs.OpenSells += b2i(active)
			if r.collected != nil {
				to := r.boundaryTS
				if tr.sellClosed {
					to = tr.sellCloseTS
				}
				w := r.windowCoverage(tr.item, tr.sellPlacedTS, to)
				o.Window = &w
			}
		}
		if !active {
			bs.TerminalOffers++
		}
		if units > 0 {
			v := r.value(tr, units)
			o.Valuation = &v
			bs.InventoryUnits += units
			bs.InventoryCostGP += int64(units) * int64(tr.quote.Buy)
			tr.lot().unresolved += units
		}
		bs.Offers = append(bs.Offers, o)
	}
	for _, tr := range r.trades {
		tr.unresolved, tr.held = 0, 0
		byLot[tr.seq] = tr
	}
	for _, tr := range r.trades {
		offer(tr)
	}
	for _, leg := range r.liquidations {
		offer(leg)
	}
	for _, h := range r.pf.Holdings() {
		tr := byLot[h.Lot]
		v := r.value(tr, h.Units)
		bs.Holdings = append(bs.Holdings, BoundaryHolding{
			ItemID: h.ItemID, ItemName: tr.item.Meta.Name, CycleTS: tr.cycleTS, SinceTS: h.SinceTS,
			Units: h.Units, UnitCostGP: h.UnitCost, CostGP: int64(h.Units) * h.UnitCost, Valuation: v,
		})
		bs.InventoryUnits += h.Units
		bs.InventoryCostGP += int64(h.Units) * h.UnitCost
		tr.held += h.Units
	}
	for _, tr := range r.trades {
		if tr.status == "held" && tr.held == 0 && tr.unresolved == 0 {
			tr.status = "liquidated"
		}
	}

	eq := Equity{Mark: r.mark, CashGP: bs.FreeCashGP + bs.ReservedGP + bs.UncollectedGP}
	tally := func(units int, v *Valuation) {
		if v.ValueGP != nil {
			eq.MarkedUnits += units
			eq.InventoryValueGP += *v.ValueGP
		} else {
			eq.UnvaluedUnits += units
		}
	}
	for i := range bs.Offers {
		if o := &bs.Offers[i]; o.Valuation != nil {
			tally(o.Units, o.Valuation)
		}
	}
	for i := range bs.Holdings {
		tally(bs.Holdings[i].Units, &bs.Holdings[i].Valuation)
	}
	if eq.UnvaluedUnits == 0 {
		total := eq.CashGP + eq.InventoryValueGP
		eq.EquityGP = &total
	}
	bs.Equity = eq
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
