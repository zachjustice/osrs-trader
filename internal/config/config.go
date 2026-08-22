// Package config is the operator configuration surface for the flip
// engine.
//
// The Python rewrite (plans/rewrite.md, Phase 2) slimmed the operator
// surface -- the set of keys a YAML file may set -- to a fixed list
// (OperatorKeys). Rule 4 ("no new knobs", root CLAUDE.md "Config surface"):
// every strategy value that used to be a tunable config key is now a named
// code constant in its owning package (Hampel window/k in series, queue
// share and the Wilson z in estimators, the q-grid and prefilter
// thresholds in evaluate, the tax rate/cap/min-price in taxes, ...).
// Changing any of them is a /tune action with a tuning/CHANGELOG.md entry,
// not a config edit.
//
// LoadConfig, the operator entry point, enforces the slim surface: it
// rejects unknown keys, AND it rejects known-REMOVED keys (RemovedKeys)
// with a loud error naming where the value went, so a stale main-era
// config.yaml (one still carrying `rho:` or `recency_half_life_hours:`)
// fails fast instead of silently dropping operator intent.
//
// Config itself carries only the operator surface and infrastructure
// plumbing (paths). The transitional compatibility fields the Python
// module kept during its own multi-phase rewrite are gone: every one of
// them is now a named constant in its owning package, or a value in
// RemovedKeys pointing at where it went.
package config

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Holding is one item the operator already holds, used by the SELL advice
// table. It mirrors flip/config.py's Holding dataclass field-for-field.
type Holding struct {
	ID      int     `yaml:"id"`
	Qty     int     `yaml:"qty"`
	AvgCost float64 `yaml:"avg_cost"`
}

// OperatorKeys is the complete operator surface (root CLAUDE.md "Config
// surface"): the ONLY keys a YAML file / operator may set. Everything else
// on Config is infrastructure plumbing (paths), not something a config.yaml
// may name.
var OperatorKeys = map[string]struct{}{
	"available_gold":      {},
	"n_slots":             {},
	"members":             {},
	"horizon_hours":       {},
	"sell_window_hours":   {},
	"min_profit_per_slot": {},
	"min_net_margin":      {},
	"shortlist_size":      {},
	"blacklist_ids":       {},
	"holdings":            {},
	"user_agent":          {},
	"db_path":             {},
	"journal_path":        {},
}

// RemovedKeys are config keys that existed on main but have been removed
// from the operator surface in the rewrite (relocated to code constants, or
// deleted outright). A stale config.yaml carrying any of them must fail
// loudly, pointing the operator at plans/rewrite.md.
//
// An empty string means "deleted, no replacement"; any other string names
// where the value went now -- a code constant in its owning package, or the
// operator key that replaced it.
var RemovedKeys = map[string]string{
	"rho":                     "",
	"recency_half_life_hours": "flip.evaluate.LEVEL_HALF_LIFE_H (levels only)",
	"ou_sparse_min_mids":      "flip.evaluate.OU_SPARSE_MIN_MIDS",
	"min_window_rows":         "flip.store (Phase 3 constant)",
	"max_position_frac":       "",
	"cash_reserve_frac":       "",
	"lookback_hours":          "flip.evaluate.LOOKBACK_HOURS",
	"min_hourly_volume":       "flip.evaluate.MIN_HOURLY_VOLUME",
	"min_hourly_edge_gp":      "flip.evaluate.MIN_HOURLY_EDGE_GP",
	"min_edge":                "the operator key `min_net_margin` (net take-home margin, after tax)",
	"participation":           "flip.estimators.QUEUE_SHARE (sizing) + REPLAY_FILL_RATE (replay)",
	"impact_free_units":       "flip.evaluate.IMPACT_FREE_UNITS",
	"q_grid":                  "flip.evaluate.Q_GRID",
	"hampel_window":           "flip.series.HAMPEL_WINDOW",
	"hampel_k":                "flip.series.HAMPEL_K",
	"min_coverage":            "flip.evaluate.MIN_COVERAGE",
	"max_staleness_min":       "flip.evaluate.MAX_STALENESS_MIN",
	"max_bucket_volume_frac":  "flip.evaluate.MAX_BUCKET_VOLUME_FRAC",
	"drift_guard_frac":        "flip.evaluate.DRIFT_GUARD_FRAC",
	"drift_window_hours":      "flip.evaluate.DRIFT_WINDOW_HOURS",
	"max_per_category":        "",
	"tax_rate":                "flip.tax.TAX_RATE",
	"tax_cap_per_item":        "flip.tax.TAX_CAP_PER_ITEM",
	"tax_min_price":           "flip.tax.TAX_MIN_PRICE",
	"tax_exempt_item_ids":     "flip.tax.DEFAULT_EXEMPT_IDS",
	"max_prefilter_items":     "flip.evaluate.MAX_PREFILTER_ITEMS",
	"backfill_hours":          "flip.store (Phase 3 constant)",
}

