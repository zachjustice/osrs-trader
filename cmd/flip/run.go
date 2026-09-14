package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/clock"
	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/grade"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/tradelog/flipcopilot"
)

// -- run --json contract --

type jsonLive struct {
	OpenOffers     int   `json:"open_offers"`
	CommittedGold  int64 `json:"committed_gold"`
	RemainingGold  int64 `json:"remaining_gold"`
	RemainingSlots int   `json:"remaining_slots"`
}

type jsonShortlistRow struct {
	ItemID    int64    `json:"item_id"`
	Name      string   `json:"name"`
	Members   bool     `json:"members"`
	BuyLimit  int64    `json:"buy_limit"`
	Buy       int      `json:"buy"`
	Sell      int      `json:"sell"`
	Qty       int      `json:"qty"`
	FullFlow  float64  `json:"full_flow"`
	Capital   int64    `json:"capital"`
	NetUnit   float64  `json:"net_unit"`
	EProfit   float64  `json:"e_profit"`
	Score     float64  `json:"score"`
	HoldH     *float64 `json:"hold_h"`
	HalfLifeH *float64 `json:"half_life_h"`
	Q         float64  `json:"q"`
	// Source/SpreadAlpha are the chosen plan's provenance (evaluate.PlanSource):
	// "quantile" (QGrid, the default) or "spread" (--wide-grid only, a
	// SpreadAlphas-anchored level; SpreadAlpha carries which fraction).
	// Always "quantile"/0 when --wide-grid is not set.
	Source      string  `json:"source"`
	SpreadAlpha float64 `json:"spread_alpha"`
}

type jsonHolding struct {
	ItemID     int64   `json:"item_id"`
	Name       string  `json:"name"`
	Qty        int64   `json:"qty"`
	AvgCost    float64 `json:"avg_cost"`
	Ask        int64   `json:"ask"`
	NetUnit    float64 `json:"net_unit"`
	PFillSell  float64 `json:"p_fill_sell"`
	Underwater bool    `json:"underwater"`
	NoData     bool    `json:"no_data"`
}

type jsonRunOut struct {
	Evaluated int                `json:"evaluated"`
	Passed    int                `json:"passed"`
	Live      *jsonLive          `json:"live"`
	Shortlist []jsonShortlistRow `json:"shortlist"`
	Holdings  []jsonHolding      `json:"holdings"`
	// RunID is the journaled run's opaque, database-allocated identity;
	// CreatedAtMs is when the run happened. They are separate fields
	// because they are separate facts: no consumer should ever have to read
	// an identifier as a timestamp, which the old unix-second run id
	// invited. Both are null when the run was not journaled.
	RunID       *int64 `json:"run_id"`
	CreatedAtMs *int64 `json:"created_at_ms"`
}

// planSourceJSON renders evaluate.PlanSource the way the CLI's JSON/prose
// outputs spell a Quote's provenance: "quantile" for the default QGrid
// plans, "spread" for --wide-grid's SpreadAlphas-anchored plans.
func planSourceJSON(s evaluate.PlanSource) string {
	if s == evaluate.PlanSpread {
		return "spread"
	}
	return "quantile"
}

func shortlistRowToJSON(ev evaluate.Evaluation, q evaluate.Quote) jsonShortlistRow {
	return jsonShortlistRow{
		ItemID: ev.Item.ID, Name: ev.Item.Name, Members: ev.Item.Members, BuyLimit: ev.Item.Limit,
		Buy: q.Buy, Sell: q.Sell, Qty: q.Qty,
		FullFlow: q.FullFlow, Capital: int64(q.Buy) * int64(q.Qty), NetUnit: q.NetUnit,
		EProfit: q.EProfit(), Score: q.Score(), HoldH: q.RT.HoldH, HalfLifeH: ev.HalfLifeH, Q: q.Q,
		Source: planSourceJSON(q.Source), SpreadAlpha: q.SpreadAlpha,
	}
}

func sellAdviceToJSON(s evaluate.SellAdvice) jsonHolding {
	return jsonHolding{
		ItemID: s.ID, Name: s.Name, Qty: s.Qty, AvgCost: s.AvgCost, Ask: s.Ask,
		NetUnit: s.NetUnit, PFillSell: s.PFillSell, Underwater: s.Underwater, NoData: s.NoData,
	}
}

func liveSummaryToJSON(ls *liveSummary) *jsonLive {
	if ls == nil {
		return nil
	}
	return &jsonLive{OpenOffers: ls.OpenOffers, CommittedGold: ls.CommittedGold,
		RemainingGold: ls.RemainingGold, RemainingSlots: ls.RemainingSlots}
}

