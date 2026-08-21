// Package harness provides the black-box conformance harness for the `flip`
// CLI and `flip web` server: a fake wiki API, a per-test CWD sandbox, SQLite
// seeders, subprocess execution, and fixture builders. Every helper here
// treats both surfaces as black boxes -- exec + HTTP only, never a Python
// import -- so the same suite runs unchanged against the Go rewrite by
// pointing FLIP_BIN at the new binary.
package harness

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Holding mirrors flip/config.py's Holding dataclass: one operator-held
// position the CLI advises on ("sell now?") alongside the shortlist.
type Holding struct {
	ID      int     `yaml:"id"`
	Qty     int     `yaml:"qty"`
	AvgCost float64 `yaml:"avg_cost"`
}

// Config mirrors flip/config.py's OPERATOR_KEYS exactly -- the 13 keys a
// config.yaml may set. Do not add fields here that aren't in OPERATOR_KEYS;
// every other strategy knob is a named code constant in its owning Python
// module (root CLAUDE.md Rule 4) and has no YAML surface to test.
type Config struct {
	AvailableGold    *int64    `yaml:"available_gold"`
	NSlots           *int      `yaml:"n_slots"`
	Members          *bool     `yaml:"members"`
	HorizonHours     *float64  `yaml:"horizon_hours"`
	SellWindowHours  *float64  `yaml:"sell_window_hours"`
	MinProfitPerSlot *int64    `yaml:"min_profit_per_slot"`
	MinNetMargin     *float64  `yaml:"min_net_margin"`
	ShortlistSize    *int      `yaml:"shortlist_size"`
	BlacklistIDs     []int     `yaml:"blacklist_ids"`
	Holdings         []Holding `yaml:"holdings"`
	UserAgent        *string   `yaml:"user_agent"`
	DBPath           *string   `yaml:"db_path"`
	JournalPath      *string   `yaml:"journal_path"`
}

// Workdir is a sandboxed CWD for one test: config.yaml, data/, .cache/, and
// (via HOME) ~/.runelite/flipcopilot/trades.json all live under it. The CLI
// is CWD-sensitive -- it auto-loads ./config.yaml and writes ./data/*.db and
// ./.cache/ with no override for the cache dir -- so isolating CWD is the
// only way to isolate a test's disk cache from every other test.
type Workdir struct {
	Dir string
}

// NewWorkdir creates a fresh temp directory to act as the CLI's CWD, cleaned
// up automatically at the end of the test (t.TempDir's usual guarantee).
func NewWorkdir(t *testing.T) *Workdir {
	t.Helper()
	dir := t.TempDir()
	return &Workdir{Dir: dir}
}

// Path joins one or more path elements onto the workdir root.
func (w *Workdir) Path(elem ...string) string {
	return filepath.Join(append([]string{w.Dir}, elem...)...)
}

// DBPath is the default location of market.db under this workdir.
func (w *Workdir) DBPath() string { return w.Path("data", "market.db") }

// JournalPath is the default location of journal.db under this workdir.
func (w *Workdir) JournalPath() string { return w.Path("data", "journal.db") }

// CacheDir is the default location of the HTTP disk cache under this
// workdir. cache_dir is NOT an operator config key (flip/config.py
// OPERATOR_KEYS), so the only way to isolate it between tests is CWD.
func (w *Workdir) CacheDir() string { return w.Path(".cache") }

// TradesPath is where the plugin's Offer History File lives under this
// workdir's HOME: ~/.runelite/flipcopilot/trades.json (see
// runelite-plugin/.../OfferHistoryFile.java: DATA_DIR_NAME="flipcopilot",
// LIVE_FILE_NAME="trades.json").
func (w *Workdir) TradesPath() string {
	return w.Path(".runelite", "flipcopilot", "trades.json")
}

// TradesBackupPath is the plugin's backup file: ~/.runelite/flipcopilot/trades.backup.json.
func (w *Workdir) TradesBackupPath() string {
	return w.Path(".runelite", "flipcopilot", "trades.backup.json")
}

