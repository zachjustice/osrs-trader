package panel_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/experiment/panel"
	"github.com/zachjustice/osrs-trader/internal/store"
)

// TestBuildPinsWindowsForLabelling proves a panel built under pinned-windows
// labels its fills over the pinned windows, the ones the Quote is priced at.
// Labelling over the tier's windows would calibrate a different order from
// the one priced.
func TestBuildPinsWindowsForLabelling(t *testing.T) {
	const itemID = 4151
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"id":4151,"name":"Fixture whip","limit":70,"members":true}]`))
	}))
	defer srv.Close()
	t.Setenv("FLIP_API_BASE", srv.URL)

	cfg := config.Default()
	dir := t.TempDir()
	cfg.DBPath = filepath.Join(dir, "market.db")
	cfg.CacheDir = filepath.Join(dir, "cache")
	cfg.UserAgent = "panel-test"

	const t0 = int64(1_700_000_000 - 1_700_000_000%300)
	const buyH, sellH = 1.0, 3.0
	if cfg.HorizonHours == buyH && cfg.SellWindowHours == sellH {
		t.Fatal("fixture windows must differ from the tier's")
	}

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	end := t0 + int64((buyH+sellH+cfg.HorizonHours+cfg.SellWindowHours)*3600) + 3600
	for ts := t0 - 26*3600; ts <= end; ts += 300 {
		wobble := int64((ts/300)%7) * 10
		hi, lo := int64(100_000)+wobble, int64(97_000)-wobble
		if _, err := st.InsertWindow(ts, map[int64]store.Row{
			itemID: {AvgHighPrice: &hi, AvgLowPrice: &lo, HighPriceVolume: 40, LowPriceVolume: 40},
		}); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()

	ticks := []panel.Tick{{RunTS: t0, ItemIDs: []int64{itemID}}}
	build := func(c *config.Config, exp evaluate.Experiment) []panel.Sample {
		t.Helper()
		s, err := panel.Build(context.Background(), c, ticks, end, panel.BuildOptions{Experiment: exp}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	pin, err := evaluate.NewExperiment("pinned-windows", map[string]float64{"buy_window_h": buyH, "sell_window_h": sellH})
	if err != nil {
		t.Fatal(err)
	}
	pinned := build(&cfg, pin)
	if len(pinned) != 1 {
		t.Fatalf("pinned panel has %d samples, want 1 (fixture produced no Quote?)", len(pinned))
	}
	if q := pinned[0].Quote; q.HorizonH != buyH || q.SellWindowH != sellH {
		t.Fatalf("Quote windows = %v/%v, want %v/%v", q.HorizonH, q.SellWindowH, buyH, sellH)
	}

	// Labelling over the pinned windows is labelling as if the operator's
	// tier had been configured with them.
	direct := cfg
	direct.HorizonHours, direct.SellWindowHours = buyH, sellH
	want := build(&direct, evaluate.Experiment{})
	if len(want) != 1 || !bytes.Equal(enc(t, pinned), enc(t, want)) {
		t.Fatalf("pinned panel is not labelled over the pinned windows:\n pinned=%+v\n   want=%+v", pinned, want)
	}
	if bytes.Equal(enc(t, pinned), enc(t, build(&cfg, evaluate.Experiment{}))) {
		t.Fatal("fixture cannot distinguish pinned from tier windows")
	}
}
