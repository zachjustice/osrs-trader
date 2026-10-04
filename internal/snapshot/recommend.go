package snapshot

import (
	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
)

// Live is one Account's request-time context for a Recommendation: the
// Profile its Personal preferences describe and the live inputs it sent.
// None of it is ever stored in a Snapshot; Recommend reads it against a
// request-owned copy.
type Live struct {
	Profile evaluate.Profile
	// Exclude is every item id that must not be suggested: the request's
	// skip and holding ids, merged. An excluded item never comes back, even
	// when nothing else is left.
	Exclude map[int64]struct{}
	// Gold is the caller's validated spendable gold, already net of
	// commitments. Slots is its validated net-free claim, capped by known
	// physical Slot occupancy before this overlay runs.
	Gold  int64
	Slots int
	// RecentBuys is units already bought by this Account in the trailing
	// four-hour GE window, keyed by item id. Nil means none are known.
	RecentBuys map[int64]int64
}

// Recommend is the personal overlay: the Suggestions one Account's Live
// context draws from this Snapshot, best first, as request-owned copies.
//
// ForProfile applies the Account's named checks (members, blacklist and
// min_net_margin over the retained measurements, min_profit on each
// Evaluation), the excluded items are dropped, and evaluate.AllocateLive
// walks the gp/slot-hr ranking jointly: each pick is capped to the gold
// still unspent and the Account's remaining buy limit, and the profit floor
// is re-checked after the cap, the
// capped copy's profit, Slot hours and score are recomputed from its own
// quantity, and the walk stops once Slots or gold run out. So the sum of
// buy price times quantity never exceeds l.Gold and the number of picks
// never exceeds l.Slots; zero gold or zero Slots is an empty result.
//
// There is no fallback: an empty result is a valid answer. Nothing is
// fetched, refitted or rescored, and the Snapshot is not modified.
func (s *Snapshot) Recommend(l Live) []evaluate.Pick {
	evaluated := s.ForProfile(l.Profile)
	passed := make([]evaluate.Evaluation, 0, len(evaluated))
	for _, ev := range evaluated {
		if ev.Rejected() != nil {
			continue
		}
		if _, excluded := l.Exclude[ev.Item.ID]; excluded {
			continue
		}
		passed = append(passed, ev)
	}
	// AllocateLive reads nothing from its configuration but the gold it
	// overrides with l.Gold, so an empty one keeps every operator value out
	// of an Account's allocation.
	picks := evaluate.AllocateLive(passed, &config.Config{}, l.Profile, l.Gold, l.Slots, l.RecentBuys)
	if picks == nil {
		picks = []evaluate.Pick{}
	}
	return picks
}
