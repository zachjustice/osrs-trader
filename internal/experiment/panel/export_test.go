package panel_test

import (
	"encoding/csv"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/experiment/panel"
)

// TestExportCSV writes the built panel as CSV so it can be analysed
// without Go. The gob cache is the working format; this is the archival
// one, for anyone reviewing the experiments who would rather load the data
// into R, pandas or a spreadsheet than take the harness's word for it.
//
// Every row is emitted, including rows the control rejected and rows that
// could not be labelled, with the flags needed to filter them. Exporting
// only the analysed subset would hide the selection this analysis makes.
func TestExportCSV(t *testing.T) {
	env, _ := setup(t)
	samples, err := env.Load()
	if err != nil {
		t.Fatalf("build the panel first (TestBuildPanel): %v", err)
	}
	sort.Slice(samples, func(i, j int) bool {
		if samples[i].RunTS != samples[j].RunTS {
			return samples[i].RunTS < samples[j].RunTS
		}
		return samples[i].ItemID < samples[j].ItemID
	})

	path := filepath.Join(env.OutDir, "panel.csv")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	wr := csv.NewWriter(f)
	defer wr.Flush()

	header := []string{
		"run_ts", "item_id", "name", "buy_limit",
		"buy", "sell", "qty", "net_unit", "full_flow", "slot_hours",
		"p_buy", "p_buy_lcb", "p_sell", "p_sell_lcb", "reject",
	}
	header = append(header, panel.Names...)
	header = append(header,
		"coverage", "labelled", "y_buy", "y_sell_defined", "y_sell",
		"t_buy_h", "hold_h", "pnl", "sold_pnl", "mark_pnl",
		"bought", "sold", "buy_frac", "sell_frac")
	if err := wr.Write(header); err != nil {
		t.Fatal(err)
	}

	num := func(v float64) string {
		if math.IsNaN(v) {
			return ""
		}
		return strconv.FormatFloat(v, 'g', 10, 64)
	}
	b := func(v bool) string {
		if v {
			return "1"
		}
		return "0"
	}

	for _, s := range samples {
		row := []string{
			fmt.Sprint(s.RunTS), fmt.Sprint(s.ItemID), s.Name, fmt.Sprint(s.Limit),
			fmt.Sprint(s.Buy()), fmt.Sprint(s.Sell()), fmt.Sprint(s.Qty()),
			num(s.NetUnit()), num(s.FullFlow()), num(s.SlotHours()),
			num(s.PBuy()), num(s.PBuyLCB()), num(s.PSell()), num(s.PSellLCB()), s.Reject,
		}
		for _, v := range s.Feat.Values() {
			row = append(row, num(v))
		}
		row = append(row,
			num(s.Coverage), b(s.Labelled), b(s.YBuy), b(s.YSellOK), b(s.YSell),
			num(s.TBuyH), num(s.HoldH), num(s.PnL), num(s.SoldPnL), num(s.MarkPnL),
			fmt.Sprint(s.Bought), fmt.Sprint(s.Sold), num(s.BuyFrac), num(s.SellFrac))
		if err := wr.Write(row); err != nil {
			t.Fatal(err)
		}
	}
	wr.Flush()
	if err := wr.Error(); err != nil {
		t.Fatal(err)
	}
	fi, _ := f.Stat()
	t.Logf("wrote %s (%d rows, %.1f MB)", path, len(samples), float64(fi.Size())/(1<<20))
}
