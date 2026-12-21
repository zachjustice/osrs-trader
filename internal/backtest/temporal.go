package backtest

import (
	"context"
	"fmt"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"slices"
	"sort"
)

// Temporal analysis of a paired comparison.
//
// Model selection must not benefit from future labels, and the hundreds of
// related Quotes one period produces are not hundreds of independent
// trials. A Manifest's Temporal declaration splits the clock into
// contiguous, ordered blocks, each with a role: train (or calibration),
// development, then held-out. A train block may precede a development
// block and a development block a held-out one, never the reverse, so the
// first non-train block is the validation boundary. An arm states the
// blocks its parameters were fitted or tuned on (ManifestArm.FitBlocks);
// only train blocks are allowed, so no fitted parameter reads a label past
// the boundary.
//
// A decision's outcome label is everything that resolves its Offers: the
// buy window, the sell window, and under manual revisits the lag before a
// deadline's cancellation and each collection, through the sell's
// Departure (labelSpanSeconds). The embargo is at least the widest arm's
// label span -- it defaults to it, and a narrower declaration is refused --
// and applies at the end of every block: a decision within the embargo of
// its block's end is excluded and reported, so every counted decision's
// label resolves inside its own block and none crosses into the next.
// Price history before a block is still read, as lookback and admission
// history, because it was legitimately available at each decision.
//
// Each block with counted decisions is replayed as its own paired
// comparison, both arms from the declared initial Personal context
// (StateReset) and accounted to the block's end. That makes blocks the
// paired, exchangeable units of resampling: every resource-dependent path
// inside a block -- reservations, Slots, Buy limits, Holdings -- is a
// replay, never a reshuffle of completed trades, and a block is longer
// than any execution window that overlaps it.
//
// Each role's blocks are pooled by summing each arm's totals and taking
// paired absolute differences of those aggregates, the rate from each
// arm's pooled sold profit over its pooled occupied Slot-hours. The
// sampling interval is a paired block bootstrap: whole blocks, both arms
// together, drawn with replacement from the manifest's seed. A role with
// fewer than MinResampleBlocks blocks with counted decisions reports
// insufficient evidence instead of an interval. Beside it, the item whose
// sold profit moved the paired difference most is removed and every block
// of the role replayed again without it (item concentration sensitivity);
// a shock common to every item in a period stays inside one block draw.
// Censoring bounds, this sampling uncertainty and the stress scenarios'
// sensitivity are reported apart and never combined.

// BlockRole is what a temporal block is for.
type BlockRole string

const (
	// BlockTrain is a train or calibration block: where an arm's parameters
	// may be fitted or tuned.
	BlockTrain BlockRole = "train"
	// BlockDevelopment is a development block: where arms are compared to
	// choose between them.
	BlockDevelopment BlockRole = "development"
	// BlockHeldOut is a held-out block: untouched validation after every
	// choice is made.
	BlockHeldOut BlockRole = "held-out"
)

// rank orders the roles in time; zero is not a role.
func (r BlockRole) rank() int {
	switch r {
	case BlockTrain:
		return 1
	case BlockDevelopment:
		return 2
	case BlockHeldOut:
		return 3
	}
	return 0
}

// StateProtocol is how a block's replay starts.
type StateProtocol string

// StateReset starts every block from the declared initial Personal context.
// It is the only protocol implemented: a carry or warm-up protocol would
// make each block depend on the previous block's resources, so blocks
// could no longer be drawn independently.
const StateReset StateProtocol = "reset"

// StateResetNote describes the reset protocol in the report.
const StateResetNote = "every block is replayed from the declared initial Personal context at its first counted decision " +
	"and accounted to its own end: no gold, Offer, Holding or Buy-limit use carries in from an earlier block, " +
	"while price history before the block is read as lookback and admission history"

// MinResampleBlocks is the fewest blocks with counted decisions a role's
// interval is drawn from. With fewer, a block bootstrap has too few
// distinct resamples to be an interval, so the role reports insufficient
// evidence instead.
const MinResampleBlocks = 8

// Resampling defaults, recorded in the pinned manifest.
const (
	DefaultResampleIterations = 2000
	DefaultResampleConfidence = 0.9
	maxResampleIterations     = 100_000
)