func runToJSON(evaluated []evaluate.Evaluation, picks []evaluate.Pick, ls *liveSummary,
	runID, createdAtMs *int64, sells []evaluate.SellAdvice) jsonRunOut {
	passed := 0
	for _, e := range evaluated {
		if e.Rejected() == nil {
			passed++
		}
	}
	shortlist := make([]jsonShortlistRow, 0, len(picks))
	for _, p := range picks {
		shortlist = append(shortlist, shortlistRowToJSON(p.Eval, p.Quote))
	}
	holdings := make([]jsonHolding, 0, len(sells))
	for _, s := range sells {
		holdings = append(holdings, sellAdviceToJSON(s))
	}
	return jsonRunOut{
		Evaluated: len(evaluated), Passed: passed, Live: liveSummaryToJSON(ls),
		Shortlist: shortlist, Holdings: holdings, RunID: runID, CreatedAtMs: createdAtMs,
	}
}

func printJSON(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return
	}
	fmt.Println(string(b))
}

// -- prose report ------------------------------------------------------------

func printShortlist(picks []evaluate.Pick, sells []evaluate.SellAdvice, cfg *config.Config, ls *liveSummary) {
	if len(picks) == 0 {
		if ls != nil {
			fmt.Printf("No items fit your remaining gold/slots this cycle (%s / %d slots free).\n",
				fmtGP(float64(ls.RemainingGold)), ls.RemainingSlots)
		} else {
			fmt.Println("No items passed all filters this cycle. Consider loosening min_profit_per_slot or min_net_margin.")
		}
	} else {
		goldLabel := fmtGP(float64(cfg.AvailableGold))
		title := "Flip shortlist"
		if ls != nil {
			goldLabel = fmtGP(float64(ls.RemainingGold))
			title = "Live session"
		}
		fmt.Printf("%s — buy %sh / sell %sh, gold %s\n", title, trimFloat(cfg.HorizonHours), trimFloat(cfg.SellWindowHours), goldLabel)
		fmt.Println("Item\tBuy\tSell\tQty\tFlow\tCapital\tNet/u\tE[profit]\tgp/slot-hr\tHold\tHL(h)\tq")
		for _, p := range picks {
			ev, q := p.Eval, p.Quote
			holdStr := "-"
			if q.RT.HoldH != nil {
				holdStr = fmt.Sprintf("%.1fh", *q.RT.HoldH)
			}
			hlStr := "-"
			if ev.HalfLifeH != nil {
				hlStr = fmt.Sprintf("%.1f", *ev.HalfLifeH)
			}
			fmt.Printf("%s\t%d\t%d\t%d\t%.0f\t%s\t%s\t%s\t%s\t%s\t%s\t%.1f\n",
				ev.Item.Name, q.Buy, q.Sell, q.Qty, q.FullFlow, fmtGP(float64(q.Buy)*float64(q.Qty)),
				fmtGP(q.NetUnit), fmtGP(q.EProfit()), fmtGP(q.Score()), holdStr, hlStr, q.Q)
		}
		if ls != nil {
			fmt.Printf("%d items sized to fit TOGETHER in what's left: %s / %d slots free (%d GE offer(s) already open, %s tied up in them).\n",
				len(picks), fmtGP(float64(ls.RemainingGold)), ls.RemainingSlots, ls.OpenOffers, fmtGP(float64(ls.CommittedGold)))
		} else {
			fmt.Printf("%d items ranked by gp/slot-hr. Each row is sized independently against your %s.\n",
				len(picks), fmtGP(float64(cfg.AvailableGold)))
		}
		for _, p := range picks {
			fmt.Printf("  %s — %s\n", p.Eval.Item.Name, wikiURL(p.Eval.Item.ID))
		}
	}

	if len(sells) > 0 {
		fmt.Println("SELL — held positions")
		fmt.Println("Item\tQty\tAvg cost\tAsk\tNet/u\tP(sell)\tFlag")
		for _, s := range sells {
			flag := ""
			if s.NoData {
				flag = "NO DATA"
			} else if s.Underwater {
				flag = "UNDERWATER"
			}
			if s.NoData {
				fmt.Printf("%s\t%d\t%.0f\t-\t-\t-\t%s\n", s.Name, s.Qty, s.AvgCost, flag)
			} else {
				fmt.Printf("%s\t%d\t%.0f\t%d\t%s\t%.0f%%\t%s\n", s.Name, s.Qty, s.AvgCost, s.Ask, fmtGP(s.NetUnit), s.PFillSell*100, flag)
			}
		}
	}
}

