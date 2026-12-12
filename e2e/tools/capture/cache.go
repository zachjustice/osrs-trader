package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// cacheExtras is how many items outside the cache's last scoring run a
// -from-cache corpus keeps, with stand-in timeseries, so a load run still
// finds items outside the Market Snapshot to Quote, as production does.
const cacheExtras = 40

// fromCache builds a production-scale corpus in testdata/wiki's layout under
// out from flip's Wiki cache, without touching the network: /mapping,
// /latest, /1h, and both timeseries of every item the cache's last scoring
// run fetched. That run is the hour before /latest was cached, and the
// corpus is dated at that /latest's 5-minute window. It returns how many
// items the corpus holds, and how many of them are stand-ins.
func fromCache(cache, out string) (items, extras int, err error) {
	path := func(u string) string { // internal/wiki's cache key
		sum := sha256.Sum256([]byte(baseURL + u))
		return filepath.Join(cache, hex.EncodeToString(sum[:])[:24]+".json")
	}
	latest, err := os.Stat(path("/latest"))
	if err != nil {
		return 0, 0, fmt.Errorf("the cache holds no /latest: %w", err)
	}
	capturedAt := latest.ModTime().Unix() / 300 * 300
	fresh := time.Unix(capturedAt, 0).Add(-time.Hour)
	if err := os.MkdirAll(filepath.Join(out, "timeseries"), 0o755); err != nil {
		return 0, 0, err
	}
	for _, f := range []struct{ u, name string }{{"/mapping", "mapping.json"}, {"/latest", "latest.json"}, {"/1h", "1h.json"}} {
		b, err := os.ReadFile(path(f.u))
		if err != nil {
			return 0, 0, err
		}
		if err := os.WriteFile(filepath.Join(out, f.name), b, 0o644); err != nil {
			return 0, 0, err
		}
	}
	var mapping []struct {
		ID int `json:"id"`
	}
	b, err := os.ReadFile(filepath.Join(out, "mapping.json"))
	if err != nil {
		return 0, 0, err
	}
	if err := json.Unmarshal(b, &mapping); err != nil {
		return 0, 0, fmt.Errorf("mapping: %w", err)
	}
	timeseries := func(id int, step string) string {
		return path(fmt.Sprintf("/timeseries?timestep=%s&id=%d", step, id))
	}
	var ids []int
	var standIn map[string][]byte
	for _, m := range mapping {
		bodies := map[string][]byte{}
		for _, step := range []string{"5m", "1h"} {
			info, err := os.Stat(timeseries(m.ID, step))
			if err != nil || info.ModTime().Before(fresh) {
				bodies = nil
				break
			}
			if bodies[step], err = os.ReadFile(timeseries(m.ID, step)); err != nil {
				return 0, 0, err
			}
		}
		if bodies == nil {
			if extras >= cacheExtras {
				continue
			}
			if standIn == nil {
				if standIn, err = standInTimeseries(timeseries); err != nil {
					return 0, 0, err
				}
			}
			extras++
			bodies = standIn
		}
		for step, b := range bodies {
			if err := os.WriteFile(filepath.Join(out, "timeseries", fmt.Sprintf("%d-%s.json", m.ID, step)), b, 0o644); err != nil {
				return 0, 0, err
			}
		}
		ids = append(ids, m.ID)
	}
	if len(ids) == extras {
		return 0, 0, fmt.Errorf("no item's timeseries was fetched in the hour before %s", time.Unix(capturedAt, 0).UTC().Format(time.RFC3339))
	}
	sort.Ints(ids)
	meta, err := json.Marshal(map[string]any{"captured_at": capturedAt, "item_ids": ids})
	if err != nil {
		return 0, 0, err
	}
	return len(ids), extras, os.WriteFile(filepath.Join(out, "meta.json"), meta, 0o644)
}

// standInTimeseries is the timeseries the corpus serves for an item the
// cache's last scoring run didn't fetch: item 2's (Cannonball, a liquid
// item).
func standInTimeseries(timeseries func(id int, step string) string) (map[string][]byte, error) {
	bodies := map[string][]byte{}
	for _, step := range []string{"5m", "1h"} {
		b, err := os.ReadFile(timeseries(2, step))
		if err != nil {
			return nil, fmt.Errorf("stand-in timeseries: %w", err)
		}
		bodies[step] = b
	}
	return bodies, nil
}
