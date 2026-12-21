package backtest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
)

// The replay's Personal context, and the production policy it constrains.
//
// Every decision builds an evaluate.PersonalContext from the replay's state
// and allocates through evaluate.AllocatePersonal, the policy production's
// personal Recommendation runs (snapshot.Snapshot.Recommend). Each field is
// what production reads from the live request and the Character's history:
//
//   - Gold and Slots: the Portfolio's free cash and free Slots.
//   - ActiveOffers: every buy or sell that has not ended, plus the initial
//     Active Offers. An Offer that ended and awaits collection is not active
//     there either, though it still holds its Slot.
//   - Holdings: units bought and not sold, wherever they are: in a buy
//     awaiting collection, the unsold remainder of a sell, a Holding lot,
//     and the initial Holdings. Production derives the same from cumulative
//     fills, which collection never erases.
//   - RecentBuys: the units filled in the trailing four-hour Buy-limit
//     window, from the Portfolio's own fills and the initial recent buys.
//
// So a held item, or one in an Active Offer, gets no new Offer, and an item
// with an active buy is never sized against units that buy will still
// fill. The four-hour window keeps the replay's boundary (remainingBuyLimit):
// a fill exactly four hours before the decision has expired.

// maxGESlots is the Grand Exchange's Slot count.
const maxGESlots = 8

// PersonalContext is the replay's initial Personal context: the Character
// at the first decision. Gold and Slots replace the configured gold and
// Slot count. Without one, a replay starts from the configured gold and
// Slots with nothing else, and reports that context.
type PersonalContext struct {
	// Gold is the spendable gold, and Slots the free Slots.
	Gold  int64 `json:"gold"`
	Slots int   `json:"slots"`
	// ActiveOffers each hold one Slot beyond Slots and make their item
	// ineligible for the whole replay: with no price, quantity or deadline,
	// the replay cannot walk, collect or cancel one, so it never ends and
	// consumes no modelled flow.
	ActiveOffers []ContextOffer `json:"active_offers"`
	// Holdings make their item ineligible for the whole replay. With no
	// cost, they are not the replay's units: no gold, unit or valuation in
	// the report counts them, and a liquidation does not sell them.
	Holdings []ContextHolding `json:"holdings"`
	// RecentBuys are fills before the first decision. Each consumes its
	// item's Buy limit until four hours after it.
	RecentBuys []ContextBuy `json:"recent_buys"`
}

// ContextOffer is one initial Active Offer.
type ContextOffer struct {
	ItemID int64 `json:"item_id"`
	IsBuy  bool  `json:"is_buy"`
}

// ContextHolding is one item's initially held units.
type ContextHolding struct {
	ItemID int64 `json:"item_id"`
	Units  int64 `json:"units"`
}

// ContextBuy is units of one item filled at TS, before the first decision.
type ContextBuy struct {
	ItemID int64 `json:"item_id"`
	TS     int64 `json:"ts"`
	Units  int64 `json:"units"`
}

