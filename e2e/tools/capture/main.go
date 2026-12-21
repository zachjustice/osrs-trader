// Command capture is a one-shot recorder: it hits the REAL OSRS Wiki prices
// API and writes e2e/testdata/wiki/, the corpus the fake wiki
// (harness/wiki.go) serves back during tests. Run it by hand when the
// fixture set needs refreshing; it is not run in CI.
//
//	cd e2e && go run ./tools/capture
//
// It is deliberately polite: one item at a time, a short sleep between
// requests, and a descriptive User-Agent naming this project and a contact,
// per the wiki API's own request ("identify your project").
//
// With -from-cache it instead builds a production-scale corpus from flip's
// Wiki cache, offline, for the perf host (e2e/README.md):
//
//	cd e2e && go run ./tools/capture -from-cache ../.cache -out ../data/perf-wiki
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

const baseURL = "https://prices.runescape.wiki/api/v1/osrs"
const userAgent = "quality-flipping-algorithm-e2e-capture/1.0 (github.com/zachjustice/quality-flipping-algorithm; contact: claude@zachjustice.dev)"

// The hand-picked item ids, each special one chosen to exercise one
// evaluate/tax/prefilter path. Comments mark WHY each special one is here;
// the rest are liquid mainstays that give the shortlist real candidates to
// rank.
var itemIDs = []int{
	// -- special cases (each exercises a specific rule) --
	554,   // Fire rune: dense/cheap, price < 50gp -> untaxed (taxes.TaxMinPrice)
	561,   // Nature rune: dense/cheap, liquid mainstay
	9731,  // Mind shield: thin/expensive
	558,   // Mind rune: taxes.DefaultExemptIDs (tax-exempt)
	13190, // Old school bond: taxes.DefaultExemptIDs, members-gated, very high price
	20997, // Twisted bow: very high price -> exercises the 5,000,000 tax cap per unit
	315,   // Shrimps: sub-50gp, F2P, tax-exempt (untaxed via price floor too)
	11212, // Infernal cape: members-only, thin/expensive market

	// -- members-only mainstays --
	12934, // Zulrah's scales
	11840, // Dragon bones
	1513,  // Magic logs
	1515,  // Yew logs

	// -- F2P mainstays --
	314,  // Feather
	1777, // Bucket
	440,  // Iron ore
	453,  // Coal

	// -- runes (dense, cheap, high volume) --
	555, // Water rune
	556, // Air rune
	557, // Earth rune
	562, // Chaos rune
	563, // Law rune
	565, // Blood rune
	560, // Death rune
	566, // Soul rune

	// -- ammo / arrows (tax-exempt low tier + non-exempt higher tier) --
	882, // Bronze arrow (exempt)
	892, // Steel arrow (non-exempt higher tier, contrast with 882)

	// -- food --
	379,  // Lobster (exempt)
	385,  // Shark (non-exempt, high volume)
	7946, // Saradomin brew(4)

	// -- potions --
	2434, // Prayer potion(4)
	3024, // Super combat potion(4)

	// -- high-value gear (thin, expensive) --
	11832, // Bandos chestplate
	11834, // Bandos tassets
	4151,  // Abyssal whip
	1215,  // Rune dagger (cheap gear, contrast)

	// -- ores / bars / smithing --
	2359, // Gold bar
	2361, // Silver bar
	2353, // Steel bar

	// -- herblore / farming --
	207,  // Grimy ranarr weed
	5295, // Ranarr seed

	// -- misc tax-exempt tools --
	1735, // Shears (exempt tool)
	1755, // Chisel (exempt tool)
	5341, // Rake (exempt tool)
	952,  // Spade (exempt tool)
	2347, // Hammer (exempt tool)

	// -- boss drop staples (liquid, mid/high value) --
	21003, // Avernic defender hilt
	13652, // Dragon claws
	11284, // Dragon boots

	// -- more liquid mainstays to round out ~50 unique ids --
	1601, // Rune sword
	1305, // Rune 2h sword
	1127, // Rune platebody
	1079, // Rune platelegs
}

