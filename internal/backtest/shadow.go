package backtest

import (
	"fmt"
	"math"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
)

// Causes a shadow admission audit attributes a candidate's fate to. Each
// candidate has exactly one: for a candidate the control did not admit, the
// first cut it failed, in pipeline order, unless exact Tax would have
// admitted it; for an admitted one, its evaluation's first failed check.
const (
	// CauseQuoted: admitted and quoted, so admission lost nothing.
	CauseQuoted = "quoted"
	// CausePrefilter: a Prefilter check rejected it; Check names the
	// structural check or the gate failure (evaluate.Gate*).
	CausePrefilter = "prefilter"
	// CauseTaxApproximation: the control rejected or truncated it, and the
	// same Prefilter charging exact Tax would have admitted it.
	CauseTaxApproximation = "tax-approximation"
	// CauseTruncation: it passed the Prefilter but ranked past
	// evaluate.MaxPrefilterItems or the caller's top-N.
	CauseTruncation = "truncation"
	// CauseDataQuality: evaluation found too little or too concentrated
	// history (no-history, coverage, staleness, volume_concentration,
	// has_data).
	CauseDataQuality = "data-quality"
	// CauseQuoteFeasibility: no Quote, or one that fails a feasibility
	// check (positive_net, no-quote, liquidity, min_qty, expected_fill).
	CauseQuoteFeasibility = "quote-feasibility"
	// CauseCycleProfit: the min_profit check, judged on one hypothetical
	// buy-limit cycle (ShadowCycleFloor).
	CauseCycleProfit = "cycle-profit"
	// CauseDrift: the drift_guard check.
	CauseDrift = "drift"
	// CauseHalfLife: no mean-reverting fit, or a half-life longer than the
	// sell window (mean_reversion, half_life).
	CauseHalfLife = "half-life"
)

// ShadowPopulationBasis is what a shadow audit's population is, exported
// in the report because its independence is what the audit is for.
const ShadowPopulationBasis = "every /mapping item with at least one completed hour of admission history " +
	"before the decision's epoch, read from market.db and /mapping alone and evaluated whether or not it was " +
	"admitted; neither journal.db nor any decision's admission, allocation or Portfolio enters it"

// ShadowAudit is the causal shadow admission audit
// (Options.ShadowAudit): at every decision, every candidate in the shadow
// population, the control's fate for it, the one cause that fate is
// attributed to, and its evaluation whether or not it was admitted.
// Candidates is the number of rows, and Fates and Causes partition them.
type ShadowAudit struct {
	Population string `json:"population"`
	Candidates int    `json:"candidates"`
	// Missed counts candidates the control did not admit whose shadow
	// evaluation quoted them.
	Missed    int              `json:"missed"`
	Fates     map[string]int   `json:"fates"`
	Causes    map[string]int   `json:"causes"`
	Decisions []ShadowDecision `json:"decisions"`
}

// ShadowDecision is one decision's shadow population, ordered as its
// decision export is: ranked candidates in rank order, then the rest by ID.
// Candidates is never null.
type ShadowDecision struct {
	TS         int64             `json:"ts"`
	Epoch      int64             `json:"epoch"`
	Candidates []ShadowCandidate `json:"candidates"`
}

// ShadowCandidate is one candidate at one decision.
type ShadowCandidate struct {
	ItemID int64 `json:"item_id"`
	// Fate is the control's admission: AdmissionAdmitted,
	// AdmissionRejected or AdmissionTruncated, as the decision export
	// reports it.
	Fate string `json:"fate"`
	// Cause is one Cause* constant and Check the specific check or cut
	// within it; Check is empty only for CauseQuoted.
	Cause string `json:"cause"`
	Check string `json:"check,omitempty"`
	// Rank is the control's edge-flow rank before any truncation.
	Rank int `json:"rank,omitempty"`
	// Evaluation is the shadow evaluation at the decision, made from the
	// lookback alone whatever the fate: "quoted" or "rejected" with
	// EvaluationReason as the decision export names it. For an admitted
	// candidate it is the replay's own evaluation.
	Evaluation       string            `json:"evaluation"`
	EvaluationReason string            `json:"evaluation_reason,omitempty"`
	Missed           bool              `json:"missed"`
	Persistence      ShadowPersistence `json:"persistence"`
	Tax              ShadowTax         `json:"tax"`
	Floors           ShadowFloors      `json:"profit_floors"`
}

