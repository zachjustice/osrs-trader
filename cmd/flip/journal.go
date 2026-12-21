package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

// newJournalCmd is the operator-only journal maintenance group.
func newJournalCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "journal",
		Short: "Operator-only journal maintenance",
	}
	cmd.AddCommand(newJournalUpgradeCmd(), newJournalBackupCmd(), newJournalExportResearchCmd())
	return cmd
}

// newJournalUpgradeCmd upgrades a journal whose trading records predate
// Characters. Every other command refuses such a journal rather than guess
// whose records they are; this one takes the answer from the operator: the
// Account, the RuneLite account hash from the Plugin's local binding, and the
// Character's display name. The upgrade itself still runs on open, after the
// usual checked backup.
func newJournalUpgradeCmd() *cobra.Command {
	var configPath, userID, accountHash, displayName string
	cmd := &cobra.Command{
		Use:   "upgrade",
		Short: "Upgrade a journal from before Characters, attributing its trading records to one named Character",
	}
	cmd.Flags().StringVarP(&configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	addUserFlag(cmd, &userID)
	cmd.Flags().StringVar(&accountHash, "account-hash", "", "RuneLite account hash of the Character that made the existing trades, as a decimal string")
	cmd.Flags().StringVar(&displayName, "display-name", "", "Display name of that Character")

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		cfg, err := resolveConfig(configPath, 0, false, 0, false, nil)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		owner, err := requireAccountID(userID)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		hash, err := journal.ParseAccountHash(accountHash)
		if err != nil {
			fmt.Fprintln(os.Stderr, "--account-hash must be the RuneLite account hash in decimal, exactly as the Plugin's local binding stores it")
			os.Exit(1)
		}
		mapping, err := journal.NewLegacyCharacterMapping(owner, hash, displayName)
		if err != nil {
			fmt.Fprintln(os.Stderr, "--display-name is required and must be at most 64 characters")
			os.Exit(1)
		}
		j, err := journal.Open(cfg.JournalPath, journal.WithLegacyCharacterMapping(mapping))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer j.Close()
		fmt.Printf("journal %s is at schema version %d; its trading records belong to %s's Character %q\n",
			cfg.JournalPath, journal.SchemaVersion, owner, displayName)
		return nil
	}
	return cmd
}
