package main

import (
	"context"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/zachjustice/osrs-trader/internal/evaluate"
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
	// BuyWaitH/HoldH are the two per-item leg times SlotHours is built
	// from: the median wait before the buy fills, and the median hold
	// before the sell fills. Either is null when history shows no such
	// fill, in which case that leg is charged its full window.
	BuyWaitH *float64     `json:"buy_wait_h"`
	HoldH    *float64     `json:"hold_h"`
	PBuy     jsonEstimate `json:"p_buy"`
	PSell    jsonEstimate `json:"p_sell"`
	// EProfitCompleted/EProfitStuck are the two branches e_profit is the
	// sum of: the round trip that completes and pays net_unit, and the one
	// whose buy fills but whose sell does not and is charged
	// stuck_markout_frac of the buy price. EProfitStuck is <= 0, so
	// e_profit itself can be negative.
	EProfitCompleted float64 `json:"e_profit_completed"`
	EProfitStuck     float64 `json:"e_profit_stuck"`
	StuckMarkoutFrac float64 `json:"stuck_markout_frac"`
	MarkPerUnit      float64 `json:"mark_per_unit"`
}

type jsonExplainOut struct {
	Item            jsonItemMeta `json:"item"`
	CoverageBid     float64      `json:"coverage_bid"`
	CoverageAsk     float64      `json:"coverage_ask"`
	OUSource        string       `json:"ou_source"`
	Checks          []jsonCheck  `json:"checks"`
	Best            *jsonBest    `json:"best"`
	DriftPerHorizon *float64     `json:"drift_per_horizon"`
	Rejected        *string      `json:"rejected"`
}

func evaluationToJSON(ev evaluate.Evaluation) jsonExplainOut {
	var best *jsonBest
	if ev.Best != nil {
		b := ev.Best
		best = &jsonBest{
			Q: b.Q, Buy: b.Buy, Sell: b.Sell, Qty: b.Qty, NetUnit: b.NetUnit,
			EProfit: b.EProfit(), Score: b.Score(), SlotHours: b.SlotHours,
			BuyWaitH: b.BuyWaitH, HoldH: b.RT.HoldH,
			PBuy:             jsonEstimate{P: b.PBuy.P, LCB: b.PBuy.LCB(), NEff: b.PBuy.NEff},
			PSell:            jsonEstimate{P: b.RT.Est.P, LCB: b.RT.Est.LCB(), NEff: b.RT.Est.NEff},
			StuckMarkoutFrac: evaluate.StuckMarkoutFrac, MarkPerUnit: b.MarkPerUnit(),
		}
		best.EProfitCompleted, best.EProfitStuck = b.ProfitBranches()
	}
	checks := make([]jsonCheck, 0, len(ev.Checks))
	for _, c := range ev.Checks {
		checks = append(checks, jsonCheck{Name: c.Name, Passed: c.Passed, Detail: c.Detail})
	}
	return jsonExplainOut{
		Item:        jsonItemMeta{ID: ev.Item.ID, Name: ev.Item.Name, Limit: ev.Item.Limit, Members: ev.Item.Members},
		CoverageBid: ev.CoverageBid, CoverageAsk: ev.CoverageAsk, OUSource: ev.OUSource,
		Checks: checks, Best: best, DriftPerHorizon: ev.DriftPerHorizon, Rejected: ev.Rejected(),
	}
}

func newExplainCmd() *cobra.Command {
	var jsonOutput bool

	cmd := &cobra.Command{
		Use:   "explain <item>",
		Short: "Show every filter's pass/fail and the fitted levels for one item",
		Args:  cobra.ExactArgs(1),
	}
	cf := addCommonConfigFlags(cmd)
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Print one JSON object instead of the report")

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		cfg, err := cf.resolve(cmd)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}

		ev, err := evaluateItem(context.Background(), cfg, args[0])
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

		if jsonOutput {
			printJSON(evaluationToJSON(*ev))
			return nil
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
			fmt.Printf("Chosen q=%.2f: buy %d → sell %d, net/unit %.0f, qty %d\n", b.Q, b.Buy, b.Sell, b.NetUnit, b.Qty)
			fmt.Printf("  P(buy):      p_hat %.0f%%  LCB %.0f%%  n_eff %.1f\n", b.PBuy.P*100, b.PBuy.LCB()*100, b.PBuy.NEff)
			fmt.Printf("  P(sell|buy): p_hat %.0f%%  LCB %.0f%%  n_eff %.1f\n", b.RT.Est.P*100, b.RT.Est.LCB()*100, b.RT.Est.NEff)
			completed, stuck := b.ProfitBranches()
			fmt.Printf("  completed:   %s  (sell fills: %.0f%% x net %s)\n",
				fmtGP(completed), b.RT.Est.LCB()*100, fmtGP(b.NetUnit))
			fmt.Printf("  stuck:       %s  (sell does not: %.0f%% x mark-out %s/unit, %.2f%% of buy)\n",
				fmtGP(stuck), (1-b.RT.Est.LCB())*100, fmtGP(b.MarkPerUnit()), evaluate.StuckMarkoutFrac*100)
			fmt.Printf("  E[profit] (LCB): %s  buy-wait %s  hold %s  slot-hours %.1fh  gp/slot-hr %s\n",
				fmtGP(b.EProfit()), waitStr, holdStr, b.SlotHours, fmtGP(b.Score()))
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
		return nil
	}

	return cmd
}
