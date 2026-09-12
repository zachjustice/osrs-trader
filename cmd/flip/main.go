// Command flip is the Go implementation of the OSRS Grand Exchange flip
// research CLI. It is graded against e2e/ -- see the root CLAUDE.md
// and plans/done/2026_08_22-go-migration.md.
package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

// @title flip web API
// @version 1.0
// @description JSON API served by `flip web` (internal/tradelog/web), backing the trade-log SPA and the RuneLite plugin's recommendation polling. Reads/writes data/journal.db; GET /api/recommendations and GET /api/quote/{item_id} additionally drive the live evaluate() pipeline via internal/evaluate.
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
		os.Exit(1)
	}
}
