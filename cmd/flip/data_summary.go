package main

import (
	"context"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/zachjustice/quality-flipping-algorithm/internal/datasummary"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
)

type jsonDataSummary struct {
	Inputs  []datasummary.Input `json:"inputs"`
	Market  datasummary.Market  `json:"market"`
	Journal datasummary.Journal `json:"journal"`
}

func newDataSummaryCmd() *cobra.Command {
	var marketPath, journalPath, userID string
	var jsonOutput bool
	cmd := &cobra.Command{
		Use:   "data-summary",
		Short: "Summarize how much market and journal data a strategy comparison would use",
		Long: "data-summary reads market.db and one Account's journal and changes neither.\n" +
			"It reports the market's covered period and every gap in collection, each\n" +
			"item's per-side usable share of that period, and the Account's Quotes,\n" +
			"Exposures, Decisions, Offers and matched lots over all its Characters, split\n" +
			"by Offer origin, semantics and tier. A timestamp counts as collected as in\n" +
			"backtest; Exposures and Offer contexts are counted as in calibrate-fill.\n" +
			"Supply completed, self-contained SQLite backups and keep them stable for the\n" +
			"entire run. Upgrade an older journal working copy before archiving and hashing\n" +
			"it. Each input file's SHA-256 identifies the bytes used.",
	}
	cmd.Flags().StringVar(&marketPath, "market-db", "", "Path to a self-contained market SQLite backup (required)")
	cmd.Flags().StringVar(&journalPath, "journal-db", "", "Path to a self-contained journal SQLite backup (required)")
	_ = cmd.MarkFlagRequired("market-db")
	_ = cmd.MarkFlagRequired("journal-db")
	addUserFlag(cmd, &userID)
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Print one JSON object instead of the report")

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		var inputs []datasummary.Input
		for _, in := range []struct{ role, path string }{{"market", marketPath}, {"journal", journalPath}} {
			sums, err := datasummary.Checksums(in.role, in.path)
			if err != nil {
				return err
			}
			inputs = append(inputs, sums...)
		}

		st, err := store.OpenExistingReadOnly(marketPath)
		if err != nil {
			return err
		}
		defer st.Close()
		market, err := datasummary.SummarizeMarket(st)
		if err != nil {
			return err
		}
		j, u, err := journal.OpenForUserReadOnly(journalPath, "--user", userID)
		if err != nil {
			return err
		}
		defer j.Close()
		personal, err := datasummary.SummarizeJournal(context.Background(), u)
		if err != nil {
			return err
		}

		if jsonOutput {
			printJSON(jsonDataSummary{Inputs: inputs, Market: market, Journal: personal})
			return nil
		}
		printDataSummary(inputs, market, personal)
		return nil
	}
	return cmd
}

func utcTS(ts int64) string { return time.Unix(ts, 0).UTC().Format(time.RFC3339) }

func formatSummaryContext(c datasummary.Context) string {
	if c.Semantics == nil {
		return "unlinked"
	}
	return fmt.Sprintf("semantics=%d tier=%dm", *c.Semantics, *c.TierMinutes)
}

func printDataSummary(inputs []datasummary.Input, m datasummary.Market, p datasummary.Journal) {
	fmt.Println("inputs:")
	for _, in := range inputs {
		fmt.Printf("  %-12s sha256=%s bytes=%d %s\n", in.Role, in.SHA256, in.Bytes, in.Path)
	}

	fmt.Println("market:")
	if m.FirstTS == nil {
		fmt.Println("  no collected data")
	} else {
		fmt.Printf("  period %s .. %s (%d..%d)\n", utcTS(*m.FirstTS), utcTS(*m.LastTS), *m.FirstTS, *m.LastTS)
		fmt.Printf("  timestamps expected=%d collected=%d missing=%d\n", m.Expected, m.Collected, m.Expected-m.Collected)
	}
	fmt.Printf("  basis: %s\n", m.Basis)
	fmt.Printf("  gaps: %d\n", len(m.Gaps))
	for _, g := range m.Gaps {
		fmt.Printf("    %s .. %s (%d..%d) missing=%d\n", utcTS(g.FromTS), utcTS(g.ToTS), g.FromTS, g.ToTS, g.Missing)
	}
	fmt.Printf("  items: %d (usable = a price and at least one unit of volume on that side)\n", len(m.Items)/2)
	fmt.Printf("    %8s %-4s %8s %8s %7s\n", "item", "side", "rows", "usable", "share")
	for _, it := range m.Items {
		fmt.Printf("    %8d %-4s %8d %8d %6.1f%%\n", it.ItemID, it.Side, it.Rows, it.Usable, it.Share*100)
	}

	fmt.Printf("journal: account %s, characters %v\n", p.UserID, p.Characters)
	fmt.Printf("  quotes total=%d\n", p.Quotes.Total)
	for _, c := range p.Quotes.Split {
		fmt.Printf("    %-26s %d\n", formatSummaryContext(c.Context), c.Count)
	}
	fmt.Printf("  exposures total=%d (repeated served polls of one Market snapshot are one Exposure)\n", p.Exposures.Total)
	for _, c := range p.Exposures.Split {
		fmt.Printf("    %-26s %d\n", formatSummaryContext(c.Context), c.Count)
	}
	fmt.Printf("  decisions total=%d\n", p.Decisions.Total)
	for _, c := range p.Decisions.Split {
		fmt.Printf("    %-26s %-6s %d\n", formatSummaryContext(c.Context), c.Action, c.Count)
	}
	fmt.Printf("  offers total=%d\n", p.Offers.Total)
	for _, c := range p.Offers.Split {
		fmt.Printf("    %-8s %-26s %d\n", c.Origin, formatSummaryContext(c.Context), c.Count)
	}
	fmt.Printf("  matched lots total=%d (context of the buy Offer)\n", p.MatchedLots.Total)
	for _, c := range p.MatchedLots.Split {
		fmt.Printf("    buy=%-8s sell=%-8s %-26s %d\n", c.BuyOrigin, c.SellOrigin, formatSummaryContext(c.Context), c.Count)
	}
}
