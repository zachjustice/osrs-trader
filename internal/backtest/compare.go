package backtest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"runtime/debug"
	"slices"
	"sort"
	"strings"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/estimators"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
	"github.com/zachjustice/quality-flipping-algorithm/internal/taxes"
)

// Paired comparison from a pinned manifest.
//
// A comparison is meaningful only when both arms share their clock, data,
// resources and execution assumptions, and someone else can rerun it. A
// Manifest declares two arms -- a control and a variant -- and everything
// they share; Compare refuses the pair unless the two agree on every
// decision timestamp, the accounting cutoff, the initial Personal context
// and the execution assumptions (revisit policy, liquidation, Holding mark
// and replay fill rate), naming each mismatch (IncompatibleError). The arms
// may differ only in the declared Treatment: their experiment, their
// Horizon, or their admission. Admission is compared by its hash after the
// replays run, so two arms that admitted different items are accepted only
// when admission is the treatment, never quietly restricted to the items
// both admitted.
//
// Compare records what the result depends on in the manifest it returns
// (Pins): the code and result-contract versions, the market.db schema and a
// digest of every five-minute row through the cutoff with its history
// extent and collection, the /mapping and Tax rule set, the queue shares
// Evaluate predicts with, each arm's profile and experiment, the resolved
// decision timestamps and every admission hash. Feeding that manifest back
// checks every pin before reporting, so a rerun on other data, mapping or
// code fails rather than answering a different question.
//
// Its output is paired absolute differences, variant minus control, of
// aggregate totals from each arm's Economics: never a mean of per-trade
// ratios, and no percentage. DB Prefilter replay is the primary comparison
// and top-volume the sensitivity control. API replay selects today's
// candidates and runs on no controlled clock or Personal context, so it is
// diagnostic only and cannot be an arm.
//
// The stress harness (Manifest.Stress) reruns the pair against capacity
// stress scenarios: every combination of 0.5M, 2M, 8.5M and 50M gold with
// three and eight Slots, then depleted Buy limits, existing Offers and
// Holdings. They are stress tests, not population weights, so no total
// across scenarios is reported.
//
// A Temporal declaration adds the temporal analysis (temporal.go): the
// pair replayed on each declared train, development and held-out block
// under an embargo, pooled per role, with a paired block bootstrap drawn
// from Seed -- the only random numbers a comparison draws -- and an item
// concentration sensitivity.

// ManifestVersion identifies the manifest's shape and meaning.
const ManifestVersion = 1

// ComparisonVersion identifies the meaning of every field in Comparison.
const ComparisonVersion = 1

// Treatment is what a paired comparison varies between its arms.
type Treatment string

const (
	// TreatmentExperiment: the arms evaluate under different experiments.
	TreatmentExperiment Treatment = "experiment"
	// TreatmentHorizon: the arms price and walk different Horizon tiers.
	TreatmentHorizon Treatment = "horizon"
	// TreatmentAdmission: the arms may admit different items (their top_n).
	TreatmentAdmission Treatment = "admission"
)

// ReplayKind is a replay a comparison runs both arms on.
type ReplayKind string

const (
	ReplayDBPrefilter ReplayKind = "db-prefilter"
	ReplayDBTopVolume ReplayKind = "db-top-volume"
	ReplayAPI         ReplayKind = "api"
)

// Replay roles, reported beside each replay's comparison.
const (
	RolePrimary            = "primary"
	RoleSensitivityControl = "sensitivity-control"
	RoleDiagnosticOnly     = "diagnostic-only"
)

// Role is how much a replay's comparison may be relied on.
func (k ReplayKind) Role() string {
	switch k {
	case ReplayDBPrefilter:
		return RolePrimary
	case ReplayDBTopVolume:
		return RoleSensitivityControl
	}
	return RoleDiagnosticOnly
}

// DifferenceBasis states how every paired difference is computed.
const DifferenceBasis = "variant minus control, each figure an aggregate total over the shared period; " +
	"a rate difference is between each arm's total sold profit over its total occupied Slot-hours, " +
	"never a mean of per-trade ratios, and no percentage is reported"

// StressNote labels the stress scenarios.
const StressNote = "capacity stress scenarios, not population weights: each is compared on its own " +
	"and no total across them is reported"

// Manifest declares one paired comparison. Compare returns it pinned: its
// clock resolved to exact decision timestamps, each arm's profile filled
// in, and Pins recording everything else the result depends on.
type Manifest struct {
	ManifestVersion int `json:"manifest_version"`
	// Seed seeds the temporal analysis's block bootstrap; nothing else in
	// a comparison is random.
	Seed      int64        `json:"seed"`
	Treatment Treatment    `json:"treatment"`
	Replays   []ReplayKind `json:"replays"`
	// TopN is each universe's per-epoch cut, unless an arm states its own.
	TopN      int               `json:"top_n"`
	Clock     ManifestClock     `json:"clock"`
	Execution ManifestExecution `json:"execution"`
	Personal  PersonalContext   `json:"personal_context"`
	// Stress, when set, adds the capacity stress scenarios.
	Stress *StressDeclaration `json:"stress,omitempty"`
	// Temporal, when set, adds the temporal analysis (temporal.go).
	Temporal *TemporalDeclaration `json:"temporal,omitempty"`
	Control  ManifestArm          `json:"control"`
	Variant  ManifestArm          `json:"variant"`
	Pins     *Pins                `json:"pins,omitempty"`
}

// ManifestClock is the controlled clock: exactly one of Decisions and the
// StartTS/StepSeconds/Count generator, plus the cutoff. SHA256, when set,
// pins the resolved schedule (clockSHA256).
type ManifestClock struct {
	Decisions   []int64 `json:"decisions,omitempty"`
	StartTS     *int64  `json:"start_ts,omitempty"`
	StepSeconds int64   `json:"step_seconds,omitempty"`
	Count       int     `json:"count,omitempty"`
	CutoffTS    int64   `json:"cutoff_ts"`
	SHA256      string  `json:"sha256,omitempty"`
}

// ManifestExecution is the execution assumptions both arms replay under.
// ReplayFillRate is the replay's own fill assumption, stated independently
// of the queue shares Evaluate predicts with (Pins.Prediction).
type ManifestExecution struct {
	Revisit        ManifestRevisit      `json:"revisit"`
	Liquidation    *ManifestLiquidation `json:"liquidation,omitempty"`
	HoldingMark    HoldingMark          `json:"holding_mark"`
	ReplayFillRate float64              `json:"replay_fill_rate"`
}

