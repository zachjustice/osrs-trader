package evaluate

import (
	"fmt"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/preferences"
)

// The four Personal-preference checks, by the name every audit reports them
// under. Each has exactly one predicate in this file; the Prefilter, the
// evaluator's check table, allocation's recheck and the per-Account
// re-application below all reach the decision through it, so there is no
// second formula to drift.
//
// members, blacklist and min_net_margin are ADMISSION checks: they decide
// which items the Prefilter lets through to a timeseries fetch, before any
// Quote exists. min_profit is an EVALUATOR check: it needs the selected
// Quote, so it lives in Evaluate's check table and is what `flip explain`
// prints.
const (
	CheckMembers      = "members"
	CheckBlacklist    = "blacklist"
	CheckMinNetMargin = "min_net_margin"
	CheckMinProfit    = "min_profit"
)

// CheckPrefilter names the fixed half of the Prefilter's admission gate: the
// volume and edge-flow gates an item must clear in enough hours under the
// global profile, whatever an Account's own preferences are. Only a
// single-item read reports it (ApplyPersonalProfile); a normal Evaluation is
// of an item that already passed it.
const CheckPrefilter = "prefilter"

// CheckLimit names the Prefilter's fixed structural buy-limit check.
const CheckLimit = "limit"

// Profile is the Account-dependent part of filtering: the settings the four
// Personal-preference checks read, and nothing else. Every fixed safety
// check (the buy-limit structural check, the Prefilter's volume and
// edge-flow gates, and Evaluate's data-quality, liquidity and drift checks)
// is mandatory under every Profile.
//
// A Profile is built only by GlobalAdmissionProfile, PersonalProfile or
// ConfigProfile; its fields are unexported so no caller can assemble one
// that a Personal preferences record could not express. The zero value is
// a free-to-play profile with no floors and no blacklist.
type Profile struct {
	members          bool
	blacklist        map[int64]struct{}
	minNetMargin     float64
	minProfitPerSlot int64
}

// GlobalAdmissionProfile is the permissive profile a shared Market Snapshot
// is measured under: every members item, no blacklist, and the least
// restrictive floors a Personal preferences record permits (margin 0,
// profit 0). Every PersonalProfile is at least this restrictive on every
// check, which is what makes filtering one snapshot per Account sound: an
// item a personal profile would admit is never one the global profile
// dropped.
func GlobalAdmissionProfile() Profile {
	return Profile{members: true}
}

// PersonalProfile is the profile one Account's Personal preferences
// describe. p must be a coherent stored value (preferences.ValidateStored);
// its bounds are what guarantee the profile only ever narrows the global
// one: floors are non-negative and a blacklist only removes items.
func PersonalProfile(p preferences.Preferences) (Profile, error) {
	if err := preferences.ValidateStored(p); err != nil {
		return Profile{}, err
	}
	return newProfile(p.Members, p.BlacklistIDs, p.MinNetMargin, p.MinProfitPerSlot), nil
}

// ConfigProfile is the profile the operator configuration's own trading
// values describe -- what the CLI and the single-operator scheduler have
// always filtered with. It is the same profile PersonalProfile builds from
// preferences.Template(cfg).
func ConfigProfile(cfg *config.Config) Profile {
	return newProfile(cfg.Members, cfg.BlacklistIDs, cfg.MinNetMargin, cfg.MinProfitPerSlot)
}

func newProfile(members bool, blacklistIDs []int64, minNetMargin float64, minProfitPerSlot int64) Profile {
	p := Profile{members: members, minNetMargin: minNetMargin, minProfitPerSlot: minProfitPerSlot}
	if len(blacklistIDs) > 0 {
		p.blacklist = make(map[int64]struct{}, len(blacklistIDs))
		for _, id := range blacklistIDs {
			p.blacklist[id] = struct{}{}
		}
	}
	return p
}

// membersAllowed is the members check: a free-to-play item always passes, a
// members item only under a profile that includes members items.
func (p Profile) membersAllowed(itemMembers bool) bool {
	return !itemMembers || p.members
}

// MinNetMargin is p's margin floor: the only part of p a ranked admission
// depends on (MarginAdmission).
func (p Profile) MinNetMargin() float64 { return p.minNetMargin }

// blacklisted is the blacklist check's failure condition.
func (p Profile) blacklisted(itemID int64) bool {
	_, ok := p.blacklist[itemID]
	return ok
}

// minProfitPasses is the min_profit check: one buy-limit cycle's expected
// profit (Quote.CycleProfit) must reach the floor. Exactly at the floor
// passes.
func minProfitPasses(cycleProfit float64, floor int64) bool {
	return cycleProfit >= float64(floor)
}

// MembersCheck reports the members check for one item.
func MembersCheck(itemMembers bool, p Profile) Check {
	switch {
	case !itemMembers:
		return Check{CheckMembers, true, "free-to-play item"}
	case p.members:
		return Check{CheckMembers, true, "members item; members items included"}
	default:
		return Check{CheckMembers, false, "members item; members items excluded"}
	}
}

// BlacklistCheck reports the blacklist check for one item.
func BlacklistCheck(itemID int64, p Profile) Check {
	if p.blacklisted(itemID) {
		return Check{CheckBlacklist, false, fmt.Sprintf("item %d is blacklisted", itemID)}
	}
	return Check{CheckBlacklist, true, fmt.Sprintf("item %d is not blacklisted", itemID)}
}

