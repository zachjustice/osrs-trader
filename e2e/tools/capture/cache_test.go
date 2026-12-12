package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestFromCacheKeepsTheLastScoringRunsItems: items fetched in the hour
// before /latest keep their own timeseries, an older one gets the stand-in,
// and the corpus is dated at /latest's 5-minute window.
func TestFromCacheKeepsTheLastScoringRunsItems(t *testing.T) {
	cache, out := t.TempDir(), t.TempDir()
	latestAt := time.Unix(1_800_000_170, 0)
	put := func(u, body string, at time.Time) {
		sum := sha256.Sum256([]byte(baseURL + u))
		p := filepath.Join(cache, hex.EncodeToString(sum[:])[:24]+".json")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	put("/mapping", `[{"id":2},{"id":10},{"id":20}]`, latestAt)
	put("/latest", `{"data":{}}`, latestAt)
	put("/1h", `{"data":{}}`, latestAt)
	for _, ts := range []struct {
		id, step string
		at       time.Time
	}{
		{"2", "5m", latestAt}, {"2", "1h", latestAt},
		{"10", "5m", latestAt.Add(-30 * time.Minute)}, {"10", "1h", latestAt.Add(-30 * time.Minute)},
		{"20", "5m", latestAt.Add(-2 * time.Hour)}, {"20", "1h", latestAt.Add(-2 * time.Hour)},
	} {
		put("/timeseries?timestep="+ts.step+"&id="+ts.id, `{"data":["`+ts.id+`-`+ts.step+`"]}`, ts.at)
	}

	items, extras, err := fromCache(cache, out)
	if err != nil {
		t.Fatal(err)
	}
	if items != 3 || extras != 1 {
		t.Errorf("fromCache = %d items, %d stand-ins; want 3 and 1", items, extras)
	}
	for file, want := range map[string]string{
		"10-5m.json": `{"data":["10-5m"]}`,
		"20-5m.json": `{"data":["2-5m"]}`,
		"20-1h.json": `{"data":["2-1h"]}`,
	} {
		if got, _ := os.ReadFile(filepath.Join(out, "timeseries", file)); string(got) != want {
			t.Errorf("%s = %s, want %s", file, got, want)
		}
	}
	var meta struct {
		CapturedAt int64 `json:"captured_at"`
		ItemIDs    []int `json:"item_ids"`
	}
	b, _ := os.ReadFile(filepath.Join(out, "meta.json"))
	if err := json.Unmarshal(b, &meta); err != nil {
		t.Fatal(err)
	}
	if meta.CapturedAt != 1_800_000_000 || len(meta.ItemIDs) != 3 {
		t.Errorf("meta = %+v, want captured_at 1800000000 and 3 items", meta)
	}
}
