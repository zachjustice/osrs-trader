package backtest

import "slices"

// The replay's economic result contract.
//
// Every figure is a portfolio aggregate over one fixed period: the first
// decision to the accounting boundary. Realized figures count sold units
// only, at the after-Tax gold their sales paid against what they cost; a
// valuation of owned units reaches only the fields labelled
// valuation-inclusive, so an appreciating Holding can never raise sold
// profit. A ratio is the period's aggregate numerator over its aggregate
// denominator, never a sum of per-Quote rates or a mean of per-Quote
// ratios, which would rank a portfolio by how its trades were sliced.
//
// Occupancy integrates physical slot time: from an Offer's placement to its
// Departure, so an Offer that ended and awaits collection still counts. An
// Offer still in a slot at the boundary is counted through the boundary and
// reported as undeparted; the replay never invents a Departure for it. A
// buy that acquired nothing places no sell, so its trade's occupancy is its
// buy alone.

// EconomicsVersion identifies the meaning of every field in Economics. It
// changes whenever a field's definition does, so two reports of different
// versions are never compared as if they measured the same thing.
const EconomicsVersion = 1

// Economics is a replay's economic result.
type Economics struct {
	Version int `json:"version"`
	// PeriodStartTS is the first decision and PeriodEndTS the accounting
	// boundary; Slots are the replay's own slots over that period. An initial
	// Personal context's Active Offers hold slots outside them and are not
	// counted here.
	PeriodStartTS int64 `json:"period_start_ts"`
	PeriodEndTS   int64 `json:"period_end_ts"`
	Slots         int   `json:"slots"`

	// SoldProfitGP is the after-Tax profit of every unit sold, at its quote
	// or by liquidation, against its purchase cost. It equals Result.Total.
	SoldProfitGP float64 `json:"sold_profit_gp"`
	// ValuationInclusiveProfitGP adds the units still owned at the boundary,
	// marked under Mark, less what they cost: simulated equity, never
	// realized. It is null while any owned unit has no mark.
	ValuationInclusiveProfitGP *float64          `json:"valuation_inclusive_profit_gp"`
	Mark                       HoldingMark       `json:"mark"`
	Terminal                   TerminalInventory `json:"terminal_inventory"`

	// OccupiedSlotHours integrate physical occupancy over the period, and
	// AvailableSlotHours are Slots times its length; IdleSlotHours are the
	// difference. UndepartedOffers are the Offers still in a slot at the
	// boundary, and UndepartedSlotHours the part of the occupancy they hold:
	// each has occupied its slot at least that long and has no Departure in
	// the period.
	OccupiedSlotHours   float64 `json:"occupied_slot_hours"`
	AvailableSlotHours  float64 `json:"available_slot_hours"`
	IdleSlotHours       float64 `json:"idle_slot_hours"`
	UndepartedOffers    int     `json:"undeparted_offers"`
	UndepartedSlotHours float64 `json:"undeparted_slot_hours"`
	// RealizedGPPerSlotHour is SoldProfitGP over OccupiedSlotHours, null when
	// nothing occupied a slot: an unavailable rate, not a zero one.
	RealizedGPPerSlotHour *float64 `json:"realized_gp_per_slot_hour"`

	// CapitalGPHours integrates the gold that was not spendable: reserved by
	// a buy, waiting uncollected in a slot, or sunk at cost in units still
	// owned.
	CapitalGPHours float64       `json:"capital_gp_hours"`
	Losses         LossTail      `json:"losses"`
	Concentration  Concentration `json:"concentration"`

	// Evidence is "bounded" when any selected Offer's outcome rests on a
	// window the collector did not fully cover, so its sold units and the
	// occupancy that followed are only what the recorded data allowed. A
	// liquidation's sell window counts like any Offer's. "complete"
	// otherwise. It is empty on a replay without a collection
	// record.
	Evidence OutcomeEvidence `json:"evidence,omitempty"`
}

// TerminalInventory is the units still owned at the boundary, in Holdings
// or inside an Offer. CostGP is their outstanding purchase cost.
// UnrealizedGP is the marked value less that cost, null while UnvaluedUnits
// is not zero.
type TerminalInventory struct {
	Units         int    `json:"units"`
	CostGP        int64  `json:"cost_gp"`
	MarkedUnits   int    `json:"marked_units"`
	MarkedValueGP int64  `json:"marked_value_gp"`
	UnvaluedUnits int    `json:"unvalued_units"`
	UnrealizedGP  *int64 `json:"unrealized_gp"`
}

// LossTail is the realized downside. A trade's profit counts its sold
// units, liquidated ones included; a loss still held is in
// TerminalInventory.UnrealizedGP instead. LossGP sums the losing trades;
// WorstTradeGP and WorstCycleGP are null when there is no trade or cycle.
// MaxDrawdownGP is Result.MaxDrawdown, over the cycles' sold profit.
type LossTail struct {
	LosingTrades  int      `json:"losing_trades"`
	LossGP        float64  `json:"loss_gp"`
	WorstTradeGP  *float64 `json:"worst_trade_gp"`
	WorstCycleGP  *float64 `json:"worst_cycle_gp"`
	MaxDrawdownGP float64  `json:"max_drawdown_gp"`
}

