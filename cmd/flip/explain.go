package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/estimators"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
)

type jsonItemMeta struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Limit   int64  `json:"limit"`
	Members bool   `json:"members"`
}

type jsonCheck struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail"`
}

type jsonEstimate struct {
	P    float64 `json:"p"`
	LCB  float64 `json:"lcb"`
	NEff float64 `json:"n_eff"`
}

type jsonBest struct {
	Q         float64 `json:"q"`
	Buy       int     `json:"buy"`
	Sell      int     `json:"sell"`
	Qty       int     `json:"qty"`
	NetUnit   float64 `json:"net_unit"`
	EProfit   float64 `json:"e_profit"`
	Score     float64 `json:"score"`
	SlotHours float64 `json:"slot_hours"`
	// Source/SpreadAlpha are the chosen plan's provenance (evaluate.PlanSource):
	// "quantile" (QGrid, Q meaningful) or "spread" (wide-grid experiment
	// only, SpreadAlpha meaningful instead of Q). Always "quantile"/0
	// outside the wide-grid experiment.
	Source      string  `json:"source"`
	SpreadAlpha float64 `json:"spread_alpha"`
	// BuyWaitH/HoldH are the two per-item leg times SlotHours is built
	// from: the median wait before the buy fills, and the median hold
	// before the sell fills. Either is null when history shows no such
	// fill, in which case that leg is charged its full window.
	BuyWaitH *float64     `json:"buy_wait_h"`
	HoldH    *float64     `json:"hold_h"`
	PBuy     jsonEstimate `json:"p_buy"`
	PSell    jsonEstimate `json:"p_sell"`
	// EBought is what the order is expected to ACQUIRE, given the buy
	// price is touched: qty is what it asks for. e_profit is paid on
	// e_bought, not on qty. FillH is the median time to fill the WHOLE
	// order (buy_wait_h times only the first unit), null when no history
	// shows a touch; FillComplete is the share of touched history where
	// the order finished inside the buy window. FillCapacity is the
	// ceiling: the units an unbounded order would expect to capture, so
	// anything ordered past it buys slot time and nothing else.
	EBought      float64  `json:"e_bought"`
	FillH        *float64 `json:"fill_h"`
	FillComplete float64  `json:"fill_complete"`
	FillCapacity float64  `json:"fill_capacity"`
	// ESold is what the position is expected to SELL inside the sell
	// window: e_profit pays net_unit on this and charges
	// stuck_markout_frac on e_bought minus it. SellH is the median time to
	// sell the WHOLE position (hold_h times only the first unit), null when
	// no history shows a sell touch; SellComplete is the share of touched
	// history where the position cleared inside the sell window.
	// SellCapacity is the ceiling: the units an unbounded position would
	// expect to shed. When it sits BELOW fill_capacity the sell side is the
	// binding one, and that is the case the sizing search sizes down for.
	ESold        float64  `json:"e_sold"`
	SellH        *float64 `json:"sell_h"`
	SellComplete float64  `json:"sell_complete"`
	SellCapacity float64  `json:"sell_capacity"`
	// SizesConsidered is how many candidate order sizes the sizing search
	// priced before choosing qty. It is what makes "why this size"
	// auditable: the size is the best gp/slot-hour among these, not the
	// output of a formula.
	SizesConsidered int `json:"sizes_considered"`
	// EProfitCompleted/EProfitStuck are the two branches e_profit is the
	// sum of: the round trip that completes and pays net_unit, and the one
	// whose buy fills but whose sell does not and is charged
	// stuck_markout_frac of the buy price. EProfitStuck is <= 0, so
	// e_profit itself can be negative.
	EProfitCompleted   float64 `json:"e_profit_completed"`
	EProfitStuck       float64 `json:"e_profit_stuck"`
	StuckMarkoutFrac   float64 `json:"stuck_markout_frac"`
	PartialMarkoutFrac float64 `json:"partial_markout_frac"`
	MarkPerUnit        float64 `json:"mark_per_unit"`
	// JointExecution is the joint-paths experiment's model at qty, absent
	// on every other arm. When it is present, e_bought, e_sold, e_profit,
	// the two e_profit branches, slot_hours and score above are its values;
	// p_buy, p_sell and the fill_*/sell_* fields stay the marginal legs'
	// audit and are not a bound on score.
	JointExecution *jsonJointExecution `json:"joint_execution,omitempty"`
}