// ResampleMethod states how a sampling interval is drawn.
const ResampleMethod = "paired block bootstrap: each resample draws as many whole blocks as the role has, with replacement, " +
	"both arms' replays of a block together; the sold profit difference is of the drawn blocks' summed totals and the rate " +
	"difference between each arm's summed sold profit over its summed occupied Slot-hours; individual Flips are never drawn"

// SeparationNote states what the temporal report keeps apart.
const SeparationNote = "censoring bounds, sampling uncertainty and scenario sensitivity are separate: the interval resamples " +
	"blocks of the declared Personal context as recorded and does not widen for bounded or unknown outcomes, which are " +
	"counted under censoring, and the stress scenarios are reported only in the whole-period comparison"

// ConcentrationNote states what the item concentration sensitivity is.
const ConcentrationNote = "the item whose sold profit moved the pooled difference most, by absolute variant-minus-control " +
	"contribution, removed from both arms and every block of the role replayed without it; a shock common to every item " +
	"in a period stays inside one block draw"

// TemporalDeclaration declares a comparison's temporal blocks.
type TemporalDeclaration struct {
	// Blocks are contiguous [start_ts, end_ts) spans, ascending, not
	// overlapping, ending by the clock's cutoff, in role order train,
	// development, held-out.
	Blocks []TemporalBlock `json:"blocks"`
	// EmbargoSeconds is excluded at the end of every block. Zero takes the
	// widest arm's label span; a declaration narrower than it is refused.
	// The pinned manifest records the embargo used.
	EmbargoSeconds int64         `json:"embargo_seconds,omitempty"`
	StateProtocol  StateProtocol `json:"state_protocol"`
	// Resample's zero fields take the defaults, which the pinned manifest
	// records.
	Resample ResampleDeclaration `json:"resample"`
}

// TemporalBlock is one declared block.
type TemporalBlock struct {
	Name    string    `json:"name"`
	Role    BlockRole `json:"role"`
	StartTS int64     `json:"start_ts"`
	EndTS   int64     `json:"end_ts"`
}

// ResampleDeclaration is the block bootstrap's size and confidence level.
type ResampleDeclaration struct {
	Iterations int     `json:"iterations,omitempty"`
	Confidence float64 `json:"confidence,omitempty"`
}

// TemporalComparison is the temporal analysis of a comparison.
type TemporalComparison struct {
	StateProtocol StateProtocol `json:"state_protocol"`
	ProtocolNote  string        `json:"protocol_note"`
	// LabelSpans are each arm's widest outcome-label span; EmbargoSeconds
	// is at least the widest of them.
	LabelSpans     []ArmLabelSpan   `json:"label_spans"`
	EmbargoSeconds int64            `json:"embargo_seconds"`
	MinBlocks      int              `json:"min_blocks"`
	Method         string           `json:"method"`
	Separation     string           `json:"separation"`
	Replays        []TemporalReplay `json:"replays"`
}

// ArmLabelSpan is one arm's widest outcome-label span and what makes it up.
type ArmLabelSpan struct {
	Arm                string `json:"arm"`
	Seconds            int64  `json:"seconds"`
	BuyWindowSeconds   int64  `json:"buy_window_seconds"`
	SellWindowSeconds  int64  `json:"sell_window_seconds"`
	RevisitLagsSeconds int64  `json:"revisit_lags_seconds"`
}

// TemporalReplay is the temporal analysis on one replay.
type TemporalReplay struct {
	Replay    ReplayKind        `json:"replay"`
	Role      string            `json:"role"`
	Blocks    []BlockComparison `json:"blocks"`
	Summaries []RoleSummary     `json:"summaries"`
}

// BlockComparison is the pair replayed on one block. Decisions are the
// clock's decisions the block counts and Embargoed those excluded because
// their labels would cross its end. A block with no counted decision has
// no replay, and its arms and difference are null.
type BlockComparison struct {
	Name       string            `json:"name"`
	Role       BlockRole         `json:"role"`
	StartTS    int64             `json:"start_ts"`
	EndTS      int64             `json:"end_ts"`
	Decisions  []int64           `json:"decisions"`
	Embargoed  []int64           `json:"embargoed"`
	Control    *ArmOutcome       `json:"control"`
	Variant    *ArmOutcome       `json:"variant"`
	Difference *PairedDifference `json:"difference"`
}

