package journal

import (
	"errors"
	"fmt"
	"slices"
)

// offer_parent_rules.go is the one definition of a well-formed Parent's
// facts, shared by every entry point into the Parent merge: the
// authenticated upload route checks it after decoding its wire grammar, and
// MergeImported checks it on each Offer History File record. The merge and
// pairing assume it -- a known state that matches the side, a progress within
// the total -- so no write may reach them without it.

var offerStates = map[string]bool{
	"BUYING": true, "SELLING": true, "BOUGHT": true, "SOLD": true,
	"CANCELLED_BUY": true, "CANCELLED_SELL": true,
}

// openOfferStates are the Offer states still live in a Grand Exchange slot;
// every other Offer state is terminal.
var openOfferStates = []string{"BUYING", "SELLING"}

// filledOfferStates are the terminal outcomes the game reaches only by
// filling an Offer's whole total; a cancellation may stop at any fill.
var filledOfferStates = []string{"BOUGHT", "SOLD"}

// IsOfferState reports whether state is one of the six Offer states.
func IsOfferState(state string) bool { return offerStates[state] }

// IsOpenOfferState reports whether state is an open Offer state.
func IsOpenOfferState(state string) bool { return slices.Contains(openOfferStates, state) }

// ValidateOfferProgress reports why filled is not a progress the Offer state
// allows for an Offer of total units, or nil when it is. An open Offer may
// already be fully filled: the Plugin posts an Offer it first sees complete
// as an open Parent at its final fill before the terminal one.
func ValidateOfferProgress(state string, filled, total int64) error {
	if slices.Contains(filledOfferStates, state) && filled != total {
		return fmt.Errorf("a %s Offer must have qty_filled equal to qty_total", state)
	}
	return nil
}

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
	if rec.IsBuy != isBuyState(rec.State) {
		return errors.New("state must match is_buy: BUYING, BOUGHT or CANCELLED_BUY for a buy, SELLING, SOLD or CANCELLED_SELL for a sell")
	}
	if err := ValidateOfferProgress(rec.State, rec.QtyFilled, rec.QtyTotal); err != nil {
		return err
	}
	// Either stamp may be null on a legacy record, but only a terminal Offer
	// has completed.
	if rec.CompletedAtMs != nil && IsOpenOfferState(rec.State) {
		return errors.New("completed_at_ms must be null while the Offer is open")
	}
	if rec.Slot != nil && (*rec.Slot < 0 || *rec.Slot >= SlotCount) {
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
