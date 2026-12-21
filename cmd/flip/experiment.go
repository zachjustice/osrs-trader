package main

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
)

// experimentFlags is the research-variant selection `flip backtest` and
// `flip explain` share: --experiment names one registered experiment with
// its parameters, and each legacy boolean flag is an alias for one
// parameterless experiment. Nothing set is the shipped control.
type experimentFlags struct {
	spec    string
	aliases map[string]*bool
}

func addExperimentFlags(cmd *cobra.Command, aliases ...string) *experimentFlags {
	f := &experimentFlags{aliases: map[string]*bool{}}
	cmd.Flags().StringVar(&f.spec, "experiment", "",
		"Research experiment to evaluate under, as name or name:key=value,...; one of "+
			strings.Join(evaluate.ExperimentNames(), ", ")+" (default: the shipped control)")
	for _, name := range aliases {
		f.aliases[name] = cmd.Flags().Bool(name, false, "Alias for --experiment "+name)
	}
	return f
}

// resolve returns the named experiment, or the control when none is named.
// Naming more than one is an error rather than a silent preference, since
// no two experiments compose.
func (f *experimentFlags) resolve() (evaluate.Experiment, error) {
	spec, named := f.spec, 0
	if spec != "" {
		named++
	}
	for name, set := range f.aliases {
		if *set {
			spec = name
			named++
		}
	}
	if named > 1 {
		return evaluate.Experiment{}, fmt.Errorf("pass at most one experiment: --experiment and its aliases each name one, and experiments do not compose")
	}
	return evaluate.ParseExperiment(spec)
}