// ManifestRevisit is the revisit policy: zero-delay, or manual with its
// interval and offset from the first decision.
type ManifestRevisit struct {
	Policy        RevisitMode `json:"policy"`
	EverySeconds  int64       `json:"every_seconds,omitempty"`
	OffsetSeconds int64       `json:"offset_seconds,omitempty"`
}

// ManifestLiquidation is a declared liquidation (LiquidationSchedule).
type ManifestLiquidation struct {
	AtTS          int64 `json:"at_ts"`
	WindowSeconds int64 `json:"window_seconds"`
}

// StressDeclaration names the items the depleted-Buy-limit, existing-Offer
// and Holding scenarios act on: at most seven, so the existing-Offer
// scenario leaves a Slot free.
type StressDeclaration struct {
	Items []int64 `json:"items"`
}

// ManifestArm is one arm. Clock, Execution and Personal, when set, replace
// the manifest's for this arm alone; a pair whose arms then disagree is
// refused, so they exist to state each arm in full, not to vary it.
type ManifestArm struct {
	Name           string `json:"name"`
	HorizonMinutes int    `json:"horizon_minutes"`
	// Experiment is the experiment spec (evaluate.ParseExperiment); empty
	// is the shipped control.
	Experiment string `json:"experiment,omitempty"`
	TopN       int    `json:"top_n,omitempty"`
	// FitBlocks names the temporal blocks the arm's parameters were fitted
	// or tuned on; only train blocks are allowed.
	FitBlocks []string           `json:"fit_blocks,omitempty"`
	Clock     *ManifestClock     `json:"clock,omitempty"`
	Execution *ManifestExecution `json:"execution,omitempty"`
	Personal  *PersonalContext   `json:"personal_context,omitempty"`
	// Profile is recorded by Compare and checked when set.
	Profile *Profile `json:"profile,omitempty"`
}

// Profile is what an arm prices under: its tier and windows after any
// experiment pins them, its experiment's identity, and the configured
// strategy knobs evaluation reads.
type Profile struct {
	HorizonMinutes   int                          `json:"horizon_minutes"`
	BuyWindowHours   float64                      `json:"buy_window_hours"`
	SellWindowHours  float64                      `json:"sell_window_hours"`
	Experiment       *evaluate.ExperimentIdentity `json:"experiment"`
	Members          bool                         `json:"members"`
	MinProfitPerSlot int64                        `json:"min_profit_per_slot"`
	MinNetMargin     float64                      `json:"min_net_margin"`
	ShortlistSize    int                          `json:"shortlist_size"`
	BlacklistIDs     []int64                      `json:"blacklist_ids"`
}

// Pins is everything a comparison's result depends on beyond its declared
// inputs. Compare fills every field; any field a manifest already carries
// must match, or the comparison is refused.
type Pins struct {
	CodeVersion string     `json:"code_version,omitempty"`
	Contracts   *Contracts `json:"contracts,omitempty"`
	// SchemaSHA256 identifies market.db's schema; Input every five-minute
	// row through the cutoff, with the history's extent and how many of its
	// five-minute timestamps were collected.
	SchemaSHA256 string                 `json:"schema_sha256,omitempty"`
	Input        *store.Digest          `json:"input,omitempty"`
	Mapping      *MappingIdentity       `json:"mapping,omitempty"`
	TaxRules     *taxes.RuleSet         `json:"tax_rules,omitempty"`
	Prediction   *PredictionAssumptions `json:"prediction,omitempty"`
	Admission    []AdmissionPin         `json:"admission,omitempty"`
}

// Contracts are the result-contract versions a comparison reports under.
type Contracts struct {
	Manifest   int `json:"manifest"`
	Comparison int `json:"comparison"`
	Economics  int `json:"economics"`
}

// MappingIdentity is the /mapping the replays read: its item count and a
// SHA-256 of every item's ID, name, Buy limit and members flag, by ID.
type MappingIdentity struct {
	Items  int    `json:"items"`
	SHA256 string `json:"sha256"`
}

// PredictionAssumptions are the queue shares Evaluate's fill curves assume.
// They are code constants, recorded beside the replay's own fill rate so
// the two cannot be mistaken for one assumption.
type PredictionAssumptions struct {
	BuyQueueShare  float64 `json:"buy_queue_share"`
	SellQueueShare float64 `json:"sell_queue_share"`
}

// AdmissionPin is one arm's admission identity on one replay: its top-N cut
// and the hash of the per-epoch universe it admitted (Result.UniverseSHA256).
type AdmissionPin struct {
	Replay ReplayKind `json:"replay"`
	Arm    string     `json:"arm"`
	TopN   int        `json:"top_n"`
	SHA256 string     `json:"sha256"`
}

// Comparison is a paired comparison's result.
type Comparison struct {
	Version    int                `json:"comparison_version"`
	Manifest   Manifest           `json:"manifest"`
	Basis      string             `json:"basis"`
	Replays    []ReplayComparison `json:"replays"`
	StressNote string             `json:"stress_note,omitempty"`
	// Temporal is present when the manifest declares temporal blocks.
	Temporal *TemporalComparison `json:"temporal,omitempty"`
}

// ReplayComparison is the pair on one replay, in every scenario.
type ReplayComparison struct {
	Replay    ReplayKind           `json:"replay"`
	Role      string               `json:"role"`
	Scenarios []ScenarioComparison `json:"scenarios"`
}

// ScenarioComparison is the pair from one initial Personal context.
// "declared" is the manifest's own context; the rest are stress scenarios.
type ScenarioComparison struct {
	Name       string           `json:"name"`
	Stress     bool             `json:"stress"`
	Personal   PersonalContext  `json:"personal_context"`
	Control    ArmOutcome       `json:"control"`
	Variant    ArmOutcome       `json:"variant"`
	Difference PairedDifference `json:"difference"`
}

// ArmOutcome is one arm's replay: the admission it ran on and its economic
// result contract.
type ArmOutcome struct {
	Name            string          `json:"name"`
	AdmissionSHA256 string          `json:"admission_sha256"`
	UniverseSize    int             `json:"universe_size"`
	Outcomes        *OutcomeSummary `json:"outcomes,omitempty"`
	Economics       Economics       `json:"economics"`
}

// PairedDifference is variant minus control on aggregate totals
// (DifferenceBasis). A difference involving an unavailable or unknown
// figure is null.
type PairedDifference struct {
	SoldProfitGP               float64  `json:"sold_profit_gp"`
	ValuationInclusiveProfitGP *float64 `json:"valuation_inclusive_profit_gp"`
	OccupiedSlotHours          float64  `json:"occupied_slot_hours"`
	IdleSlotHours              float64  `json:"idle_slot_hours"`
	RealizedGPPerSlotHour      *float64 `json:"realized_gp_per_slot_hour"`
	CapitalGPHours             float64  `json:"capital_gp_hours"`
	OutstandingCostGP          int64    `json:"outstanding_cost_gp"`
	LossGP                     float64  `json:"loss_gp"`
	MaxDrawdownGP              float64  `json:"max_drawdown_gp"`
}