// jsonJointExecution is evaluate.JointExecution: expected units, sold
// profit apart from the Holding valuation, the uncertainty of their sum,
// and mean physical Slot time, all over the same paired paths.
type jsonJointExecution struct {
	Bought           float64 `json:"bought"`
	Sold             float64 `json:"sold"`
	Held             float64 `json:"held"`
	SoldProfit       float64 `json:"sold_profit"`
	HoldingValuation float64 `json:"holding_valuation"`
	EconomicProfit   float64 `json:"economic_profit"`
	ProfitSD         float64 `json:"profit_sd"`
	ProfitLower      float64 `json:"profit_lower"`
	BuySlotHours     float64 `json:"buy_slot_hours"`
	SellSlotHours    float64 `json:"sell_slot_hours"`
	MeanSlotHours    float64 `json:"mean_slot_hours"`
	NoBuyShare       float64 `json:"no_buy_share"`
	Support          struct {
		Paths         int     `json:"paths"`
		NEff          float64 `json:"n_eff"`
		SpanHours     float64 `json:"span_hours"`
		BucketMinutes float64 `json:"bucket_minutes"`
		BuyWindowH    float64 `json:"buy_window_hours"`
		SellWindowH   float64 `json:"sell_window_hours"`
	} `json:"support"`
}

func jointExecutionToJSON(je *evaluate.JointExecution) *jsonJointExecution {
	if je == nil {
		return nil
	}
	out := &jsonJointExecution{
		Bought: je.Bought, Sold: je.Sold, Held: je.Held,
		SoldProfit: je.SoldProfit, HoldingValuation: je.HoldingValuation, EconomicProfit: je.EconomicProfit,
		ProfitSD: je.ProfitSD, ProfitLower: je.ProfitLower,
		BuySlotHours: je.BuySlotH, SellSlotHours: je.SellSlotH, MeanSlotHours: je.SlotH,
		NoBuyShare: je.NoBuyShare,
	}
	out.Support.Paths, out.Support.NEff, out.Support.SpanHours = je.Support.Paths, je.Support.NEff, je.Support.SpanH
	out.Support.BucketMinutes = je.Support.BucketH * 60
	out.Support.BuyWindowH, out.Support.SellWindowH = je.Support.BuyWindowH, je.Support.SellWindowH
	return out
}

type jsonExplainOut struct {
	Context jsonExplainContext `json:"context"`
	// Experiment is the research variant this item was evaluated under,
	// absent for the shipped control.
	Experiment      *evaluate.ExperimentIdentity `json:"experiment,omitempty"`
	Item            jsonItemMeta                 `json:"item"`
	CoverageBid     float64                      `json:"coverage_bid"`
	CoverageAsk     float64                      `json:"coverage_ask"`
	OUSource        string                       `json:"ou_source"`
	Checks          []jsonCheck                  `json:"checks"`
	Best            *jsonBest                    `json:"best"`
	DriftPerHorizon *float64                     `json:"drift_per_horizon"`
	Rejected        *string                      `json:"rejected"`
	// LiveAllocation is the live-rerank or feasible-alternatives
	// experiment's allocation of this item alone, absent on every other arm
	// and for an item the checks rejected.
	LiveAllocation *jsonLiveAllocation `json:"live_allocation,omitempty"`
	// Alternatives is the feasible-alternatives experiment's set of plans,
	// absent on every other arm. retained[0] is best and retained[1] the
	// runner-up.
	Alternatives *jsonAlternatives `json:"alternatives,omitempty"`
}

// jsonAlternatives is evaluate.AlternativeSet: how many plans the price
// grid priced, and every candidate (those plans at their searched size and
// at the Buy limit) in exactly one of three lists. Retained is ranked best
// Score first; the other two keep candidate order.
type jsonAlternatives struct {
	PricedPlans int               `json:"priced_plans"`
	Retained    []jsonAlternative `json:"retained"`
	Dominated   []jsonAlternative `json:"dominated"`
	Infeasible  []jsonAlternative `json:"infeasible"`
}

