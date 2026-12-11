package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// configFixture mirrors testdata/config_surface.json. It pins OperatorKeys,
// RemovedKeys, and Default()'s field values against a checked-in fixture,
// so a change to any of them is deliberate and visible in a diff rather
// than a silent drift.
type configFixture struct {
	OperatorKeys []string          `json:"operator_keys"`
	RemovedKeys  map[string]string `json:"removed_keys"`
	Defaults     map[string]any    `json:"defaults"`
}

func loadConfigFixture(t *testing.T) configFixture {
	t.Helper()
	data, err := os.ReadFile("testdata/config_surface.json")
	if err != nil {
		t.Fatalf("reading fixture: %v", err)
	}
	var p configFixture
	if err := json.Unmarshal(data, &p); err != nil {
		t.Fatalf("parsing fixture: %v", err)
	}
	return p
}

func TestOperatorKeys(t *testing.T) {
	p := loadConfigFixture(t)
	var got []string
	for k := range OperatorKeys {
		got = append(got, k)
	}
	sort.Strings(got)
	sort.Strings(p.OperatorKeys)
	if strings.Join(got, ",") != strings.Join(p.OperatorKeys, ",") {
		t.Errorf("OperatorKeys mismatch:\n  got:  %v\n  want: %v", got, p.OperatorKeys)
	}
}

func TestRemovedKeys(t *testing.T) {
	p := loadConfigFixture(t)
	if len(RemovedKeys) != len(p.RemovedKeys) {
		t.Fatalf("RemovedKeys has %d entries, fixture has %d", len(RemovedKeys), len(p.RemovedKeys))
	}
	for k, wantDest := range p.RemovedKeys {
		gotDest, ok := RemovedKeys[k]
		if !ok {
			t.Errorf("RemovedKeys missing key %q (present in fixture)", k)
			continue
		}
		if gotDest != wantDest {
			t.Errorf("RemovedKeys[%q] = %q, want %q", k, gotDest, wantDest)
		}
	}
	for k := range RemovedKeys {
		if _, ok := p.RemovedKeys[k]; !ok {
			t.Errorf("RemovedKeys has extra key %q (not present in fixture)", k)
		}
	}
}

func TestOperatorAndRemovedAreDisjoint(t *testing.T) {
	for k := range OperatorKeys {
		if _, ok := RemovedKeys[k]; ok {
			t.Errorf("key %q is in both OperatorKeys and RemovedKeys", k)
		}
	}
}

func TestDefault(t *testing.T) {
	p := loadConfigFixture(t)
	cfg := Default()

	checks := map[string]any{
		"available_gold":    cfg.AvailableGold,
		"n_slots":           cfg.NSlots,
		"members":           cfg.Members,
		"horizon_hours":     cfg.HorizonHours,
		"sell_window_hours": cfg.SellWindowHours,
		// Derived from the default tier, not settable; pinned so a change
		// to the 50/50 tier split shows up as a fixture diff.
		"trade_horizon_minutes":         cfg.TradeHorizonMinutes,
		"default_trade_horizon_minutes": cfg.DefaultTradeHorizonMinutes,
		"min_profit_per_slot":           cfg.MinProfitPerSlot,
		"min_net_margin":                cfg.MinNetMargin,
		"blacklist_ids":                 cfg.BlacklistIDs,
		"shortlist_size":                cfg.ShortlistSize,
		"user_agent":                    cfg.UserAgent,
		"db_path":                       cfg.DBPath,
		"journal_path":                  cfg.JournalPath,
		"cache_dir":                     cfg.CacheDir,
		"concurrency":                   cfg.Concurrency,
	}
	for k, want := range p.Defaults {
		got, ok := checks[k]
		if !ok {
			t.Errorf("no Go default checked for fixture field %q", k)
			continue
		}
		gotNum, gotIsNum := toFloat(got)
		wantNum, wantIsNum := toFloat(want)
		if gotIsNum && wantIsNum {
			if gotNum != wantNum {
				t.Errorf("Default().%s = %v, want %v", k, got, want)
			}
			continue
		}
		// Fixture JSON decodes a list as []any, so compare rendered
		// forms rather than requiring the Go and JSON types to match.
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("Default().%s = %v, want %v", k, got, want)
		}
	}
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	default:
		return 0, false
	}
}

