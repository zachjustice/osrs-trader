// Command flip is the Go implementation of the OSRS Grand Exchange flip
// research CLI. It is graded against e2e/ -- see the root CLAUDE.md
// and plans/done/2026_08_22-go-migration.md.
package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

// @title flip trade-log API
// @version 1.0
// @description JSON API of internal/tradelog/web. `flip web` now serves GET /api/tax-config and GET /api/auth/csrf publicly; every other route below is one Account's Portfolio (or, for GET /api/quote/{item_id}, a Plugin-scoped caller) and stays denied until a later feature adds a browser session or bearer-token check for it to pass (see internal/tradelog/web/policy.go). This specification is the contract those routes are written and tested against, not a description of what an unauthenticated caller can reach today.
// @BasePath /
//
//go:generate swag init -g cmd/flip/main.go -d ../.. --parseInternal -o ../../internal/tradelog/web/docs --exclude ../../web,../../e2e,../../runelite-plugin,../../plans
func main() {
	root := &cobra.Command{
		Use:           "flip",
		Short:         "OSRS Grand Exchange flip research CLI",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(
		newRunCmd(),
		newExplainCmd(),
		newCollectCmd(),
		newGradeCmd(),
		newCalibrateFillCmd(),
		newBacktestCmd(),
		newWebCmd(),
		newAccountsCmd(),
	)

	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(exitCodeFor(err))
	}
}

// exitCodeError lets one command distinguish a specific, expected failure by
// exit status instead of forcing callers to match on a message. Wrap
// sparingly: a new code is a contract e2e has to pin.
type exitCodeError struct {
	err  error
	code int
}

func (e *exitCodeError) Error() string { return e.err.Error() }
func (e *exitCodeError) Unwrap() error { return e.err }
func (e *exitCodeError) ExitCode() int { return e.code }

// exitCodeFor is 1 -- the CLI's generic failure status -- for every error
// that does not deliberately name its own.
func exitCodeFor(err error) int {
	var coded interface{ ExitCode() int }
	if errors.As(err, &coded) {
		return coded.ExitCode()
	}
	return 1
}