func uniqueIDs(ids []int) []int {
	seen := map[int]bool{}
	out := make([]int, 0, len(ids))
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

func main() {
	cache := flag.String("from-cache", "", "build a production-scale corpus from this flip Wiki cache directory instead of capturing")
	out := flag.String("out", "", "with -from-cache: the corpus directory to write")
	flag.Parse()
	if *cache != "" {
		if *out == "" {
			fmt.Fprintln(os.Stderr, "capture: -from-cache needs -out")
			os.Exit(2)
		}
		items, extras, err := fromCache(*cache, *out)
		if err != nil {
			fmt.Fprintf(os.Stderr, "capture: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("%d items, %d of them stand-ins outside the last scoring run\n", items, extras)
		return
	}

	ids := uniqueIDs(itemIDs)
	fmt.Printf("capturing %d unique item ids\n", len(ids))

	// Run this from the e2e/ module root: `go run ./tools/capture`.
	outDir := "testdata/wiki"
	mustMkdir(filepath.Join(outDir, "timeseries"))
	mustMkdir(filepath.Join(outDir, "5m"))

	client := &http.Client{Timeout: 30 * time.Second}
	totalBytes := 0

	// -- /mapping, trimmed to our ids --
	mappingRaw := fetch(client, baseURL+"/mapping")
	var mappingAll []map[string]any
	must(json.Unmarshal(mappingRaw, &mappingAll))
	idSet := map[int]bool{}
	for _, id := range ids {
		idSet[id] = true
	}
	var mappingTrimmed []map[string]any
	for _, item := range mappingAll {
		idFloat, ok := item["id"].(float64)
		if !ok {
			continue
		}
		if idSet[int(idFloat)] {
			mappingTrimmed = append(mappingTrimmed, item)
		}
	}
	found := map[int]bool{}
	for _, item := range mappingTrimmed {
		found[int(item["id"].(float64))] = true
	}
	for _, id := range ids {
		if !found[id] {
			fmt.Printf("WARNING: id %d not found in /mapping -- dropping from corpus\n", id)
		}
	}
	// Only keep ids that actually resolved in /mapping from here on.
	var resolvedIDs []int
	for _, id := range ids {
		if found[id] {
			resolvedIDs = append(resolvedIDs, id)
		}
	}
	totalBytes += writeJSON(filepath.Join(outDir, "mapping.json"), mappingTrimmed)
	fmt.Printf("mapping: %d/%d ids resolved\n", len(resolvedIDs), len(ids))

	// -- /latest, trimmed --
	latestRaw := fetch(client, baseURL+"/latest")
	var latestEnvelope struct {
		Data map[string]any `json:"data"`
	}
	must(json.Unmarshal(latestRaw, &latestEnvelope))
	latestTrimmed := trimDataMap(latestEnvelope.Data, resolvedIDs)
	totalBytes += writeJSON(filepath.Join(outDir, "latest.json"), map[string]any{"data": latestTrimmed})

	// -- /1h, trimmed --
	oneHourRaw := fetch(client, baseURL+"/1h")
	var oneHourEnvelope struct {
		Data map[string]any `json:"data"`
	}
	must(json.Unmarshal(oneHourRaw, &oneHourEnvelope))
	oneHourTrimmed := trimDataMap(oneHourEnvelope.Data, resolvedIDs)
	totalBytes += writeJSON(filepath.Join(outDir, "1h.json"), map[string]any{"data": oneHourTrimmed})

	// -- /timeseries for each id, at both 5m and 1h --
	for _, id := range resolvedIDs {
		for _, timestep := range []string{"5m", "1h"} {
			url := fmt.Sprintf("%s/timeseries?timestep=%s&id=%d", baseURL, timestep, id)
			raw := fetch(client, url)
			var envelope struct {
				Data []any `json:"data"`
			}
			must(json.Unmarshal(raw, &envelope))
			fname := filepath.Join(outDir, "timeseries", fmt.Sprintf("%d-%s.json", id, timestep))
			totalBytes += writeJSON(fname, map[string]any{"data": envelope.Data})
			politeSleep()
		}
	}

	// -- /5m: fetch the current window (used as the "latest" fixture) plus a
	// few aligned historical windows so `flip collect` has something to
	// backfill against. We derive the historical windows' per-item data from
	// the 5m timeseries we already captured (same source data, just
	// reshaped into the full-market envelope shape), rather than hitting
	// /5m?timestamp=... repeatedly for windows the real API may not have
	// full-market snapshots for at exactly this moment.
	latestFiveMinRaw := fetch(client, baseURL+"/5m")
	var latestFiveMin struct {
		Timestamp int64          `json:"timestamp"`
		Data      map[string]any `json:"data"`
	}
	must(json.Unmarshal(latestFiveMinRaw, &latestFiveMin))
	latestFiveMinTrimmed := trimDataMap(latestFiveMin.Data, resolvedIDs)
	totalBytes += writeJSON(filepath.Join(outDir, "5m", "latest.json"), map[string]any{
		"timestamp": latestFiveMin.Timestamp,
		"data":      latestFiveMinTrimmed,
	})

	capturedAt := time.Now().Unix()
	// Also write a handful of past aligned windows synthesized from the 5m
	// timeseries data captured above, so SeedMarket / collect --backfill
	// tests have more than one window to work with. Read them back out of
	// the timeseries files we just wrote.
	windowsWritten := synthesizeHistoricalWindows(outDir, resolvedIDs, capturedAt)
	fmt.Printf("synthesized %d historical /5m windows from captured timeseries\n", windowsWritten)

	meta := map[string]any{
		"captured_at": capturedAt,
		"item_count":  len(resolvedIDs),
		"item_ids":    resolvedIDs,
	}
	totalBytes += writeJSON(filepath.Join(outDir, "meta.json"), meta)

	marketRows := deriveMarketJSONL(outDir, resolvedIDs, "testdata/market/five_minute.jsonl")
	fmt.Printf("derived %d five_minute rows into testdata/market/five_minute.jsonl\n", marketRows)

	fmt.Printf("done: %d items, ~%d bytes written, captured_at=%d\n", len(resolvedIDs), totalBytes, capturedAt)
}

// marketRow is one line of testdata/market/five_minute.jsonl -- the exact
// column set of internal/store's `five_minute` table, so harness.SeedMarket
// can insert these rows verbatim.
type marketRow struct {
	TS              int64  `json:"ts"`
	ItemID          int    `json:"item_id"`
	AvgHighPrice    *int64 `json:"avg_high_price"`
	AvgLowPrice     *int64 `json:"avg_low_price"`
	HighPriceVolume int64  `json:"high_price_volume"`
	LowPriceVolume  int64  `json:"low_price_volume"`
}

// deriveMarketJSONL reads back the captured 5m timeseries files and emits
// one JSONL line per (item_id, ts) point -- feeds the multi-hour
// persistence prefilter and `backtest --source db` when seeded via
// harness.SeedMarket. Uses the FULL captured 5m history per item (not just
// the synthesized recent windows) so there are enough hours of coverage for
// the prefilter's PREFILTER_MIN_HISTORY_HOURS floor.
func deriveMarketJSONL(wikiDir string, ids []int, outPath string) int {
	type point struct {
		Timestamp       int64  `json:"timestamp"`
		AvgHighPrice    *int64 `json:"avgHighPrice"`
		AvgLowPrice     *int64 `json:"avgLowPrice"`
		HighPriceVolume *int64 `json:"highPriceVolume"`
		LowPriceVolume  *int64 `json:"lowPriceVolume"`
	}

	mustMkdir(filepath.Dir(outPath))
	f, err := os.Create(outPath)
	must(err)
	defer f.Close()
	enc := json.NewEncoder(f)

	count := 0
	for _, id := range ids {
		fname := filepath.Join(wikiDir, "timeseries", fmt.Sprintf("%d-5m.json", id))
		b, err := os.ReadFile(fname)
		if err != nil {
			continue
		}
		var envelope struct {
			Data []point `json:"data"`
		}
		if err := json.Unmarshal(b, &envelope); err != nil {
			continue
		}
		for _, p := range envelope.Data {
			if p.AvgHighPrice == nil && p.AvgLowPrice == nil {
				continue // no trades this bucket -- nothing to seed
			}
			hv := int64(0)
			if p.HighPriceVolume != nil {
				hv = *p.HighPriceVolume
			}
			lv := int64(0)
			if p.LowPriceVolume != nil {
				lv = *p.LowPriceVolume
			}
			row := marketRow{
				TS:              p.Timestamp,
				ItemID:          id,
				AvgHighPrice:    p.AvgHighPrice,
				AvgLowPrice:     p.AvgLowPrice,
				HighPriceVolume: hv,
				LowPriceVolume:  lv,
			}
			must(enc.Encode(row))
			count++
		}
	}
	return count
}

// synthesizeHistoricalWindows reads back the 5m timeseries JSON files just
// written and re-slices them into full-market {"timestamp","data"} envelopes
// for the last few aligned 300s buckets that have data for at least one
// item, writing one file per window under testdata/wiki/5m/<ts>.json.
func synthesizeHistoricalWindows(outDir string, ids []int, capturedAt int64) int {
	type point struct {
		Timestamp       int64  `json:"timestamp"`
		AvgHighPrice    *int64 `json:"avgHighPrice"`
		AvgLowPrice     *int64 `json:"avgLowPrice"`
		HighPriceVolume *int64 `json:"highPriceVolume"`
		LowPriceVolume  *int64 `json:"lowPriceVolume"`
	}
	perItem := map[int][]point{}
	for _, id := range ids {
		fname := filepath.Join(outDir, "timeseries", fmt.Sprintf("%d-5m.json", id))
		b, err := os.ReadFile(fname)
		if err != nil {
			continue
		}
		var envelope struct {
			Data []point `json:"data"`
		}
		if err := json.Unmarshal(b, &envelope); err != nil {
			continue
		}
		perItem[id] = envelope.Data
	}

	// Collect the union of the most recent ~24 aligned timestamps across all
	// items (5m timeseries endpoint returns a bounded recent window).
	tsSet := map[int64]bool{}
	for _, points := range perItem {
		start := 0
		if len(points) > 24 {
			start = len(points) - 24
		}
		for _, p := range points[start:] {
			tsSet[p.Timestamp] = true
		}
	}

	written := 0
	for ts := range tsSet {
		data := map[string]any{}
		for id, points := range perItem {
			for _, p := range points {
				if p.Timestamp != ts {
					continue
				}
				data[strconv.Itoa(id)] = map[string]any{
					"avgHighPrice":    p.AvgHighPrice,
					"avgLowPrice":     p.AvgLowPrice,
					"highPriceVolume": p.HighPriceVolume,
					"lowPriceVolume":  p.LowPriceVolume,
				}
				break
			}
		}
		if len(data) == 0 {
			continue
		}
		fname := filepath.Join(outDir, "5m", fmt.Sprintf("%d.json", ts))
		writeJSON(fname, map[string]any{"timestamp": ts, "data": data})
		written++
	}
	return written
}

func trimDataMap(data map[string]any, ids []int) map[string]any {
	out := map[string]any{}
	for _, id := range ids {
		key := strconv.Itoa(id)
		if v, ok := data[key]; ok {
			out[key] = v
		}
	}
	return out
}

func fetch(client *http.Client, url string) []byte {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	must(err)
	req.Header.Set("User-Agent", userAgent)
	resp, err := client.Do(req)
	must(err)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		panic(fmt.Sprintf("GET %s: status %d: %s", url, resp.StatusCode, string(body)))
	}
	body, err := io.ReadAll(resp.Body)
	must(err)
	fmt.Printf("GET %s -> %d bytes\n", url, len(body))
	return body
}

func politeSleep() {
	time.Sleep(150 * time.Millisecond)
}

func writeJSON(path string, v any) int {
	b, err := json.Marshal(v)
	must(err)
	must(os.WriteFile(path, b, 0o644))
	return len(b)
}

func mustMkdir(path string) {
	must(os.MkdirAll(path, 0o755))
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}
