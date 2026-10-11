package preferences

import (
	"math"
	"slices"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/config"
)

var tiers = []int{30, 60, 240, 480}

func valid() Preferences {
	return Preferences{
		DefaultHorizonMinutes: 60,
		Members:               true,
		BlacklistIDs:          []int64{4151, 2},
		MinProfitPerSlot:      50_000,
		MinNetMargin:          0.01,
		Display:               Display{Theme: "dark", Timezone: "America/New_York"},
		Notifications:         Notifications{Fills: true, Sound: true},
	}
}

func TestValidateAcceptsBoundaries(t *testing.T) {
	ids := make([]int64, MaxBlacklistIDs)
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	for name, mutate := range map[string]func(*Preferences){
		"valid":            func(*Preferences) {},
		"empty blacklist":  func(p *Preferences) { p.BlacklistIDs = []int64{} },
		"max blacklist":    func(p *Preferences) { p.BlacklistIDs = ids },
		"zero profit":      func(p *Preferences) { p.MinProfitPerSlot = 0 },
		"max profit":       func(p *Preferences) { p.MinProfitPerSlot = MaxMinProfitPerSlot },
		"zero margin":      func(p *Preferences) { p.MinNetMargin = 0 },
		"one margin":       func(p *Preferences) { p.MinNetMargin = 1 },
		"UTC":              func(p *Preferences) { p.Display.Timezone = "UTC" },
		"light and system": func(p *Preferences) { p.Display.Theme = "light" },
		"system":           func(p *Preferences) { p.Display.Theme = "system" },
	} {
		p := valid()
		mutate(&p)
		if err := Validate(p, tiers); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestValidateRejectsEveryBound(t *testing.T) {
	tooMany := make([]int64, MaxBlacklistIDs+1)
	for i := range tooMany {
		tooMany[i] = int64(i + 1)
	}
	for name, mutate := range map[string]func(*Preferences){
		"unconfigured horizon": func(p *Preferences) { p.DefaultHorizonMinutes = 45 },
		"zero horizon":         func(p *Preferences) { p.DefaultHorizonMinutes = 0 },
		"nil blacklist":        func(p *Preferences) { p.BlacklistIDs = nil },
		"too many ids":         func(p *Preferences) { p.BlacklistIDs = tooMany },
		"zero id":              func(p *Preferences) { p.BlacklistIDs = []int64{0} },
		"negative id":          func(p *Preferences) { p.BlacklistIDs = []int64{-5} },
		"duplicate id":         func(p *Preferences) { p.BlacklistIDs = []int64{7, 8, 7} },
		"negative profit":      func(p *Preferences) { p.MinProfitPerSlot = -1 },
		"profit over int32":    func(p *Preferences) { p.MinProfitPerSlot = MaxMinProfitPerSlot + 1 },
		"negative margin":      func(p *Preferences) { p.MinNetMargin = -0.001 },
		"margin over one":      func(p *Preferences) { p.MinNetMargin = 1.001 },
		"NaN margin":           func(p *Preferences) { p.MinNetMargin = math.NaN() },
		"Inf margin":           func(p *Preferences) { p.MinNetMargin = math.Inf(1) },
		"unknown theme":        func(p *Preferences) { p.Display.Theme = "solarized" },
		"empty theme":          func(p *Preferences) { p.Display.Theme = "" },
		"empty timezone":       func(p *Preferences) { p.Display.Timezone = "" },
		"unknown timezone":     func(p *Preferences) { p.Display.Timezone = "Mars/Olympus" },
		"server-local zone":    func(p *Preferences) { p.Display.Timezone = "Local" },
	} {
		p := valid()
		mutate(&p)
		if err := Validate(p, tiers); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestValidateStoredDoesNotCheckTierMembership(t *testing.T) {
	p := valid()
	p.DefaultHorizonMinutes = 45
	if err := ValidateStored(p); err != nil {
		t.Fatalf("stored value with a retired tier must stay readable: %v", err)
	}
}

func TestTemplateTakesTradingValuesFromConfigAndCopiesTheBlacklist(t *testing.T) {
	cfg := config.Default()
	cfg.Members = false
	cfg.MinProfitPerSlot = 123
	cfg.MinNetMargin = 0.05
	cfg.DefaultTradeHorizonMinutes = 240
	cfg.BlacklistIDs = []int64{9, 3, 9}
	got, err := Template(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	want := Preferences{
		DefaultHorizonMinutes: 240, Members: false, BlacklistIDs: []int64{9},
		MinProfitPerSlot: 123, MinNetMargin: 0.05,
		Display:       Display{Theme: "system", Timezone: "UTC"},
		Notifications: Notifications{Fills: true, Sound: false},
	}
	if got.DefaultHorizonMinutes != want.DefaultHorizonMinutes || got.Members != want.Members ||
		got.MinProfitPerSlot != want.MinProfitPerSlot || got.MinNetMargin != want.MinNetMargin ||
		got.Display != want.Display || got.Notifications != want.Notifications ||
		!slices.Equal(got.BlacklistIDs, []int64{9, 3}) {
		t.Fatalf("template = %+v, want %+v", got, want)
	}
	cfg.BlacklistIDs[0] = 10
	if got.BlacklistIDs[0] != 9 {
		t.Fatal("template shares its blacklist with the configuration")
	}
}

func TestTemplateRejectsAConfigurationThatCannotSeedARecord(t *testing.T) {
	for name, mutate := range map[string]func(*config.Config){
		"profit over int32": func(c *config.Config) { c.MinProfitPerSlot = MaxMinProfitPerSlot + 1 },
		"negative margin":   func(c *config.Config) { c.MinNetMargin = -0.5 },
		"zero item id":      func(c *config.Config) { c.BlacklistIDs = []int64{0} },
		"unconfigured tier": func(c *config.Config) { c.DefaultTradeHorizonMinutes = 45 },
	} {
		cfg := config.Default()
		mutate(&cfg)
		if _, err := Template(&cfg); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	if err := ValidateStored(FallbackTemplate()); err != nil {
		t.Fatal(err)
	}
}

func TestLoadTimezoneAcceptsOnlyDatabaseNames(t *testing.T) {
	loc, err := LoadTimezone("America/New_York")
	if err != nil || loc.String() != "America/New_York" {
		t.Fatalf("LoadTimezone(America/New_York) = %v, %v", loc, err)
	}
	// "" and "Local" both load without error (UTC and the process's own
	// zone), so only an explicit refusal keeps them out.
	for _, name := range []string{"", "Local", "Mars/Olympus", "-04:00"} {
		if loc, err := LoadTimezone(name); err == nil {
			t.Errorf("LoadTimezone(%q) = %v, want an error", name, loc)
		}
	}
}
