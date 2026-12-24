package evaluate

import "github.com/zachjustice/quality-flipping-algorithm/internal/config"

// PersonalContext is a Character's state when a personal Recommendation is
// built: what beyond the shared market limits which Suggestions it may
// receive and how large they may be. Production builds one per request from
// the client's live snapshot and the Character's recorded history; the
// backtest replay builds one at every decision from its simulated Portfolio.
// AllocatePersonal is the one policy both apply to it.
type PersonalContext struct {
	// Gold is the spendable gold, already net of commitments, and Slots the
	// free Slots.
	Gold  int64
	Slots int
	// ActiveOffers is the item of every active BUYING or SELLING Offer. An
	// Offer that ended and is awaiting collection is not active: it uses a
	// Slot but does not count here.
	ActiveOffers map[int64]struct{}
	// Holdings is the unsold units owned, by item. Any item listed is held.
	Holdings map[int64]int64
	// Skip is items the caller excluded by hand.
	Skip map[int64]struct{}
	// RecentBuys is the units bought in the trailing four-hour GE window, by
	// item. Nil means none are known.
	RecentBuys map[int64]int64
}

// Reasons an item cannot receive a new Suggestion. A held item and one in an
// Active Offer are excluded because a second Offer in the same item would
// compete with the first for the same flow and inventory. A Quote's
// capacity_reasons and the replay's decision export use these words.
const (
	IneligibleHeldItem  = "held_item"
	IneligibleOpenOffer = "open_offer"
	IneligibleSkipped   = "skip"
)

// Ineligible names why itemID cannot receive a new Suggestion in this
// context, or returns "" when it can. When several reasons apply, a held
// item is reported first, then an Active Offer, then a manual skip.
func (c PersonalContext) Ineligible(itemID int64) string {
	if _, held := c.Holdings[itemID]; held {
		return IneligibleHeldItem
	}
	if _, open := c.ActiveOffers[itemID]; open {
		return IneligibleOpenOffer
	}
	if _, skipped := c.Skip[itemID]; skipped {
		return IneligibleSkipped
	}
	return ""
}

// AllocatePersonal draws one Character's Suggestions from evals, best first.
// Rejected Evaluations and ineligible items are dropped, even when nothing
// else is left, and AllocateLive walks the rest jointly against c's gold,
// free Slots and remaining Buy limits. So the gold spent never exceeds
// c.Gold, the Suggestions never outnumber c.Slots, and zero gold or zero
// Slots is an empty result.
func AllocatePersonal(evals []Evaluation, profile Profile, c PersonalContext) []Pick {
	// AllocateLive reads nothing from its configuration but the gold it
	// overrides with c.Gold, so an empty one keeps every operator value out
	// of a Character's allocation.
	return AllocateLive(eligible(evals, c), &config.Config{}, profile, c.Gold, c.Slots, c.RecentBuys)
}

// ComparePersonal sizes each eligible option against the full spendable
// balance. One free Slot admits every alternative. A simultaneous placement
// must still use AllocatePersonal.
func ComparePersonal(evals []Evaluation, profile Profile, c PersonalContext) []Pick {
	if c.Slots <= 0 || c.Gold <= 0 {
		return nil
	}
	return Allocate(eligible(evals, c), &config.Config{AvailableGold: c.Gold}, profile, c.RecentBuys)
}

// eligible is the candidates evals offers c: passing, quoted and eligible.
func eligible(evals []Evaluation, c PersonalContext) []Evaluation {
	passed := make([]Evaluation, 0, len(evals))
	for _, ev := range evals {
		if ev.Rejected() != nil || ev.Best == nil || c.Ineligible(ev.Item.ID) != "" {
			continue
		}
		passed = append(passed, ev)
	}
	return passed
}
