package config

import (
	"encoding/json"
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
		"available_gold":      cfg.AvailableGold,
		"n_slots":             cfg.NSlots,
		"members":             cfg.Members,
		"horizon_hours":       cfg.HorizonHours,
		"sell_window_hours":   cfg.SellWindowHours,
		"min_profit_per_slot": cfg.MinProfitPerSlot,
		"min_net_margin":      cfg.MinNetMargin,
		"shortlist_size":      cfg.ShortlistSize,
		"user_agent":          cfg.UserAgent,
		"db_path":             cfg.DBPath,
		"journal_path":        cfg.JournalPath,
		"cache_dir":           cfg.CacheDir,
		"concurrency":         cfg.Concurrency,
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
		if got != want {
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
horizon_hours: 4
sell_window_hours: 36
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
	if cfg.SellWindowHours != 36 {
		t.Errorf("SellWindowHours = %v, want 36", cfg.SellWindowHours)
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
				t.Errorf("error %q missing Rule-4 relocation pointer", msg)
			}
			if !strings.Contains(msg, "plans/rewrite.md") {
				t.Errorf("error %q missing plans/rewrite.md pointer", msg)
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
	if !strings.Contains(err.Error(), "plans/rewrite.md") {
		t.Errorf("expected the removed-key error (naming plans/rewrite.md) to win, got: %v", err)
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
			if !strings.Contains(err.Error(), "plans/rewrite.md") {
				t.Errorf("error %q missing plans/rewrite.md pointer", err.Error())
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
// nil BlacklistIDs (Default()'s own value) still round-trips through
// ToJSONMap and encoding/json as `[]`, never `null` -- runs.config_json is
// read back by internal/grade and by the tradelog web UI, both of which
// would need to special-case a null blacklist_ids if this ever regressed.
func TestToJSONMap_EmptyBlacklistMarshalsAsEmptyArray(t *testing.T) {
	cfg := Default()
	if cfg.BlacklistIDs != nil {
		t.Fatalf("test assumes Default().BlacklistIDs is nil, got %v", cfg.BlacklistIDs)
	}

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