// pairedDifference is variant minus control. Each rate is recomputed from
// its arm's totals, so the difference is of aggregate ratios.
func pairedDifference(control, variant Economics) PairedDifference {
	d := PairedDifference{
		SoldProfitGP:      variant.SoldProfitGP - control.SoldProfitGP,
		OccupiedSlotHours: variant.OccupiedSlotHours - control.OccupiedSlotHours,
		IdleSlotHours:     variant.IdleSlotHours - control.IdleSlotHours,
		CapitalGPHours:    variant.CapitalGPHours - control.CapitalGPHours,
		OutstandingCostGP: variant.Terminal.CostGP - control.Terminal.CostGP,
		LossGP:            variant.Losses.LossGP - control.Losses.LossGP,
		MaxDrawdownGP:     variant.Losses.MaxDrawdownGP - control.Losses.MaxDrawdownGP,
	}
	if c, v := control.ValuationInclusiveProfitGP, variant.ValuationInclusiveProfitGP; c != nil && v != nil {
		diff := *v - *c
		d.ValuationInclusiveProfitGP = &diff
	}
	c := ratePerSlotHour(control.SoldProfitGP, control.OccupiedSlotHours)
	v := ratePerSlotHour(variant.SoldProfitGP, variant.OccupiedSlotHours)
	if c != nil && v != nil {
		diff := *v - *c
		d.RealizedGPPerSlotHour = &diff
	}
	return d
}

// IncompatibleError refuses a pair, naming every mismatch found.
type IncompatibleError struct {
	Control, Variant string
	Mismatches       []Mismatch
}

// Mismatch is one way two arms disagree. Kind is one of the Mismatch*
// constants.
type Mismatch struct {
	Kind   string
	Detail string
}

// Mismatch kinds.
const (
	MismatchClock     = "decision clock"
	MismatchBoundary  = "boundary"
	MismatchResources = "resources"
	MismatchExecution = "execution assumption"
	MismatchTreatment = "treatment"
	MismatchAdmission = "admission"
)

func (e *IncompatibleError) Error() string {
	parts := make([]string, len(e.Mismatches))
	for i, m := range e.Mismatches {
		parts[i] = m.Kind + " mismatch: " + m.Detail
	}
	return fmt.Sprintf("paired arms %s and %s are incompatible: %s", e.Control, e.Variant, strings.Join(parts, "; "))
}

