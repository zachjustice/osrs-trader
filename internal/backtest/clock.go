package backtest

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"

	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
)

// ClockMode names the decision clock a replay ran on.
type ClockMode string

const (
	// ClockLegacyGrid is the compatibility clock: decisions step by the buy
	// window from a data-derived origin, and outcomes are counted through
	// `last decision + buy window + sell window`. Both therefore move with
	// the Horizon, so two legacy reports with different windows were never
	// measured on the same clock.
	ClockLegacyGrid ClockMode = "legacy-grid"
	// ClockSchedule is the controlled clock: the caller states every
	// decision timestamp and the terminal accounting cutoff, and neither
	// depends on the Horizon or the sell window.
	ClockSchedule ClockMode = "schedule"
)

// Clock is the reported identity of the clock a replay ran on. A legacy
// replay reports only its Mode, so it cannot be mistaken for a controlled
// comparison; a controlled replay exports the resolved schedule, which can
// be fed back verbatim as an explicit decision list.
type Clock struct {
	Mode ClockMode `json:"mode"`
	// Decisions are the resolved decision timestamps, ascending.
	Decisions []int64 `json:"decisions,omitempty"`
	// CutoffTS is the terminal accounting cutoff: events stamped at or
	// before it are counted, and nothing stamped after it is read.
	CutoffTS int64 `json:"cutoff_ts,omitempty"`
	// SHA256 identifies Decisions plus CutoffTS (clockSHA256). An explicit
	// list and the start/step/count that generates it hash identically.
	SHA256 string `json:"sha256,omitempty"`
}

func legacyClock() Clock { return Clock{Mode: ClockLegacyGrid} }

// Schedule requests the controlled clock. Exactly one of Decisions and
// Every states the decision times; CutoffTS is always required, and is
// deliberately not derived from a window: a cutoff that moved with the
// sell window would hand the longer arm more time to resolve its Offers.
type Schedule struct {
	// Decisions is an explicit, strictly ascending list of decision
	// timestamps.
	Decisions []int64
	// Every generates Count decisions from StartTS at StepSeconds apart.
	Every *ScheduleEvery
	// CutoffTS is the terminal accounting cutoff. Every decision must
	// precede it.
	CutoffTS int64
	// Revisit, if non-nil, replays the manual revisit policy on this clock;
	// nil is the zero-delay sensitivity case.
	Revisit *RevisitSchedule
	// Liquidation, if non-nil, offers every Holding for sale once, at a
	// declared time; nil leaves Holdings held through the cutoff.
	Liquidation *LiquidationSchedule
}

// ScheduleEvery is the start/step/count form of a Schedule.
type ScheduleEvery struct {
	StartTS     int64
	StepSeconds int64
	Count       int
}

// Resolve validates the schedule's shape and returns its decision
// timestamps. It never repairs a schedule -- sorting, de-duplicating or
// dropping a late decision would silently move an arm's clock -- so every
// malformed shape is a distinct error. Whether the DATA can honour the
// schedule is a separate question, answered by controlledGrid.
func (s Schedule) Resolve() ([]int64, error) {
	if s.Every != nil && len(s.Decisions) > 0 {
		return nil, fmt.Errorf("decision schedule: give either explicit decision timestamps or a start/step/count, not both")
	}
	var decisions []int64
	switch {
	case s.Every != nil:
		e := *s.Every
		if e.StepSeconds <= 0 {
			return nil, fmt.Errorf("decision schedule: step must be greater than zero, got %ds", e.StepSeconds)
		}
		if e.Count <= 0 {
			return nil, fmt.Errorf("decision schedule: count must be greater than zero, got %d", e.Count)
		}
		decisions = make([]int64, e.Count)
		for i := range decisions {
			decisions[i] = e.StartTS + int64(i)*e.StepSeconds
		}
	case len(s.Decisions) > 0:
		decisions = append([]int64(nil), s.Decisions...)
		for i := 1; i < len(decisions); i++ {
			if decisions[i] == decisions[i-1] {
				return nil, fmt.Errorf("decision schedule: decision timestamp %d is duplicated (positions %d and %d)",
					decisions[i], i, i+1)
			}
			if decisions[i] < decisions[i-1] {
				return nil, fmt.Errorf("decision schedule: decision timestamps must be ascending, but %d (position %d) follows %d",
					decisions[i], i+1, decisions[i-1])
			}
		}
	default:
		return nil, fmt.Errorf("decision schedule: no decisions; give explicit decision timestamps or a start/step/count")
	}
	if last := decisions[len(decisions)-1]; last >= s.CutoffTS {
		return nil, fmt.Errorf("decision schedule: decision %d is at or after the accounting cutoff %d; every decision needs time before the cutoff for its Offers to resolve",
			last, s.CutoffTS)
	}
	var revisits []int64
	if s.Revisit != nil {
		var err error
		if revisits, err = s.Revisit.resolve(decisions[0], s.CutoffTS); err != nil {
			return nil, err
		}
	}
	if s.Liquidation != nil {
		if err := s.Liquidation.validate(decisions, s.CutoffTS, revisits); err != nil {
			return nil, err
		}
	}
	return decisions, nil
}

