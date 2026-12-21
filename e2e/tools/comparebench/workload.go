package main

// workload.go generates the benchmark's fixed workload: a market.db, a
// config.yaml, a /mapping and a manifest, all from code, so a fresh
// checkout needs no captured data and every revision replays the same
// input. Change workloadVersion with any change here: timings and exports
// compare only within one version.
//
// The manifest reaches every costly path of a paired comparison: both DB
// replays, the declared context and the eleven capacity stress scenarios,
// reset temporal blocks with eight development blocks (enough for a
// block-bootstrap interval) and two held-out ones (too few, so insufficient
// evidence), the concentration rerun of each role without its top item, and
// the arm exports. One decision opens each five-hour block, past the 168
// hours the Prefilter's admission needs and clear of the four-hour embargo
// (one-hour windows plus two hours of 30-minute revisit lags).

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

const workloadVersion = "paired-compare-v1"

const (
	benchBase        int64 = 500_200 * 3600
	benchWarmupHours int64 = 168
	benchBlockHours  int64 = 5
)

// benchBlocks are the temporal blocks in order, each benchBlockHours long.
var benchBlocks = func() [][2]string {
	blocks := [][2]string{{"train", "train"}}
	for i := 1; i <= 8; i++ {
		blocks = append(blocks, [2]string{fmt.Sprintf("dev-%d", i), "development"})
	}
	for i := 1; i <= 2; i++ {
		blocks = append(blocks, [2]string{fmt.Sprintf("held-out-%d", i), "held-out"})
	}
	return blocks
}()

// benchEndHour is the hour the last block ends.
var benchEndHour = benchWarmupHours + benchBlockHours*int64(len(benchBlocks))

// benchNow is FLIP_NOW for every run: just past the market's last row.
var benchNow = benchBase + (benchEndHour+3)*3600

// benchItem trades around low on a sine of period five-minute buckets,
// drifting on a slower one, with a fixed spread and volume a side. The
// four pass the Prefilter, so the top-3 cut truncates one and the two DB
// replays admit different universes.
type benchItem struct {
	id                       int
	name                     string
	limit                    int
	low, amp, period, spread int64
	volume                   int64
}

var benchItems = []benchItem{
	{554, "Fire rune", 50000, 1000, 25, 5, 90, 300},
	{556, "Air rune", 50000, 2000, 25, 6, 90, 600},
	{562, "Chaos rune", 18000, 3000, 25, 7, 90, 900},
	{560, "Death rune", 25000, 1500, 30, 11, 80, 500},
}

// benchMapping is the /mapping the fake Wiki serves.
func benchMapping() []byte {
	type row struct {
		ID      int    `json:"id"`
		Name    string `json:"name"`
		Limit   int    `json:"limit"`
		Members bool   `json:"members"`
	}
	rows := make([]row, len(benchItems))
	for i, it := range benchItems {
		rows[i] = row{ID: it.id, Name: it.name, Limit: it.limit}
	}
	b, _ := json.Marshal(rows)
	return b
}

// benchConfig pins every operator key the replay reads, so a change to a
// shipped default shows up as a changed result rather than a new workload.
const benchConfig = `members: false
trade_horizon_minutes:
  - 120
default_trade_horizon_minutes: 120
min_profit_per_slot: 100
min_net_margin: 0
blacklist_ids: []
`

func benchManifest() []byte {
	type block struct {
		Name    string `json:"name"`
		Role    string `json:"role"`
		StartTS int64  `json:"start_ts"`
		EndTS   int64  `json:"end_ts"`
	}
	blocks := make([]block, len(benchBlocks))
	for i, b := range benchBlocks {
		start := benchBase + (benchWarmupHours+benchBlockHours*int64(i))*3600
		blocks[i] = block{Name: b[0], Role: b[1], StartTS: start, EndTS: start + benchBlockHours*3600}
	}
	m := map[string]any{
		"manifest_version": 1,
		"seed":             900,
		"treatment":        "experiment",
		"replays":          []string{"db-prefilter", "db-top-volume"},
		"top_n":            3,
		"clock": map[string]any{
			"start_ts":     blocks[0].StartTS,
			"step_seconds": benchBlockHours * 3600,
			"count":        len(blocks),
			"cutoff_ts":    benchBase + (benchEndHour+2)*3600,
		},
		"execution": map[string]any{
			"revisit":          map[string]any{"policy": "manual", "every_seconds": 1800},
			"holding_mark":     "bid",
			"replay_fill_rate": 0.1,
		},
		"personal_context": map[string]any{"gold": 8_500_000, "slots": 8},
		"stress":           map[string]any{"items": []int{554, 556, 562}},
		"temporal":         map[string]any{"blocks": blocks, "state_protocol": "reset"},
		"control":          map[string]any{"name": "control", "horizon_minutes": 120, "fit_blocks": []string{"train"}},
		"variant":          map[string]any{"name": "joint-paths", "horizon_minutes": 120, "experiment": "joint-paths"},
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	return append(b, '\n')
}

// writeFixture writes config.yaml, manifest.json and data/market.db into dir.
func writeFixture(dir string) error {
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(benchConfig), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), benchManifest(), 0o644); err != nil {
		return err
	}
	return writeMarket(filepath.Join(dir, "data", "market.db"))
}

// writeMarket writes the five_minute rows (internal/store's table); flip
// applies the rest of its schema when it opens the file.
func writeMarket(path string) error {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE five_minute (
    ts        INTEGER NOT NULL,
    item_id   INTEGER NOT NULL,
    avg_high_price     INTEGER,
    avg_low_price      INTEGER,
    high_price_volume  INTEGER NOT NULL DEFAULT 0,
    low_price_volume   INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (ts, item_id)
) WITHOUT ROWID`); err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`INSERT INTO five_minute VALUES (?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	wave := func(b int64, amp, period int64) int64 {
		return int64(float64(amp) * math.Sin(2*math.Pi*float64(b)/float64(period)))
	}
	for b := int64(0); b < (benchEndHour+3)*12; b++ {
		for _, it := range benchItems {
			low := it.low + wave(b, it.amp, it.period) + wave(b, 40, it.period*37)
			if _, err := stmt.Exec(benchBase+b*300, it.id, low+it.spread, low, it.volume, it.volume); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}