func writeConfig(t *testing.T, dir, body string) string {
	t.Helper()
	p := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatalf("write config.yaml: %v", err)
	}
	return p
}

func TestLoadConfig_OperatorYAMLLoads(t *testing.T) {
	dir := t.TempDir()
	path := writeConfig(t, dir, `
available_gold: 8500000
n_slots: 8
members: true
trade_horizon_minutes: [30, 60, 240, 480]
default_trade_horizon_minutes: 240
min_profit_per_slot: 5000
shortlist_size: 20
blacklist_ids: []
holdings: []
user_agent: "test/1.0"
db_path: data/market.db
journal_path: data/journal.db
`)
	cfg, err := LoadConfig(path, Overrides{})
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.AvailableGold != 8_500_000 {
		t.Errorf("AvailableGold = %d, want 8500000", cfg.AvailableGold)
	}
	// 240-minute tier, split 50/50 -> 2h per leg.
	if cfg.HorizonHours != 2 {
		t.Errorf("HorizonHours = %v, want 2", cfg.HorizonHours)
	}
	if cfg.SellWindowHours != 2 {
		t.Errorf("SellWindowHours = %v, want 2", cfg.SellWindowHours)
	}
	if cfg.JournalPath != "data/journal.db" {
		t.Errorf("JournalPath = %q, want data/journal.db", cfg.JournalPath)
	}
}

func TestLoadConfig_HoldingsParsed(t *testing.T) {
	dir := t.TempDir()
	path := writeConfig(t, dir, `
holdings:
  - {id: 561, qty: 5000, avg_cost: 132}
`)
	cfg, err := LoadConfig(path, Overrides{})
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if len(cfg.Holdings) != 1 {
		t.Fatalf("len(Holdings) = %d, want 1", len(cfg.Holdings))
	}
	if cfg.Holdings[0].ID != 561 || cfg.Holdings[0].Qty != 5000 {
		t.Errorf("Holdings[0] = %+v, want id=561 qty=5000", cfg.Holdings[0])
	}
}

func TestLoadConfig_MinNetMarginDefaultsAndLoads(t *testing.T) {
	dir := t.TempDir()
	path := writeConfig(t, dir, "min_net_margin: 0.005\n")
	cfg, err := LoadConfig(path, Overrides{})
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.MinNetMargin != 0.005 {
		t.Errorf("MinNetMargin = %v, want 0.005", cfg.MinNetMargin)
	}
	if Default().MinNetMargin != 0.01 {
		t.Errorf("Default().MinNetMargin = %v, want 0.01", Default().MinNetMargin)
	}
}

func TestLoadConfig_UnknownKeyRejected(t *testing.T) {
	dir := t.TempDir()
	path := writeConfig(t, dir, "totally_made_up_key: 1\n")
	_, err := LoadConfig(path, Overrides{})
	if err == nil {
		t.Fatal("expected error for unknown key, got nil")
	}
	if !strings.Contains(err.Error(), "Unknown config keys") {
		t.Errorf("error %q does not contain %q", err.Error(), "Unknown config keys")
	}
	if !strings.Contains(err.Error(), "totally_made_up_key") {
		t.Errorf("error %q does not name the offending key", err.Error())
	}
}

func TestLoadConfig_RemovedKeyRejected(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		key  string
	}{
		{"rho_deleted", "rho: 0.5\n", "rho"},
		{"lookback_hours_relocated", "lookback_hours: 12\n", "lookback_hours"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := writeConfig(t, dir, tc.yaml)
			_, err := LoadConfig(path, Overrides{})
			if err == nil {
				t.Fatalf("expected error for removed key %q, got nil", tc.key)
			}
			msg := err.Error()
			if !strings.Contains(msg, tc.key) {
				t.Errorf("error %q does not name %q", msg, tc.key)
			}
			if !strings.Contains(msg, "no longer operator knobs") {
				t.Errorf("error %q missing relocation pointer", msg)
			}
			if !strings.Contains(msg, "tuning/CHANGELOG.md") {
				t.Errorf("error %q missing tuning/CHANGELOG.md pointer", msg)
			}
		})
	}
}

