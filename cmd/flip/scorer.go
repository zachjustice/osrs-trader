package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"runtime/debug"
	"slices"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/zachjustice/quality-flipping-algorithm/internal/snapshot"
	tlweb "github.com/zachjustice/quality-flipping-algorithm/internal/tradelog/web"
	"github.com/zachjustice/quality-flipping-algorithm/internal/wiki"
)

// generationDirEnv names the directory the scorer publishes generations
// into, and the one flip web reads them from. It is an environment variable
// rather than a config.yaml key so that both service units name the same
// absolute path even when the two processes run as different users with
// different working directories and config files (ADR 0021): moving the
// directory is a change to both units and none to the code.
const generationDirEnv = "FLIP_GENERATION_DIR"

// defaultGenerationDir is the directory when FLIP_GENERATION_DIR is unset,
// relative to the working directory like market.db's default.
const defaultGenerationDir = "data/generations"

func generationDir() string {
	if dir := os.Getenv(generationDirEnv); dir != "" {
		return dir
	}
	return defaultGenerationDir
}

// newScorerCmd scores the market outside flip web (ADR 0021): the cycle
// flip web's scheduler used to run, published as one file per generation.
func newScorerCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "scorer",
		Short: "Score the market every interval and publish each generation to a file",
		Long: "Score the market every interval and publish each generation to a file.\n\n" +
			"Runs until it receives SIGINT or SIGTERM. It starts a market cycle at once and then one " +
			"every five minutes: one fetch of the wiki market API, the Prefilter over market.db's " +
			"history, and scoring at every configured trade-horizon tier with every Account value " +
			"cleared. Each cycle, scored or failed, is published as one generation file, atomically " +
			"replacing the previous one, in the directory FLIP_GENERATION_DIR names " +
			"(default " + defaultGenerationDir + "). Generation numbers continue from the highest " +
			"ever published there, so a restart never reuses one. Shutdown or an oversized update " +
			"leaves the previous generation in place.\n\n" +
			"Reads the same operator configuration as flip web (config.yaml if present: tiers, " +
			"db_path and user_agent). It needs no FLIP_WEB_* setting and never opens journal.db. " +
			"Each cycle logs one 'market pass' line naming how long each stage took.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runScorer(cmd)
		},
	}
	cmd.AddCommand(newScorerReadyCmd())
	return cmd
}

// newScorerReadyCmd asks, with this binary, what a deploy must know before it
// restarts flip web (docs/deployment.md): whether a flip web started now would
// serve every tier from the generation it finds. The scorer that publishes
// may be an older or newer build, or write into a directory flip web has not
// read before; only this binary's reader can say whether it serves the file.
func newScorerReadyCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ready",
		Short: "Report whether flip web would serve the current generation",
		Long: "Report whether flip web would serve the current generation.\n\n" +
			"Reads the current generation in FLIP_GENERATION_DIR (default " + defaultGenerationDir + ") " +
			"as a flip web of this binary would at startup, and judges it by the same rules: " +
			"readable in this binary's format, a scored cycle covering every configured trade-horizon " +
			"tier, and no older than two market intervals. Prints the generation's number and exits 0 " +
			"when it is, and exits 1 naming the reason when it is not. Reads config.yaml for the tiers " +
			"like flip web; installs, writes and fetches nothing.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := resolveConfigOnly("")
			if err != nil {
				return err
			}
			dir := generationDir()
			n, err := tlweb.ServableGeneration(dir, cfg.TradeHorizonMinutes, marketTickSeam())
			if err != nil {
				return fmt.Errorf("no generation flip web can serve in %s: %w", dir, err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Generation %d in %s is ready for flip web.\n", n, dir)
			return nil
		},
	}
}

func runScorer(cmd *cobra.Command) error {
	cfg, err := resolveConfigOnly("")
	if err != nil {
		return err
	}
	interval := marketTickSeam()
	if interval == 0 {
		interval = tlweb.MarketSnapshotIntervalSeconds * time.Second
	}
	s := &scorer{
		market:   &marketScorer{cfg: cfg, logf: prefixedLogf("flip scorer: ")},
		tiers:    cfg.TradeHorizonMinutes,
		dir:      generationDir(),
		interval: interval,
		logf:     log.Printf,
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fmt.Fprintf(cmd.OutOrStdout(), "Scoring the market every %s; publishing generations to %s\n", interval, s.dir)
	return s.run(ctx)
}

// cycler is the market pass a scorer runs: marketScorer in production.
type cycler interface {
	Cycle(ctx context.Context, number uint64, tiers []int) snapshot.Generation
}

// scorer runs one market cycle at once and then one per interval,
// publishing each generation into dir until its context ends.
type scorer struct {
	market   cycler
	tiers    []int
	dir      string
	interval time.Duration
	logf     func(format string, args ...any)
	// release returns freed heap to the OS after each publication; nil
	// selects debug.FreeOSMemory.
	release func()
}

// run returns nil once ctx ends, and an error only when it cannot learn
// which generation number comes next. A failed publication is logged and
// the next cycle tries again; until one succeeds, the last published
// generation ages out in flip web like any other.
func (s *scorer) run(ctx context.Context) error {
	number, err := snapshot.LastPublished(s.dir)
	if err != nil {
		return err
	}
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	release := s.release
	if release == nil {
		release = debug.FreeOSMemory
	}
	for {
		number++
		if stopped := s.publishCycle(ctx, number); stopped {
			return nil
		}
		// flip web shares this 1 GiB host (docs/deployment.md) and is now
		// installing the generation just published. Nothing references the
		// cycle's Generation any more, but Go returns freed heap to the OS
		// only over minutes, so without this the two peaks overlap past the
		// memory gate.
		release()
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// publishCycle runs and publishes generation number, reporting stopped for a
// cycle cut short by shutdown, which it does not publish. It keeps the
// Generation out of run, which outlives every cycle.
func (s *scorer) publishCycle(ctx context.Context, number uint64) (stopped bool) {
	g := s.market.Cycle(ctx, number, s.tiers)
	if g.Err != nil && ctx.Err() != nil {
		// The cycle failed because the scorer is stopping, which says
		// nothing about the market: the last generation stays current.
		return true
	}
	if errors.Is(g.Err, wiki.ErrResponseTooLarge) {
		s.logf("flip scorer: refused generation %d: %v", number, g.Err)
		return false
	}
	if err := snapshot.PublishGeneration(s.dir, g); err != nil {
		s.logf("flip scorer: publish generation %d: %v", number, err)
	} else {
		s.logf("flip scorer: published generation %d: %s", number, generationOutcome(g, s.tiers))
	}
	return false
}

// generationOutcome names g's outcome for the log, as snapshot.Store would judge it
// against tiers.
func generationOutcome(g snapshot.Generation, tiers []int) string {
	if g.Err != nil {
		return "failed: " + g.Err.Error()
	}
	seen := make(map[int]bool, len(tiers))
	for _, s := range g.Snapshots {
		switch {
		case s == nil || seen[s.Tier()]:
			return "partial"
		case slices.Contains(tiers, s.Tier()):
			seen[s.Tier()] = true
		}
	}
	if len(seen) != len(tiers) {
		return "partial"
	}
	return "scored"
}

// prefixedLogf is log.Printf with prefix before each line, naming the
// process that wrote it.
func prefixedLogf(prefix string) func(format string, args ...any) {
	return func(format string, args ...any) { log.Printf(prefix+format, args...) }
}