// jsonAlternative is one plan: its Quote's components, the two economic
// coordinates dominance reads beside e_profit and slot_hours, and its own
// Quote checks.
type jsonAlternative struct {
	Rank            int         `json:"rank,omitempty"`
	Capital         int64       `json:"capital"`
	ResidualHolding float64     `json:"residual_holding"`
	Quote           *jsonBest   `json:"quote"`
	Checks          []jsonCheck `json:"checks"`
}

func alternativesToJSON(set *evaluate.AlternativeSet) *jsonAlternatives {
	if set == nil {
		return nil
	}
	list := func(as []evaluate.Alternative, ranked bool) []jsonAlternative {
		out := make([]jsonAlternative, 0, len(as))
		for i, a := range as {
			j := jsonAlternative{Capital: a.Capital(), ResidualHolding: a.ResidualHolding(),
				Quote: quoteToJSON(&a.Quote), Checks: checksToJSON(a.Checks)}
			if ranked {
				j.Rank = i + 1
			}
			out = append(out, j)
		}
		return out
	}
	return &jsonAlternatives{PricedPlans: len(set.Priced), Retained: list(set.Retained, true),
		Dominated: list(set.Dominated, false), Infeasible: list(set.Infeasible, false)}
}

func checksToJSON(cs []evaluate.Check) []jsonCheck {
	out := make([]jsonCheck, 0, len(cs))
	for _, c := range cs {
		out = append(out, jsonCheck{Name: c.Name, Passed: c.Passed, Detail: c.Detail})
	}
	return out
}

// jsonLiveAllocation is a live allocation of the explained item against
// --gold and --slots and its whole Buy limit: the Capacity reasons that
// changed its plan, never a market rejection, and the Quote it would place,
// every component re-read at the placed size. Placed is null when nothing
// fits; capacity_reasons is never null.
type jsonLiveAllocation struct {
	Gold            int64     `json:"gold"`
	Slots           int       `json:"slots"`
	BuyLimit        int64     `json:"buy_limit"`
	FullQty         int       `json:"full_qty"`
	CapacityReasons []string  `json:"capacity_reasons"`
	Placed          *jsonBest `json:"placed"`
	// Alternative is, under feasible-alternatives, the rank in
	// alternatives.retained of the plan placed.
	Alternative int `json:"alternative,omitempty"`
}

// liveAllocation allocates ev alone under exp against cfg's gold and Slots,
// through the policy the replay runs. Nil for an arm that keeps no Capacity
// account, and for an item that never reaches allocation.
func liveAllocation(exp evaluate.Experiment, ev evaluate.Evaluation, cfg *config.Config) *jsonLiveAllocation {
	c := evaluate.PersonalContext{Gold: cfg.AvailableGold, Slots: cfg.NSlots}
	alloc := evaluate.AllocatePersonalExperiment(exp, []evaluate.Evaluation{ev}, evaluate.ConfigProfile(cfg), c)
	if alloc.Capacity == nil || ev.Rejected() != nil || ev.Best == nil {
		return nil
	}
	out := &jsonLiveAllocation{Gold: c.Gold, Slots: c.Slots, BuyLimit: ev.Item.Limit, FullQty: ev.Best.Qty,
		CapacityReasons: append([]string{}, alloc.Capacity[ev.Item.ID]...)}
	if len(alloc.Picks) == 1 {
		out.Placed = quoteToJSON(&alloc.Picks[0].Quote)
		out.Alternative = alloc.Alternative[ev.Item.ID]
	}
	return out
}

type jsonExplainContext struct {
	UserID      string                 `json:"user_id"`
	CharacterID string                 `json:"character_id"`
	Membership  string                 `json:"membership"`
	F2PWorld    bool                   `json:"f2p_world"`
	UsableSlots int                    `json:"usable_slots"`
	Saved       *savedCharacterContext `json:"saved_character_context,omitempty"`
}

type savedCharacterContext struct {
	RecommendationID int64          `json:"recommendation_id"`
	Membership       string         `json:"membership"`
	F2PWorld         bool           `json:"f2p_world"`
	UsableSlots      int            `json:"usable_slots"`
	AccessDecision   map[string]any `json:"access_decision,omitempty"`
}