// WriteConfig marshals cfg to YAML by hand (the operator surface is small
// and flat enough that a hand-rolled emitter avoids an extra dependency) and
// writes it to <workdir>/config.yaml.
func (w *Workdir) WriteConfig(t *testing.T, cfg Config) {
	t.Helper()
	var b strings.Builder
	if cfg.AvailableGold != nil {
		fmt.Fprintf(&b, "available_gold: %d\n", *cfg.AvailableGold)
	}
	if cfg.NSlots != nil {
		fmt.Fprintf(&b, "n_slots: %d\n", *cfg.NSlots)
	}
	if cfg.Members != nil {
		fmt.Fprintf(&b, "members: %s\n", strconv.FormatBool(*cfg.Members))
	}
	if cfg.HorizonHours != nil {
		fmt.Fprintf(&b, "horizon_hours: %s\n", trimFloat(*cfg.HorizonHours))
	}
	if cfg.SellWindowHours != nil {
		fmt.Fprintf(&b, "sell_window_hours: %s\n", trimFloat(*cfg.SellWindowHours))
	}
	if cfg.MinProfitPerSlot != nil {
		fmt.Fprintf(&b, "min_profit_per_slot: %d\n", *cfg.MinProfitPerSlot)
	}
	if cfg.MinNetMargin != nil {
		fmt.Fprintf(&b, "min_net_margin: %s\n", trimFloat(*cfg.MinNetMargin))
	}
	if cfg.ShortlistSize != nil {
		fmt.Fprintf(&b, "shortlist_size: %d\n", *cfg.ShortlistSize)
	}
	if cfg.BlacklistIDs != nil {
		fmt.Fprintf(&b, "blacklist_ids:\n")
		for _, id := range cfg.BlacklistIDs {
			fmt.Fprintf(&b, "  - %d\n", id)
		}
	}
	if cfg.Holdings != nil {
		fmt.Fprintf(&b, "holdings:\n")
		for _, h := range cfg.Holdings {
			fmt.Fprintf(&b, "  - id: %d\n    qty: %d\n    avg_cost: %s\n", h.ID, h.Qty, trimFloat(h.AvgCost))
		}
	}
	if cfg.UserAgent != nil {
		fmt.Fprintf(&b, "user_agent: %q\n", *cfg.UserAgent)
	}
	if cfg.DBPath != nil {
		fmt.Fprintf(&b, "db_path: %q\n", *cfg.DBPath)
	}
	if cfg.JournalPath != nil {
		fmt.Fprintf(&b, "journal_path: %q\n", *cfg.JournalPath)
	}
	if err := os.WriteFile(w.Path("config.yaml"), []byte(b.String()), 0o644); err != nil {
		t.Fatalf("write config.yaml: %v", err)
	}
}

// WriteRawConfig writes literal YAML text to config.yaml -- for cases that
// need an unknown or removed key (config-rejection tests) that the typed
// Config struct deliberately can't express.
func (w *Workdir) WriteRawConfig(t *testing.T, yaml string) {
	t.Helper()
	if err := os.WriteFile(w.Path("config.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatalf("write config.yaml: %v", err)
	}
}

// WriteTrades writes the plugin's Offer History File (trades.json) under
// this workdir's HOME. Pass raw JSON bytes built with PluginJSON/PluginOffer
// from fixtures.go, or hand-written JSON for malformed-file cases.
func (w *Workdir) WriteTrades(t *testing.T, jsonBytes []byte) {
	t.Helper()
	path := w.TradesPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir trades dir: %v", err)
	}
	if err := os.WriteFile(path, jsonBytes, 0o644); err != nil {
		t.Fatalf("write trades.json: %v", err)
	}
}

// WriteTradesBackup writes the plugin's backup Offer History File
// (trades.backup.json) under this workdir's HOME.
func (w *Workdir) WriteTradesBackup(t *testing.T, jsonBytes []byte) {
	t.Helper()
	path := w.TradesBackupPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir trades backup dir: %v", err)
	}
	if err := os.WriteFile(path, jsonBytes, 0o644); err != nil {
		t.Fatalf("write trades.backup.json: %v", err)
	}
}

func trimFloat(f float64) string {
	s := strconv.FormatFloat(f, 'f', -1, 64)
	return s
}
