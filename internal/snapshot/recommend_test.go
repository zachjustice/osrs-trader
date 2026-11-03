package snapshot

import (
	"reflect"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/preferences"
)

func live(p evaluate.Profile, gold int64, slots int, exclude ...int64) Live {
	l := Live{Profile: p, Personal: evaluate.PersonalContext{Gold: gold, Slots: slots, Skip: map[int64]struct{}{}}}
	for _, id := range exclude {
		l.Personal.Skip[id] = struct{}{}
	}
	return l
}

func pickIDs(picks []evaluate.Pick) []int64 {
	out := make([]int64, len(picks))
	for i, p := range picks {
		out[i] = p.Eval.Item.ID
	}
	return out
}

func spend(picks []evaluate.Pick) int64 {
	var total int64
	for _, p := range picks {
		total += int64(p.Quote.Buy) * int64(p.Quote.Qty)
	}
	return total
}

// priced is evaluation with its buy price moved to buy and its sell price
// kept netUnit above it.
func priced(id int64, buy int, netUnit float64) evaluate.Evaluation {
	ev := evaluation(id, false, netUnit)
	ev.Best.Buy = buy
	ev.Best.Sell = buy + int(netUnit)
	ev.Checks[1] = evaluate.MinProfitCheck(*ev.Best, ev.Item.Limit, evaluate.GlobalAdmissionProfile())
	return ev
}

func TestRecommendAppliesTheAccountsNamedChecks(t *testing.T) {
	snap := New(30, 0, measurements(), evaluations())

	all := snap.Recommend(live(evaluate.GlobalAdmissionProfile(), 1_000_000_000, 8))
	if got := pickIDs(all); len(got) != 4 {
		t.Fatalf("permissive overlay = %v, want every item", got)
	}

	exclusive := personal(t, func(p *preferences.Preferences) {
		p.Members = false
		p.BlacklistIDs = []int64{blacklisted}
		p.MinNetMargin = 0.05
		p.MinProfitPerSlot = 0
	})
	if got := pickIDs(snap.Recommend(live(exclusive, 1_000_000_000, 8))); !reflect.DeepEqual(got, []int64{freeItem}) {
		t.Errorf("members/blacklist/margin overlay = %v, want only the free item", got)
	}

	floor := personal(t, func(p *preferences.Preferences) { p.MinProfitPerSlot = preferences.MaxMinProfitPerSlot })
	if got := snap.Recommend(live(floor, 1_000_000_000, 8)); len(got) != 0 {
		t.Errorf("unreachable profit floor = %v, want nothing", pickIDs(got))
	}
}

func TestRecommendNeverReturnsAnExcludedItem(t *testing.T) {
	snap := New(30, 0, measurements(), evaluations())
	p := evaluate.GlobalAdmissionProfile()

	got := snap.Recommend(live(p, 1_000_000_000, 8, membersItem, freeItem, membersItem))
	for _, id := range pickIDs(got) {
		if id == membersItem || id == freeItem {
			t.Errorf("excluded item %d was suggested: %v", id, pickIDs(got))
		}
	}
	if len(got) != 2 {
		t.Errorf("picks = %v, want the two items nobody excluded", pickIDs(got))
	}

	// Excluding every candidate leaves nothing, and nothing comes back.
	none := snap.Recommend(live(p, 1_000_000_000, 8, freeItem, membersItem, blacklisted, thinMarginItem, 999))
	if none == nil || len(none) != 0 {
		t.Errorf("everything excluded = %#v, want an empty, non-nil result", none)
	}
}