// ParsePersonalContext reads an initial Personal context from JSON: exactly
// gold and slots, and optionally active_offers, holdings and recent_buys,
// with no other field. Its shape is checked here; the first decision it must
// precede is checked when the replay starts.
func ParsePersonalContext(raw []byte) (*PersonalContext, error) {
	var in struct {
		Gold         *int64           `json:"gold"`
		Slots        *int             `json:"slots"`
		ActiveOffers []ContextOffer   `json:"active_offers"`
		Holdings     []ContextHolding `json:"holdings"`
		RecentBuys   []ContextBuy     `json:"recent_buys"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("personal context: %w", err)
	}
	if dec.More() {
		return nil, fmt.Errorf("personal context: want exactly one JSON object")
	}
	if in.Gold == nil || in.Slots == nil {
		return nil, fmt.Errorf("personal context: gold and slots are required")
	}
	c := &PersonalContext{Gold: *in.Gold, Slots: *in.Slots,
		ActiveOffers: in.ActiveOffers, Holdings: in.Holdings, RecentBuys: in.RecentBuys}
	if err := c.validate(); err != nil {
		return nil, err
	}
	return c.normalized(), nil
}

func (c PersonalContext) validate() error {
	if c.Gold < 0 {
		return fmt.Errorf("personal context: gold must not be negative, got %d", c.Gold)
	}
	if c.Slots < 0 || c.Slots+len(c.ActiveOffers) > maxGESlots {
		return fmt.Errorf("personal context: slots (%d) plus active_offers (%d) must be between 0 and the Grand Exchange's %d Slots",
			c.Slots, len(c.ActiveOffers), maxGESlots)
	}
	for _, o := range c.ActiveOffers {
		if o.ItemID <= 0 {
			return fmt.Errorf("personal context: active offer item_id must be positive, got %d", o.ItemID)
		}
	}
	held := map[int64]bool{}
	for _, h := range c.Holdings {
		if h.ItemID <= 0 || h.Units <= 0 {
			return fmt.Errorf("personal context: holding needs a positive item_id and units, got %+v", h)
		}
		if held[h.ItemID] {
			return fmt.Errorf("personal context: item %d is held twice; state its units once", h.ItemID)
		}
		held[h.ItemID] = true
	}
	for _, b := range c.RecentBuys {
		if b.ItemID <= 0 || b.Units <= 0 {
			return fmt.Errorf("personal context: recent buy needs a positive item_id and units, got %+v", b)
		}
	}
	return nil
}

// checkBefore refuses a recent buy after the first decision: the context
// describes the Character before the replay starts.
func (c PersonalContext) checkBefore(firstDecision int64) error {
	for _, b := range c.RecentBuys {
		if b.TS > firstDecision {
			return fmt.Errorf("personal context: recent buy of item %d at %d is after the first decision %d",
				b.ItemID, b.TS, firstDecision)
		}
	}
	return nil
}

// normalized is c with empty lists rather than nil ones, so the report
// always carries every list, and recent buys in time order.
func (c PersonalContext) normalized() *PersonalContext {
	out := PersonalContext{Gold: c.Gold, Slots: c.Slots,
		ActiveOffers: append([]ContextOffer{}, c.ActiveOffers...),
		Holdings:     append([]ContextHolding{}, c.Holdings...),
		RecentBuys:   append([]ContextBuy{}, c.RecentBuys...)}
	sort.SliceStable(out.RecentBuys, func(i, j int) bool { return out.RecentBuys[i].TS < out.RecentBuys[j].TS })
	return &out
}

// configuredContext is the context a replay without one starts from.
func configuredContext(cfg *config.Config) *PersonalContext {
	return PersonalContext{Gold: cfg.AvailableGold, Slots: cfg.NSlots}.normalized()
}

// withPersonal is cfg with c's gold and Slots in place of the configured
// ones; the replay's Portfolio and conservation trace start from them.
// Evaluation reads neither.
func withPersonal(cfg *config.Config, c *PersonalContext) *config.Config {
	own := *cfg
	own.AvailableGold, own.NSlots = c.Gold, c.Slots
	return &own
}

// seedPersonal records c as the replay's initial context and enters its
// recent buys in the Buy-limit ledger.
func (r *replayState) seedPersonal(c *PersonalContext) {
	r.personal = c
	for _, b := range c.RecentBuys {
		r.pf.PriorBuy(b.ItemID, b.TS, int(b.Units))
	}
}

// personalAt is the Personal context a decision at ts allocates against,
// with recent buys for the candidate items.
func (r *replayState) personalAt(ts int64, candidates []int64) evaluate.PersonalContext {
	c := evaluate.PersonalContext{
		Gold: r.pf.FreeCash(), Slots: r.pf.FreeSlots(),
		ActiveOffers: map[int64]struct{}{}, Holdings: map[int64]int64{}, RecentBuys: map[int64]int64{},
	}
	hold := func(itemID int64, units int64) {
		if units > 0 {
			c.Holdings[itemID] += units
		}
	}
	if p := r.personal; p != nil {
		for _, o := range p.ActiveOffers {
			c.ActiveOffers[o.ItemID] = struct{}{}
		}
		for _, h := range p.Holdings {
			hold(h.ItemID, h.Units)
		}
	}
	for _, b := range r.pf.OpenBuyOffers() {
		if !b.Terminal {
			c.ActiveOffers[b.ItemID] = struct{}{}
		}
		hold(b.ItemID, int64(b.Filled))
	}
	for _, s := range r.pf.OpenSellOffers() {
		if !s.Terminal {
			c.ActiveOffers[s.ItemID] = struct{}{}
		}
		hold(s.ItemID, int64(s.Qty-s.Filled))
	}
	for _, h := range r.pf.Holdings() {
		hold(h.ItemID, int64(h.Units))
	}
	for _, id := range candidates {
		if used := r.pf.RecentBought(id, ts); used > 0 {
			c.RecentBuys[id] = used
		}
	}
	return c
}
