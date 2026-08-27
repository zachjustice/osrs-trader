// Package config is the operator configuration surface for the flip
// engine.
//
// The operator surface -- the set of keys a YAML file may set -- is a
// fixed list (OperatorKeys). Rule 4 ("no new knobs", root CLAUDE.md
// "Config surface"): every strategy value is a named code constant in its
// owning package (Hampel window/k in series, queue share and the Wilson z
// in estimators, the q-grid and prefilter thresholds in evaluate, the tax
// rate/cap/min-price in taxes, ...), never a tunable config key. Changing
// any of them is a /tune action with a tuning/CHANGELOG.md entry, not a
// config edit.
//
// LoadConfig, the operator entry point, enforces the slim surface: it
// rejects unknown keys, AND it rejects known-REMOVED keys (RemovedKeys)
// with a loud error naming where the value went, so a stale config.yaml
// (one still carrying `rho:` or `recency_half_life_hours:`) fails fast
// instead of silently dropping operator intent.
//
// Config itself carries only the operator surface and infrastructure
// plumbing (paths). It carries no transitional compatibility fields: every
// former config key is now either a named constant in its owning package,
// or a value in RemovedKeys pointing at where it went.
package config

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Holding is one item the operator already holds, used by the SELL advice
// table.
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
	"recency_half_life_hours": "internal/evaluate.LevelHalfLifeH (levels only)",
	"ou_sparse_min_mids":      "internal/evaluate.OUSparseMinMids",
	"min_window_rows":         "internal/store.MinWindowRows",
	"max_position_frac":       "",
	"cash_reserve_frac":       "",
	"lookback_hours":          "internal/evaluate.LookbackHours",
	"min_hourly_volume":       "internal/evaluate.MinHourlyVolume",
	"min_hourly_edge_gp":      "internal/evaluate.MinHourlyEdgeGP",
	"min_edge":                "the operator key `min_net_margin` (net take-home margin, after tax)",
	"participation":           "internal/estimators.BuyQueueShare/SellQueueShare (sizing, per leg) + ReplayFillRate (replay)",
	"impact_free_units":       "deleted; internal/evaluate.SizeQty now searches for the order size instead of hand-correcting a formula",
	"q_grid":                  "internal/evaluate.QGrid",
	"hampel_window":           "internal/series.HampelWindow",
	"hampel_k":                "internal/series.HampelK",
	"min_coverage":            "internal/evaluate.MinCoverage",
	"max_staleness_min":       "internal/evaluate.MaxStalenessMin",
	"max_bucket_volume_frac":  "internal/evaluate.MaxBucketVolumeFrac",
	"drift_guard_frac":        "internal/evaluate.DriftGuardFrac",
	"drift_window_hours":      "internal/evaluate.DriftWindowHours",
	"max_per_category":        "",
	"tax_rate":                "internal/taxes.TaxRate",
	"tax_cap_per_item":        "internal/taxes.TaxCapPerItem",
	"tax_min_price":           "internal/taxes.TaxMinPrice",
	"tax_exempt_item_ids":     "internal/taxes.DefaultExemptIDs",
	"max_prefilter_items":     "internal/evaluate.MaxPrefilterItems",
	"backfill_hours":          "cmd/flip's collectBackfillHours constant",
}

// Config is the operator configuration, resolved from YAML plus any CLI
// overrides.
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

// Default returns a Config populated with this package's declared
// defaults.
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

// ToJSONMap is the FULL resolved operator config (including infra plumbing
// fields), in the shape `runs.config_json` stores. Both journaled writers --
// the CLI's `flip run` (cmd/flip/run.go) and the live web scheduler
// (internal/tradelog/web's RunPipelineTick) -- call this SAME function
// rather than each keeping their own serialization, so runs.config_json
// means the same thing no matter which path wrote a given row.
func ToJSONMap(cfg *Config) map[string]any {
	blacklist := make([]int64, len(cfg.BlacklistIDs))
	copy(blacklist, cfg.BlacklistIDs)
	holdings := make([]map[string]any, 0, len(cfg.Holdings))
	for _, h := range cfg.Holdings {
		holdings = append(holdings, map[string]any{"id": h.ID, "qty": h.Qty, "avg_cost": h.AvgCost})
	}
	return map[string]any{
		"available_gold":      cfg.AvailableGold,
		"n_slots":             cfg.NSlots,
		"members":             cfg.Members,
		"horizon_hours":       cfg.HorizonHours,
		"sell_window_hours":   cfg.SellWindowHours,
		"min_profit_per_slot": cfg.MinProfitPerSlot,
		"min_net_margin":      cfg.MinNetMargin,
		"shortlist_size":      cfg.ShortlistSize,
		"blacklist_ids":       blacklist,
		"holdings":            holdings,
		"user_agent":          cfg.UserAgent,
		"db_path":             cfg.DBPath,
		"journal_path":        cfg.JournalPath,
		"cache_dir":           cfg.CacheDir,
		"concurrency":         cfg.Concurrency,
	}
}

// Overrides are keyword overrides applied after YAML load, bypassing the
// operator-surface check -- they are CLI plumbing (code), not operator
// YAML. A nil field is left untouched.
type Overrides struct {
	AvailableGold *int64
	NSlots        *int
	Members       *bool
}

// LoadConfig loads config from YAML at path (if path is non-empty) and
// applies non-nil overrides on top. It enforces the slim OperatorKeys
// surface: an unknown key in the YAML fails, and a known-RemovedKeys key
// fails with a message naming where the value went, so a stale
// config.yaml fails loudly rather than silently dropping intent.
//
// path == "" skips loading entirely and the defaults apply -- callers that
// want "load config.yaml if it exists, else defaults" must resolve that
// existence check themselves and pass "" when there's nothing to load. An
// explicit path that does not exist is a real error (os.ReadFile's error is
// returned as-is).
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
		return nil, fmt.Errorf("Unknown config keys: %s", quotedList(unknown))
	}

	cfg := Default()
	if len(raw) > 0 {
		// Re-marshal the validated node map and unmarshal it onto a
		// pre-populated Config so keys absent from the YAML keep their
		// declared defaults instead of zero-valuing them.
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

// quotedList formats a string slice as a single-quoted, bracketed list,
// e.g. ["a", "b"] -> "['a', 'b']", for the "Unknown config keys: ..." error.
func quotedList(items []string) string {
	quoted := make([]string, len(items))
	for i, s := range items {
		quoted[i] = "'" + s + "'"
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}