// ParseManifest reads a manifest: exactly one JSON object with no unknown
// field, every required field present and well formed. A pinned manifest
// Compare returned parses as it is.
func ParseManifest(raw []byte) (*Manifest, error) {
	type wireArm struct {
		Name           string             `json:"name"`
		HorizonMinutes int                `json:"horizon_minutes"`
		Experiment     string             `json:"experiment"`
		TopN           int                `json:"top_n"`
		FitBlocks      []string           `json:"fit_blocks"`
		Clock          *ManifestClock     `json:"clock"`
		Execution      *ManifestExecution `json:"execution"`
		Personal       json.RawMessage    `json:"personal_context"`
		Profile        *Profile           `json:"profile"`
	}
	var in struct {
		ManifestVersion *int                 `json:"manifest_version"`
		Seed            *int64               `json:"seed"`
		Treatment       Treatment            `json:"treatment"`
		Replays         []ReplayKind         `json:"replays"`
		TopN            int                  `json:"top_n"`
		Clock           *ManifestClock       `json:"clock"`
		Execution       *ManifestExecution   `json:"execution"`
		Personal        json.RawMessage      `json:"personal_context"`
		Stress          *StressDeclaration   `json:"stress"`
		Temporal        *TemporalDeclaration `json:"temporal"`
		Control         *wireArm             `json:"control"`
		Variant         *wireArm             `json:"variant"`
		Pins            *Pins                `json:"pins"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	if dec.More() {
		return nil, fmt.Errorf("manifest: want exactly one JSON object")
	}
	switch {
	case in.ManifestVersion == nil:
		return nil, fmt.Errorf("manifest: manifest_version is required")
	case in.Seed == nil:
		return nil, fmt.Errorf("manifest: seed is required; a pinned comparison records the seed its resampling uses")
	case in.Clock == nil:
		return nil, fmt.Errorf("manifest: clock is required: the decision timestamps and accounting cutoff both arms share")
	case in.Execution == nil:
		return nil, fmt.Errorf("manifest: execution is required: the revisit policy, holding_mark and replay_fill_rate both arms replay under")
	case len(in.Personal) == 0:
		return nil, fmt.Errorf("manifest: personal_context is required: the resources both arms start from")
	case in.Control == nil || in.Variant == nil:
		return nil, fmt.Errorf("manifest: control and variant arms are both required")
	}
	personal, err := ParsePersonalContext(in.Personal)
	if err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	arm := func(role string, w *wireArm) (ManifestArm, error) {
		a := ManifestArm{Name: w.Name, HorizonMinutes: w.HorizonMinutes, Experiment: w.Experiment, TopN: w.TopN,
			FitBlocks: w.FitBlocks, Clock: w.Clock, Execution: w.Execution, Profile: w.Profile}
		if len(w.Personal) > 0 {
			p, err := ParsePersonalContext(w.Personal)
			if err != nil {
				return ManifestArm{}, fmt.Errorf("manifest: %s arm: %w", role, err)
			}
			a.Personal = p
		}
		return a, nil
	}
	m := &Manifest{ManifestVersion: *in.ManifestVersion, Seed: *in.Seed, Treatment: in.Treatment,
		Replays: in.Replays, TopN: in.TopN, Clock: *in.Clock, Execution: *in.Execution, Personal: *personal,
		Stress: in.Stress, Temporal: in.Temporal, Pins: in.Pins}
	if m.Control, err = arm("control", in.Control); err != nil {
		return nil, err
	}
	if m.Variant, err = arm("variant", in.Variant); err != nil {
		return nil, err
	}
	if err := m.validate(); err != nil {
		return nil, err
	}
	return m, nil
}

// validate checks the manifest's own shape. Whether its two arms may be
// paired is checkPair's question.
func (m Manifest) validate() error {
	if m.ManifestVersion != ManifestVersion {
		return fmt.Errorf("manifest: manifest_version must be %d, got %d", ManifestVersion, m.ManifestVersion)
	}
	switch m.Treatment {
	case TreatmentExperiment, TreatmentHorizon, TreatmentAdmission:
	default:
		return fmt.Errorf("manifest: treatment must be %q, %q or %q, got %q",
			TreatmentExperiment, TreatmentHorizon, TreatmentAdmission, m.Treatment)
	}
	if len(m.Replays) == 0 {
		return fmt.Errorf("manifest: replays must name at least one of %q (primary) and %q (sensitivity control)",
			ReplayDBPrefilter, ReplayDBTopVolume)
	}
	seen := map[ReplayKind]bool{}
	for _, k := range m.Replays {
		switch k {
		case ReplayDBPrefilter, ReplayDBTopVolume:
		case ReplayAPI:
			return fmt.Errorf("manifest: replay %q is diagnostic only: it selects today's candidates and runs on no controlled clock or Personal context, so it cannot be a paired arm; compare %q (primary) or %q (sensitivity control)",
				k, ReplayDBPrefilter, ReplayDBTopVolume)
		default:
			return fmt.Errorf("manifest: unknown replay %q; use %q (primary) or %q (sensitivity control)",
				k, ReplayDBPrefilter, ReplayDBTopVolume)
		}
		if seen[k] {
			return fmt.Errorf("manifest: replay %q is listed twice", k)
		}
		seen[k] = true
	}
	if m.TopN <= 0 {
		return fmt.Errorf("manifest: top_n must be greater than zero, got %d", m.TopN)
	}
	if err := m.Personal.validate(); err != nil {
		return fmt.Errorf("manifest: %w", err)
	}
	if s := m.Stress; s != nil {
		if len(s.Items) == 0 || len(s.Items) > maxGESlots-1 {
			return fmt.Errorf("manifest: stress items must name 1 to %d items, so the existing-Offer scenario leaves a free Slot; got %d",
				maxGESlots-1, len(s.Items))
		}
		ids := map[int64]bool{}
		for _, id := range s.Items {
			if id <= 0 || ids[id] {
				return fmt.Errorf("manifest: stress items must be distinct positive item IDs, got %v", s.Items)
			}
			ids[id] = true
		}
	}
	for _, a := range []struct {
		role string
		arm  ManifestArm
	}{{"control", m.Control}, {"variant", m.Variant}} {
		if a.arm.Name == "" {
			return fmt.Errorf("manifest: the %s arm needs a name", a.role)
		}
		if a.arm.HorizonMinutes <= 0 {
			return fmt.Errorf("manifest: the %s arm needs horizon_minutes, the tier it prices under", a.role)
		}
		if a.arm.TopN < 0 {
			return fmt.Errorf("manifest: the %s arm's top_n must not be negative, got %d", a.role, a.arm.TopN)
		}
		if _, err := evaluate.ParseExperiment(a.arm.Experiment); err != nil {
			return fmt.Errorf("manifest: the %s arm: %w", a.role, err)
		}
		if p := a.arm.Personal; p != nil {
			if err := p.validate(); err != nil {
				return fmt.Errorf("manifest: the %s arm: %w", a.role, err)
			}
		}
		if _, err := m.terms(a.arm); err != nil {
			return fmt.Errorf("manifest: the %s arm: %w", a.role, err)
		}
	}
	if m.Control.Name == m.Variant.Name {
		return fmt.Errorf("manifest: the arms need distinct names, both are %q", m.Control.Name)
	}
	return m.validateTemporal()
}

// armTerms is what two paired arms must share.
type armTerms struct {
	decisions []int64
	cutoff    int64
	personal  *PersonalContext
	execution ManifestExecution
}

// terms resolves an arm's clock, resources and execution, its own where it
// states them and the manifest's otherwise.
func (m Manifest) terms(a ManifestArm) (armTerms, error) {
	clock, exec, personal := m.Clock, m.Execution, m.Personal
	if a.Clock != nil {
		clock = *a.Clock
	}
	if a.Execution != nil {
		exec = *a.Execution
	}
	if a.Personal != nil {
		personal = *a.Personal
	}
	if err := exec.validate(); err != nil {
		return armTerms{}, err
	}
	sched := clock.schedule(exec)
	decisions, err := sched.Resolve()
	if err != nil {
		return armTerms{}, err
	}
	if clock.SHA256 != "" && clock.SHA256 != clockSHA256(decisions, clock.CutoffTS) {
		return armTerms{}, fmt.Errorf("pin mismatch: clock sha256 is pinned as %s, but its decisions and cutoff hash to %s",
			clock.SHA256, clockSHA256(decisions, clock.CutoffTS))
	}
	return armTerms{decisions: decisions, cutoff: clock.CutoffTS, personal: personal.normalized(), execution: exec}, nil
}

func (e ManifestExecution) validate() error {
	switch e.Revisit.Policy {
	case RevisitZeroDelay:
		if e.Revisit.EverySeconds != 0 || e.Revisit.OffsetSeconds != 0 {
			return fmt.Errorf("execution: revisit every_seconds and offset_seconds apply only to the manual policy")
		}
	case RevisitManual:
		if e.Revisit.EverySeconds <= 0 {
			return fmt.Errorf("execution: the manual revisit policy needs every_seconds greater than zero")
		}
	default:
		return fmt.Errorf("execution: revisit policy must be %q or %q, got %q", RevisitZeroDelay, RevisitManual, e.Revisit.Policy)
	}
	switch e.HoldingMark {
	case MarkBid, MarkAsk, MarkNone:
	default:
		return fmt.Errorf("execution: holding_mark must be %q, %q or %q, got %q", MarkBid, MarkAsk, MarkNone, e.HoldingMark)
	}
	if !(e.ReplayFillRate > 0 && e.ReplayFillRate <= 1) {
		return fmt.Errorf("execution: replay_fill_rate must be in (0, 1], got %v; it is the replay's own fill assumption, stated apart from the prediction queue shares", e.ReplayFillRate)
	}
	return nil
}

// schedule is the replay Schedule clock and exec declare.
func (c ManifestClock) schedule(exec ManifestExecution) *Schedule {
	s := &Schedule{Decisions: append([]int64(nil), c.Decisions...), CutoffTS: c.CutoffTS}
	if c.StartTS != nil || c.StepSeconds != 0 || c.Count != 0 {
		start := int64(0)
		if c.StartTS != nil {
			start = *c.StartTS
		}
		s.Every = &ScheduleEvery{StartTS: start, StepSeconds: c.StepSeconds, Count: c.Count}
	}
	if exec.Revisit.Policy == RevisitManual {
		s.Revisit = &RevisitSchedule{OffsetSeconds: exec.Revisit.OffsetSeconds, EverySeconds: exec.Revisit.EverySeconds}
	}
	if l := exec.Liquidation; l != nil {
		s.Liquidation = &LiquidationSchedule{AtTS: l.AtTS, WindowSeconds: l.WindowSeconds}
	}
	return s
}

// checkPair refuses two arms that do not share their clock, boundary,
// resources and execution, or that differ in anything but the treatment.
func (m Manifest) checkPair(c, v armTerms) error {
	var out []Mismatch
	add := func(kind, format string, args ...any) {
		out = append(out, Mismatch{Kind: kind, Detail: fmt.Sprintf(format, args...)})
	}
	cn, vn := m.Control.Name, m.Variant.Name
	if !slices.Equal(c.decisions, v.decisions) {
		add(MismatchClock, "%s decides at %s and %s at %s, first differing at %s; paired arms must share every decision timestamp",
			cn, describeDecisions(c.decisions), vn, describeDecisions(v.decisions), firstDifference(c.decisions, v.decisions))
	}
	if c.cutoff != v.cutoff {
		add(MismatchBoundary, "%s's accounting cutoff is %d and %s's is %d; paired arms must resolve their Offers against one cutoff",
			cn, c.cutoff, vn, v.cutoff)
	}
	if diff := personalDiff(*c.personal, *v.personal); len(diff) > 0 {
		add(MismatchResources, "the initial Personal contexts differ in %s; paired arms must start from the same resources",
			strings.Join(diff, ", "))
	}
	if diff := executionDiff(c.execution, v.execution); len(diff) > 0 {
		add(MismatchExecution, "%s; paired arms must replay under the same execution assumptions", strings.Join(diff, ", "))
	}
	ce, _ := evaluate.ParseExperiment(m.Control.Experiment)
	ve, _ := evaluate.ParseExperiment(m.Variant.Experiment)
	if ce.String() != ve.String() && m.Treatment != TreatmentExperiment {
		add(MismatchTreatment, "the arms differ in experiment (%s vs %s) but the declared treatment is %s",
			ce, ve, m.Treatment)
	}
	if m.Control.HorizonMinutes != m.Variant.HorizonMinutes && m.Treatment != TreatmentHorizon {
		add(MismatchTreatment, "the arms differ in horizon_minutes (%d vs %d) but the declared treatment is %s",
			m.Control.HorizonMinutes, m.Variant.HorizonMinutes, m.Treatment)
	}
	if len(out) > 0 {
		return &IncompatibleError{Control: cn, Variant: vn, Mismatches: out}
	}
	return nil
}

func describeDecisions(d []int64) string {
	return fmt.Sprintf("%d timestamps %d..%d", len(d), d[0], d[len(d)-1])
}

// firstDifference names the first position two decision lists disagree.
func firstDifference(a, b []int64) string {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			return fmt.Sprintf("decision %d (%d vs %d)", i+1, a[i], b[i])
		}
	}
	return fmt.Sprintf("decision %d (one arm has no decision there)", min(len(a), len(b))+1)
}

func personalDiff(a, b PersonalContext) []string {
	var out []string
	if a.Gold != b.Gold {
		out = append(out, fmt.Sprintf("gold (%d vs %d)", a.Gold, b.Gold))
	}
	if a.Slots != b.Slots {
		out = append(out, fmt.Sprintf("slots (%d vs %d)", a.Slots, b.Slots))
	}
	if !reflect.DeepEqual(a.ActiveOffers, b.ActiveOffers) {
		out = append(out, fmt.Sprintf("active_offers (%v vs %v)", a.ActiveOffers, b.ActiveOffers))
	}
	if !reflect.DeepEqual(a.Holdings, b.Holdings) {
		out = append(out, fmt.Sprintf("holdings (%v vs %v)", a.Holdings, b.Holdings))
	}
	if !reflect.DeepEqual(a.RecentBuys, b.RecentBuys) {
		out = append(out, fmt.Sprintf("recent_buys (%v vs %v)", a.RecentBuys, b.RecentBuys))
	}
	return out
}

func executionDiff(a, b ManifestExecution) []string {
	var out []string
	if a.Revisit != b.Revisit {
		out = append(out, fmt.Sprintf("revisit policy (%s vs %s)", a.Revisit, b.Revisit))
	}
	if !reflect.DeepEqual(a.Liquidation, b.Liquidation) {
		out = append(out, fmt.Sprintf("liquidation (%s vs %s)", describeLiquidation(a.Liquidation), describeLiquidation(b.Liquidation)))
	}
	if a.HoldingMark != b.HoldingMark {
		out = append(out, fmt.Sprintf("holding_mark (%s vs %s)", a.HoldingMark, b.HoldingMark))
	}
	if a.ReplayFillRate != b.ReplayFillRate {
		out = append(out, fmt.Sprintf("replay_fill_rate (%v vs %v)", a.ReplayFillRate, b.ReplayFillRate))
	}
	return out
}

func (r ManifestRevisit) String() string {
	if r.Policy == RevisitManual {
		return fmt.Sprintf("manual every %ds offset %ds", r.EverySeconds, r.OffsetSeconds)
	}
	return string(r.Policy)
}

func describeLiquidation(l *ManifestLiquidation) string {
	if l == nil {
		return "none"
	}
	return fmt.Sprintf("at %d for %ds", l.AtTS, l.WindowSeconds)
}

// resultTerms reads back the terms a replay actually ran under, so a pair
// is checked against what ran as well as against what was declared.
// The fill rate is not reported by a replay and is taken as declared.
func resultTerms(res *Result, declared ManifestExecution) armTerms {
	t := armTerms{decisions: res.Clock.Decisions, cutoff: res.Clock.CutoffTS, personal: res.Personal,
		execution: ManifestExecution{Revisit: ManifestRevisit{Policy: res.Revisit.Mode},
			HoldingMark: res.Economics.Mark, ReplayFillRate: declared.ReplayFillRate}}
	if s := res.Revisit.Schedule; s != nil {
		t.execution.Revisit.EverySeconds, t.execution.Revisit.OffsetSeconds = s.EverySeconds, s.OffsetSeconds
	}
	if l := res.Liquidation; l != nil {
		t.execution.Liquidation = &ManifestLiquidation{AtTS: l.AtTS, WindowSeconds: l.WindowSeconds}
	}
	return t
}

// scenario is one initial Personal context the pair is compared from.
type scenario struct {
	name     string
	stress   bool
	personal *PersonalContext
}

// Stress scenario parameters. The depleted-limit, existing-Offer and
// Holding scenarios start from the October investigation's 8.5M gold and
// eight Slots.
var (
	stressGold  = []int64{500_000, 2_000_000, 8_500_000, 50_000_000}
	stressSlots = []int{3, maxGESlots}
)

const stressBaseGold = 8_500_000

// stressScenarios builds the capacity stress scenarios. A depleted Buy
// limit is the item's whole limit bought a minute before the first
// decision, so it binds until four hours later; an existing Offer is an
// Active buy holding one of the eight Slots; a Holding is one Buy limit of
// units. limits are the mapping's Buy limits by item ID.
func stressScenarios(d StressDeclaration, firstDecision int64, limits map[int64]int64) ([]scenario, error) {
	var out []scenario
	for _, gold := range stressGold {
		for _, slots := range stressSlots {
			out = append(out, scenario{name: fmt.Sprintf("gold-%s-slots-%d", goldLabel(gold), slots), stress: true,
				personal: PersonalContext{Gold: gold, Slots: slots}.normalized()})
		}
	}
	depleted := PersonalContext{Gold: stressBaseGold, Slots: maxGESlots}
	offers := PersonalContext{Gold: stressBaseGold, Slots: maxGESlots - len(d.Items)}
	held := PersonalContext{Gold: stressBaseGold, Slots: maxGESlots}
	for _, id := range d.Items {
		limit, ok := limits[id]
		if !ok || limit <= 0 {
			return nil, fmt.Errorf("stress item %d has no Buy limit in /mapping, so its limit cannot be depleted", id)
		}
		depleted.RecentBuys = append(depleted.RecentBuys, ContextBuy{ItemID: id, TS: firstDecision - 60, Units: limit})
		offers.ActiveOffers = append(offers.ActiveOffers, ContextOffer{ItemID: id, IsBuy: true})
		held.Holdings = append(held.Holdings, ContextHolding{ItemID: id, Units: limit})
	}
	return append(out,
		scenario{name: "depleted-buy-limits", stress: true, personal: depleted.normalized()},
		scenario{name: "existing-offers", stress: true, personal: offers.normalized()},
		scenario{name: "holdings", stress: true, personal: held.normalized()},
	), nil
}

func goldLabel(gold int64) string {
	if gold >= 1_000_000 {
		return strings.TrimSuffix(strings.TrimRight(fmt.Sprintf("%.1f", float64(gold)/1_000_000), "0"), ".") + "m"
	}
	return fmt.Sprintf("%dk", gold/1000)
}

// CodeVersion is the build's VCS revision, suffixed "+modified" for a
// build from a modified tree, or the module version when the build records
// none (a test binary reports "(devel)").
func CodeVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	rev, modified := "", false
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			modified = s.Value == "true"
		}
	}
	if rev == "" {
		return info.Main.Version
	}
	if modified {
		rev += "+modified"
	}
	return rev
}

// mappingIdentity hashes the mapping in item-ID order.
func mappingIdentity(mapping []evaluate.MappingItem) (MappingIdentity, error) {
	sorted := append([]evaluate.MappingItem(nil), mapping...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
	raw, err := json.Marshal(sorted)
	if err != nil {
		return MappingIdentity{}, err
	}
	sum := sha256.Sum256(raw)
	return MappingIdentity{Items: len(sorted), SHA256: hex.EncodeToString(sum[:])}, nil
}

// pinCheck compares one pinned value with the one this run computed, by
// their JSON, and names the pin when they differ.
func pinCheck(name string, pinned, computed any) error {
	if reflect.ValueOf(pinned).IsNil() {
		return nil
	}
	a, _ := json.Marshal(pinned)
	b, _ := json.Marshal(computed)
	if !bytes.Equal(a, b) {
		return fmt.Errorf("pin mismatch: %s is pinned as %s, but this run has %s", name, a, b)
	}
	return nil
}

// Compare runs both arms of m on each declared replay, from the declared
// Personal context and, when m declares stress items, every stress
// scenario, and reports their paired differences with m pinned. cfg is the
// base configuration; each arm prices under its own tier of it. A pair that
// cannot be compared is an *IncompatibleError; a pin that does not hold is
// an error naming it; a replay the data cannot support is the
// *InsufficientDataError Run gives.
func Compare(ctx context.Context, cfg *config.Config, m Manifest) (*Comparison, error) {
	c, _, err := compare(ctx, cfg, m, false, nil)
	return c, err
}

// ArmExport is one arm's replay on one DB replay from the declared Personal
// context, with its conservation trace and decision export: the evidence
// behind the economics the comparison paired. Role is "control" or
// "variant".
type ArmExport struct {
	Replay ReplayKind
	Role   string
	Arm    string
	Result *Result
}

// CompareExporting is Compare that also returns each arm's declared-scenario
// replay on every replay, control then variant, with Options.
// ExportConservation and Options.ExportDecisions set. Stress scenarios and
// temporal blocks are not exported. The Comparison is Compare's.
func CompareExporting(ctx context.Context, cfg *config.Config, m Manifest) (*Comparison, []ArmExport, error) {
	return compare(ctx, cfg, m, true, nil)
}

func compare(ctx context.Context, cfg *config.Config, m Manifest, export bool, replays *armReplays) (*Comparison, []ArmExport, error) {
	var exports []ArmExport
	if err := m.validate(); err != nil {
		return nil, nil, err
	}
	ct, err := m.terms(m.Control)
	if err != nil {
		return nil, nil, err
	}
	vt, err := m.terms(m.Variant)
	if err != nil {
		return nil, nil, err
	}
	if err := m.checkPair(ct, vt); err != nil {
		return nil, nil, err
	}

	arms := make([]compareArm, 2)
	for i, a := range []ManifestArm{m.Control, m.Variant} {
		tier, err := cfg.TierConfig(a.HorizonMinutes)
		if err != nil {
			return nil, nil, fmt.Errorf("%s arm: %w", a.Name, err)
		}
		exp, _ := evaluate.ParseExperiment(a.Experiment)
		priced := exp.PinWindows(tier)
		topN := m.TopN
		if a.TopN > 0 {
			topN = a.TopN
		}
		blacklist := append([]int64{}, cfg.BlacklistIDs...)
		slices.Sort(blacklist)
		profile := Profile{HorizonMinutes: a.HorizonMinutes, BuyWindowHours: priced.HorizonHours,
			SellWindowHours: priced.SellWindowHours, Experiment: exp.Identity(), Members: cfg.Members,
			MinProfitPerSlot: cfg.MinProfitPerSlot, MinNetMargin: cfg.MinNetMargin,
			ShortlistSize: cfg.ShortlistSize, BlacklistIDs: blacklist}
		if err := pinCheck(a.Name+" arm profile", a.Profile, profile); err != nil {
			return nil, nil, err
		}
		arms[i] = compareArm{arm: a, cfg: tier, exp: exp, topN: topN, profile: profile}
	}

	// The embargo depends on the arms' windows, so the temporal blocks are
	// resolved, and refused, once the profiles are known and before
	// anything is replayed.
	var spans []ArmLabelSpan
	var resolved TemporalDeclaration
	var blocks []resolvedBlock
	if m.Temporal != nil {
		if err := checkTemporalTerms(*m.Temporal, ct); err != nil {
			return nil, nil, err
		}
		spans = []ArmLabelSpan{labelSpanSeconds(arms[0].arm.Name, arms[0].profile, ct.execution),
			labelSpanSeconds(arms[1].arm.Name, arms[1].profile, vt.execution)}
		if resolved, blocks, err = resolveTemporal(*m.Temporal, spans, ct.decisions); err != nil {
			return nil, nil, err
		}
	}

	pins, mapping, err := pinInputs(ctx, cfg, ct.cutoff, replays.durable())
	if err != nil {
		return nil, nil, err
	}
	if p := m.Pins; p != nil {
		if p.CodeVersion != "" && p.CodeVersion != pins.CodeVersion {
			return nil, nil, fmt.Errorf("pin mismatch: code_version is pinned as %s, but this build is %s", p.CodeVersion, pins.CodeVersion)
		}
		if p.SchemaSHA256 != "" && p.SchemaSHA256 != pins.SchemaSHA256 {
			return nil, nil, fmt.Errorf("pin mismatch: schema_sha256 is pinned as %s, but market.db's schema is %s", p.SchemaSHA256, pins.SchemaSHA256)
		}
		for _, check := range []error{
			pinCheck("contracts", p.Contracts, pins.Contracts),
			pinCheck("input (market.db through the cutoff)", p.Input, pins.Input),
			pinCheck("mapping", p.Mapping, pins.Mapping),
			pinCheck("tax_rules", p.TaxRules, pins.TaxRules),
			pinCheck("prediction", p.Prediction, pins.Prediction),
		} {
			if check != nil {
				return nil, nil, check
			}
		}
	}

	// Keep all replay inputs scoped to these pins, even if the mapping
	// cache is refreshed by another process during the comparison.
	shared := &comparisonInputs{}
	for i := range arms {
		arms[i].mapping = mapping
		arms[i].shared = shared
	}

	scenarios := []scenario{{name: "declared", personal: ct.personal}}
	if m.Stress != nil {
		limits := make(map[int64]int64, len(mapping))
		for _, item := range mapping {
			if item.Limit != nil {
				limits[item.ID] = *item.Limit
			}
		}
		stress, err := stressScenarios(*m.Stress, ct.decisions[0], limits)
		if err != nil {
			return nil, nil, err
		}
		scenarios = append(scenarios, stress...)
	}

	// The checkpoint identity is the resolved manifest before replay-derived
	// admission pins are added. Requested admission pins are still checked
	// against the replay evidence below.
	pinned := m
	pinned.Clock = ManifestClock{Decisions: ct.decisions, CutoffTS: ct.cutoff, SHA256: clockSHA256(ct.decisions, ct.cutoff)}
	pinned.Personal = *ct.personal
	pinned.Execution = ct.execution
	pinned.Control, pinned.Variant = pinnedArm(arms[0].arm, arms[0].profile), pinnedArm(arms[1].arm, arms[1].profile)
	pinned.Pins = pins
	if m.Temporal != nil {
		pinned.Temporal = &resolved
	}
	if replays != nil && replays.checkpoint != nil {
		defer replays.checkpoint.close()
		if err := replays.checkpoint.open(pinned, export, mapping); err != nil {
			return nil, nil, fmt.Errorf("checkpoint: %w", err)
		}
	}
	if replays != nil && replays.reuse != nil {
		if err := replays.reuse.open(pins, mapping); err != nil {
			return nil, nil, fmt.Errorf("reuse: %w", err)
		}
	}

	out := &Comparison{Version: ComparisonVersion, Basis: DifferenceBasis}
	if m.Stress != nil {
		out.StressNote = StressNote
	}
	for _, kind := range m.Replays {
		rc := ReplayComparison{Replay: kind, Role: kind.Role()}
		admitted := make([]string, len(arms))
		// Only resources vary within this loop. Keep each arm's tier,
		// experiment, pricing and prediction inputs isolated and discard
		// evaluations before changing replay kind or entering reset blocks.
		var evaluations [2]*scenarioEvaluations
		if len(scenarios) > 1 {
			for i := range arms {
				evaluations[i] = &scenarioEvaluations{}
			}
		}
		for _, sc := range scenarios {
			outcomes := make([]ArmOutcome, len(arms))
			results := make([]*Result, len(arms))
			for i, a := range arms {
				a.evaluations = evaluations[i]
				terms := ct
				if i == 1 {
					terms = vt
				}
				terms.personal = sc.personal
				exporting := export && !sc.stress
				role := compareArmRole(i)
				unit := checkpointUnit{Replay: kind, Phase: "scenario", Name: sc.name, Arm: role}
				res, err := replays.run(ctx, unit, a, terms, exporting, nil)
				if err != nil {
					return nil, nil, err
				}
				if exporting {
					exports = append(exports, ArmExport{Replay: kind, Role: role, Arm: a.arm.Name, Result: res})
				}
				if admitted[i] == "" {
					admitted[i] = *res.UniverseSHA256
				} else if admitted[i] != *res.UniverseSHA256 {
					return nil, nil, fmt.Errorf("backtest: arm %s admitted a different universe in scenario %s; admission must not depend on resources",
						a.arm.Name, sc.name)
				}
				results[i] = res
				outcomes[i] = armOutcome(a.arm.Name, res)
			}
			// The replays ran under exactly what was declared; reading their
			// terms back and pairing them again catches any arm that did not.
			if err := m.checkPair(resultTerms(results[0], ct.execution), resultTerms(results[1], vt.execution)); err != nil {
				return nil, nil, err
			}
			if admitted[0] != admitted[1] && m.Treatment != TreatmentAdmission {
				return nil, nil, &IncompatibleError{Control: m.Control.Name, Variant: m.Variant.Name, Mismatches: []Mismatch{{
					Kind: MismatchAdmission,
					Detail: fmt.Sprintf("on %s %s (top_n %d) admitted universe %s and %s (top_n %d) admitted %s; different admissions are compared only when the declared treatment is %s, never restricted to the items both admitted",
						kind, arms[0].arm.Name, arms[0].topN, admitted[0], arms[1].arm.Name, arms[1].topN, admitted[1], TreatmentAdmission),
				}}}
			}
			rc.Scenarios = append(rc.Scenarios, ScenarioComparison{Name: sc.name, Stress: sc.stress,
				Personal: *sc.personal, Control: outcomes[0], Variant: outcomes[1],
				Difference: pairedDifference(outcomes[0].Economics, outcomes[1].Economics)})
		}
		for i, a := range arms {
			pins.Admission = append(pins.Admission, AdmissionPin{Replay: kind, Arm: a.arm.Name, TopN: a.topN, SHA256: admitted[i]})
		}
		out.Replays = append(out.Replays, rc)
	}
	if m.Pins != nil {
		for _, want := range m.Pins.Admission {
			found := false
			for _, got := range pins.Admission {
				if got.Replay == want.Replay && got.Arm == want.Arm {
					found = true
					if got != want {
						return nil, nil, fmt.Errorf("pin mismatch: admission on %s for arm %s is pinned as top_n %d sha256 %s, but this run admitted top_n %d sha256 %s",
							want.Replay, want.Arm, want.TopN, want.SHA256, got.TopN, got.SHA256)
					}
				}
			}
			if !found {
				return nil, nil, fmt.Errorf("pin mismatch: admission is pinned for arm %s on %s, which this manifest does not run", want.Arm, want.Replay)
			}
		}
	}

	if m.Temporal != nil {
		tc := &TemporalComparison{StateProtocol: resolved.StateProtocol, ProtocolNote: StateResetNote,
			LabelSpans: spans, EmbargoSeconds: resolved.EmbargoSeconds, MinBlocks: MinResampleBlocks,
			Method: ResampleMethod, Separation: SeparationNote}
		for _, kind := range m.Replays {
			tr, err := compareTemporal(ctx, m, resolved, blocks, arms, [2]armTerms{ct, vt}, kind, replays)
			if err != nil {
				return nil, nil, err
			}
			tc.Replays = append(tc.Replays, tr)
		}
		out.Temporal = tc
	}
	out.Manifest = pinned
	replays.finish()
	return out, exports, nil
}

func compareArmRole(i int) string {
	if i == 0 {
		return "control"
	}
	return "variant"
}

// compareArm is one arm as Compare replays it: priced under its own tier
// and experiment, admitted under its own top-N cut.
type compareArm struct {
	arm         ManifestArm
	cfg         *config.Config
	exp         evaluate.Experiment
	topN        int
	profile     Profile
	mapping     []evaluate.MappingItem
	shared      *comparisonInputs
	evaluations *scenarioEvaluations
}

// run replays the arm on one DB replay under terms: its decisions, cutoff,
// execution and initial Personal context, with exclude removed from the
// market (Options.ExcludeItemIDs). export adds the conservation trace and
// decision export.
func (a compareArm) run(ctx context.Context, kind ReplayKind, terms armTerms, export bool, exclude ...int64) (*Result, error) {
	universe := UniverseTopVolume
	if kind == ReplayDBPrefilter {
		universe = UniversePrefilter
	}
	res, err := Run(ctx, a.cfg, Options{
		Source: SourceDB, Universe: universe, TopN: a.topN,
		Schedule:    terms.schedule(),
		HoldingMark: terms.execution.HoldingMark, ReplayFillRate: terms.execution.ReplayFillRate,
		Experiment: a.exp, Personal: terms.personal, RankByScore: true, ExcludeItemIDs: exclude,
		ExportConservation: export, ExportDecisions: export, mapping: a.mapping, shared: a.shared,
		evaluations: a.evaluations,
	})
	if err != nil {
		return nil, err
	}
	if res.UniverseSHA256 == nil {
		return nil, fmt.Errorf("backtest: %s replay of arm %s reported no admission identity", kind, a.arm.Name)
	}
	return res, nil
}

// schedule is the arm's resolved clock as a fresh Schedule.
func (t armTerms) schedule() *Schedule {
	return ManifestClock{Decisions: t.decisions, CutoffTS: t.cutoff}.schedule(t.execution)
}

// pinnedArm is an arm as the pinned manifest records it: its shared terms
// already in the manifest, its profile filled in.
func pinnedArm(a ManifestArm, p Profile) ManifestArm {
	a.Clock, a.Execution, a.Personal = nil, nil, nil
	a.Profile = &p
	return a
}

// pinInputs computes the run's input pins and returns the decoded mapping
// used for stress scenarios and all arm replays.
func pinInputs(ctx context.Context, cfg *config.Config, cutoffTS int64, durable bool) (*Pins, []evaluate.MappingItem, error) {
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return nil, nil, err
	}
	defer st.Close()
	digest, err := st.DigestFiveMinute(cutoffTS)
	if err != nil {
		return nil, nil, err
	}
	if digest.Rows == 0 {
		if durable {
			return nil, nil, fmt.Errorf("checkpoint: no collected data in %s at or before accounting cutoff %d", cfg.DBPath, cutoffTS)
		}
		return nil, nil, &InsufficientDataError{fmt.Sprintf(
			"No collected data in %s at or before the cutoff %d. Run `flip collect` first.", cfg.DBPath, cutoffTS)}
	}
	// A missing cutoff bucket can be supported by a later collected row.
	// The through-cutoff digest intentionally excludes that row, but a
	// resumed or reused replay must still satisfy controlledGrid's extent check.
	if durable && *digest.LastTS < cutoffTS {
		_, last, err := st.CoveredWindowBounds(0)
		if err != nil {
			return nil, nil, err
		}
		if last == nil || *last < cutoffTS {
			return nil, nil, fmt.Errorf("checkpoint: market history no longer reaches accounting cutoff %d", cutoffTS)
		}
	}
	mapping, err := replayMapping(ctx, cfg, nil)
	if err != nil {
		return nil, nil, err
	}
	ident, err := mappingIdentity(mapping)
	if err != nil {
		return nil, nil, err
	}
	rules := taxes.Rules()
	return &Pins{
		CodeVersion:  CodeVersion(),
		Contracts:    &Contracts{Manifest: ManifestVersion, Comparison: ComparisonVersion, Economics: EconomicsVersion},
		SchemaSHA256: store.SchemaSHA256(),
		Input:        &digest,
		Mapping:      &ident,
		TaxRules:     &rules,
		Prediction:   &PredictionAssumptions{BuyQueueShare: estimators.BuyQueueShare, SellQueueShare: estimators.SellQueueShare},
	}, mapping, nil
}
