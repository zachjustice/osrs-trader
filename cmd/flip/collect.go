package main

import (
	"context"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/spf13/cobra"

	"github.com/zachjustice/quality-flipping-algorithm/internal/clock"
	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
	"github.com/zachjustice/quality-flipping-algorithm/internal/wiki"
)

// collectBackfillHours is how far back `flip collect --backfill-hours`
// reaches by default.
const collectBackfillHours = 24.0

// latestCompletedWindow returns the most recent fully-closed 5-minute
// bucket start.
func latestCompletedWindow(now float64) int64 {
	aligned := int64(now) / store.BucketSeconds * store.BucketSeconds
	return aligned - store.BucketSeconds
}

type statusJSON struct {
	FirstTS         *int64  `json:"first_ts"`
	LastTS          *int64  `json:"last_ts"`
	Windows         int64   `json:"windows"`
	WindowsExpected int64   `json:"windows_expected"`
	Coverage        float64 `json:"coverage"`
	Rows            int64   `json:"rows"`
	Gaps24h         int64   `json:"gaps_24h"`
}

type statusSummary struct {
	store.CoverageSummary
	GapCount int64
	Gaps24h  int64
}

func statusSummaryFor(cfg *config.Config) (statusSummary, error) {
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return statusSummary{}, err
	}
	defer st.Close()

	summary, err := st.DerivedCoverageSummary(0)
	if err != nil {
		return statusSummary{}, err
	}
	latest := latestCompletedWindow(clock.Now())
	startBackfill := latest - int64(collectBackfillHours*3600)

	var gapCount int64
	if summary.FirstTS != nil {
		gaps, err := st.DerivedMissingWindows(startBackfill, latest, 0)
		if err != nil {
			return statusSummary{}, err
		}
		gapCount = int64(len(gaps))
	} else {
		gapCount = (latest-startBackfill)/store.BucketSeconds + 1
	}

	start24h := latest - 24*3600
	var gaps24h int64
	if summary.FirstTS != nil {
		gaps, err := st.DerivedMissingWindows(start24h, latest, 0)
		if err != nil {
			return statusSummary{}, err
		}
		gaps24h = int64(len(gaps))
	} else {
		gaps24h = (latest-start24h)/store.BucketSeconds + 1
	}

	return statusSummary{CoverageSummary: summary, GapCount: gapCount, Gaps24h: gaps24h}, nil
}

func printStatus(s statusSummary) {
	if s.FirstTS == nil {
		fmt.Println("No windows collected yet.")
		return
	}
	first := time.Unix(*s.FirstTS, 0).UTC()
	last := time.Unix(*s.LastTS, 0).UTC()
	fmt.Printf("First window: %s  Last window: %s\n", first.Format(time.RFC3339), last.Format(time.RFC3339))
	fmt.Printf("Windows: %d / %d (%.1f%% coverage)  Rows: %d\n", s.WindowCount, s.ExpectedWindowCount, s.Coverage*100, s.RowCount)
	fmt.Printf("Gaps in last %gh: %d\n", collectBackfillHours, s.GapCount)
}

func statusToJSON(s statusSummary) statusJSON {
	return statusJSON{
		FirstTS: s.FirstTS, LastTS: s.LastTS, Windows: s.WindowCount,
		WindowsExpected: s.ExpectedWindowCount, Coverage: s.Coverage, Rows: s.RowCount, Gaps24h: s.Gaps24h,
	}
}

func runCollect(ctx context.Context, cfg *config.Config, backfillHours float64) error {
	latest := latestCompletedWindow(clock.Now())
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer st.Close()

	start := latest - int64(backfillHours*3600)
	allGaps, err := st.DerivedMissingWindows(start, latest, 0)
	if err != nil {
		return err
	}
	var gaps []int64
	for _, ts := range allGaps {
		if ts != latest {
			gaps = append(gaps, ts)
		}
	}
	sort.Slice(gaps, func(i, j int) bool { return gaps[i] < gaps[j] })

	wc, err := wiki.NewClient(cfg.CacheDir, cfg.UserAgent, cfg.Concurrency)
	if err != nil {
		return err
	}

	fetched := 0
	rowsInserted := 0
	for _, ts := range gaps {
		payload, err := wc.FiveMinute(ctx, &ts)
		if err != nil {
			fmt.Printf("gap fetch failed for window %d: %v\n", ts, err)
			continue
		}
		data, minRows, err := decodeFiveMinutePayload(payload)
		if err != nil {
			return err
		}
		if len(data) < minRows {
			fmt.Printf("gap window %d came back empty/degraded (%d rows); leaving it for re-collection\n", ts, len(data))
		}
		n, err := st.InsertWindow(ts, data)
		if err != nil {
			return err
		}
		rowsInserted += n
		fetched++
	}

	payload, err := wc.FiveMinute(ctx, &latest)
	if err != nil {
		fmt.Printf("latest window fetch failed: %v\n", err)
		return errExitOne{}
	}
	data, minRows, err := decodeFiveMinutePayload(payload)
	if err != nil {
		return err
	}
	if len(data) < minRows {
		fmt.Printf("latest window %d came back empty/degraded (%d rows); leaving it for re-collection\n", latest, len(data))
	}
	n, err := st.InsertWindow(latest, data)
	if err != nil {
		return err
	}
	rowsInserted += n
	fetched++

	remaining, err := st.DerivedMissingWindows(start, latest, 0)
	if err != nil {
		return err
	}
	fmt.Printf("collect: %d windows fetched, %d rows inserted, %d gaps remaining\n", fetched, rowsInserted, len(remaining))
	return nil
}

// errExitOne signals "already reported, exit 1" without printing again.
type errExitOne struct{}

func (errExitOne) Error() string { return "" }

func newCollectCmd() *cobra.Command {
	var backfillHours float64
	var backfillSet bool
	var status bool
	var strict bool
	var jsonOutput bool

	cmd := &cobra.Command{
		Use:   "collect",
		Short: "Snapshot the full-market /5m endpoint into the local DB, backfilling gaps",
	}
	var configPath string
	cmd.Flags().StringVarP(&configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	cmd.Flags().Float64Var(&backfillHours, "backfill-hours", 0, "Backfill horizon override (hours)")
	cmd.Flags().BoolVar(&status, "status", false, "Print coverage and exit; no network")
	cmd.Flags().BoolVar(&strict, "strict", false, "Exit 1 if last 24h has gaps (with --status)")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Print one JSON object instead of the report (with --status)")

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		backfillSet = cmd.Flags().Changed("backfill-hours")
		cfg, err := resolveConfig(configPath, 0, false, 0, false, nil)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		backfill := collectBackfillHours
		if backfillSet {
			backfill = backfillHours
		}

		if status {
			summary, err := statusSummaryFor(cfg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			if jsonOutput {
				printJSON(statusToJSON(summary))
			} else {
				printStatus(summary)
			}
			if strict && summary.Gaps24h > 0 {
				os.Exit(1)
			}
			return nil
		}

		if err := runCollect(context.Background(), cfg, backfill); err != nil {
			if _, ok := err.(errExitOne); ok {
				os.Exit(1)
			}
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return nil
	}

	return cmd
}
