package access

import (
	"encoding/json"
	"reflect"
	"testing"
)

func ms(v int64) *int64 { return &v }

func uses(n int) *Allowance {
	a := &Allowance{Uses: n, Limit: FreeAllowanceLimit}
	if n > 0 {
		a.WindowEndMs = ms(1_787_359_402_000)
	}
	return a
}

func TestDecideCharacterAccess(t *testing.T) {
	for _, tc := range []struct {
		name    string
		input   Input
		state   State
		reason  Reason
		allowed bool
	}{
		{"free assignment", Input{Assignment: AssignmentFree}, StateFree, "", true},
		{"free window not open", Input{Assignment: AssignmentFree, Allowance: uses(0)}, StateFree, "", true},
		{"free allowance remaining", Input{Assignment: AssignmentFree, Allowance: uses(FreeAllowanceLimit - 1)}, StateFree, "", true},
		{"free allowance spent", Input{Assignment: AssignmentFree, Allowance: uses(FreeAllowanceLimit)}, StateFreeExhausted, "", true},
		{"free allowance overspent", Input{Assignment: AssignmentFree, Allowance: uses(FreeAllowanceLimit + 3)}, StateFreeExhausted, "", true},
		{"purchased assignment", Input{Assignment: AssignmentPurchased}, StatePaid, "", true},
		{"purchased slot cooldown", Input{Assignment: AssignmentPurchased, ReassignmentDeadlineMs: ms(1_802_592_000_000)}, StatePaid, "", true},
		{"available assignment", Input{InactiveReason: ReasonUnassigned}, StateInactive, ReasonUnassigned, false},
		{"capacity exhausted", Input{InactiveReason: ReasonNoCapacity}, StateInactive, ReasonNoCapacity, false},
		{"capacity exhausted with held cooldown", Input{InactiveReason: ReasonNoCapacity, ReassignmentDeadlineMs: ms(1_802_592_000_000)}, StateInactive, ReasonNoCapacity, false},
		{"cooldown", Input{InactiveReason: ReasonCooldown, ReassignmentDeadlineMs: ms(1_802_592_000_000)}, StateInactive, ReasonCooldown, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Decide(tc.input)
			if err != nil {
				t.Fatalf("Decide(%+v): %v", tc.input, err)
			}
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

func TestDecideRejectsInconsistentFacts(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input Input
	}{
		{"paid with Free allowance", Input{Assignment: AssignmentPurchased, Allowance: uses(3)}},
		{"inactive without reason", Input{}},
		{"inactive with unknown reason", Input{InactiveReason: "active"}},
		{"inactive with Free allowance", Input{InactiveReason: ReasonUnassigned, Allowance: uses(0)}},
		{"assigned with inactive reason", Input{Assignment: AssignmentPurchased, InactiveReason: ReasonCooldown}},
		{"unknown assignment", Input{Assignment: "trial"}},
		{"free slot with cooldown", Input{Assignment: AssignmentFree, ReassignmentDeadlineMs: ms(1)}},
		{"cooldown without deadline", Input{InactiveReason: ReasonCooldown}},
		{"open slot with deadline", Input{InactiveReason: ReasonUnassigned, ReassignmentDeadlineMs: ms(1)}},
		{"uses without a window", Input{Assignment: AssignmentFree, Allowance: &Allowance{Uses: 2, Limit: FreeAllowanceLimit}}},
		{"negative uses", Input{Assignment: AssignmentFree, Allowance: &Allowance{Uses: -1, Limit: FreeAllowanceLimit}}},
		{"another limit", Input{Assignment: AssignmentFree, Allowance: &Allowance{Uses: 4, Limit: 3, WindowEndMs: ms(1)}}},
		{"grace without deadline", Input{Assignment: AssignmentPurchased, BillingNotice: &BillingNotice{Kind: NoticeRenewalGrace}}},
		{"pending payment with deadline", Input{Assignment: AssignmentPurchased, BillingNotice: &BillingNotice{Kind: NoticePaymentPending, DeadlineMs: ms(1)}}},
		{"unknown notice", Input{Assignment: AssignmentPurchased, BillingNotice: &BillingNotice{Kind: "refunded"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := Decide(tc.input); err == nil {
				t.Errorf("Decide(%+v) = %+v, want an error", tc.input, got)
			}
		})
	}
}

// A billing notice is the Account's, so every access phase carries any of
// them unchanged.
func TestBillingNoticeIsIndependentOfAccess(t *testing.T) {
	notices := []*BillingNotice{nil, {Kind: NoticePaymentPending}, {Kind: NoticePaymentFailed},
		{Kind: NoticeRenewalGrace, DeadlineMs: ms(1_802_592_000_000)}}
	phases := []Input{{Assignment: AssignmentFree, Allowance: uses(FreeAllowanceLimit)}, {Assignment: AssignmentPurchased},
		{InactiveReason: ReasonNoCapacity}}
	for _, phase := range phases {
		for _, notice := range notices {
			phase.BillingNotice = notice
			got, err := Decide(phase)
			if err != nil || got.BillingNotice != notice {
				t.Errorf("Decide(%+v) = %+v, %v; want notice %+v", phase, got, err, notice)
			}
		}
	}
}

func TestContractJSONRoundTrip(t *testing.T) {
	inputs := []Input{
		{Assignment: AssignmentFree},
		{Assignment: AssignmentFree, Allowance: uses(0), BillingNotice: &BillingNotice{Kind: NoticePaymentPending}},
		{Assignment: AssignmentFree, Allowance: uses(FreeAllowanceLimit - 1)},
		{Assignment: AssignmentFree, Allowance: uses(FreeAllowanceLimit + 1), BillingNotice: &BillingNotice{Kind: NoticePaymentFailed}},
		{Assignment: AssignmentPurchased, ReassignmentDeadlineMs: ms(1_802_592_000_000),
			BillingNotice: &BillingNotice{Kind: NoticeRenewalGrace, DeadlineMs: ms(1_802_000_000_000)}},
		{InactiveReason: ReasonUnassigned},
		{InactiveReason: ReasonNoCapacity},
		{InactiveReason: ReasonNoCapacity, ReassignmentDeadlineMs: ms(1_802_592_000_000)},
		{InactiveReason: ReasonCooldown, ReassignmentDeadlineMs: ms(1_802_592_000_000)},
	}
	for _, in := range inputs {
		want, err := Decide(in)
		if err != nil {
			t.Fatalf("Decide(%+v): %v", in, err)
		}
		raw, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		var got Contract
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("round trip of %s = %+v, want %+v", raw, got, want)
		}
	}
}

func TestContractJSONRejectsInconsistentPayloads(t *testing.T) {
	const allowance = `{"uses":3,"limit":100,"window_end_ms":1787359402000}`
	for _, raw := range []string{
		`{"access_decision":{"state":"paid","reason":null,"reassignment_deadline_ms":null},"billing_notice":null,"allowance":` + allowance + `}`,
		`{"access_decision":{"state":"inactive","reason":null,"reassignment_deadline_ms":null},"billing_notice":null,"allowance":null}`,
		`{"access_decision":{"state":"inactive","reason":"cooldown","reassignment_deadline_ms":null},"billing_notice":null,"allowance":null}`,
		`{"access_decision":{"state":"paid","reason":"cooldown","reassignment_deadline_ms":1802592000000},"billing_notice":null,"allowance":null}`,
		`{"access_decision":{"state":"free","reason":null,"reassignment_deadline_ms":1802592000000},"billing_notice":null,"allowance":null}`,
		`{"access_decision":{"state":"free_exhausted","reason":null,"reassignment_deadline_ms":null},"billing_notice":null,"allowance":` + allowance + `}`,
		`{"access_decision":{"state":"free_exhausted","reason":null,"reassignment_deadline_ms":null},"billing_notice":null,"allowance":null}`,
		`{"access_decision":{"state":"free","reason":null,"reassignment_deadline_ms":null},"billing_notice":null,"allowance":{"uses":100,"limit":100,"window_end_ms":1787359402000}}`,
		`{"access_decision":{"state":"trial","reason":null,"reassignment_deadline_ms":null},"billing_notice":null,"allowance":null}`,
		`{"access_decision":{"state":"paid","reason":null,"reassignment_deadline_ms":null},"billing_notice":{"kind":"renewal_grace","deadline_ms":null},"allowance":null}`,
	} {
		var got Contract
		if err := json.Unmarshal([]byte(raw), &got); err == nil {
			t.Errorf("decode %s = %+v, want an error", raw, got)
		}
	}
}
