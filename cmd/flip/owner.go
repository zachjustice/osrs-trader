package main

import (
	"github.com/spf13/cobra"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

// userFlagHelp is the shared --user description. It names the discovery
// command rather than a format, because the value is an opaque id an
// operator copies, not something they compose.
const userFlagHelp = "Account id that owns the journal records this command reads or writes (see `flip accounts list`)"

// characterFlagHelp is the shared --character description. An Account with
// one Character needs no flag; with several, the refusal lists their ids.
const characterFlagHelp = "App identifier of the Character whose Portfolio this command reads; required when the Account has several Characters"

func addUserFlag(cmd *cobra.Command, target *string) {
	cmd.Flags().StringVar(target, "user", "", userFlagHelp)
}

// addPortfolioFlags adds --user and --character, the pair every command that
// reads one Character's Portfolio takes.
func addPortfolioFlags(cmd *cobra.Command, user, character *string) {
	addUserFlag(cmd, user)
	cmd.Flags().StringVar(character, "character", "", characterFlagHelp)
}

// resolvePortfolioOwner turns this command's --user and --character values
// into the Portfolio they name, for the callers that hand it to a function
// which opens the journal itself (grade, fill calibration). It performs every
// check journal.OpenPortfolio does and then closes its handle, so validation
// still happens at the command edge rather than somewhere inside the
// analysis. See journal.OpenForUser and UserJournal.SelectCharacter for why
// none of the refusals picks an Account or a Character.
func resolvePortfolioOwner(cfg *config.Config, rawUser, rawCharacter string) (journal.PortfolioOwner, error) {
	j, pf, err := journal.OpenPortfolio(cfg.JournalPath, "--user", rawUser, "--character", rawCharacter,
		journal.WithOperatorConfig(cfg))
	if err != nil {
		return journal.PortfolioOwner{}, err
	}
	defer j.Close()
	return pf.Owner(), nil
}