// RoleSummary pools one role's blocks.
type RoleSummary struct {
	Role BlockRole `json:"role"`
	// Blocks names the blocks pooled: the role's blocks with counted
	// decisions.
	Blocks        []string                 `json:"blocks"`
	Control       PooledTotals             `json:"control"`
	Variant       PooledTotals             `json:"variant"`
	Difference    PooledDifference         `json:"difference"`
	Sampling      SamplingUncertainty      `json:"sampling"`
	Concentration ConcentrationSensitivity `json:"concentration"`
	Censoring     CensoringSummary         `json:"censoring"`
}

// PooledTotals are one arm's totals summed over a role's blocks. The rate
// is the summed sold profit over the summed occupied Slot-hours, null when
// none were occupied; the valuation-inclusive profit is null while any
// block's is.
type PooledTotals struct {
	SoldProfitGP               float64  `json:"sold_profit_gp"`
	ValuationInclusiveProfitGP *float64 `json:"valuation_inclusive_profit_gp"`
	OccupiedSlotHours          float64  `json:"occupied_slot_hours"`
	CapitalGPHours             float64  `json:"capital_gp_hours"`
	RealizedGPPerSlotHour      *float64 `json:"realized_gp_per_slot_hour"`
}

// PooledDifference is variant minus control of two arms' pooled totals.
type PooledDifference struct {
	SoldProfitGP               float64  `json:"sold_profit_gp"`
	ValuationInclusiveProfitGP *float64 `json:"valuation_inclusive_profit_gp"`
	OccupiedSlotHours          float64  `json:"occupied_slot_hours"`
	CapitalGPHours             float64  `json:"capital_gp_hours"`
	RealizedGPPerSlotHour      *float64 `json:"realized_gp_per_slot_hour"`
}

// SamplingUncertainty is a role's block-bootstrap interval, or why it has
// none. When Insufficient is set both intervals are null. A resample in
// which an arm occupied no Slot has no rate; when more of them than the
// interval's tail allows are unavailable the rate interval is null and
// RateUnavailable says why.
type SamplingUncertainty struct {
	Blocks                int       `json:"blocks"`
	Iterations            int       `json:"iterations"`
	Confidence            float64   `json:"confidence"`
	Seed                  int64     `json:"seed"`
	Insufficient          string    `json:"insufficient,omitempty"`
	SoldProfitGP          *Interval `json:"sold_profit_gp"`
	RealizedGPPerSlotHour *Interval `json:"realized_gp_per_slot_hour"`
	UnavailableResamples  int       `json:"unavailable_resamples"`
	RateUnavailable       string    `json:"rate_unavailable,omitempty"`
}

// Interval is a percentile interval of resampled differences.
type Interval struct {
	Lower float64 `json:"lower"`
	Upper float64 `json:"upper"`
}

// ConcentrationSensitivity is a role's item concentration sensitivity
// (ConcentrationNote). It is unavailable when no item's sold profit
// differed between the arms in the role's blocks.
type ConcentrationSensitivity struct {
	Note        string `json:"note"`
	Unavailable string `json:"unavailable,omitempty"`
	TopItemID   int64  `json:"top_item_id,omitempty"`
	TopItemName string `json:"top_item_name,omitempty"`
	// ContributionGP is the variant's sold profit on the item less the
	// control's, over the role's blocks; Share is its absolute value over
	// the sum of every item's absolute contribution.
	ContributionGP float64           `json:"contribution_gp"`
	Share          float64           `json:"share"`
	Without        *PooledDifference `json:"without"`
}

// CensoringSummary counts, per arm over a role's blocks, the outcomes that
// are bounds rather than measurements.
type CensoringSummary struct {
	Control ArmCensoring `json:"control"`
	Variant ArmCensoring `json:"variant"`
}