// controlledGrid resolves sched, checks it against what the collected data
// can support and turns it into the replay's grid. firstTS and lastTS
// are the collected data's span; minimumDecision, when non-nil, is a
// universe's own warm-up (historical prefilter admission) on top of the
// evaluator's lookback.
//
// A shortfall is an *InsufficientDataError naming the unmet requirement,
// the same refusal --last-decision-ts gives: never an arm quietly scored
// over fewer decisions or a shorter accounting period than it asked for.
func controlledGrid(sched Schedule, firstTS, lastTS int64, minimumDecision *int64) (decisionGrid, error) {
	decisions, err := sched.Resolve()
	if err != nil {
		return decisionGrid{}, err
	}
	cutoffTS := sched.CutoffTS
	lookbackS := int64(evaluate.LookbackHours * 3600)
	earliest := firstTS + lookbackS
	first := decisions[0]
	if first < earliest {
		return decisionGrid{}, &InsufficientDataError{fmt.Sprintf(
			"Decision %d precedes the available lookback: the data starts at %d and a decision needs %.1fh of history behind it, so the earliest decision is %d; short by %.1fh.",
			first, firstTS, evaluate.LookbackHours, earliest, float64(earliest-first)/3600.0)}
	}
	if minimumDecision != nil && first < *minimumDecision {
		return decisionGrid{}, &InsufficientDataError{fmt.Sprintf(
			"Decision %d precedes the historical admission warm-up: the earliest decision with a complete admission window is %d; short by %.1fh.",
			first, *minimumDecision, float64(*minimumDecision-first)/3600.0)}
	}
	if cutoffTS > lastTS {
		return decisionGrid{}, &InsufficientDataError{fmt.Sprintf(
			"Accounting cutoff %d over-runs the collected data, which ends at %d; short by %.1fh. Outcomes past the data would go uncounted, so pass a cutoff of %d or earlier, or collect more data.",
			cutoffTS, lastTS, float64(cutoffTS-lastTS)/3600.0, lastTS)}
	}
	stepHours := 0.0
	if sched.Every != nil {
		stepHours = float64(sched.Every.StepSeconds) / 3600.0
	}
	revisit := zeroDelayPolicy()
	var revisits []int64
	if sched.Revisit != nil {
		// Resolve has already validated it.
		revisits, _ = sched.Revisit.resolve(first, cutoffTS)
		revisit = manualPolicy(*sched.Revisit, revisits)
	}
	return decisionGrid{
		stepHours:   stepHours,
		revisits:    revisits,
		revisit:     &revisit,
		liquidation: sched.Liquidation,
		CycleStarts: decisions,
		LastStart:   decisions[len(decisions)-1],
		clock: &Clock{
			Mode: ClockSchedule, Decisions: decisions, CutoffTS: cutoffTS,
			SHA256: clockSHA256(decisions, cutoffTS),
		},
	}, nil
}

// clockSHA256 hashes the decision count, each decision, then the cutoff,
// all as big-endian signed 64-bit values, so two arms can prove they ran
// on one clock with a single field.
func clockSHA256(decisions []int64, cutoffTS int64) string {
	h := sha256.New()
	var buf [8]byte
	write := func(v int64) {
		binary.BigEndian.PutUint64(buf[:], uint64(v))
		_, _ = h.Write(buf[:])
	}
	write(int64(len(decisions)))
	for _, d := range decisions {
		write(d)
	}
	write(cutoffTS)
	return hex.EncodeToString(h.Sum(nil))
}
