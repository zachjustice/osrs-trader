package main

import (
	"github.com/spf13/cobra"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

// userFlagHelp is the shared --user description. It names the discovery
// command rather than a format, because the value is an opaque id an
// operator copies, not something they compose.
const userFlagHelp = "Account id that owns the journal records this command reads or writes (see `flip accounts list`)"

func addUserFlag(cmd *cobra.Command, target *string) {
	cmd.Flags().StringVar(target, "user", "", userFlagHelp)
}

// resolveOwner turns this command's `--user` value into an open journal and
// the repository scoped to that Account, or fails before any personal work
// begins.
//
// It is journal.OpenForUser against the configured journal path, named here
// because "resolve the owner" is a step of every personal command in this
// binary and reads better at those call sites than the path plumbing does.
// See OpenForUser for why omitted, malformed and nonexistent are three
// separate messages, and why none of them picks an owner.
//
// The caller owns the returned journal and must Close it.
func resolveOwner(cfg *config.Config, raw string) (*journal.Journal, *journal.UserJournal, error) {
	return journal.OpenForUser(cfg.JournalPath, "--user", raw, journal.WithOperatorConfig(cfg))
}

// resolveOwnerID is resolveOwner for the callers that hand an account id to
// a function which opens the journal itself (grade, fill calibration, the
// experiment harness). It performs the same three checks and then closes
// its handle, so validation still happens at the command edge rather than
// somewhere inside the analysis.
func resolveOwnerID(cfg *config.Config, raw string) (auth.UserID, error) {
	j, u, err := resolveOwner(cfg, raw)
	if err != nil {
		return "", err
	}
	defer j.Close()
	return u.UserID(), nil
}
