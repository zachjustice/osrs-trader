// Command import-offer-history is a THROWAWAY, run-once script. Delete this
// directory after the operator's Offer History File has been carried over.
//
// It is deliberately not a `flip` subcommand, has no HTTP equivalent, and is
// not e2e-tested: the shared server never reads an Offer History File.
//
// Usage:
//
//	go run ./cmd/import-offer-history -user <account-id> [-character <id>] -file ~/.runelite/flipcopilot/trades.json
//
// -user and -file are required (get the id from `flip accounts list`);
// -character names the Character to import into when the Account has
// several, and -journal overrides the journal.db path. The file is parsed
// with the existing legacy parser (legacyoffers.ParsePluginJSON) and written
// only through the Character-scoped journal repository, as origin=imported Offers with no
// device, via the same monotonic merge and adoption pairing live uploads
// use (journal.Offers.MergeImported). A record only ever establishes or
// advances an Offer, so running it twice, or over Offers the journal already
// holds at or beyond the file's progress, changes nothing. The file is only
// read, never modified. Run it once per file (e.g. trades.json, then
// trades.backup.json if the backup holds anything the live file lacks).
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/zachjustice/quality-flipping-algorithm/internal/clock"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/tradelog/legacyoffers"
)

func main() {
	userID := flag.String("user", "", "account id to import into (required; see `flip accounts list`)")
	characterID := flag.String("character", "", "app identifier of the Character to import into (required when the Account has several)")
	file := flag.String("file", "", "Offer History File to read (required)")
	journalPath := flag.String("journal", journal.DefaultJournalPath, "journal.db path")
	flag.Parse()
	if err := run(*journalPath, *userID, *characterID, *file); err != nil {
		fmt.Fprintln(os.Stderr, "import-offer-history:", err)
		os.Exit(1)
	}
}

func run(journalPath, userID, characterID, file string) error {
	if file == "" {
		return fmt.Errorf("-file is required")
	}
	raw, err := legacyoffers.LoadPluginFile(file)
	if err != nil {
		return err
	}
	records := legacyoffers.ParsePluginJSON(raw)

	j, pf, err := journal.OpenPortfolio(journalPath, "-user", userID, "-character", characterID)
	if err != nil {
		return err
	}
	defer j.Close()

	res, err := pf.Offers().MergeImported(context.Background(), records, int64(clock.Now()*1000))
	if err != nil {
		return err
	}
	fmt.Printf("parsed %d offers from %s: %d merged or already present, %d skipped\n",
		len(records), file, res.Accepted, res.Unresolved)
	for i, reason := range res.Reasons {
		if reason != "" {
			fmt.Printf("  skipped %s: %s\n", records[i].UUID, reason)
		}
	}
	return nil
}
