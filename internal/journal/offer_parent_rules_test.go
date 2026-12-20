package journal

import "testing"

// TestValidateParentChecksPhaseSpecificProgress pins the facts each Offer
// phase allows: a BOUGHT or SOLD outcome filled its whole total, only a
// terminal Offer carries a completion stamp, a cancellation may stop at any
// fill, and the Plugin's synthetic open posted Parent for an Offer first seen
// complete is already fully filled. Legacy records may lack either stamp.
func TestValidateParentChecksPhaseSpecificProgress(t *testing.T) {
	sell := func(rec OfferRecord) OfferRecord { rec.IsBuy = false; return rec }
	stamped := func(rec OfferRecord, posted, completed *int64) OfferRecord {
		rec.PostedAtMs, rec.CompletedAtMs = posted, completed
		return rec
	}
	for name, tc := range map[string]struct {
		rec   OfferRecord
		valid bool
	}{
		"short-filled BOUGHT":           {monotonicOffer("o", "BOUGHT", 99, 145), false},
		"unfilled BOUGHT":               {monotonicOffer("o", "BOUGHT", 0, 145), false},
		"short-filled SOLD":             {sell(monotonicOffer("o", "SOLD", 1, 145)), false},
		"BUYING with completion stamp":  {stamped(monotonicOffer("o", "BUYING", 5, 145), i64(1_000), i64(2_000)), false},
		"SELLING with completion stamp": {stamped(sell(monotonicOffer("o", "SELLING", 0, 145)), nil, i64(2_000)), false},
		"full BOUGHT":                   {stamped(monotonicOffer("o", "BOUGHT", 100, 145), i64(1_000), i64(2_000)), true},
		"full SOLD":                     {sell(monotonicOffer("o", "SOLD", 100, 145)), true},
		"partially cancelled buy":       {stamped(monotonicOffer("o", "CANCELLED_BUY", 30, 145), i64(1_000), i64(2_000)), true},
		"unfilled cancelled sell":       {sell(monotonicOffer("o", "CANCELLED_SELL", 0, 145)), true},
		"fully filled cancelled buy":    {monotonicOffer("o", "CANCELLED_BUY", 100, 145), true},
		"synthetic posted, full fill":   {stamped(monotonicOffer("o", "BUYING", 100, 145), i64(1_000), nil), true},
		"legacy terminal, no stamps":    {monotonicOffer("o", "BOUGHT", 100, 145), true},
		"open, no stamps":               {monotonicOffer("o", "BUYING", 5, 145), true},
	} {
		t.Run(name, func(t *testing.T) {
			if err := ValidateParent(tc.rec); (err == nil) != tc.valid {
				t.Fatalf("ValidateParent(%+v) = %v, want valid=%v", tc.rec, err, tc.valid)
			}
		})
	}
}