// ShadowPersistence is the Prefilter's persistence basis: the multi-hour
// gate counts the hours the store observed, not the hours in its window,
// so an item with sparse rows is judged on fewer hours.
type ShadowPersistence struct {
	Path          string  `json:"path"`
	HistoryHours  int     `json:"history_hours"`
	ObservedHours int     `json:"observed_hours"`
	WindowHours   int     `json:"window_hours"`
	PassingHours  int     `json:"passing_hours"`
	PassFraction  float64 `json:"pass_fraction"`
}

// ShadowTax is the candidate's Tax under the Prefilter's approximation,
// high*TaxRate, and exactly, at its representative sell price
// (evaluate.PrefilterShadow), and the gate under each.
type ShadowTax struct {
	SellGP   int     `json:"sell_gp"`
	ApproxGP float64 `json:"approx_gp"`
	ExactGP  int     `json:"exact_gp"`
	// Rule is the taxes rule that set ExactGP; empty when no measured hour
	// was two-sided and there is no sell price to tax.
	Rule   string        `json:"rule,omitempty"`
	Approx ShadowTaxGate `json:"approx"`
	Exact  ShadowTaxGate `json:"exact"`
}

// ShadowTaxGate is the Prefilter under one Tax treatment. Admitted is
// whether that Prefilter would admit the candidate at this decision: it
// passes the structural checks and the gate, and ranks within
// evaluate.MaxPrefilterItems and the top-N.
type ShadowTaxGate struct {
	PassingHours int     `json:"passing_hours"`
	EdgeFlow     float64 `json:"edge_flow"`
	Passes       bool    `json:"passes"`
	Failed       string  `json:"failed,omitempty"`
	Rank         int     `json:"rank,omitempty"`
	Admitted     bool    `json:"admitted"`
}

// ShadowFloors are the quantity and time each profit floor is judged on.
type ShadowFloors struct {
	Edge ShadowEdgeFloor `json:"min_hourly_edge"`
	// Cycle is present when evaluation priced a Quote.
	Cycle *ShadowCycleFloor `json:"min_profit,omitempty"`
}

// ShadowEdgeFloor is the Prefilter's evaluate.MinHourlyEdgeGP, charged per
// observed hour against that hour's traded volume on both sides, under the
// approximate Tax.
type ShadowEdgeFloor struct {
	FloorGP float64 `json:"floor_gp"`
	// BasisQty is the median observed hour's traded volume, and BasisHours
	// the one hour each is judged over.
	BasisQty      float64 `json:"basis_qty"`
	BasisHours    float64 `json:"basis_hours"`
	PassingHours  int     `json:"passing_hours"`
	ObservedHours int     `json:"observed_hours"`
}

// ShadowCycleFloor is the min_profit check's basis: Quote.CycleProfit
// judges a hypothetical order of min(buy limit, full flow) units walked
// through the buy and sell windows, not the order Evaluate sized. The
// selected order's own profit and Slot time stand beside it, so a reader
// can see what the floor would say about the order that would be placed.
// Neither changes the check.
type ShadowCycleFloor struct {
	FloorGP int64 `json:"floor_gp"`
	// BasisQty is the hypothetical order, BasisQtySource "buy_limit" or
	// "full_flow" for whichever bound it.
	BasisQty       float64 `json:"basis_qty"`
	BasisQtySource string  `json:"basis_qty_source"`
	BuyLimit       int64   `json:"buy_limit"`
	FullFlow       float64 `json:"full_flow"`
	BuyWindowH     float64 `json:"buy_window_h"`
	SellWindowH    float64 `json:"sell_window_h"`
	ProfitGP       float64 `json:"profit_gp"`
	Passed         bool    `json:"passed"`
	// The selected order: its size, expected profit, Slot-hours, and
	// whether that profit reaches the same floor.
	SelectedQty       int     `json:"selected_qty"`
	SelectedProfitGP  float64 `json:"selected_profit_gp"`
	SelectedSlotHours float64 `json:"selected_slot_hours"`
	PassesAtSelected  bool    `json:"passes_at_selected"`
}

