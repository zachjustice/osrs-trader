package main

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

// newJournalExportResearchCmd writes the pseudonymized research export
// (journal.ExportResearch): every Account's trading record under ids drawn
// fresh for this export, with nothing that identifies a person, so agents
// can read it. Personal commands run on it with --user set to one of the
// pseudonyms its manifest lists.
func newJournalExportResearchCmd() *cobra.Command {
	var configPath, outPath string
	cmd := &cobra.Command{
		Use:   "export-research",
		Short: "Write a pseudonymized copy of every Account's trading record for agent research",
		Long: "Snapshots journal.db as `flip journal backup` does, then writes to --out a journal at the current " +
			"schema version holding only allowlisted trading tables and columns, with every Account, Character, " +
			"Linked device, Offer, Observation and Decision id replaced by a random id new to this export. " +
			"Emails, names, credentials, sessions, tokens, billing and free text are left out. A manifest " +
			"(--out plus .manifest.json) records the export time, schema version, row counts, the " +
			"pseudonymous Account ids and the export's SHA-256. Both files are staged privately and published " +
			"only once checked, the database last. Neither file may exist; a manifest left without its " +
			"database by an interrupted export is replaced. The journal is never written.",
		Args: cobra.NoArgs,
	}
	cmd.Flags().StringVarP(&configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	cmd.Flags().StringVar(&outPath, "out", "", "new file the export is written to")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		cmd.SilenceUsage = true
		if outPath == "" {
			return errors.New("--out is required: the new file the research export is written to")
		}
		cfg, err := resolveConfig(configPath, 0, false, 0, false, nil)
		if err != nil {
			return err
		}
		// A signal interrupts the export instead of killing the process, so
		// the plaintext snapshot and the partial export are still removed.
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		m, err := journal.ExportResearch(ctx, cfg.JournalPath, outPath, nowMillis())
		if err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "research export %s: schema version %d, %d Account(s); manifest %s\n",
			outPath, m.SchemaVersion, len(m.Accounts), journal.ResearchManifestPath(outPath))
		return nil
	}
	return cmd
}
