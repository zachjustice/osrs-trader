// Package config is the operator configuration surface for the flip
// engine.
//
// The operator surface -- the set of keys a YAML file may set -- is a fixed
// list (OperatorKeys): every strategy value is a named code constant in its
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
// The one place this package computes rather than merely validates is the
// trade-horizon TIER. `trade_horizon_minutes` lists round-trip deadlines in
// minutes, each covering BOTH legs of a flip; a tier of T minutes is split
// 50/50 into a T/120-hour buy window and a T/120-hour sell window. The
// former `horizon_hours` / `sell_window_hours` keys are gone from the
// operator surface (they are in RemovedKeys) and survive only as DERIVED
// fields on Config, resolved from the default tier by LoadConfig and
// re-derived for any other tier by TierConfig. A *Config therefore always
// answers "which tier am I priced under", which is what lets one fetched
// market snapshot be scored at several tiers in one pass.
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
	"strconv"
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

// OperatorKeys is the complete operator surface: the ONLY keys a YAML file
// / operator may set. Everything else on Config is infrastructure plumbing
// (paths), not something a config.yaml may name.
var OperatorKeys = map[string]struct{}{
	"available_gold":                {},
	"n_slots":                       {},
	"members":                       {},
	"trade_horizon_minutes":         {},
	"default_trade_horizon_minutes": {},
	"min_profit_per_slot":           {},
	"min_net_margin":                {},
	"shortlist_size":                {},
	"blacklist_ids":                 {},
	"holdings":                      {},
	"user_agent":                    {},
	"db_path":                       {},
	"journal_path":                  {},
}

// RemovedKeys are config keys removed from the operator surface (relocated
// to code constants, or deleted outright). A stale config.yaml carrying any
// of them must fail loudly rather than silently drop the operator's intent.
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
	"horizon_hours":           "the operator key `trade_horizon_minutes` (a tier covers BOTH legs; the buy window is tier/2)",
	"sell_window_hours":       "the operator key `trade_horizon_minutes` (a tier covers BOTH legs; the sell window is tier/2)",
}

// Config is the operator configuration, resolved from YAML plus any CLI
// overrides.
type Config struct {
	// -- operator surface ----------------------------------------------
	AvailableGold    int64     `yaml:"available_gold"`
	NSlots           int       `yaml:"n_slots"`
	Members          bool      `yaml:"members"`
	MinProfitPerSlot int64     `yaml:"min_profit_per_slot"`
	MinNetMargin     float64   `yaml:"min_net_margin"`
	ShortlistSize    int       `yaml:"shortlist_size"`
	BlacklistIDs     []int64   `yaml:"blacklist_ids"`
	Holdings         []Holding `yaml:"holdings"`

	// TradeHorizonMinutes is the configured set of round-trip deadline
	// TIERS, in minutes, each covering BOTH legs of a flip. A tier of T
	// minutes is split 50/50: HorizonHours == SellWindowHours == T/120.
	// The list is validated non-empty, strictly positive, deduped and
	// sorted ascending by LoadConfig.
	TradeHorizonMinutes []int `yaml:"trade_horizon_minutes"`
	// DefaultTradeHorizonMinutes is the tier used when a caller names
	// none: the HTTP API's no-param case and a bare CLI invocation. It
	// must be a member of TradeHorizonMinutes.
	DefaultTradeHorizonMinutes int `yaml:"default_trade_horizon_minutes"`

	// HorizonHours and SellWindowHours are DERIVED from a tier, never set
	// from YAML -- they carry no yaml tag on purpose, and both former keys
	// are in RemovedKeys. LoadConfig resolves them from
	// DefaultTradeHorizonMinutes; TierConfig re-derives them for any other
	// tier. They stay on Config because every downstream reader
	// (evaluate.Evaluate, evaluate.SizeQty, backtest, the estimators)
	// takes its window from the *Config it is handed, so "which tier am I
	// priced under" is answered by which Config you hold.
	HorizonHours    float64 `yaml:"-"`
	SellWindowHours float64 `yaml:"-"`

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
		MinProfitPerSlot: 5_000,
		MinNetMargin:     0.01,
		ShortlistSize:    10,
		// Items whose buy and sell queues sit 1 gp apart, so no offer can
		// improve on the queue (tuning/CHANGELOG.md, #497).
		BlacklistIDs: []int64{
			314,   // Feather
			554,   // Fire rune
			555,   // Water rune
			556,   // Air rune
			557,   // Earth rune
			558,   // Mind rune
			13190, // Old school bond
			27616, // Ancient essence
		},
		Holdings: nil,

		TradeHorizonMinutes:        []int{30, 60, 240, 480},
		DefaultTradeHorizonMinutes: 480,
		HorizonHours:               4,
		SellWindowHours:            4,

		UserAgent:   "quality-flipping-algorithm/1.0 - contact: claude@zachjustice.dev",
		DBPath:      "data/market.db",
		JournalPath: "data/journal.db",
		CacheDir:    ".cache",
		Concurrency: 5,
	}
}

