package backtest

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/store"
)

// newTestStore opens a fresh market.db under t.TempDir().
func newTestStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "market.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	return st, path
}

func testCfg(t *testing.T, dbPath string) *config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.DBPath = dbPath
	cfg.CacheDir = t.TempDir()
	return &cfg
}

// TestRunDBNoCollectedData: an empty (freshly created) market.db must bail
// out with the "No collected data" message rather than an error -- see the
// InsufficientDataError doc comment for why this is a *InsufficientDataError,
// not a generic error.
func TestRunDBNoCollectedData(t *testing.T) {
	_, path := newTestStore(t)
	cfg := testCfg(t, path)

	_, err := runDB(context.Background(), cfg, 75, nil, false, false, false, nil, false)
	if err == nil {
		t.Fatal("expected an error for an empty market.db")
	}
	ide, ok := err.(*InsufficientDataError)
	if !ok {
		t.Fatalf("expected *InsufficientDataError, got %T: %v", err, err)
	}
	if !strings.Contains(ide.Error(), "No collected data in") {
		t.Errorf("unexpected message: %q", ide.Error())
	}
}

// TestRunDBCoverageTooShort: seeding far less than
// LookbackHours+horizon+sell_window of span must produce the "DB coverage
// too short" message -- the same boundary e2e/cli_backtest_test.go
// pins at the CLI layer (TestBacktestDBCoverageTooShort), exercised here
// directly against this package's own runDB.
func TestRunDBCoverageTooShort(t *testing.T) {
	st, path := newTestStore(t)
	base := int64(1_700_000_000)
	for i := int64(0); i < 5; i++ {
		ts := base + i*300
		high, low := int64(100), int64(90)
		if _, err := st.InsertWindow(ts, map[int64]store.Row{
			561: {AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: 100, LowPriceVolume: 100},
		}); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	st.Close()

	cfg := testCfg(t, path)
	_, err := runDB(context.Background(), cfg, 75, nil, false, false, false, nil, false)
	if err == nil {
		t.Fatal("expected an error for a too-short DB span")
	}
	ide, ok := err.(*InsufficientDataError)
	if !ok {
		t.Fatalf("expected *InsufficientDataError, got %T: %v", err, err)
	}
	if !strings.Contains(ide.Error(), "DB coverage too short") {
		t.Errorf("unexpected message: %q", ide.Error())
	}
}

// TestBuildTopVolumeScheduleExcludesFutureVolume pins the fix in
// plans/done/2026_08_30-test-backtest-no-lookahead.md: an early cycle's per-cycle
// top-volume schedule must not change when a bucket timestamped after that
// cycle is later appended to the store, and a later cycle whose own
// trailing lookback window reaches that bucket must rank it in.
//
// Item 1 gets the larger volume at firstTS, so it ranks first for an early
// cycle whose lookback window is [firstTS, earlyT0-1]. Item 2 then gets a
// much larger bucket strictly after earlyT0: recomputing the early cycle's
// schedule must return the identical, item-1-first order (no lookahead),
// while a later cycle whose window reaches the new bucket must rank item 2
// first (the same data, once it is actually historical, is admitted).
func TestBuildTopVolumeScheduleExcludesFutureVolume(t *testing.T) {
	st, _ := newTestStore(t)
	firstTS := int64(1_700_000_000)
	high, low := int64(100), int64(90)

	if _, err := st.InsertWindow(firstTS, map[int64]store.Row{
		1: {AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: 5000, LowPriceVolume: 5000},
		2: {AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: 10, LowPriceVolume: 10},
	}); err != nil {
		t.Fatalf("seed prior volume: %v", err)
	}

	earlyT0 := firstTS + 3600 // lookback window: [firstTS, earlyT0-1]
	before, _, err := buildTopVolumeSchedule(st, []int64{earlyT0}, firstTS, 2)
	if err != nil {
		t.Fatalf("buildTopVolumeSchedule (before): %v", err)
	}
	wantEarly := []int64{1, 2}
	if !reflect.DeepEqual(before[earlyT0], wantEarly) {
		t.Fatalf("early cycle before append: got %v, want %v", before[earlyT0], wantEarly)
	}

	// A very large item-2 bucket strictly after earlyT0.
	futureTS := earlyT0 + 300
	if _, err := st.InsertWindow(futureTS, map[int64]store.Row{
		2: {AvgHighPrice: &high, AvgLowPrice: &low, HighPriceVolume: 1_000_000, LowPriceVolume: 1_000_000},
	}); err != nil {
		t.Fatalf("seed future volume: %v", err)
	}

	after, _, err := buildTopVolumeSchedule(st, []int64{earlyT0}, firstTS, 2)
	if err != nil {
		t.Fatalf("buildTopVolumeSchedule (after): %v", err)
	}
	if !reflect.DeepEqual(after[earlyT0], before[earlyT0]) {
		t.Fatalf("appending future volume changed the early cycle's schedule: before %v, after %v",
			before[earlyT0], after[earlyT0])
	}

	// A later cycle whose lookback window reaches futureTS must rank item 2
	// first, now that the bucket is actually historical.
	lateT0 := futureTS + 3600
	late, _, err := buildTopVolumeSchedule(st, []int64{lateT0}, firstTS, 2)
	if err != nil {
		t.Fatalf("buildTopVolumeSchedule (late): %v", err)
	}
	wantLate := []int64{2, 1}
	if !reflect.DeepEqual(late[lateT0], wantLate) {
		t.Fatalf("late cycle: got %v, want %v (item 2's now-historical volume should rank first)", late[lateT0], wantLate)
	}

	// The window ends at t0-1, not t0: a bucket stamped at the decision
	// instant itself is not prior evidence. A cycle starting exactly on the
	// huge item-2 bucket must still rank item 1 first -- an inclusive
	// [lo, t0] window would flip this to {2, 1}.
	onTheInstant, _, err := buildTopVolumeSchedule(st, []int64{futureTS}, firstTS, 2)
	if err != nil {
		t.Fatalf("buildTopVolumeSchedule (on the instant): %v", err)
	}
	if !reflect.DeepEqual(onTheInstant[futureTS], wantEarly) {
		t.Fatalf("a cycle starting at t0=%d counted its own bucket as prior evidence: got %v, want %v",
			futureTS, onTheInstant[futureTS], wantEarly)
	}
}