func planSourceJSON(s evaluate.PlanSource) string {
	if s == evaluate.PlanSpread {
		return "spread"
	}
	return "quantile"
}

// quoteToJSON is one Quote's components as explain reports them, each read
// at the Quote's own Qty.
func quoteToJSON(b *evaluate.Quote) *jsonBest {
	if b == nil {
		return nil
	}
	best := &jsonBest{
		Q: b.Q, Buy: b.Buy, Sell: b.Sell, Qty: b.Qty, NetUnit: b.NetUnit,
		EProfit: b.EProfit(), Score: b.Score(), SlotHours: b.SlotHours(),
		BuyWaitH: b.BuyWaitH, HoldH: b.RT.HoldH,
		PBuy:             jsonEstimate{P: b.PBuy.P, LCB: b.PBuy.LCB(), NEff: b.PBuy.NEff},
		PSell:            jsonEstimate{P: b.RT.Est.P, LCB: b.RT.Est.LCB(), NEff: b.RT.Est.NEff},
		StuckMarkoutFrac: evaluate.StuckMarkoutFrac, MarkPerUnit: b.MarkPerUnit(),
		PartialMarkoutFrac: evaluate.PartialMarkoutFrac,
		EBought:            b.Units(), FillH: b.FillH, SizesConsidered: b.SizesConsidered,
		FillComplete: b.FillComplete, FillCapacity: b.Fill.Capacity(),
		ESold: b.SoldUnits(), SellH: b.SellH,
		SellComplete: b.SellComplete, SellCapacity: b.SellFill.Capacity(),
		Source: planSourceJSON(b.Source), SpreadAlpha: b.SpreadAlpha,
		JointExecution: jointExecutionToJSON(b.JointExecution()),
	}
	best.EProfitCompleted, best.EProfitStuck = b.ProfitBranches()
	return best
}

func evaluationToJSON(ev evaluate.Evaluation) jsonExplainOut {
	return jsonExplainOut{
		Item:        jsonItemMeta{ID: ev.Item.ID, Name: ev.Item.Name, Limit: ev.Item.Limit, Members: ev.Item.Members},
		CoverageBid: ev.CoverageBid, CoverageAsk: ev.CoverageAsk, OUSource: ev.OUSource,
		Checks: checksToJSON(ev.Checks), Best: quoteToJSON(ev.Best), DriftPerHorizon: ev.DriftPerHorizon,
		Rejected: ev.Rejected(), Alternatives: alternativesToJSON(ev.Alternatives),
	}
}

