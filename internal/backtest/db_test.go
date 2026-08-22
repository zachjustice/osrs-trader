package backtest

import (
	"context"
	"path/filepath"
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
// out with the "No collected data" message rather than an error, matching
// flip/backtest.py's _run_db early return -- see the InsufficientDataError
// doc comment for why this is a *InsufficientDataError, not a generic error.
func TestRunDBNoCollectedData(t *testing.T) {
	_, path := newTestStore(t)
	cfg := testCfg(t, path)

	_, err := runDB(context.Background(), cfg, 75, nil, false)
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
// too short" message -- the same boundary conformance/cli_backtest_test.go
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
	_, err := runDB(context.Background(), cfg, 75, nil, false)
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
