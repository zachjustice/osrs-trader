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
// @description JSON API of internal/tradelog/web. Public authentication entry points establish durable Browser sessions; Browser-authorized identity and session-management routes accept pending Accounts. Portfolio, Plugin, and administrator routes remain denied until their owning authorization slices land (see internal/tradelog/web/policy.go).
// @BasePath /
// @securityDefinitions.apikey BrowserSession
// @in header
// @name Cookie
// @description Send the __Host-flip_session cookie issued by POST /api/auth/login. Browser mutations also require the documented X-CSRF-Token header.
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