// ToJSONMap is the FULL resolved operator config (including infra plumbing
// fields), in the shape `recommendations.config_json` stores. The web scheduler uses
// it for new rows; historical CLI rows used the same shape.
func ToJSONMap(cfg *Config) map[string]any {
	blacklist := make([]int64, len(cfg.BlacklistIDs))
	copy(blacklist, cfg.BlacklistIDs)
	tiers := make([]int, len(cfg.TradeHorizonMinutes))
	copy(tiers, cfg.TradeHorizonMinutes)
	holdings := make([]map[string]any, 0, len(cfg.Holdings))
	for _, h := range cfg.Holdings {
		holdings = append(holdings, map[string]any{"id": h.ID, "qty": h.Qty, "avg_cost": h.AvgCost})
	}
	return map[string]any{
		"available_gold": cfg.AvailableGold,
		"n_slots":        cfg.NSlots,
		"members":        cfg.Members,
		// horizon_hours / sell_window_hours are no longer operator keys but
		// are still emitted: they record the RESOLVED window this run was
		// priced under, and internal/grade's decision calibration reads
		// config_json["horizon_hours"] directly (grade.go configNumber).
		"horizon_hours":                 cfg.HorizonHours,
		"sell_window_hours":             cfg.SellWindowHours,
		"trade_horizon_minutes":         tiers,
		"default_trade_horizon_minutes": cfg.DefaultTradeHorizonMinutes,
		"min_profit_per_slot":           cfg.MinProfitPerSlot,
		"min_net_margin":                cfg.MinNetMargin,
		"shortlist_size":                cfg.ShortlistSize,
		"blacklist_ids":                 blacklist,
		"holdings":                      holdings,
		"user_agent":                    cfg.UserAgent,
		"db_path":                       cfg.DBPath,
		"journal_path":                  cfg.JournalPath,
		"cache_dir":                     cfg.CacheDir,
		"concurrency":                   cfg.Concurrency,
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
			"Config key(s) removed from the operator surface are still present in %s:\n%s\n\n"+
				"These are no longer operator knobs. "+
				"Remove them from the YAML; change the value via /tune with a "+
				"tuning/CHANGELOG.md entry.",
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

	// Whether the operator NAMED a default tier, as opposed to inheriting
	// Default()'s -- an inherited one is meaningless against a custom tier
	// list, so normalizeTiers falls back to the shortest configured tier.
	// A config that names no tier list keeps Default()'s list, and so its
	// default tier too.
	_, defaultTierNamed := raw["default_trade_horizon_minutes"]
	if _, tiersNamed := raw["trade_horizon_minutes"]; !tiersNamed {
		defaultTierNamed = true
	}
	if err := normalizeTiers(&cfg, defaultTierNamed); err != nil {
		return nil, err
	}

	return &cfg, nil
}

// normalizeTiers validates the trade-horizon tier surface and resolves the
// default tier onto cfg.HorizonHours/SellWindowHours.
//
// This is the only numeric validation LoadConfig performs, and it is here
// because these two values are the only ones a bad number makes UNSOUND
// rather than merely aggressive: a zero or negative window reaches
// estimators.windowBuckets (which would produce an empty or inverted
// forward grid) and divides in backtest/replay.go's GPPerHour. Every other
// operator key degrades gracefully at any value.
func normalizeTiers(cfg *Config, defaultTierNamed bool) error {
	if len(cfg.TradeHorizonMinutes) == 0 {
		return fmt.Errorf("trade_horizon_minutes must list at least one tier (minutes per round trip, e.g. [30, 60, 240, 480])")
	}
	seen := make(map[int]struct{}, len(cfg.TradeHorizonMinutes))
	tiers := make([]int, 0, len(cfg.TradeHorizonMinutes))
	for _, m := range cfg.TradeHorizonMinutes {
		if m <= 0 {
			return fmt.Errorf("trade_horizon_minutes: tier %d is not positive; every tier is a round-trip deadline in minutes", m)
		}
		if _, dup := seen[m]; dup {
			continue
		}
		seen[m] = struct{}{}
		tiers = append(tiers, m)
	}
	sort.Ints(tiers)
	cfg.TradeHorizonMinutes = tiers

	// An unnamed default tier resolves to the SHORTEST configured tier
	// rather than to Default()'s value: Default()'s default belongs to
	// Default()'s tier list, and carrying it onto an operator's own list
	// would either name a tier they did not configure or silently pick a
	// window they never asked for.
	if !defaultTierNamed || cfg.DefaultTradeHorizonMinutes == 0 {
		cfg.DefaultTradeHorizonMinutes = tiers[0]
	}
	if _, ok := seen[cfg.DefaultTradeHorizonMinutes]; !ok {
		return fmt.Errorf(
			"default_trade_horizon_minutes: %d is not one of the configured tiers %s",
			cfg.DefaultTradeHorizonMinutes, FormatTiers(tiers))
	}

	cfg.HorizonHours, cfg.SellWindowHours = tierWindows(cfg.DefaultTradeHorizonMinutes)
	return nil
}

// tierWindows splits a tier (minutes, covering BOTH legs) 50/50 into the
// buy window and the sell window, in hours. This is the single definition
// of what a tier MEANS; nothing else may derive a window from a tier.
func tierWindows(minutes int) (horizonH, sellWindowH float64) {
	h := float64(minutes) / 120.0
	return h, h
}

// TierConfig returns a copy of c priced at the given tier, or an error
// naming the configured tiers if minutes is not one of them.
//
// Callers hold the returned *Config for the whole of one scoring pass, so
// every window-reading callee downstream (Evaluate, SizeQty, the fill
// curves) is automatically consistent with the tier the caller selected.
// Never mutate HorizonHours/SellWindowHours in place instead of calling
// this: the receiver is shared across tiers on the web scheduler's path.
func (c *Config) TierConfig(minutes int) (*Config, error) {
	if !c.HasTier(minutes) {
		return nil, fmt.Errorf("horizon must be one of %s", FormatTiers(c.TradeHorizonMinutes))
	}
	tier := *c
	tier.HorizonHours, tier.SellWindowHours = tierWindows(minutes)
	return &tier, nil
}

// HasTier reports whether minutes is a configured tier.
func (c *Config) HasTier(minutes int) bool {
	for _, m := range c.TradeHorizonMinutes {
		if m == minutes {
			return true
		}
	}
	return false
}

// FormatTiers renders a tier list for an error message, e.g. "30, 60, 240, 480".
func FormatTiers(tiers []int) string {
	parts := make([]string, len(tiers))
	for i, m := range tiers {
		parts[i] = strconv.Itoa(m)
	}
	return strings.Join(parts, ", ")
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
