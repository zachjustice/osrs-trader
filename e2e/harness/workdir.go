// Package harness provides the black-box e2e harness for the `flip`
// CLI and `flip web` server: a fake wiki API, a per-test CWD sandbox, SQLite
// seeders, subprocess execution, and fixture builders. Every helper here
// treats both surfaces as black boxes -- exec + HTTP only, never a Go
// import -- so the same suite runs unchanged against any binary by pointing
// FLIP_BIN at it.
package harness

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Holding mirrors internal/config's Holding struct: one operator-held
// position the CLI advises on ("sell now?") alongside the shortlist.
type Holding struct {
	ID      int     `yaml:"id"`
	Qty     int     `yaml:"qty"`
	AvgCost float64 `yaml:"avg_cost"`
}

// Config mirrors internal/config's OPERATOR_KEYS exactly -- the keys a
// config.yaml may set. Do not add fields here that aren't in OPERATOR_KEYS;
// every other strategy knob is a named code constant in its owning Go
// package (root CLAUDE.md Rule 4) and has no YAML surface to test.
type Config struct {
	AvailableGold *int64 `yaml:"available_gold"`
	NSlots        *int   `yaml:"n_slots"`
	Members       *bool  `yaml:"members"`
	// TradeHorizonMinutes / DefaultTradeHorizonMinutes replace the old
	// horizon_hours / sell_window_hours pair: a tier is ONE number of
	// minutes covering both legs, split 50/50 (horizon_hours ==
	// sell_window_hours == minutes/120). See plans/done/2026_08_29-trade-horizon-tiers.md.
	TradeHorizonMinutes        []int     `yaml:"trade_horizon_minutes"`
	DefaultTradeHorizonMinutes *int      `yaml:"default_trade_horizon_minutes"`
	MinProfitPerSlot           *int64    `yaml:"min_profit_per_slot"`
	MinNetMargin               *float64  `yaml:"min_net_margin"`
	ShortlistSize              *int      `yaml:"shortlist_size"`
	BlacklistIDs               []int     `yaml:"blacklist_ids"`
	Holdings                   []Holding `yaml:"holdings"`
	UserAgent                  *string   `yaml:"user_agent"`
	DBPath                     *string   `yaml:"db_path"`
	JournalPath                *string   `yaml:"journal_path"`
}

// SuiteTradeHorizonMinutes is the trade-horizon tier every acceptance test
// runs under unless it names its own. 480 minutes is 4h/4h, which keeps the
// suite's BUY window at the 4h the goldens were originally baselined under;
// the 50/50 tier split means the old 36h sell window is no longer
// expressible at all (see plans/done/2026_08_29-trade-horizon-tiers.md).
const SuiteTradeHorizonMinutes = 480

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
// workdir. cache_dir is NOT an operator config key (internal/config's
// OPERATOR_KEYS), so the only way to isolate it between tests is CWD.
func (w *Workdir) CacheDir() string { return w.Path(".cache") }

// TradesPath is where earlier plugin versions kept their Offer History File
// under this workdir's HOME: ~/.runelite/flipcopilot/trades.json. The server
// reads no such file; tests plant one here to prove it.
func (w *Workdir) TradesPath() string {
	return w.Path(".runelite", "flipcopilot", "trades.json")
}

// TradesBackupPath is where earlier plugin versions kept the Offer History
// File's backup: ~/.runelite/flipcopilot/trades.backup.json.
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
	// The suite pins its OWN operating point rather than inheriting
	// internal/config's shipped tier list: the goldens are a function of
	// the window, so a change to the shipped default (which is a strategy
	// decision, made via /tune) must not silently re-mean every acceptance
	// expectation. SuiteTradeHorizonMinutes is that pin.
	tiers := cfg.TradeHorizonMinutes
	if tiers == nil {
		tiers = []int{SuiteTradeHorizonMinutes}
	}
	fmt.Fprintf(&b, "trade_horizon_minutes:\n")
	for _, m := range tiers {
		fmt.Fprintf(&b, "  - %d\n", m)
	}
	def := tiers[0]
	if cfg.DefaultTradeHorizonMinutes != nil {
		def = *cfg.DefaultTradeHorizonMinutes
	}
	fmt.Fprintf(&b, "default_trade_horizon_minutes: %d\n", def)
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