func TestLoadConfig_StaleMinEdgePointsToNewKey(t *testing.T) {
	dir := t.TempDir()
	path := writeConfig(t, dir, "min_edge: 0.02\n")
	_, err := LoadConfig(path, Overrides{})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	msg := err.Error()
	if !strings.Contains(msg, "min_edge") || !strings.Contains(msg, "min_net_margin") {
		t.Errorf("error %q should name both min_edge and min_net_margin", msg)
	}
}

func TestLoadConfig_RemovedBeforeUnknown(t *testing.T) {
	dir := t.TempDir()
	path := writeConfig(t, dir, "rho: 0.6\nmade_up: 1\n")
	_, err := LoadConfig(path, Overrides{})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "no longer operator knobs") {
		t.Errorf("expected the removed-key error to win, got: %v", err)
	}
}

func TestLoadConfig_EveryRemovedKeyRejected(t *testing.T) {
	for k := range RemovedKeys {
		k := k
		t.Run(k, func(t *testing.T) {
			dir := t.TempDir()
			path := writeConfig(t, dir, k+": 1\n")
			_, err := LoadConfig(path, Overrides{})
			if err == nil {
				t.Fatalf("expected error for removed key %q, got nil", k)
			}
			if !strings.Contains(err.Error(), k) {
				t.Errorf("error %q does not name %q", err.Error(), k)
			}
			if !strings.Contains(err.Error(), "no longer operator knobs") {
				t.Errorf("error %q missing relocation pointer", err.Error())
			}
		})
	}
}

func TestLoadConfig_MissingExplicitFileErrors(t *testing.T) {
	_, err := LoadConfig("/nonexistent/does-not-exist.yaml", Overrides{})
	if err == nil {
		t.Fatal("expected error for missing explicit config path, got nil")
	}
}

func TestLoadConfig_EmptyPathUsesDefaults(t *testing.T) {
	cfg, err := LoadConfig("", Overrides{})
	if err != nil {
		t.Fatalf("LoadConfig(\"\", ...): %v", err)
	}
	want := Default()
	if !reflect.DeepEqual(*cfg, want) {
		t.Errorf("LoadConfig(\"\", ...) = %+v, want defaults %+v", *cfg, want)
	}
}

func TestLoadConfig_EmptyFileUsesDefaults(t *testing.T) {
	dir := t.TempDir()
	path := writeConfig(t, dir, "   \n\n")
	cfg, err := LoadConfig(path, Overrides{})
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	want := Default()
	if !reflect.DeepEqual(*cfg, want) {
		t.Errorf("LoadConfig(empty file) = %+v, want defaults %+v", *cfg, want)
	}
}

func TestLoadConfig_OverridesBypassSurface(t *testing.T) {
	gold := int64(1_234)
	cfg, err := LoadConfig("", Overrides{AvailableGold: &gold})
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.AvailableGold != 1_234 {
		t.Errorf("AvailableGold = %d, want 1234", cfg.AvailableGold)
	}
}

func TestLoadConfig_NilOverridesIgnored(t *testing.T) {
	cfg, err := LoadConfig("", Overrides{})
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.AvailableGold != Default().AvailableGold {
		t.Errorf("AvailableGold = %d, want default %d", cfg.AvailableGold, Default().AvailableGold)
	}
}

func TestLoadConfig_CLIOverrideWinsOverYAML(t *testing.T) {
	dir := t.TempDir()
	path := writeConfig(t, dir, "available_gold: 1000000\n")
	gold := int64(7_000_000)
	cfg, err := LoadConfig(path, Overrides{AvailableGold: &gold})
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.AvailableGold != 7_000_000 {
		t.Errorf("AvailableGold = %d, want 7000000 (CLI override should win over YAML)", cfg.AvailableGold)
	}
}