func newExplainCmd() *cobra.Command {
	var jsonOutput bool
	var userID, characterID string
	var recommendationID int64

	cmd := &cobra.Command{
		Use:   "explain <item>",
		Short: "Show every filter's pass/fail and the fitted levels for one item",
		Args:  cobra.ExactArgs(1),
	}
	cf := addCommonConfigFlags(cmd)
	addPortfolioFlags(cmd, &userID, &characterID)
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Print one JSON object instead of the report")
	expFlags := addExperimentFlags(cmd, "wide-grid")
	cmd.Flags().Int64Var(&recommendationID, "recommendation-id", 0, "Show the saved Character context of this Recommendation")

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		exp, err := expFlags.resolve()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		cfg, err := cf.resolve(cmd)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		owner, err := resolvePortfolioOwner(cfg, userID, characterID)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		view := explainContext(owner)
		view.Membership = "f2p"
		if cf.liveMembers(cmd) {
			view.Membership = "member"
		}
		view.UsableSlots = 3
		view.F2PWorld = cf.f2pWorld
		if cfg.Members {
			view.UsableSlots = 8
		}
		if recommendationID != 0 {
			view.Saved, err = savedExplainContext(cfg, userID, characterID, recommendationID)
			if err != nil {
				return err
			}
		}

		score := func(item evaluate.ItemMeta, s5m, s1h series.MarketSeries, latest *evaluate.Latest, cfg *config.Config, now float64) evaluate.Evaluation {
			return evaluate.EvaluateExperiment(exp, item, s5m, s1h, latest, cfg, now)
		}
		ev, err := evaluateItem(context.Background(), cfg, args[0], score)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if ev == nil {
			if !jsonOutput {
				fmt.Printf("Item not found in /mapping, or its timeseries fetch failed: %q\n", args[0])
			}
			os.Exit(1)
		}

		live := liveAllocation(exp, *ev, cfg)
		if jsonOutput {
			out := evaluationToJSON(*ev)
			out.Context = view
			out.Experiment = exp.Identity()
			out.LiveAllocation = live
			printJSON(out)
			return nil
		}

		fmt.Printf("Account: %s  Character: %s\n", owner.UserID, owner.CharacterID)
		fmt.Printf("Current context: membership %s, F2P world %t, usable Slots %d\n", view.Membership, view.F2PWorld, view.UsableSlots)
		if !exp.IsControl() {
			fmt.Printf("Experiment: %s\n", exp)
		}
		if view.Saved != nil {
			fmt.Printf("Recommendation %d context: membership %s, F2P world %t, usable Slots %d\n",
				view.Saved.RecommendationID, view.Saved.Membership, view.Saved.F2PWorld, view.Saved.UsableSlots)
			if state, ok := view.Saved.AccessDecision["state"].(string); ok {
				fmt.Printf("Recommendation %d access decision: %s\n", view.Saved.RecommendationID, state)
			}
		}
		fmt.Printf("%s (id %d, limit %d) — %s\n", ev.Item.Name, ev.Item.ID, ev.Item.Limit, wikiURL(ev.Item.ID))
		fmt.Printf("Coverage: bid %.0f%%, ask %.0f%% (mean-reversion fit: %s)\n",
			ev.CoverageBid*100, ev.CoverageAsk*100, ev.OUSource)
		fmt.Println("Filter checks — full audit (Rule: checks never truncate)")
		for _, c := range ev.Checks {
			result := "PASS"
			if !c.Passed {
				result = "FAIL"
			}
			fmt.Printf("  %s: %s — %s\n", c.Name, result, c.Detail)
		}
		if ev.Best != nil {
			b := ev.Best
			holdStr := "-"
			if b.RT.HoldH != nil {
				holdStr = fmt.Sprintf("%.1fh", *b.RT.HoldH)
			}
			waitStr := "-"
			if b.BuyWaitH != nil {
				waitStr = fmt.Sprintf("%.1fh", *b.BuyWaitH)
			}
			fillStr := "-"
			if b.FillH != nil {
				fillStr = fmt.Sprintf("%.1fh", *b.FillH)
			}
			sellStr := "-"
			if b.SellH != nil {
				sellStr = fmt.Sprintf("%.1fh", *b.SellH)
			}
			planStr := fmt.Sprintf("q=%.2f", b.Q)
			if b.Source == evaluate.PlanSpread {
				planStr = fmt.Sprintf("spread alpha=%.3f", b.SpreadAlpha)
			}
			fmt.Printf("Chosen %s: buy %d → sell %d, net/unit %.0f, qty %d\n", planStr, b.Buy, b.Sell, b.NetUnit, b.Qty)
			fmt.Printf("  size:        qty %d, the best gp/slot-hr of %d candidate sizes\n", b.Qty, b.SizesConsidered)
			if je := b.JointExecution(); je != nil {
				printJointExecution(b, je)
			} else {
				fmt.Printf("  fill:        expect %.1f of %d units  (capacity %.1f, finishes %.0f%% of the time, full fill %s)\n",
					b.Units(), b.Qty, b.Fill.Capacity(), b.FillComplete*100, fillStr)
				fmt.Printf("  sell:        expect %.1f of %.1f bought units  (capacity %.1f, clears %.0f%% of the time, full sale %s)\n",
					b.SoldUnits(), b.Units(), b.SellFill.Capacity(), b.SellComplete*100, sellStr)
				fmt.Printf("  P(buy):      p_hat %.0f%%  LCB %.0f%%  n_eff %.1f\n", b.PBuy.P*100, b.PBuy.LCB()*100, b.PBuy.NEff)
				fmt.Printf("  P(sell|buy): p_hat %.0f%%  LCB %.0f%%  n_eff %.1f\n", b.RT.Est.P*100, b.RT.Est.LCB()*100, b.RT.Est.NEff)
				completed, stuck := b.ProfitBranches()
				fmt.Printf("  completed:   %s  (sell fills: %.0f%% x net %s)\n",
					fmtGP(completed), b.RT.Est.LCB()*100, fmtGP(b.NetUnit))
				fmt.Printf("  stuck:       %s  (%.1f units unsold; mark-out %s/unit at %.2f%% of buy when the ask is never reached, %s at %.2f%% when it is)\n",
					fmtGP(stuck), b.StuckUnits(),
					fmtGP(b.MarkPerUnit()), evaluate.StuckMarkoutFrac*100,
					fmtGP(b.PartialMarkPerUnit()), evaluate.PartialMarkoutFrac*100)
				fmt.Printf("  E[profit] (LCB): %s  buy-wait %s  hold %s  slot-hours %.1fh  gp/slot-hr %s\n",
					fmtGP(b.EProfit()), waitStr, holdStr, b.SlotHours(), fmtGP(b.Score()))
			}
		}
		if ev.DriftPerHorizon != nil {
			fmt.Printf("  drift_per_horizon: %+.1f gp/horizon\n", *ev.DriftPerHorizon)
		} else {
			fmt.Println("  drift_per_horizon: None (insufficient 1h history)")
		}
		if ev.Rejected() != nil {
			fmt.Printf("REJECTED at: %s\n", *ev.Rejected())
		} else {
			fmt.Println("PASSES all filters.")
		}
		if alts := alternativesToJSON(ev.Alternatives); alts != nil {
			printAlternatives(alts)
		}
		if live != nil {
			printLiveAllocation(live)
		}
		return nil
	}

	return cmd
}