// ArmCensoring is one arm's censoring over a role's blocks: blocks whose
// evidence is bounded, selected Offers with bounded or unknown outcomes,
// Offers still in a Slot at a block's end and owned units with no mark.
type ArmCensoring struct {
	BoundedBlocks    int `json:"bounded_blocks"`
	BoundedOutcomes  int `json:"bounded_outcomes"`
	UnknownOutcomes  int `json:"unknown_outcomes"`
	UndepartedOffers int `json:"undeparted_offers"`
	UnvaluedUnits    int `json:"unvalued_units"`
}

// validateTemporal checks the temporal declaration's own shape and each
// arm's fit blocks. Whether each block is longer than the embargo depends
// on the arms' windows and is resolveTemporal's question.
func (m Manifest) validateTemporal() error {
	t := m.Temporal
	if t == nil {
		for _, a := range []ManifestArm{m.Control, m.Variant} {
			if len(a.FitBlocks) > 0 {
				return fmt.Errorf("manifest: the %s arm names fit_blocks but the manifest declares no temporal blocks", a.Name)
			}
		}
		return nil
	}
	if len(t.Blocks) == 0 {
		return fmt.Errorf("manifest: temporal blocks must name at least one block")
	}
	if t.StateProtocol != StateReset {
		return fmt.Errorf("manifest: temporal state_protocol must be %q, got %q; carry and warm-up protocols are not implemented, because they would make each block depend on the one before",
			StateReset, t.StateProtocol)
	}
	if t.EmbargoSeconds < 0 {
		return fmt.Errorf("manifest: temporal embargo_seconds must not be negative, got %d", t.EmbargoSeconds)
	}
	if r := t.Resample; r.Iterations < 0 || r.Iterations > maxResampleIterations {
		return fmt.Errorf("manifest: temporal resample iterations must be 1 to %d, or omitted for %d; got %d",
			maxResampleIterations, DefaultResampleIterations, r.Iterations)
	}
	if c := t.Resample.Confidence; c < 0 || c >= 1 {
		return fmt.Errorf("manifest: temporal resample confidence must be in (0, 1), or omitted for %g; got %g", DefaultResampleConfidence, c)
	}
	byName := map[string]TemporalBlock{}
	for i, b := range t.Blocks {
		switch {
		case b.Name == "":
			return fmt.Errorf("manifest: temporal block %d needs a name", i+1)
		case byName[b.Name].Name != "":
			return fmt.Errorf("manifest: temporal block %q is declared twice", b.Name)
		case b.Role.rank() == 0:
			return fmt.Errorf("manifest: temporal block %q: role must be %q, %q or %q, got %q",
				b.Name, BlockTrain, BlockDevelopment, BlockHeldOut, b.Role)
		case b.EndTS <= b.StartTS:
			return fmt.Errorf("manifest: temporal block %q must end after it starts, got %d..%d", b.Name, b.StartTS, b.EndTS)
		}
		if i > 0 {
			prev := t.Blocks[i-1]
			if b.StartTS < prev.EndTS {
				return fmt.Errorf("manifest: temporal block %q starts at %d, before block %q ends at %d; blocks must be ascending and must not overlap",
					b.Name, b.StartTS, prev.Name, prev.EndTS)
			}
			if b.Role.rank() < prev.Role.rank() {
				return fmt.Errorf("manifest: temporal block %q (%s) follows block %q (%s); blocks must run train, then development, then held-out, so no block is validated before one it could have been fitted on",
					b.Name, b.Role, prev.Name, prev.Role)
			}
		}
		byName[b.Name] = b
	}
	boundary, _ := t.validationBoundary()
	for _, a := range []ManifestArm{m.Control, m.Variant} {
		seen := map[string]bool{}
		for _, name := range a.FitBlocks {
			b, ok := byName[name]
			switch {
			case !ok:
				return fmt.Errorf("manifest: the %s arm fits on block %q, which is not declared", a.Name, name)
			case seen[name]:
				return fmt.Errorf("manifest: the %s arm names fit block %q twice", a.Name, name)
			case b.Role != BlockTrain:
				// A block that is not a train block is at or after the
				// validation boundary, so there is one.
				return fmt.Errorf("manifest: the %s arm fits on %s block %q, whose labels lie past the validation boundary at %d; an arm may fit only on train blocks",
					a.Name, b.Role, name, boundary)
			}
			seen[name] = true
		}
	}
	return nil
}