// Concentration is how much of the gold spent buying, and of the occupied
// Slot-hours, went to one item. Items counts the items traded. A share is
// null when its total is zero.
type Concentration struct {
	Items     int                 `json:"items"`
	SpentGP   *ConcentrationShare `json:"spent_gp"`
	SlotHours *ConcentrationShare `json:"slot_hours"`
}

// ConcentrationShare is the largest single item's share of a total, ties
// going to the lower item ID, and the Herfindahl index of all the items'
// shares: 1 when one item has everything.
type ConcentrationShare struct {
	TopItemID int64   `json:"top_item_id"`
	TopShare  float64 `json:"top_share"`
	HHI       float64 `json:"hhi"`
}

// occupy charges seconds of one slot to itemID.
func (r *replayState) occupy(itemID int64, seconds int64) {
	r.slotHours += float64(seconds) / 3600.0
	r.itemSlotSeconds[itemID] += float64(seconds)
}

// advance integrates the committed capital up to ts. It runs before every
// change to the Portfolio, so the capital it integrates is the value held
// since the previous change. Committed capital is the account at cost less
// its spendable gold, and the account at cost is the starting gold plus
// the profit sold so far (TestReplayPortfolioReconcilesToResult).
func (r *replayState) advance(ts int64) {
	if ts > r.capitalTS {
		committed := float64(r.cfg.AvailableGold) + r.realized - float64(r.pf.FreeCash())
		r.capitalGPSeconds += committed * float64(ts-r.capitalTS)
		r.capitalTS = ts
	}
}

// economics reports the replay once closeBoundary has charged the slot time
// still outstanding; bs is that boundary, nil when nothing is.
func (r *replayState) economics(bs *BoundaryState) Economics {
	start := r.cycleStarts[0]
	e := Economics{
		Version: EconomicsVersion, PeriodStartTS: start, PeriodEndTS: r.boundaryTS, Slots: r.cfg.NSlots,
		SoldProfitGP: r.realized, Mark: r.mark,
		OccupiedSlotHours:  r.slotHours,
		AvailableSlotHours: float64(r.cfg.NSlots) * float64(r.boundaryTS-start) / 3600.0,
		UndepartedOffers:   r.undeparted, UndepartedSlotHours: r.undepartedHours,
		CapitalGPHours: r.capitalGPSeconds / 3600.0,
	}
	e.IdleSlotHours = e.AvailableSlotHours - e.OccupiedSlotHours
	e.RealizedGPPerSlotHour = ratePerSlotHour(e.SoldProfitGP, e.OccupiedSlotHours)

	if bs != nil {
		e.Terminal = TerminalInventory{Units: bs.InventoryUnits, CostGP: bs.InventoryCostGP,
			MarkedUnits: bs.Equity.MarkedUnits, MarkedValueGP: bs.Equity.InventoryValueGP,
			UnvaluedUnits: bs.Equity.UnvaluedUnits}
	}
	if e.Terminal.UnvaluedUnits == 0 {
		unrealized := e.Terminal.MarkedValueGP - e.Terminal.CostGP
		inclusive := e.SoldProfitGP + float64(unrealized)
		e.Terminal.UnrealizedGP, e.ValuationInclusiveProfitGP = &unrealized, &inclusive
	}

	spent := map[int64]float64{}
	for _, tr := range r.trades {
		spent[tr.item.Meta.ID] += float64(tr.bought) * float64(tr.quote.Buy)
		if tr.pnl < 0 {
			e.Losses.LosingTrades++
			e.Losses.LossGP += tr.pnl
		}
		if w := e.Losses.WorstTradeGP; w == nil || tr.pnl < *w {
			pnl := tr.pnl
			e.Losses.WorstTradeGP = &pnl
		}
	}
	if r.collected != nil {
		e.Evidence = EvidenceComplete
		for _, tr := range r.trades {
			if tr.evidence == EvidenceBounded {
				e.Evidence = EvidenceBounded
			}
		}
		for _, leg := range r.liquidations {
			if leg.sellWindow != nil && !leg.sellWindow.complete() {
				e.Evidence = EvidenceBounded
			}
		}
	}
	for _, p := range r.cyclePnl {
		if w := e.Losses.WorstCycleGP; w == nil || p < *w {
			p := p
			e.Losses.WorstCycleGP = &p
		}
	}
	e.Losses.MaxDrawdownGP = maxDrawdown(r.cyclePnl)
	e.Concentration = Concentration{Items: len(spent),
		SpentGP: concentrationOf(spent), SlotHours: concentrationOf(r.itemSlotSeconds)}
	return e
}

// ratePerSlotHour is gp over slotHours, unavailable (nil) when nothing
// occupied a slot.
func ratePerSlotHour(gp, slotHours float64) *float64 {
	if slotHours <= 0 {
		return nil
	}
	rate := gp / slotHours
	return &rate
}

// concentrationOf summarises how a non-negative per-item total is spread.
func concentrationOf(byItem map[int64]float64) *ConcentrationShare {
	ids := make([]int64, 0, len(byItem))
	for id := range byItem {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	total := 0.0
	for _, id := range ids {
		total += byItem[id]
	}
	if total <= 0 {
		return nil
	}
	var c ConcentrationShare
	top := -1.0
	for _, id := range ids {
		share := byItem[id] / total
		c.HHI += share * share
		if byItem[id] > top {
			top, c.TopItemID, c.TopShare = byItem[id], id, share
		}
	}
	return &c
}