// printCalibrationFooter prints how this Account's own past suggestions
// actually turned out. It reads only that Account's rows: a calibration
// number pooled across a shared journal would describe nobody's strategy,
// and would quietly tell one operator that somebody else's fills were
// theirs.
func printCalibrationFooter(cfg *config.Config, owner auth.UserID) {
	graded, _, err := grade.GradeAll(cfg, owner, nil, clock.Now())
	if err != nil || len(graded) == 0 {
		return
	}
	summ := grade.CalibrationSummarize(graded)
	if summ.N == 0 {
		return
	}
	fmt.Printf("Latest calibration (%d scored): P(buy) pred %.0f%% real %.0f%%  P(sell|buy) pred %.0f%% real %.0f%%\n",
		summ.N, summ.PredPBuy*100, summ.RealPBuy*100, summ.PredPSell*100, summ.RealPSell*100)
}

// -- CSV writer --------------------------------------------------------------

var runCSVHeader = []string{
	"item", "id", "buy", "sell", "qty", "full_flow", "capital", "net_unit",
	"e_profit", "score", "hold_h", "slot_hours",
	"p_buy", "p_sell", "p_buy_lcb", "p_sell_lcb",
	"n_eff_buy", "n_eff_sell", "half_life_h", "drift", "q", "wiki",
}

func writeRunCSV(path string, picks []evaluate.Pick) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	defer w.Flush()
	if err := w.Write(runCSVHeader); err != nil {
		return err
	}
	for _, p := range picks {
		ev, q := p.Eval, p.Quote
		holdH := ""
		if q.RT.HoldH != nil {
			holdH = formatFloat(round2(*q.RT.HoldH))
		}
		halfLife := ""
		if ev.HalfLifeH != nil {
			halfLife = formatFloat(round2(*ev.HalfLifeH))
		}
		drift := ""
		if ev.DriftPerHorizon != nil {
			drift = formatFloat(round1(*ev.DriftPerHorizon))
		}
		row := []string{
			ev.Item.Name, strconv.FormatInt(ev.Item.ID, 10),
			strconv.Itoa(q.Buy), strconv.Itoa(q.Sell), strconv.Itoa(q.Qty),
			formatFloat(round1(q.FullFlow)),
			strconv.FormatInt(int64(q.Buy)*int64(q.Qty), 10),
			formatFloat(round1(q.NetUnit)),
			formatFloat(math.Round(q.EProfit())),
			formatFloat(math.Round(q.Score())),
			holdH,
			formatFloat(round2(q.SlotHours())),
			formatFloat(round3(q.PBuy.P)),
			formatFloat(round3(q.RT.Est.P)),
			formatFloat(round3(q.PBuy.LCB())),
			formatFloat(round3(q.RT.Est.LCB())),
			formatFloat(round2(q.PBuy.NEff)),
			formatFloat(round2(q.RT.Est.NEff)),
			halfLife,
			drift,
			formatFloat(q.Q),
			wikiURL(ev.Item.ID),
		}
		if err := w.Write(row); err != nil {
			return err
		}
	}
	return nil
}

// -- command ------------------------------------------------------------