// validationBoundary is the start of the first block that is not a train
// block.
func (t TemporalDeclaration) validationBoundary() (int64, bool) {
	for _, b := range t.Blocks {
		if b.Role != BlockTrain {
			return b.StartTS, true
		}
	}
	return 0, false
}

// labelSpanSeconds bounds how long after a decision its Offers' outcome
// can still be resolving: the buy window and the sell window, and under
// manual revisits the lags around them. A buy is cancelled at the first
// revisit at or after its deadline -- less than one interval later, or the
// offset when the first revisit comes after the deadline -- and collected
// one interval after that; its sell is placed then, cancelled less than an
// interval after its own deadline and collected one interval later, at
// its Departure.
func labelSpanSeconds(arm string, p Profile, e ManifestExecution) ArmLabelSpan {
	s := ArmLabelSpan{Arm: arm, BuyWindowSeconds: int64(p.BuyWindowHours * 3600), SellWindowSeconds: int64(p.SellWindowHours * 3600)}
	if r := e.Revisit; r.Policy == RevisitManual {
		s.RevisitLagsSeconds = max(r.EverySeconds, r.OffsetSeconds) + 3*r.EverySeconds
	}
	s.Seconds = s.BuyWindowSeconds + s.SellWindowSeconds + s.RevisitLagsSeconds
	return s
}

// resolvedBlock is a declared block with the clock's decisions assigned.
type resolvedBlock struct {
	TemporalBlock
	decisions, embargoed []int64
}

// checkTemporalTerms refuses the declarations that only the resolved arm
// terms can judge: an arm may override the manifest's execution and clock,
// so a liquidation or cutoff on the manifest alone says nothing about what
// each block replay runs under. The arms are already known to agree.
func checkTemporalTerms(t TemporalDeclaration, terms armTerms) error {
	if terms.execution.Liquidation != nil {
		return fmt.Errorf("manifest: temporal blocks cannot be combined with a liquidation, which is one instant on the whole-period clock while each block accounts to its own end")
	}
	for _, b := range t.Blocks {
		if b.EndTS > terms.cutoff {
			return fmt.Errorf("manifest: temporal block %q ends at %d, after the accounting cutoff %d; no label may be read past the cutoff",
				b.Name, b.EndTS, terms.cutoff)
		}
	}
	return nil
}

// resolveTemporal fixes the embargo from the arms' label spans and assigns
// the clock's decisions to blocks, refusing a declared embargo narrower
// than the widest label span and a block no longer than the embargo.
func resolveTemporal(t TemporalDeclaration, spans []ArmLabelSpan, decisions []int64) (TemporalDeclaration, []resolvedBlock, error) {
	widest := spans[0]
	for _, s := range spans[1:] {
		if s.Seconds > widest.Seconds {
			widest = s
		}
	}
	if t.EmbargoSeconds != 0 && t.EmbargoSeconds < widest.Seconds {
		return t, nil, fmt.Errorf("temporal: embargo_seconds %d is narrower than the widest outcome-label span, %ds for arm %s (buy window %ds + sell window %ds + revisit lags %ds); a label would cross into the next block",
			t.EmbargoSeconds, widest.Seconds, widest.Arm, widest.BuyWindowSeconds, widest.SellWindowSeconds, widest.RevisitLagsSeconds)
	}
	if t.EmbargoSeconds == 0 {
		t.EmbargoSeconds = widest.Seconds
	}
	if t.Resample.Iterations == 0 {
		t.Resample.Iterations = DefaultResampleIterations
	}
	if t.Resample.Confidence == 0 {
		t.Resample.Confidence = DefaultResampleConfidence
	}
	blocks := make([]resolvedBlock, len(t.Blocks))
	for i, b := range t.Blocks {
		if b.EndTS-b.StartTS <= t.EmbargoSeconds {
			return t, nil, fmt.Errorf("temporal: block %q spans %ds, no longer than the %ds embargo, so no decision's label could resolve inside it",
				b.Name, b.EndTS-b.StartTS, t.EmbargoSeconds)
		}
		rb := resolvedBlock{TemporalBlock: b, decisions: []int64{}, embargoed: []int64{}}
		for _, d := range decisions {
			switch {
			case d < b.StartTS || d >= b.EndTS:
			case d+t.EmbargoSeconds <= b.EndTS:
				rb.decisions = append(rb.decisions, d)
			default:
				rb.embargoed = append(rb.embargoed, d)
			}
		}
		blocks[i] = rb
	}
	return t, blocks, nil
}