// Config is the operator configuration, resolved from YAML plus any CLI
// overrides. Field defaults match flip/config.py's dataclass defaults.
type Config struct {
	// -- operator surface (root CLAUDE.md "Config surface") -------------
	AvailableGold    int64     `yaml:"available_gold"`
	NSlots           int       `yaml:"n_slots"`
	Members          bool      `yaml:"members"`
	HorizonHours     float64   `yaml:"horizon_hours"`
	SellWindowHours  float64   `yaml:"sell_window_hours"`
	MinProfitPerSlot int64     `yaml:"min_profit_per_slot"`
	MinNetMargin     float64   `yaml:"min_net_margin"`
	ShortlistSize    int       `yaml:"shortlist_size"`
	BlacklistIDs     []int64   `yaml:"blacklist_ids"`
	Holdings         []Holding `yaml:"holdings"`

	// -- plumbing (paths / infra the code needs; not strategy knobs) ----
	UserAgent   string `yaml:"user_agent"`
	DBPath      string `yaml:"db_path"`
	JournalPath string `yaml:"journal_path"`
	CacheDir    string `yaml:"-"`
	Concurrency int    `yaml:"-"`
}

// Default returns a Config populated with the same defaults as
// flip/config.py's Config dataclass.
func Default() Config {
	return Config{
		AvailableGold:    50_000_000,
		NSlots:           8,
		Members:          true,
		HorizonHours:     4.0,
		SellWindowHours:  36.0,
		MinProfitPerSlot: 50_000,
		MinNetMargin:     0.01,
		ShortlistSize:    10,
		BlacklistIDs:     nil,
		Holdings:         nil,
		UserAgent:        "flip-research/1.0 - contact: claude@zachjustice.dev",
		DBPath:           "data/market.db",
		JournalPath:      "data/journal.db",
		CacheDir:         ".cache",
		Concurrency:      5,
	}
}

// Overrides are keyword overrides applied after YAML load, bypassing the
// operator-surface check -- they are CLI plumbing (code), not operator
// YAML, matching flip/config.py's load_config(**overrides) contract. A nil
// field is left untouched, the same as a None keyword argument in Python.
type Overrides struct {
	AvailableGold *int64
	NSlots        *int
	Members       *bool
}

// LoadConfig loads config from YAML at path (if path is non-empty) and
// applies non-nil overrides on top. It enforces the slim OperatorKeys
// surface: an unknown key in the YAML fails, and a known-RemovedKeys key
// fails with a message naming where the value went, so a stale
// main-era config.yaml fails loudly rather than silently dropping intent.
//
// path == "" mirrors flip/config.py's `if path:` check (a falsy path skips
// loading entirely and the defaults apply) -- callers that want "load
// config.yaml if it exists, else defaults" must resolve that existence
// check themselves and pass "" when there's nothing to load. An explicit
// path that does not exist is a real error (os.ReadFile's error is
// returned as-is), matching Python's Path(path).read_text() raising
// FileNotFoundError.
func LoadConfig(path string, overrides Overrides) (*Config, error) {
	var raw map[string]yaml.Node
	if path != "" {
		bytes, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if err := yaml.Unmarshal(bytes, &raw); err != nil {
			return nil, fmt.Errorf("parsing %s: %w", path, err)
		}
	}

	// Removed keys are checked (and reported) before unknown keys: a
	// removed key is the more actionable error, and stale + unknown keys
	// can appear in the same file.
	var stale []string
	for k := range raw {
		if _, isRemoved := RemovedKeys[k]; isRemoved {
			stale = append(stale, k)
		}
	}
	if len(stale) > 0 {
		sort.Strings(stale)
		var lines []string
		for _, k := range stale {
			dest := RemovedKeys[k]
			where := "deleted (no replacement)"
			if dest != "" {
				where = "relocated -> " + dest
			}
			lines = append(lines, fmt.Sprintf("  - %s: %s", k, where))
		}
		display := path
		if display == "" {
			display = "the config"
		}
		return nil, fmt.Errorf(
			"Config key(s) removed from the operator surface in the flip-engine "+
				"rewrite are still present in %s:\n%s\n\n"+
				"These are no longer operator knobs (Rule 4, \"no new knobs\"). "+
				"Remove them from the YAML; change the value via /tune with a "+
				"tuning/CHANGELOG.md entry. See plans/rewrite.md, \"Config surface\".",
			display, strings.Join(lines, "\n"),
		)
	}

	var unknown []string
	for k := range raw {
		if _, ok := OperatorKeys[k]; !ok {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return nil, fmt.Errorf("Unknown config keys: %s", pyListRepr(unknown))
	}

	cfg := Default()
	if len(raw) > 0 {
		// Re-marshal the validated node map and unmarshal it onto a
		// pre-populated Config so keys absent from the YAML keep their
		// defaults, exactly like flip/config.py's Config(**data) leaving
		// unset dataclass fields at their declared defaults.
		buf, err := yaml.Marshal(raw)
		if err != nil {
			return nil, fmt.Errorf("re-marshaling %s: %w", path, err)
		}
		if err := yaml.Unmarshal(buf, &cfg); err != nil {
			return nil, fmt.Errorf("parsing %s: %w", path, err)
		}
	}

	if overrides.AvailableGold != nil {
		cfg.AvailableGold = *overrides.AvailableGold
	}
	if overrides.NSlots != nil {
		cfg.NSlots = *overrides.NSlots
	}
	if overrides.Members != nil {
		cfg.Members = *overrides.Members
	}

	return &cfg, nil
}

// pyListRepr formats a string slice the way Python's repr(sorted(x)) does
// for a list of str, e.g. ["a", "b"] -> "['a', 'b']". Matches
// flip/config.py's f"Unknown config keys: {sorted(unknown)}" formatting.
func pyListRepr(items []string) string {
	quoted := make([]string, len(items))
	for i, s := range items {
		quoted[i] = "'" + s + "'"
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}
