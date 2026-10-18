package access

import "testing"

func TestDecideCharacterAccess(t *testing.T) {
	for _, tc := range []struct {
		name    string
		input   Input
		state   State
		reason  Reason
		allowed bool
	}{
		{"free assignment", Input{Assignment: AssignmentFree}, StateFree, "", true},
		{"free allowance remaining", Input{Assignment: AssignmentFree, Allowance: &Allowance{Uses: FreeAllowanceLimit - 1}}, StateFree, "", true},
		{"free allowance spent", Input{Assignment: AssignmentFree, Allowance: &Allowance{Uses: FreeAllowanceLimit}}, StateFreeExhausted, "", true},
		{"free allowance overspent", Input{Assignment: AssignmentFree, Allowance: &Allowance{Uses: FreeAllowanceLimit + 3}}, StateFreeExhausted, "", true},
		{"purchased assignment", Input{Assignment: AssignmentPurchased}, StatePaid, "", true},
		{"available assignment", Input{InactiveReason: ReasonUnassigned}, StateInactive, ReasonUnassigned, false},
		{"capacity exhausted", Input{InactiveReason: ReasonNoCapacity}, StateInactive, ReasonNoCapacity, false},
		{"cooldown", Input{InactiveReason: ReasonCooldown}, StateInactive, ReasonCooldown, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Decide(tc.input)
			reason := Reason("")
			if got.AccessDecision.Reason != nil {
				reason = *got.AccessDecision.Reason
			}
			newBuys := tc.state == StateFree || tc.state == StatePaid
			if got.AccessDecision.State != tc.state || reason != tc.reason || got.AllowsAdvice() != tc.allowed || got.OffersNewBuys() != newBuys {
				t.Errorf("Decide(%+v) = %+v, want state %q reason %q allows %t", tc.input, got, tc.state, tc.reason, tc.allowed)
			}
		})
	}
}