// blockRun is one block's pair as replayed.
type blockRun struct {
	block   resolvedBlock
	results [2]*Result
}

// compareTemporal replays the pair on every block of one replay with
// counted decisions, pools each validation role and draws its interval.
func compareTemporal(ctx context.Context, m Manifest, t TemporalDeclaration, blocks []resolvedBlock,
	arms []compareArm, terms [2]armTerms, kind ReplayKind, replays *armReplays) (TemporalReplay, error) {
	out := TemporalReplay{Replay: kind, Role: kind.Role(), Blocks: []BlockComparison{}, Summaries: []RoleSummary{}}
	runBlock := func(b resolvedBlock, exclude int64) ([2]*Result, error) {
		var results [2]*Result
		for i, a := range arms {
			bt := terms[i]
			bt.decisions, bt.cutoff = b.decisions, b.EndTS
			phase := "block"
			if exclude != 0 {
				phase = "exclusion"
			}
			unit := checkpointUnit{Replay: kind, Phase: phase, Name: b.Name, Arm: compareArmRole(i), Exclude: exclude}
			block := &replayBlock{StartTS: b.StartTS, EndTS: b.EndTS, EmbargoSeconds: t.EmbargoSeconds, StateProtocol: t.StateProtocol}
			res, err := replays.run(ctx, unit, a, bt, false, block)
			if err != nil {
				return results, fmt.Errorf("temporal block %s: %w", b.Name, err)
			}
			results[i] = res
		}
		if exclude != 0 {
			return results, nil
		}
		ct, vt := terms[0], terms[1]
		ct.decisions, ct.cutoff, vt.decisions, vt.cutoff = b.decisions, b.EndTS, b.decisions, b.EndTS
		if err := m.checkPair(resultTerms(results[0], ct.execution), resultTerms(results[1], vt.execution)); err != nil {
			return results, err
		}
		if c, v := *results[0].UniverseSHA256, *results[1].UniverseSHA256; c != v && m.Treatment != TreatmentAdmission {
			return results, &IncompatibleError{Control: m.Control.Name, Variant: m.Variant.Name, Mismatches: []Mismatch{{
				Kind: MismatchAdmission,
				Detail: fmt.Sprintf("on %s in temporal block %s, %s admitted universe %s and %s admitted %s; different admissions are compared only when the declared treatment is %s",
					kind, b.Name, m.Control.Name, c, m.Variant.Name, v, TreatmentAdmission),
			}}}
		}
		return results, nil
	}

	byRole := map[BlockRole][]blockRun{}
	for _, b := range blocks {
		bc := BlockComparison{Name: b.Name, Role: b.Role, StartTS: b.StartTS, EndTS: b.EndTS,
			Decisions: b.decisions, Embargoed: b.embargoed}
		if len(b.decisions) > 0 {
			results, err := runBlock(b, 0)
			if err != nil {
				return out, err
			}
			c, v := armOutcome(arms[0].arm.Name, results[0]), armOutcome(arms[1].arm.Name, results[1])
			d := pairedDifference(c.Economics, v.Economics)
			bc.Control, bc.Variant, bc.Difference = &c, &v, &d
			byRole[b.Role] = append(byRole[b.Role], blockRun{block: b, results: results})
		}
		out.Blocks = append(out.Blocks, bc)
	}

	for _, role := range []BlockRole{BlockDevelopment, BlockHeldOut} {
		declared := false
		for _, b := range blocks {
			declared = declared || b.Role == role
		}
		if !declared {
			continue
		}
		runs := byRole[role]
		s := RoleSummary{Role: role, Blocks: []string{}}
		pairs := make([]blockPair, len(runs))
		for i, r := range runs {
			s.Blocks = append(s.Blocks, r.block.Name)
			pairs[i] = blockPair{control: r.results[0].Economics, variant: r.results[1].Economics}
			s.Censoring.Control.add(r.results[0])
			s.Censoring.Variant.add(r.results[1])
		}
		s.Control, s.Variant = poolEconomics(pairs, 0), poolEconomics(pairs, 1)
		s.Difference = pooledDifference(s.Control, s.Variant)
		s.Sampling = blockBootstrap(pairs, m.Seed, string(kind)+"/"+string(role), t.Resample)

		s.Concentration = ConcentrationSensitivity{Note: ConcentrationNote}
		top, ok := topContribution(runs)
		if !ok {
			s.Concentration.Unavailable = "no item's sold profit differed between the arms in these blocks"
		} else {
			s.Concentration.TopItemID, s.Concentration.TopItemName = top.itemID, top.name
			s.Concentration.ContributionGP, s.Concentration.Share = top.contribution, top.share
			without := make([]blockPair, len(runs))
			for i, r := range runs {
				results, err := runBlock(r.block, top.itemID)
				if err != nil {
					return out, err
				}
				without[i] = blockPair{control: results[0].Economics, variant: results[1].Economics}
			}
			d := pooledDifference(poolEconomics(without, 0), poolEconomics(without, 1))
			s.Concentration.Without = &d
		}
		out.Summaries = append(out.Summaries, s)
	}
	return out, nil
}

