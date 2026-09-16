package main

import (
	"github.com/spf13/cobra"

	tlweb "github.com/zachjustice/osrs-trader/internal/tradelog/web"
)

// newWebCmd registers `flip web` as a command that refuses to start.
//
// The command stays in the binary, rather than disappearing from it, because
// an operator who runs it is asking a real question -- "can I open the trade
// log?" -- and the useful answer is which stage is missing and what to use
// instead, not "unknown command". See tradelog/web.ErrAuthenticationRequired
// for why the answer is no: every route that server exposes is one Account's
// Portfolio, and nothing here can tell whose request it is yet.
//
// It declares no flags at all, and tolerates any it is passed. The flags it
// used to carry -- a bind host and port, a journal path, the plugin's file
// locations, and an owner -- describe a server that runs, and `--user` in
// particular would read as the one argument that turns the refusal off.
// Accepting them silently keeps a scripted invocation on the guidance below
// instead of on a parse error about a flag whose real problem is the command
// it belongs to.
func newWebCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "web",
		Short: "Start the flip trade-log web app (unavailable until browser authentication ships)",
		Long: "Start the flip trade-log web app.\n\n" +
			"Unavailable in this build: the server has no way to authenticate a caller, " +
			"and every route it serves belongs to one Account. Run it to see the full " +
			"explanation and what to use in the meantime.",
		// Whitelisted so an argv left over from a previous build reaches RunE
		// and gets the explanation, rather than dying on an unknown flag.
		FParseErrWhitelist: cobra.FParseErrWhitelist{UnknownFlags: true},
		RunE: func(cmd *cobra.Command, args []string) error {
			// First and only statement: nothing above it can open a journal,
			// import an Offer History File, schedule a personal write, or
			// bind a port.
			return tlweb.ErrAuthenticationRequired
		},
	}
}
