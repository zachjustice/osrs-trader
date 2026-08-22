// Command flip is the Go implementation of the OSRS Grand Exchange flip
// research CLI. It is graded against conformance/ -- see the root CLAUDE.md
// and plans/go-migration.md.
package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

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
		newBacktestCmd(),
		newWebCmd(),
	)

	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