func armOutcome(name string, res *Result) ArmOutcome {
	return ArmOutcome{Name: name, AdmissionSHA256: *res.UniverseSHA256, UniverseSize: res.UniverseSize,
		Outcomes: res.Outcomes, Economics: res.Economics}
}

func (c *ArmCensoring) add(res *Result) {
	e := res.Economics
	if e.Evidence == EvidenceBounded {
		c.BoundedBlocks++
	}
	if o := res.Outcomes; o != nil {
		c.BoundedOutcomes += o.Bounded
		c.UnknownOutcomes += o.Unknown
	}
	c.UndepartedOffers += e.UndepartedOffers
	c.UnvaluedUnits += e.Terminal.UnvaluedUnits
}

// blockPair is one block's two Economics, control then variant.
type blockPair struct{ control, variant Economics }

func (p blockPair) arm(i int) Economics {
	if i == 0 {
		return p.control
	}
	return p.variant
}

// poolEconomics sums arm i's totals over blocks; the rate is recomputed
// from the sums.
func poolEconomics(pairs []blockPair, i int) PooledTotals {
	var t PooledTotals
	inclusive, known := 0.0, true
	for _, p := range pairs {
		e := p.arm(i)
		t.SoldProfitGP += e.SoldProfitGP
		t.OccupiedSlotHours += e.OccupiedSlotHours
		t.CapitalGPHours += e.CapitalGPHours
		if e.ValuationInclusiveProfitGP == nil {
			known = false
		} else {
			inclusive += *e.ValuationInclusiveProfitGP
		}
	}
	if known {
		t.ValuationInclusiveProfitGP = &inclusive
	}
	t.RealizedGPPerSlotHour = ratePerSlotHour(t.SoldProfitGP, t.OccupiedSlotHours)
	return t
}

func pooledDifference(c, v PooledTotals) PooledDifference {
	d := PooledDifference{
		SoldProfitGP:      v.SoldProfitGP - c.SoldProfitGP,
		OccupiedSlotHours: v.OccupiedSlotHours - c.OccupiedSlotHours,
		CapitalGPHours:    v.CapitalGPHours - c.CapitalGPHours,
	}
	if c.ValuationInclusiveProfitGP != nil && v.ValuationInclusiveProfitGP != nil {
		diff := *v.ValuationInclusiveProfitGP - *c.ValuationInclusiveProfitGP
		d.ValuationInclusiveProfitGP = &diff
	}
	if c.RealizedGPPerSlotHour != nil && v.RealizedGPPerSlotHour != nil {
		diff := *v.RealizedGPPerSlotHour - *c.RealizedGPPerSlotHour
		d.RealizedGPPerSlotHour = &diff
	}
	return d
}

