package legacyoffers

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

// This file holds test infrastructure shared across the package's tests: the
// expected-output JSON fixture shape the parsing scenarios compare against,
// and small OfferRecord/file builders.

const pluginDir = "../../../e2e/testdata/plugin"

// fixtureRow is the JSON shape one fixture's "rows" entries decode into.
type fixtureRow struct {
	UUID          string `json:"uuid"`
	ItemID        int64  `json:"item_id"`
	ItemName      string `json:"item_name"`
	IsBuy         int64  `json:"is_buy"`
	Price         int64  `json:"price"`
	QtyFilled     int64  `json:"qty_filled"`
	QtyTotal      int64  `json:"qty_total"`
	Slot          *int64 `json:"slot"`
	State         string `json:"state"`
	CompletedAtMs *int64 `json:"completed_at_ms"`
	PostedAtMs    *int64 `json:"posted_at_ms"`
	ImportedAtMs  int64  `json:"imported_at_ms"`
}

func loadFixture(t *testing.T, name string, v any) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		t.Fatalf("decode fixture %s: %v", name, err)
	}
}

func ptrEq(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func assertRowsEqual(t *testing.T, got, want []fixtureRow) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("row count = %d, want %d\ngot:  %+v\nwant: %+v", len(got), len(want), got, want)
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.UUID != w.UUID || g.ItemID != w.ItemID || g.ItemName != w.ItemName ||
			g.IsBuy != w.IsBuy || g.Price != w.Price || g.QtyFilled != w.QtyFilled ||
			g.QtyTotal != w.QtyTotal || !ptrEq(g.Slot, w.Slot) || g.State != w.State ||
			!ptrEq(g.CompletedAtMs, w.CompletedAtMs) || !ptrEq(g.PostedAtMs, w.PostedAtMs) {
			t.Errorf("row %d mismatch:\n got:  %+v\n want: %+v", i, g, w)
		}
	}
}

// recordsToRows projects parsed records onto the fixture row shape, sorted by
// uuid. ImportedAtMs is left zero: parsing stamps nothing, and
// assertRowsEqual does not compare it.
func recordsToRows(records []journal.OfferRecord) []fixtureRow {
	out := make([]fixtureRow, 0, len(records))
	for _, r := range records {
		isBuy := int64(0)
		if r.IsBuy {
			isBuy = 1
		}
		out = append(out, fixtureRow{
			UUID: r.UUID, ItemID: r.ItemID, ItemName: r.ItemName, IsBuy: isBuy,
			Price: r.Price, QtyFilled: r.QtyFilled, QtyTotal: r.QtyTotal,
			Slot: r.Slot, State: r.State, CompletedAtMs: r.CompletedAtMs,
			PostedAtMs: r.PostedAtMs,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UUID < out[j].UUID })
	return out
}

// parseFile loads and parses one plugin dump file.
func parseFile(t *testing.T, path string) []journal.OfferRecord {
	t.Helper()
	raw, err := LoadPluginFile(path)
	if err != nil {
		t.Fatalf("LoadPluginFile %s: %v", path, err)
	}
	return ParsePluginJSON(raw)
}

func writeFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