func TestLoadConfig_TaxKeysRemoved(t *testing.T) {
	for _, k := range []string{"tax_rate", "tax_cap_per_item", "tax_min_price", "tax_exempt_item_ids"} {
		if _, ok := RemovedKeys[k]; !ok {
			t.Errorf("expected %q in RemovedKeys", k)
		}
		if _, ok := OperatorKeys[k]; ok {
			t.Errorf("%q must not be in OperatorKeys", k)
		}
	}
}

// TestToJSONMap_EmptyBlacklistMarshalsAsEmptyArray pins that a Config with a
// nil BlacklistIDs still round-trips through
// ToJSONMap and encoding/json as `[]`, never `null` -- recommendations.config_json is
// read back by internal/grade and by the tradelog web UI, both of which
// would need to special-case a null blacklist_ids if this ever regressed.
func TestToJSONMap_EmptyBlacklistMarshalsAsEmptyArray(t *testing.T) {
	cfg := Default()
	cfg.BlacklistIDs = nil

	m := ToJSONMap(&cfg)
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}

	var round map[string]json.RawMessage
	if err := json.Unmarshal(b, &round); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	got := string(round["blacklist_ids"])
	if got != "[]" {
		t.Errorf(`blacklist_ids marshaled as %s, want "[]" (not null)`, got)
	}
}

// --- trade-horizon tiers ------------------------------------------------
//
// A tier is the only value in this package that is COMPUTED rather than
// merely validated, and the only one whose bad values are unsound rather
// than merely aggressive (a non-positive window reaches
// estimators.windowBuckets and divides in backtest's GPPerHour). These
// tests pin both the arithmetic and the guards.

func TestLoadConfig_TierSplit5050(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		tier  int
		wantH float64
	}{
		{30, 0.25}, {60, 0.5}, {180, 1.5}, {240, 2}, {480, 4},
	} {
		path := writeConfig(t, dir, fmt.Sprintf(
			"trade_horizon_minutes: [%d]\ndefault_trade_horizon_minutes: %d\n", tc.tier, tc.tier))
		cfg, err := LoadConfig(path, Overrides{})
		if err != nil {
			t.Fatalf("tier %d: LoadConfig: %v", tc.tier, err)
		}
		if cfg.HorizonHours != tc.wantH || cfg.SellWindowHours != tc.wantH {
			t.Errorf("tier %d -> buy %v / sell %v, want %v / %v",
				tc.tier, cfg.HorizonHours, cfg.SellWindowHours, tc.wantH, tc.wantH)
		}
	}
}

func TestLoadConfig_TiersSortedAndDeduped(t *testing.T) {
	dir := t.TempDir()
	path := writeConfig(t, dir, "trade_horizon_minutes: [480, 30, 240, 30, 60]\ndefault_trade_horizon_minutes: 60\n")
	cfg, err := LoadConfig(path, Overrides{})
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	want := []int{30, 60, 240, 480}
	if !reflect.DeepEqual(cfg.TradeHorizonMinutes, want) {
		t.Errorf("TradeHorizonMinutes = %v, want %v", cfg.TradeHorizonMinutes, want)
	}
}

func TestLoadConfig_DefaultTierDefaultsToShortest(t *testing.T) {
	dir := t.TempDir()
	path := writeConfig(t, dir, "trade_horizon_minutes: [240, 60]\n")
	cfg, err := LoadConfig(path, Overrides{})
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.DefaultTradeHorizonMinutes != 60 {
		t.Errorf("DefaultTradeHorizonMinutes = %d, want 60", cfg.DefaultTradeHorizonMinutes)
	}
	if cfg.HorizonHours != 0.5 {
		t.Errorf("HorizonHours = %v, want 0.5", cfg.HorizonHours)
	}
}

// A config that names no tiers inherits Default()'s default tier, not the
// shortest one: production runs without a config.yaml.
func TestLoadConfig_UnnamedTiersKeepDefaultTier(t *testing.T) {
	dir := t.TempDir()
	path := writeConfig(t, dir, "min_profit_per_slot: 1000\n")
	cfg, err := LoadConfig(path, Overrides{})
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	want := Default()
	if cfg.DefaultTradeHorizonMinutes != want.DefaultTradeHorizonMinutes {
		t.Errorf("DefaultTradeHorizonMinutes = %d, want %d", cfg.DefaultTradeHorizonMinutes, want.DefaultTradeHorizonMinutes)
	}
	if cfg.HorizonHours != want.HorizonHours || cfg.SellWindowHours != want.SellWindowHours {
		t.Errorf("windows = %v / %v, want %v / %v", cfg.HorizonHours, cfg.SellWindowHours, want.HorizonHours, want.SellWindowHours)
	}
}