// blockBootstrap draws the paired block bootstrap (ResampleMethod). The
// generator is PCG seeded from the manifest's seed and a stream named for
// the replay and role, and an index is its output modulo the block count,
// so a seed reproduces the same interval on any build.
func blockBootstrap(pairs []blockPair, seed int64, stream string, r ResampleDeclaration) SamplingUncertainty {
	s := SamplingUncertainty{Blocks: len(pairs), Iterations: r.Iterations, Confidence: r.Confidence, Seed: seed}
	n := len(pairs)
	if n < MinResampleBlocks {
		s.Insufficient = fmt.Sprintf("%d blocks with counted decisions; a dependence-aware interval needs at least %d paired blocks",
			n, MinResampleBlocks)
		return s
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(stream))
	rng := rand.New(rand.NewPCG(uint64(seed), h.Sum64()))
	profits := make([]float64, 0, r.Iterations)
	rates := make([]float64, 0, r.Iterations)
	for range r.Iterations {
		var cs, co, vs, vo float64
		for range n {
			p := pairs[rng.Uint64()%uint64(n)]
			cs, co = cs+p.control.SoldProfitGP, co+p.control.OccupiedSlotHours
			vs, vo = vs+p.variant.SoldProfitGP, vo+p.variant.OccupiedSlotHours
		}
		profits = append(profits, vs-cs)
		if co > 0 && vo > 0 {
			rates = append(rates, vs/vo-cs/co)
		}
	}
	alpha := 1 - r.Confidence
	s.SoldProfitGP = percentileInterval(profits, alpha)
	s.UnavailableResamples = r.Iterations - len(rates)
	if tail := int(math.Floor(alpha / 2 * float64(r.Iterations))); s.UnavailableResamples > tail {
		s.RateUnavailable = fmt.Sprintf("%d of %d resamples drew no occupied Slot-hours for an arm, more than the interval's %d-resample tail",
			s.UnavailableResamples, r.Iterations, tail)
	} else {
		s.RealizedGPPerSlotHour = percentileInterval(rates, alpha)
	}
	return s
}

// percentileInterval is the nearest-rank interval holding 1-alpha of vals.
func percentileInterval(vals []float64, alpha float64) *Interval {
	if len(vals) == 0 {
		return nil
	}
	sorted := slices.Clone(vals)
	sort.Float64s(sorted)
	k := len(sorted)
	lo := int(math.Floor(alpha / 2 * float64(k)))
	hi := int(math.Ceil((1-alpha/2)*float64(k))) - 1
	lo, hi = min(max(lo, 0), k-1), min(max(hi, lo), k-1)
	return &Interval{Lower: sorted[lo], Upper: sorted[hi]}
}

type itemContribution struct {
	itemID       int64
	name         string
	contribution float64
	share        float64
}

// topContribution finds the item whose sold profit moved the role's paired
// difference most: the largest absolute variant-minus-control profit,
// ties going to the lower item ID.
func topContribution(runs []blockRun) (itemContribution, bool) {
	byItem := map[int64]*itemContribution{}
	for _, r := range runs {
		for i, res := range r.results {
			sign := -1.0
			if i == 1 {
				sign = 1
			}
			for _, it := range res.Items {
				c := byItem[it.ItemID]
				if c == nil {
					c = &itemContribution{itemID: it.ItemID, name: it.ItemName}
					byItem[it.ItemID] = c
				}
				c.contribution += sign * it.PnL
			}
		}
	}
	ids := make([]int64, 0, len(byItem))
	for id := range byItem {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	total := 0.0
	for _, id := range ids {
		total += math.Abs(byItem[id].contribution)
	}
	if total == 0 {
		return itemContribution{}, false
	}
	top := *byItem[ids[0]]
	for _, id := range ids[1:] {
		if c := byItem[id]; math.Abs(c.contribution) > math.Abs(top.contribution) {
			top = *c
		}
	}
	top.share = math.Abs(top.contribution) / total
	return top, true
}