// shadowAdmission is one candidate's admission at one epoch: the control's
// disposition, as the decision export derives it, and the Prefilter shadow
// behind it.
type shadowAdmission struct {
	decision  DecisionItem
	prefilter evaluate.PrefilterShadow
}

// evaluationCause maps an evaluation verdict to its cause. An unknown check
// is an error rather than a guess: every candidate must have one cause.
func evaluationCause(verdict, reason string) (string, error) {
	if verdict == "quoted" {
		return CauseQuoted, nil
	}
	switch reason {
	case ReasonNoHistory, "coverage", "staleness", "volume_concentration", "has_data":
		return CauseDataQuality, nil
	case "mean_reversion", "half_life":
		return CauseHalfLife, nil
	case "positive_net", ReasonNoQuote, "liquidity", "min_qty", "expected_fill":
		return CauseQuoteFeasibility, nil
	case evaluate.CheckMinProfit:
		return CauseCycleProfit, nil
	case "drift_guard":
		return CauseDrift, nil
	}
	return "", fmt.Errorf("backtest: shadow audit has no cause for evaluation check %q", reason)
}

// shadowEvaluation is the decision's evaluation of it, exactly as the
// replay makes it for an admitted item. An item whose reported Buy limit is
// not positive cannot be bought at all, so it is not sized; the Prefilter's
// limit check has already rejected it.
func shadowEvaluation(it *itemSeries, t0 int64, cfg *config.Config, exp evaluate.Experiment) (verdict, reason string, ev evaluate.Evaluation) {
	if it == nil {
		return "rejected", ReasonNoHistory, ev
	}
	if it.Meta.Limit <= 0 {
		return "rejected", evaluate.CheckLimit, ev
	}
	ev, ok := evaluateAt(it, t0, cfg, exp)
	switch {
	case !ok:
		return "rejected", ReasonNoHistory, ev
	case ev.Rejected() != nil:
		return "rejected", *ev.Rejected(), ev
	case ev.Best == nil:
		return "rejected", ReasonNoQuote, ev
	}
	return "quoted", "", ev
}

// cycleFloor is the min_profit check's basis for ev's Best.
func cycleFloor(ev evaluate.Evaluation, cfg *config.Config) *ShadowCycleFloor {
	q := ev.Best
	if q == nil {
		return nil
	}
	limit := ev.Item.Limit
	f := &ShadowCycleFloor{
		FloorGP: cfg.MinProfitPerSlot, BuyLimit: limit, FullFlow: q.FullFlow,
		BuyWindowH: q.HorizonH, SellWindowH: q.SellWindowH,
		BasisQty: math.Min(float64(limit), q.FullFlow), BasisQtySource: "buy_limit",
		ProfitGP: q.CycleProfit(limit), Passed: evaluate.MinProfitCheck(*q, limit, evaluate.ConfigProfile(cfg)).Passed,
		SelectedQty: q.Qty, SelectedProfitGP: q.EProfit(), SelectedSlotHours: q.SlotHours(),
	}
	if q.FullFlow < float64(limit) {
		f.BasisQtySource = "full_flow"
	}
	if q.Joint != nil {
		// The joint-paths walk takes whole units.
		f.BasisQty = math.Floor(f.BasisQty)
	}
	f.PassesAtSelected = f.SelectedProfitGP >= float64(f.FloorGP)
	return f
}