func TestRecommendFitsGoldAndSlotsJointly(t *testing.T) {
	snap := New(30, 0, measurements(), evaluations())
	p := evaluate.GlobalAdmissionProfile()

	unconstrained := snap.Recommend(live(p, 1_000_000_000, 8))
	for _, gold := range []int64{0, 1, 999, 1000, 1001, 250_000, 499_999, 500_000, 1_000_000, 1_999_999, 2_000_000, 1_000_000_000} {
		for slots := 0; slots <= 8; slots++ {
			picks := snap.Recommend(live(p, gold, slots))
			if picks == nil {
				t.Fatalf("gold %d slots %d: nil result, want an empty slice", gold, slots)
			}
			if len(picks) > slots {
				t.Errorf("gold %d slots %d: %d picks", gold, slots, len(picks))
			}
			if total := spend(picks); total > gold {
				t.Errorf("gold %d slots %d: total buy cost %d exceeds the gold", gold, slots, total)
			}
			for _, pick := range picks {
				if pick.Quote.Qty < 1 {
					t.Errorf("gold %d slots %d: item %d sized to %d", gold, slots, pick.Eval.Item.ID, pick.Quote.Qty)
				}
			}
			if gold == 0 || slots == 0 {
				if len(picks) != 0 {
					t.Errorf("gold %d slots %d: %v, want nothing", gold, slots, pickIDs(picks))
				}
			}
		}
	}
	// With gold to spare, fewer Slots is a prefix of the same walk.
	for slots := 0; slots <= 8; slots++ {
		picks := snap.Recommend(live(p, 1_000_000_000, slots))
		want := unconstrained[:min(slots, len(unconstrained))]
		if !reflect.DeepEqual(pickIDs(picks), pickIDs(want)) {
			t.Errorf("slots %d: %v, want the first %d of %v", slots, pickIDs(picks), slots, pickIDs(unconstrained))
		}
	}
}

func TestRecommendZeroOrNegativeSlotCapacityReturnsNoSuggestions(t *testing.T) {
	snap := New(30, 0, measurements(), evaluations())
	for _, slots := range []int{0, -1, -8} {
		got := snap.Recommend(live(evaluate.GlobalAdmissionProfile(), 1_000_000_000, slots))
		if got == nil || len(got) != 0 {
			t.Errorf("%d free Slots yielded %v, want an empty array", slots, pickIDs(got))
		}
	}
}

// TestRecommendRanksAfterCaps: an item whose full order scores best but
// whose price the gold can barely touch is demoted below one the gold can
// fully fund, and its capped copy's numbers are recomputed from the capped
// quantity rather than scaled.
func TestRecommendRanksAfterCaps(t *testing.T) {
	const pricey, cheap int64 = 10, 11
	ms := []evaluate.PrefilterMeasurement{
		measurement(pricey, false, 100_000, 120_000),
		measurement(cheap, false, 1000, 1200),
	}
	evs := []evaluate.Evaluation{priced(pricey, 100_000, 5000), priced(cheap, 1000, 150)}
	snap := New(30, 0, ms, evs)
	p := evaluate.GlobalAdmissionProfile()

	rich := snap.Recommend(live(p, 1_000_000_000, 8))
	if got := pickIDs(rich); !reflect.DeepEqual(got, []int64{pricey, cheap}) {
		t.Fatalf("uncapped ranking = %v, want the pricey item first", got)
	}

	poor := snap.Recommend(live(p, 600_000, 8))
	if got := pickIDs(poor); !reflect.DeepEqual(got, []int64{cheap, pricey}) {
		t.Fatalf("ranking under 600k = %v, want the fully funded item first", got)
	}
	capped := poor[1].Quote
	if capped.Qty != 1 {
		t.Errorf("pricey item after the cheap one = %d units, want what the remaining 100k buys", capped.Qty)
	}
	full := rich[0].Quote
	scaled := full.Score() * float64(capped.Qty) / float64(full.Qty)
	if capped.Score() == scaled {
		t.Errorf("capped score %v equals the proportionally scaled one; want it recomputed", capped.Score())
	}
	if poor[0].Quote.Score() < poor[1].Quote.Score() {
		t.Errorf("picks out of score order after caps: %v then %v", poor[0].Quote.Score(), poor[1].Quote.Score())
	}
}

func TestRecommendLeavesTheSnapshotUnchanged(t *testing.T) {
	snap := New(30, 1_700_000_000_000, measurements(), evaluations())
	before := canonical(snap)
	picks := snap.Recommend(live(evaluate.GlobalAdmissionProfile(), 1_234_567, 3, blacklisted))
	for i := range picks {
		picks[i].Quote.Fill.Captured[0] = -1
		picks[i].Eval.Best.Fill.Captured[0] = -1
		*picks[i].Eval.HalfLifeH = -1
	}
	if after := canonical(snap); after != before {
		t.Fatalf("Recommend changed the Snapshot:\nbefore %s\n after %s", before, after)
	}
}