// LimitCheck reports the Prefilter's fixed structural buy-limit verdict.
func LimitCheck(limit int64) Check {
	if limit <= 0 {
		return Check{CheckLimit, false, fmt.Sprintf("reported buy limit %d is not positive", limit)}
	}
	return Check{CheckLimit, true, fmt.Sprintf("reported buy limit %d is positive", limit)}
}

// MinNetMarginCheck re-runs the Prefilter's persistence rule over m's
// retained hourly measurements with p's margin floor. The floor is applied
// per hour, inside the count, exactly as the Prefilter applies it, so the
// answer is the Prefilter's own admission decision for m under p.
//
// Over a measurement the global profile admitted, every fixed gate already
// passed with a zero floor, so a failure here is the margin floor's alone.
func MinNetMarginCheck(m PrefilterMeasurement, p Profile) Check {
	check, _ := minNetMarginCheckWithAudit(m, p)
	return check
}

func minNetMarginCheckWithAudit(m PrefilterMeasurement, p Profile) (Check, prefilterGateAudit) {
	audit, ok := m.gate(p.minNetMargin)
	return Check{CheckMinNetMargin, ok, fmt.Sprintf("%d/%d %s hours pass at net margin >= %s (need %s)",
		audit.passing, audit.denominator, audit.extras.prefilterPath,
		floatDetailG(p.minNetMargin), floatDetailG(PrefilterPassFraction))}, audit
}

// MinProfitCheck reports the min_profit check: the profit of one full
// buy-limit cycle of q, at limit, against p's floor. It is the check
// Evaluate's table carries and `flip explain` prints, so its detail string
// is that audit's contract.
func MinProfitCheck(q Quote, limit int64, p Profile) Check {
	cycleProfit := q.CycleProfit(limit)
	return Check{CheckMinProfit, minProfitPasses(cycleProfit, p.minProfitPerSlot),
		fmt.Sprintf("cycle profit %s (min %s)", commaFloat0(cycleProfit), commaInt(p.minProfitPerSlot))}
}

// AdmissionChecks are the Personal-preference admission checks for one
// measured item, in the order the Prefilter applies them. The item is
// admitted under p only if every one passes.
func AdmissionChecks(m PrefilterMeasurement, p Profile) []Check {
	checks, _ := admissionChecksWithAudit(m, p)
	return checks
}

// admissionChecksWithAudit evaluates the named checks once and retains the
// same gate evidence used to rank admitted items and populate audit rows.
func admissionChecksWithAudit(m PrefilterMeasurement, p Profile) ([]Check, prefilterGateAudit) {
	margin, audit := minNetMarginCheckWithAudit(m, p)
	return []Check{
		BlacklistCheck(m.ID, p),
		MembersCheck(m.Members, p),
		margin,
	}, audit
}

// ApplyProfile re-runs the evaluator's Personal-preference check on an
// Evaluation scored under another profile -- normally the global one, for a
// shared Market Snapshot -- and returns the result as though Evaluate had run
// under p. Nothing but the min_profit check reads a Personal preference
// (quote selection, sizing and every other check are profile-independent),
// so that one check is replaced in place, at its own position, and the
// rejection reason, selected Quote and its numbers are exactly Evaluate's.
//
// Admission checks are not repeated here: an item is only evaluated for an
// Account after AdmitPrefilter has admitted it under the same profile.
// ev is not modified.
//
// Under the feasible-alternatives experiment the Evaluation keeps every
// priced plan, and p's floor filters them: selection reruns over those
// plans (reselect), so Best can move to another retained alternative, and
// nothing is fitted again.
func ApplyProfile(ev Evaluation, p Profile) Evaluation {
	if ev.Best == nil {
		return ev
	}
	if ev.Alternatives != nil {
		return reselect(ev, p)
	}
	checks := make([]Check, len(ev.Checks))
	copy(checks, ev.Checks)
	for i, c := range checks {
		if c.Name == CheckMinProfit {
			checks[i] = MinProfitCheck(*ev.Best, ev.Item.Limit, p)
		}
	}
	ev.Checks = checks
	return ev
}

// ApplyPersonalProfile is ev as one Account's Personal preferences see it:
// ApplyProfile's min_profit re-check, with the item's admission checks in
// front of the evaluator's, in the order the Prefilter applies them before it
// ever evaluates an item -- blacklist, limit, members, then the margin gate. The
// margin gate is reported twice: first at the global profile's zero floor as
// CheckPrefilter, the fixed volume and edge-flow gates no preference
// relaxes, so an item outside the Prefilter says so; then at the Account's
// own floor as CheckMinNetMargin. Rejected names the first failure. ev is not
// modified.
//
// It exists for a single-item read (an on-demand Quote), which has no
// Prefilter pass to have applied the admission checks already.
func ApplyPersonalProfile(ev Evaluation, m PrefilterMeasurement, p Profile) Evaluation {
	applied := ApplyProfile(ev, p)
	admission := AdmissionChecks(m, p)
	fixed := MinNetMarginCheck(m, GlobalAdmissionProfile())
	fixed.Name = CheckPrefilter
	checks := make([]Check, 0, len(admission)+2+len(applied.Checks))
	checks = append(checks, admission[0], LimitCheck(ev.Item.Limit), admission[1])
	checks = append(checks, fixed, admission[2])
	applied.Checks = append(checks, applied.Checks...)
	return applied
}
