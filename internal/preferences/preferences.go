// Package preferences is the typed Personal preferences value: the one record
// each Account owns, the rules that make one valid, and the deployment
// template new Accounts copy.
//
// The value and its rules live apart from internal/journal so the read route
// (issue #139) and the write route (issue #140) validate through the same
// code, and so the journal can refuse corrupt stored data with the same
// checks it uses to refuse a bad write.
//
// Validation is split in two on purpose. Validate checks a value a caller is
// proposing, including that its default horizon is one of the server's
// configured tiers. ValidateStored checks a value read back from storage and
// cannot check the tier list: the operator may later edit trade_horizon_minutes,
// and a row that was valid when written must still be readable. Every other
// rule is shared.
package preferences

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/zachjustice/osrs-trader/internal/config"
)

// Bounds the rules below enforce, exported so the journal's CHECK constraints
// and tests name the same numbers.
const (
	MaxBlacklistIDs     = 1000
	MaxMinProfitPerSlot = 2147483647
)

// Themes is the closed set display.theme may take.
var Themes = []string{"system", "light", "dark"}

// Display is the stored display preference. Both fields are required.
type Display struct {
	Theme    string `json:"theme"`
	Timezone string `json:"timezone"`
}

// Notifications is the stored notification preference. Both fields are
// required Booleans.
type Notifications struct {
	Fills bool `json:"fills"`
	Sound bool `json:"sound"`
}

// Preferences is one Account's writable settings. Membership comes from the
// live Character and world when advice is requested, not this stored record.
// GET returns this shape alongside server-owned metadata.
type Preferences struct {
	DefaultHorizonMinutes int           `json:"default_horizon_minutes"`
	Members               bool          `json:"-"`
	BlacklistIDs          []int64       `json:"blacklist_ids"`
	MinProfitPerSlot      int64         `json:"min_profit_per_slot"`
	MinNetMargin          float64       `json:"min_net_margin"`
	Display               Display       `json:"display"`
	Notifications         Notifications `json:"notifications"`
}

// Stored is a Preferences value with the server-owned columns of its row.
type Stored struct {
	Preferences
	Version     int64
	UpdatedAtMS int64
}

// Validate checks a proposed value against every rule, including that its
// default horizon is one of horizons (the server's configured tiers).
func Validate(p Preferences, horizons []int) error {
	if !slices.Contains(horizons, p.DefaultHorizonMinutes) {
		return fmt.Errorf("preferences: default_horizon_minutes %d is not a configured trade horizon", p.DefaultHorizonMinutes)
	}
	return ValidateStored(p)
}

// ValidateStored checks every rule that does not depend on the current tier
// list. A value read from storage that fails it is corrupt.
func ValidateStored(p Preferences) error {
	if p.DefaultHorizonMinutes <= 0 {
		return fmt.Errorf("preferences: default_horizon_minutes %d must be positive", p.DefaultHorizonMinutes)
	}
	if p.BlacklistIDs == nil {
		return errors.New("preferences: blacklist_ids is required")
	}
	if len(p.BlacklistIDs) > MaxBlacklistIDs {
		return fmt.Errorf("preferences: blacklist_ids has %d entries, at most %d allowed", len(p.BlacklistIDs), MaxBlacklistIDs)
	}
	seen := make(map[int64]struct{}, len(p.BlacklistIDs))
	for _, id := range p.BlacklistIDs {
		if id <= 0 {
			return fmt.Errorf("preferences: blacklist_ids entry %d must be a positive item id", id)
		}
		if _, dup := seen[id]; dup {
			return fmt.Errorf("preferences: blacklist_ids repeats %d", id)
		}
		seen[id] = struct{}{}
	}
	if p.MinProfitPerSlot < 0 || p.MinProfitPerSlot > MaxMinProfitPerSlot {
		return fmt.Errorf("preferences: min_profit_per_slot %d must be between 0 and %d", p.MinProfitPerSlot, MaxMinProfitPerSlot)
	}
	if math.IsNaN(p.MinNetMargin) || math.IsInf(p.MinNetMargin, 0) || p.MinNetMargin < 0 || p.MinNetMargin > 1 {
		return fmt.Errorf("preferences: min_net_margin %v must be a finite number between 0 and 1", p.MinNetMargin)
	}
	if !slices.Contains(Themes, p.Display.Theme) {
		return fmt.Errorf("preferences: display.theme %q must be one of system, light, dark", p.Display.Theme)
	}
	if p.Display.Timezone == "" {
		return errors.New("preferences: display.timezone is required")
	}
	if _, err := LoadTimezone(p.Display.Timezone); err != nil {
		return fmt.Errorf("preferences: display.timezone %q is not in the platform timezone database", p.Display.Timezone)
	}
	return nil
}

// LoadTimezone resolves an IANA zone name such as "America/New_York". It is
// the one definition of a valid zone, shared by display.timezone and the
// history routes' tz parameter so the two can never disagree about a name.
// "" and "Local" load without error (UTC and the server's own zone) but name
// no entry in the timezone database, so both are refused: a zone must never
// silently mean the machine that happens to run `flip web`.
func LoadTimezone(name string) (*time.Location, error) {
	if name == "" || name == "Local" {
		return nil, fmt.Errorf("preferences: timezone %q is not in the platform timezone database", name)
	}
	return time.LoadLocation(name)
}

// Template builds the deployment template from resolved operator
// configuration: the five trading values come from cfg, the display and
// notification defaults are fixed. The result is a fresh value sharing nothing
// with cfg. The operator's blacklist is a set to the evaluator, so a repeated
// id is dropped (first occurrence kept, order preserved) rather than refused.
// An operator configuration that otherwise cannot form a valid record (a
// negative or oversized minimum profit, a margin outside 0..1, a non-positive
// item id) is an error here, at startup, rather than at the first
// registration.
func Template(cfg *config.Config) (Preferences, error) {
	blacklist := make([]int64, 0, len(cfg.BlacklistIDs))
	for _, id := range cfg.BlacklistIDs {
		if !slices.Contains(blacklist, id) {
			blacklist = append(blacklist, id)
		}
	}
	p := Preferences{
		DefaultHorizonMinutes: cfg.DefaultTradeHorizonMinutes,
		Members:               cfg.Members,
		BlacklistIDs:          blacklist,
		MinProfitPerSlot:      cfg.MinProfitPerSlot,
		MinNetMargin:          cfg.MinNetMargin,
		Display:               Display{Theme: "system", Timezone: "UTC"},
		Notifications:         Notifications{Fills: true, Sound: false},
	}
	if err := Validate(p, cfg.TradeHorizonMinutes); err != nil {
		return Preferences{}, fmt.Errorf("operator configuration cannot seed Personal preferences: %w", err)
	}
	return p, nil
}

// FallbackTemplate is the template built from config.Default(). It is what a
// fresh journal uses when its opener names none. Upgrading pre-existing
// Accounts to v15 requires an explicit template instead.
func FallbackTemplate() Preferences {
	d := config.Default()
	p, err := Template(&d)
	if err != nil {
		panic(err) // config.Default() is a code constant; a failure is a programming error
	}
	return p
}

// Clone returns a copy that shares no slice with p.
func (p Preferences) Clone() Preferences {
	p.BlacklistIDs = slices.Clone(p.BlacklistIDs)
	return p
}
