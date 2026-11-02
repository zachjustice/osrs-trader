package backtest

import (
	"fmt"
	"sort"
)

// RevisitMode names the execution policy a replay ran under: when the
// operator acts on the Offers the replay placed for them.
type RevisitMode string

const (
	// RevisitZeroDelay acts on every Offer at its own event instant: a buy
	// is collected and its sell placed the moment the buy closes, a deadline
	// cancels by itself, and proceeds and refunds are spendable as they
	// land. It is the replay's historical behaviour, kept as a sensitivity
	// case: no operator watches the GE screen continuously.
	RevisitZeroDelay RevisitMode = "zero-delay"
	// RevisitManual acts only at the declared revisits (RevisitSchedule).
	RevisitManual RevisitMode = "manual"
)

// The actions a manual revisit performs, in the fixed order it performs
// them. A decision stamped at the same instant as a revisit runs after all
// three, so it allocates against what the revisit collected.
const (
	// ActionCollect takes every Offer's collectable gold (sell proceeds, and
	// a terminal buy's refund) into free cash, and every terminal Offer's
	// units with it. A terminal Offer leaves its slot here: its Departure.
	ActionCollect = "collect"
	// ActionCancel aborts every Active Offer whose deadline has been
	// reached. A cancelled Offer is terminal but keeps its slot, its refund
	// and its units until the next revisit's collection.
	ActionCancel = "cancel"
	// ActionPlaceSell places a sell, in the slot just cleared, for every
	// buy this revisit collected that acquired units.
	ActionPlaceSell = "place-sell"
)

// revisitActions is RevisitPolicy.Actions for a manual replay.
var revisitActions = []string{ActionCollect, ActionCancel, ActionPlaceSell}

// RevisitSchedule declares the manual revisits on the controlled clock: the
// first is OffsetSeconds after the clock's first decision, and they repeat
// every EverySeconds through the accounting cutoff. It is an input, never
// fitted from market data -- the Wiki's buckets say nothing about when a
// person comes back to the GE.
type RevisitSchedule struct {
	OffsetSeconds int64
	EverySeconds  int64
}

// RevisitPolicy is the reported execution policy. A zero-delay report
// carries only its mode and the sensitivity label; a manual one also the
// action order and the resolved schedule.
type RevisitPolicy struct {
	Mode RevisitMode `json:"mode"`
	// Sensitivity marks the zero-delay case, so it cannot be read as the
	// baseline manual policy.
	Sensitivity bool             `json:"sensitivity,omitempty"`
	Actions     []string         `json:"actions,omitempty"`
	Schedule    *RevisitResolved `json:"schedule,omitempty"`
}

// RevisitResolved is a manual schedule as the replay ran it.
type RevisitResolved struct {
	OffsetSeconds int64 `json:"offset_seconds"`
	EverySeconds  int64 `json:"every_seconds"`
	Count         int   `json:"count"`
	FirstTS       int64 `json:"first_ts"`
	LastTS        int64 `json:"last_ts"`
}

func zeroDelayPolicy() RevisitPolicy {
	return RevisitPolicy{Mode: RevisitZeroDelay, Sensitivity: true}
}

// resolve returns the revisit timestamps from firstDecision through cutoffTS
// inclusive. Like Schedule.Resolve it never repairs a request: a schedule
// whose first revisit falls after the cutoff would leave every Offer
// uncollected, so it is refused rather than reported as a replay.
func (rs RevisitSchedule) resolve(firstDecision, cutoffTS int64) ([]int64, error) {
	if rs.EverySeconds <= 0 {
		return nil, fmt.Errorf("revisit schedule: every must be greater than zero, got %ds", rs.EverySeconds)
	}
	if rs.OffsetSeconds < 0 {
		return nil, fmt.Errorf("revisit schedule: offset must not be negative, got %ds", rs.OffsetSeconds)
	}
	first := firstDecision + rs.OffsetSeconds
	if first > cutoffTS {
		return nil, fmt.Errorf("revisit schedule: the first revisit %d is after the accounting cutoff %d, so no Offer would ever be collected",
			first, cutoffTS)
	}
	out := make([]int64, 0, (cutoffTS-first)/rs.EverySeconds+1)
	for ts := first; ts <= cutoffTS; ts += rs.EverySeconds {
		out = append(out, ts)
	}
	return out, nil
}

func manualPolicy(rs RevisitSchedule, revisits []int64) RevisitPolicy {
	return RevisitPolicy{
		Mode:    RevisitManual,
		Actions: append([]string(nil), revisitActions...),
		Schedule: &RevisitResolved{
			OffsetSeconds: rs.OffsetSeconds, EverySeconds: rs.EverySeconds,
			Count: len(revisits), FirstTS: revisits[0], LastTS: revisits[len(revisits)-1],
		},
	}
}

// cancelAt is the revisit that cancels an Offer whose deadline is
// deadlineTS: the first revisit at or after it. ok is false when no revisit
// before the boundary reaches it, and the Offer is still active there.
func (r *replayState) cancelAt(deadlineTS int64) (int64, bool) {
	i := sort.Search(len(r.revisits), func(i int) bool { return r.revisits[i] >= deadlineTS })
	if i == len(r.revisits) {
		return 0, false
	}
	return r.revisits[i], true
}