// shadowCandidate attributes one admission's fate and fills in its
// evidence. admitWithin is the number of ranks the control admits,
// min(MaxPrefilterItems, top-N).
func shadowCandidate(a shadowAdmission, admitWithin int, verdict, reason string, ev evaluate.Evaluation, cfg *config.Config) (ShadowCandidate, error) {
	d, p := a.decision, a.prefilter
	if p.ItemID != d.ItemID || p.Approx.Rank != d.Rank {
		return ShadowCandidate{}, fmt.Errorf("backtest: shadow Prefilter for item %d (rank %d) disagrees with the control's admission (item %d, rank %d)",
			p.ItemID, p.Approx.Rank, d.ItemID, d.Rank)
	}
	exactAdmitted := p.Structural == "" && p.Exact.Rank > 0 && p.Exact.Rank <= admitWithin
	c := ShadowCandidate{
		ItemID: d.ItemID, Fate: d.Admission, Rank: d.Rank,
		Evaluation: verdict, EvaluationReason: reason,
		Missed: d.Admission != AdmissionAdmitted && verdict == "quoted",
		Persistence: ShadowPersistence{
			Path: p.Path, HistoryHours: p.HistoryHours, ObservedHours: p.ObservedHours,
			WindowHours: int(evaluate.PrefilterWindowHours), PassingHours: p.Approx.PassingHours,
			PassFraction: evaluate.PrefilterPassFraction,
		},
		Tax: ShadowTax{
			SellGP: p.SellGP, ApproxGP: p.ApproxTaxGP, ExactGP: p.ExactTaxGP, Rule: p.TaxRule,
			Approx: ShadowTaxGate{PassingHours: p.Approx.PassingHours, EdgeFlow: p.Approx.EdgeFlow,
				Passes: p.Approx.Admits, Failed: p.Approx.Failed, Rank: p.Approx.Rank,
				Admitted: d.Admission == AdmissionAdmitted},
			Exact: ShadowTaxGate{PassingHours: p.Exact.PassingHours, EdgeFlow: p.Exact.EdgeFlow,
				Passes: p.Exact.Admits, Failed: p.Exact.Failed, Rank: p.Exact.Rank,
				Admitted: exactAdmitted},
		},
		Floors: ShadowFloors{
			Edge: ShadowEdgeFloor{FloorGP: evaluate.MinHourlyEdgeGP, BasisQty: p.MedianHourVolume, BasisHours: 1,
				PassingHours: p.EdgeFloorHours, ObservedHours: p.ObservedHours},
			Cycle: cycleFloor(ev, cfg),
		},
	}
	switch d.Admission {
	case AdmissionAdmitted:
		cause, err := evaluationCause(verdict, reason)
		if err != nil {
			return ShadowCandidate{}, err
		}
		c.Cause, c.Check = cause, reason
	case AdmissionRejected:
		c.Cause, c.Check = CausePrefilter, d.AdmissionReason
		if p.Structural == "" {
			c.Check = p.Approx.Failed
			if exactAdmitted {
				c.Cause = CauseTaxApproximation
			}
		}
	case AdmissionTruncated:
		c.Cause, c.Check = CauseTruncation, d.AdmissionReason
		if exactAdmitted {
			c.Cause = CauseTaxApproximation
		}
	default:
		return ShadowCandidate{}, fmt.Errorf("backtest: shadow audit has no fate %q", d.Admission)
	}
	return c, nil
}

// buildShadowAudit evaluates every decision's shadow population. Its inputs
// are the admission each epoch's Prefilter made, the items' market series,
// the decision times and the strategy: no Portfolio, allocation or journal,
// so what any decision selected cannot change what the audit reports.
func buildShadowAudit(admissions map[int64][]shadowAdmission, series map[int64]*itemSeries, decisions []int64,
	cfg *config.Config, exp evaluate.Experiment, topN int) (*ShadowAudit, error) {
	admitWithin := min(evaluate.MaxPrefilterItems, max(topN, 0))
	out := &ShadowAudit{Population: ShadowPopulationBasis, Fates: map[string]int{}, Causes: map[string]int{},
		Decisions: make([]ShadowDecision, 0, len(decisions))}
	for _, t0 := range decisions {
		epoch := floorToHour(t0)
		rows := admissions[epoch]
		d := ShadowDecision{TS: t0, Epoch: epoch, Candidates: make([]ShadowCandidate, 0, len(rows))}
		for _, a := range rows {
			verdict, reason, ev := shadowEvaluation(series[a.decision.ItemID], t0, cfg, exp)
			c, err := shadowCandidate(a, admitWithin, verdict, reason, ev, cfg)
			if err != nil {
				return nil, err
			}
			d.Candidates = append(d.Candidates, c)
			out.Candidates++
			out.Fates[c.Fate]++
			out.Causes[c.Cause]++
			if c.Missed {
				out.Missed++
			}
		}
		out.Decisions = append(out.Decisions, d)
	}
	return out, nil
}
