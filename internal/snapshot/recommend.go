package snapshot

import (
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
)

// Live is one Account's request-time context for a Recommendation: the
// Profile built from operator filters and live membership, plus its live
// Portfolio context. None of it is ever stored in a Snapshot; Recommend reads it against
// the Snapshot's immutable Evaluations in place and copies only returned
// picks.
//
// Personal.Gold is the caller's validated spendable gold, already net of
// commitments, and Personal.Slots its validated net-free claim, capped by
// known physical Slot occupancy before this overlay runs. An item held, in
// an Active Offer or skipped never comes back, even when nothing else is
// left.
type Live struct {
	Profile  evaluate.Profile
	Personal evaluate.PersonalContext
}

// Recommend is the personal overlay: the Suggestions one Account's Live
// context draws from this Snapshot, best first. It reads Evaluations in
// place and copies only the returned picks.
//
// forProfile applies the Account's named checks (members, blacklist and
// min_net_margin over the retained measurements, min_profit on each
// Evaluation) without copying; evaluate.AllocatePersonal drops the ineligible items and
// walks the gp/slot-hr ranking jointly: each pick is capped to the gold
// still unspent and the Account's remaining buy limit, and the profit floor
// is re-checked after the cap, the
// capped copy's profit, Slot hours and score are recomputed from its own
// quantity, and the walk stops once Slots or gold run out. So the sum of
// buy price times quantity never exceeds the context's gold and the number
// of picks never exceeds its Slots; zero gold or zero Slots is an empty
// result.
//
// There is no fallback: an empty result is a valid answer. Nothing is
// fetched, refitted or rescored, and the Snapshot is not modified.
//
// Admission, the re-check and the walk read the Snapshot's Evaluations in
// place, and only the picks, at most one per Slot, are copied on the way
// out, rather than all thousand or so admitted Evaluations. Nothing on that
// path writes through an Evaluation: ApplyProfile and CapQuoteToBudget
// return new values.
func (s *Snapshot) Recommend(l Live) []evaluate.Pick {
	picks := evaluate.AllocatePersonal(s.forProfile(l.Profile), l.Profile, l.Personal)
	return copyPicks(picks)
}

// Compare returns up to limit ranked alternatives, each independently affordable.
func (s *Snapshot) Compare(l Live, limit int) []evaluate.Pick {
	picks := evaluate.ComparePersonal(s.forProfile(l.Profile), l.Profile, l.Personal)
	return copyPicks(picks[:min(len(picks), max(limit, 0))])
}

func copyPicks(picks []evaluate.Pick) []evaluate.Pick {
	if picks == nil {
		return []evaluate.Pick{}
	}
	for i, pick := range picks {
		picks[i] = evaluate.Pick{Eval: pick.Eval.Clone(), Quote: pick.Quote.Clone()}
	}
	return picks
}