func savedExplainContext(cfg *config.Config, user, character string, id int64) (*savedCharacterContext, error) {
	if id < 1 {
		return nil, fmt.Errorf("--recommendation-id must be positive")
	}
	j, portfolio, err := journal.OpenPortfolio(cfg.JournalPath, "--user", user, "--character", character)
	if err != nil {
		return nil, err
	}
	defer j.Close()
	rec, err := portfolio.GetRecommendation(id)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, fmt.Errorf("Recommendation %d not found for this Character", id)
	}
	value, ok := rec.Config["personal_context"]
	if !ok {
		return nil, nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var context savedCharacterContext
	if err := json.Unmarshal(data, &context); err != nil {
		return nil, err
	}
	context.RecommendationID = id
	if decision, ok := rec.Config["access_decision"].(map[string]any); ok {
		context.AccessDecision = decision
	}
	return &context, nil
}

func explainContext(owner journal.PortfolioOwner) jsonExplainContext {
	return jsonExplainContext{UserID: string(owner.UserID), CharacterID: owner.CharacterID}
}

// printJointExecution is explain's report of a joint-paths quote: the
// paths' support, then units, money and Slot time from the same walk, then
// the Score they make. The marginal touch probabilities are printed as the
// legs' own evidence and labelled as not bounding the Score.
func printJointExecution(b *evaluate.Quote, je *evaluate.JointExecution) {
	sup := je.Support
	fmt.Printf("  paths:       %d paired buy-then-sell paths on %.0fm buckets (buy window %.2fh, sell window %.2fh), n_eff %.1f over %.1fh; %.0f%% bought nothing\n",
		sup.Paths, sup.BucketH*60, sup.BuyWindowH, sup.SellWindowH, sup.NEff, sup.SpanH, je.NoBuyShare*100)
	fmt.Printf("  units:       expect %.1f bought, %.1f sold, %.1f held of %d ordered\n", je.Bought, je.Sold, je.Held, b.Qty)
	fmt.Printf("  sold profit: %s realized  Holding valuation %s  economic %s  (sd %s per path)\n",
		fmtGP(je.SoldProfit), fmtGP(je.HoldingValuation), fmtGP(je.EconomicProfit), fmtGP(je.ProfitSD))
	fmt.Printf("  occupancy:   mean %.2fh buy + %.2fh sell = %.2fh physical Slot time (no sell time on a path that bought nothing)\n",
		je.BuySlotH, je.SellSlotH, je.SlotH)
	fmt.Printf("  P(buy):      p_hat %.0f%%  LCB %.0f%%  n_eff %.1f  (marginal touch evidence, not a bound on the Score)\n",
		b.PBuy.P*100, b.PBuy.LCB()*100, b.PBuy.NEff)
	fmt.Printf("  P(sell|buy): p_hat %.0f%%  LCB %.0f%%  n_eff %.1f  (marginal touch evidence, not a bound on the Score)\n",
		b.RT.Est.P*100, b.RT.Est.LCB()*100, b.RT.Est.NEff)
	fmt.Printf("  E[profit] (lower, z=%.0f): %s  slot-hours %.2fh  gp/slot-hr %s  (sampling bound at this size, not a confidence bound on the searched ratio)\n",
		estimators.WilsonZ, fmtGP(je.ProfitLower), je.SlotH, fmtGP(b.Score()))
}

