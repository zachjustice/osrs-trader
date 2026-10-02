package journal

import (
	"errors"
	"fmt"
)

// offer_parent_rules.go is the one definition of a well-formed Parent's
// facts, shared by every entry point into the Parent merge: the
// authenticated upload route checks it after decoding its wire grammar, and
// MergeImported checks it on each Offer History File record. The merge and
// pairing assume it -- a known state that matches the side, a progress within
// the total -- so no write may reach them without it.

// MaxOfferSlot is the highest GE slot index (slots are exactly 0-7).
const MaxOfferSlot = 7

var offerStates = map[string]bool{
	"BUYING": true, "SELLING": true, "BOUGHT": true, "SOLD": true,
	"CANCELLED_BUY": true, "CANCELLED_SELL": true,
}

var buyOfferStates = map[string]bool{"BUYING": true, "BOUGHT": true, "CANCELLED_BUY": true}

// IsOfferState reports whether state is one of the six Offer states.
func IsOfferState(state string) bool { return offerStates[state] }

// ValidateParent reports why rec's facts are not a well-formed Parent, or
// nil when they are.
func ValidateParent(rec OfferRecord) error {
	if rec.UUID == "" {
		return errors.New("uuid must be a non-empty string")
	}
	if rec.ItemID <= 0 {
		return errors.New("item_id must be positive")
	}
	if rec.Price < 0 || rec.QtyFilled < 0 || rec.QtyTotal <= 0 || rec.QtyFilled > rec.QtyTotal {
		return errors.New("require price >= 0 and 0 <= qty_filled <= qty_total with qty_total > 0")
	}
	if !offerStates[rec.State] {
		return errors.New("state is not a known Offer state")
	}
	if rec.IsBuy != buyOfferStates[rec.State] {
		return errors.New("state must match is_buy: BUYING, BOUGHT or CANCELLED_BUY for a buy, SELLING, SOLD or CANCELLED_SELL for a sell")
	}
	if rec.Slot != nil && (*rec.Slot < 0 || *rec.Slot > MaxOfferSlot) {
		return errors.New("slot must be 0-7 or null")
	}
	for _, f := range []struct {
		name string
		v    *int64
	}{{"completed_at_ms", rec.CompletedAtMs}, {"posted_at_ms", rec.PostedAtMs}, {"spent", rec.Spent}} {
		if f.v != nil && *f.v < 0 {
			return fmt.Errorf("%s must be non-negative or null", f.name)
		}
	}
	return nil
}