func TestLoadConfig_TierValidationRejects(t *testing.T) {
	dir := t.TempDir()
	for name, tc := range map[string]struct{ body, wantSubstr string }{
		"empty list":     {"trade_horizon_minutes: []\n", "at least one tier"},
		"zero tier":      {"trade_horizon_minutes: [0, 60]\n", "not positive"},
		"negative tier":  {"trade_horizon_minutes: [-30]\n", "not positive"},
		"default not in": {"trade_horizon_minutes: [30, 60]\ndefault_trade_horizon_minutes: 90\n", "not one of the configured tiers"},
	} {
		t.Run(name, func(t *testing.T) {
			path := writeConfig(t, dir, tc.body)
			_, err := LoadConfig(path, Overrides{})
			if err == nil {
				t.Fatalf("LoadConfig accepted %q, want an error", tc.body)
			}
			if !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Errorf("error = %v, want it to mention %q", err, tc.wantSubstr)
			}
		})
	}
}

func TestLoadConfig_RemovedWindowKeysFailLoudly(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"horizon_hours: 1.5", "sell_window_hours: 1.5"} {
		path := writeConfig(t, dir, key+"\n")
		_, err := LoadConfig(path, Overrides{})
		if err == nil {
			t.Fatalf("LoadConfig accepted removed key %q", key)
		}
		if !strings.Contains(err.Error(), "trade_horizon_minutes") {
			t.Errorf("error for %q = %v, want it to point at trade_horizon_minutes", key, err)
		}
	}
}

func TestTierConfig(t *testing.T) {
	cfg := Default()
	cfg.TradeHorizonMinutes = []int{30, 240}
	cfg.DefaultTradeHorizonMinutes = 30
	cfg.HorizonHours, cfg.SellWindowHours = 0.25, 0.25

	tier, err := cfg.TierConfig(240)
	if err != nil {
		t.Fatalf("TierConfig(240): %v", err)
	}
	if tier.HorizonHours != 2 || tier.SellWindowHours != 2 {
		t.Errorf("TierConfig(240) = %v / %v, want 2 / 2", tier.HorizonHours, tier.SellWindowHours)
	}
	// The receiver must not be mutated: the web scheduler holds one *Config
	// and derives every tier from it within a single tick.
	if cfg.HorizonHours != 0.25 {
		t.Errorf("TierConfig mutated the receiver: HorizonHours = %v, want 0.25", cfg.HorizonHours)
	}

	_, err = cfg.TierConfig(90)
	if err == nil {
		t.Fatal("TierConfig(90) succeeded, want an error naming the valid tiers")
	}
	if !strings.Contains(err.Error(), "30, 240") {
		t.Errorf("error = %v, want it to list the configured tiers", err)
	}
}

func TestToJSONMapCarriesResolvedWindowAndTiers(t *testing.T) {
	cfg := Default()
	m := ToJSONMap(&cfg)
	// grade's decision calibration reads config_json["horizon_hours"]
	// directly, so the resolved window must survive the tier rewrite.
	if m["horizon_hours"] != 4.0 || m["sell_window_hours"] != 4.0 {
		t.Errorf("ToJSONMap windows = %v / %v, want 4 / 4", m["horizon_hours"], m["sell_window_hours"])
	}
	if m["default_trade_horizon_minutes"] != 480 {
		t.Errorf("ToJSONMap default tier = %v, want 480", m["default_trade_horizon_minutes"])
	}
	if !reflect.DeepEqual(m["trade_horizon_minutes"], []int{30, 60, 240, 480}) {
		t.Errorf("ToJSONMap tiers = %v", m["trade_horizon_minutes"])
	}
}