// printLiveAllocation is explain's report of the live-rerank allocation:
// the context, what was placed against the proposal and why it differs,
// then the placed Quote's own fill, profit and Slot time.
func printLiveAllocation(l *jsonLiveAllocation) {
	reasons := "none"
	if len(l.CapacityReasons) > 0 {
		reasons = strings.Join(l.CapacityReasons, ", ")
	}
	fmt.Printf("Live allocation: gold %s, Slots %d, Buy limit %s\n", commaInt(l.Gold), l.Slots, commaInt(l.BuyLimit))
	p := l.Placed
	if p == nil {
		fmt.Printf("  placed:      nothing of %d units  (Capacity reasons: %s)\n", l.FullQty, reasons)
		return
	}
	fillStr := "-"
	if p.FillH != nil {
		fillStr = fmt.Sprintf("%.2fh", *p.FillH)
	}
	if l.Alternative > 0 {
		fmt.Printf("  placed:      alternative #%d, buy %d → sell %d, qty %d of %d  (Capacity reasons: %s)\n",
			l.Alternative, p.Buy, p.Sell, p.Qty, l.FullQty, reasons)
	} else {
		fmt.Printf("  placed:      qty %d of %d  (Capacity reasons: %s)\n", p.Qty, l.FullQty, reasons)
	}
	fmt.Printf("  at qty %d:   expect %.1f bought, %.1f sold, full fill %s  E[profit] (LCB) %s  slot-hours %.2fh  gp/slot-hr %s\n",
		p.Qty, p.EBought, p.ESold, fillStr, fmtGP(p.EProfit), p.SlotHours, fmtGP(p.Score))
}

// printAlternatives is explain's report of the feasible-alternatives set:
// its size, the chosen plan and the runner-up with the coordinates
// dominance compares, and each infeasible plan with the checks it failed.
func printAlternatives(a *jsonAlternatives) {
	fmt.Printf("Alternatives: %d retained, %d dominated, %d failing a Quote check, of %d priced plans and their Buy-limit boundaries\n",
		len(a.Retained), len(a.Dominated), len(a.Infeasible), a.PricedPlans)
	for i, alt := range a.Retained {
		if i > 1 {
			break
		}
		label := "chosen   "
		if i == 1 {
			label = "runner-up"
		}
		q := alt.Quote
		fmt.Printf("  %s #%d: buy %d → sell %d, qty %d  E[profit] (LCB) %s  capital %s  slot-hours %.2fh  residual Holding %s  gp/slot-hr %s\n",
			label, alt.Rank, q.Buy, q.Sell, q.Qty, fmtGP(q.EProfit), commaInt(alt.Capital), q.SlotHours, fmtGP(alt.ResidualHolding), fmtGP(q.Score))
	}
	for _, alt := range a.Infeasible {
		var failed []string
		for _, c := range alt.Checks {
			if !c.Passed {
				failed = append(failed, c.Name)
			}
		}
		fmt.Printf("  infeasible:   buy %d → sell %d, qty %d fails %s\n", alt.Quote.Buy, alt.Quote.Sell, alt.Quote.Qty, strings.Join(failed, ", "))
	}
}