func newRunCmd() *cobra.Command {
	var userID string
	var csvOut string
	var noJournal bool
	var live bool
	var jsonOutput bool
	var wideGrid bool

	cmd := &cobra.Command{
		Use:   "run",
		Short: "Produce the ranked flip shortlist for this cycle",
	}
	cf := addCommonConfigFlags(cmd)
	addUserFlag(cmd, &userID)
	cmd.Flags().StringVar(&csvOut, "csv", "", "Also write shortlist to CSV")
	cmd.Flags().BoolVar(&noJournal, "no-journal", false, "Do not journal the shortlist to journal.db")
	cmd.Flags().BoolVar(&live, "live", false, "Session mode: size a real shopping list against gold/slots still free")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Print one JSON object instead of the report")
	cmd.Flags().BoolVar(&wideGrid, "wide-grid", false, "Experiment: price each item over the wide spread-anchored grid (QGrid unioned with spread-anchored plans), not QGrid alone")

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		cfg, err := cf.resolve(cmd)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}

		// `flip run` touches personal journal records in three places: the
		// live import reads this Account's open offers, journaling writes
		// its run, and the calibration footer reads its past ones. Any one
		// of those makes an explicit owner mandatory, and it is resolved
		// HERE -- before the market work, before anything is written --
		// because failing after a two-minute pipeline run would be a
		// miserable way to learn about a typo. A browse-only run that
		// journals nothing needs no owner at all, and does not ask for one.
		touchesJournal := live || !noJournal
		var runJournal *journal.Journal
		var owner *journal.UserJournal
		if touchesJournal {
			runJournal, owner, err = resolveOwner(cfg, userID)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			defer runJournal.Close()
		}

		var remainingGold *int64
		var remainingSlots *int
		var ls *liveSummary
		if live {
			// nil gate: `flip run --live` is one-shot, so it has no earlier
			// import in this process to trust and must always re-read.
			rg, rs, summ, err := liveRemaining(cfg, flipcopilot.DefaultLivePath, flipcopilot.DefaultBackupPath, nil, owner)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			remainingGold, remainingSlots, ls = &rg, &rs, &summ
			if !jsonOutput {
				fmt.Printf("Live: %d GE offer(s) open, %s committed -> %s / %d slots free.\n",
					summ.OpenOffers, fmtGP(float64(summ.CommittedGold)), fmtGP(float64(rg)), rs)
			}
			if rs == 0 {
				if jsonOutput {
					printJSON(runToJSON(nil, nil, ls, nil, nil, nil))
				} else {
					fmt.Println("No GE slots free — every slot is already in an open offer.")
				}
				return nil
			}
		}

		var logf func(string)
		if !jsonOutput {
			logf = func(s string) { fmt.Println(s) }
		}
		var recentBuys map[int64]int64
		if ls != nil {
			recentBuys = ls.RecentBuys
		}
		result, err := runPipeline(context.Background(), cfg, logf, remainingGold, remainingSlots, recentBuys, wideGrid)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}

		if !jsonOutput {
			passed := 0
			for _, e := range result.Evaluated {
				if e.Rejected() == nil {
					passed++
				}
			}
			fmt.Printf("Evaluated %d items; %d passed filters.\n", len(result.Evaluated), passed)
			printShortlist(result.Picks, result.Sells, cfg, ls)
		}

		var runID, createdAtMs *int64
		if !noJournal && len(result.Picks) > 0 {
			journaled := result.Picks
			if len(journaled) > cfg.NSlots {
				journaled = journaled[:cfg.NSlots]
			}
			rows := make([]journal.Suggestion, 0, len(journaled))
			for _, p := range journaled {
				sw := cfg.SellWindowHours
				pBuyLCB := p.Quote.PBuy.LCB()
				pSellLCB := p.Quote.RT.Est.LCB()
				essBuy := p.Quote.PBuy.NEff
				essSell := p.Quote.RT.Est.NEff
				rows = append(rows, journal.Suggestion{
					ItemID: p.Eval.Item.ID, Name: p.Eval.Item.Name,
					BuyPrice: int64(p.Quote.Buy), SellPrice: int64(p.Quote.Sell), Qty: int64(p.Quote.Qty),
					NetUnit: p.Quote.NetUnit, EProfit: p.Quote.EProfit(),
					PBuy: p.Quote.PBuy.P, PSell: p.Quote.RT.Est.P,
					PBuyLCB: &pBuyLCB, PSellLCB: &pSellLCB,
					EssBuy: &essBuy, EssSell: &essSell,
					Q: p.Quote.Q, HorizonHours: cfg.HorizonHours,
					SellWindowHours: &sw, ExpectedHoldH: p.Quote.RT.HoldH,
					ExpectedBuyWaitH: p.Quote.BuyWaitH,
				})
			}
			// The invocation clock is the run's event time, and the
			// database chooses its identity: two `flip run` calls in the
			// same millisecond are two records, which is exactly what the
			// old timestamp-as-identity scheme could not represent.
			// score_generated_at_ms stays NULL -- this path scores and
			// records in one breath, so there is no separate snapshot time
			// to report, and inventing one would be a fact this run does
			// not have.
			created := nowMS()
			rid, err := owner.RecordRun(journal.RunRecord{
				CreatedAtMs: created,
				Source:      journal.SourceCLI,
				GitSHA:      gitSHA(),
				Semantics:   int64(cliSemantics),
				Config:      config.ToJSONMap(cfg),
			}, rows)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			runID, createdAtMs = &rid, &created
			if !jsonOutput {
				fmt.Printf("Journaled %d suggestions (run_id=%d); grade after %sh with `flip grade`.\n",
					len(journaled), rid, trimFloat(cfg.HorizonHours))
				printCalibrationFooter(cfg, owner.UserID())
			}
		}

		if csvOut != "" {
			if err := writeRunCSV(csvOut, result.Picks); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			if !jsonOutput {
				fmt.Printf("Wrote %s\n", csvOut)
			}
		}

		if jsonOutput {
			printJSON(runToJSON(result.Evaluated, result.Picks, ls, runID, createdAtMs, result.Sells))
		}
		return nil
	}

	return cmd
}
