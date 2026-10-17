package journal

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/preferences"
)

// preferencesSchema is issue #139's table: exactly one Personal preferences
// row per Account, keyed by user_id and removed with the Account.
//
// display_json and notifications_json (and the blacklist) are a storage
// representation of one typed value, not an extension point: they are written
// only from a validated preferences.Preferences, and read back through a strict
// decoder that rejects unknown members, missing members, and trailing data.
// The CHECKs restate the rules the database can state for itself so a row that
// reached the file some other way is still refused. version starts at 1 and
// updated_at_ms is server-owned; neither comes from a caller's JSON.
const preferencesSchema = `
CREATE TABLE IF NOT EXISTS user_preferences (
    user_id                 TEXT NOT NULL PRIMARY KEY REFERENCES users(user_id) ON DELETE CASCADE,
    version                 INTEGER NOT NULL CHECK (version >= 1),
    default_horizon_minutes INTEGER NOT NULL CHECK (default_horizon_minutes > 0),
    members                 INTEGER NOT NULL CHECK (members IN (0, 1)),
    blacklist_ids_json      TEXT NOT NULL CHECK (json_valid(blacklist_ids_json)),
    min_profit_per_slot     INTEGER NOT NULL CHECK (min_profit_per_slot BETWEEN 0 AND 2147483647),
    min_net_margin          REAL NOT NULL CHECK (min_net_margin BETWEEN 0 AND 1),
    display_json            TEXT NOT NULL CHECK (json_valid(display_json)),
    notifications_json      TEXT NOT NULL CHECK (json_valid(notifications_json)),
    updated_at_ms           INTEGER NOT NULL CHECK (updated_at_ms >= 0)
);
`

// ErrPreferencesMissing reports an Account with no Personal preferences row.
// After the v15 upgrade and with creation atomic, that is an integrity error,
// never a state to repair: neither a read nor anything else creates the row
// lazily.
var ErrPreferencesMissing = errors.New("journal: Account has no Personal preferences row")

// CorruptPreferencesError reports a stored preferences row that fails the
// rules. It carries no stored content: preference values are never logged.
type CorruptPreferencesError struct {
	Reason string
}

func (e *CorruptPreferencesError) Error() string {
	return "journal: stored Personal preferences are corrupt: " + e.Reason
}

// Option configures Open.
type Option func(*openOptions) error

// openOptions is what Open's options set, before the schema is initialized.
type openOptions struct {
	prefTemplate     preferences.Preferences
	templateExplicit bool
	legacyCharacter  *LegacyCharacterMapping
}

// WithPreferencesTemplate sets the deployment template that Register copies
// into each new Account's row, and that the v15 upgrade gives every Account
// that predates it. Without it a journal uses
// preferences.FallbackTemplate. The template is taken by copy; changing it
// later (or opening another Journal with a different one) affects only
// Accounts created afterward. A template that breaks the stored rules makes
// Open fail.
func WithPreferencesTemplate(t preferences.Preferences) Option {
	return func(o *openOptions) error {
		if err := preferences.ValidateStored(t); err != nil {
			return fmt.Errorf("journal: Personal preferences template: %w", err)
		}
		o.prefTemplate = t.Clone()
		o.templateExplicit = true
		return nil
	}
}

// WithOperatorConfig is WithPreferencesTemplate with the deployment template
// derived from resolved operator configuration (preferences.Template). Every
// command that opens the journal with a configuration in hand passes it, so
// whichever one happens to run an upgrade seeds existing Accounts from the
// operator's own values rather than the code defaults.
func WithOperatorConfig(cfg *config.Config) Option {
	return func(o *openOptions) error {
		t, err := preferences.Template(cfg)
		if err != nil {
			return fmt.Errorf("journal: %w", err)
		}
		o.prefTemplate = t
		o.templateExplicit = true
		return nil
	}
}

// insertPreferences writes an Account's version-1 row on the caller's open
// transaction.
func insertPreferences(ctx context.Context, x execer, userID auth.UserID, p preferences.Preferences, nowMS int64) error {
	if err := preferences.ValidateStored(p); err != nil {
		return err
	}
	blacklist, err := json.Marshal(p.BlacklistIDs)
	if err != nil {
		return err
	}
	display, err := json.Marshal(p.Display)
	if err != nil {
		return err
	}
	notifications, err := json.Marshal(p.Notifications)
	if err != nil {
		return err
	}
	_, err = x.ExecContext(ctx, `INSERT INTO user_preferences
		(user_id, version, default_horizon_minutes, members, blacklist_ids_json,
		 min_profit_per_slot, min_net_margin, display_json, notifications_json, updated_at_ms)
		VALUES (?, 1, ?, ?, ?, ?, ?, ?, ?, ?)`,
		string(userID), p.DefaultHorizonMinutes, boolInt(p.Members), string(blacklist),
		p.MinProfitPerSlot, p.MinNetMargin, string(display), string(notifications), nowMS)
	return err
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// UserPreferences is the Account-scoped repository over user_preferences.
type UserPreferences struct {
	db    *sql.DB
	owner string
}

// Preferences returns the repository for this Account's Personal preferences.
func (u *UserJournal) Preferences() *UserPreferences {
	return &UserPreferences{db: u.j.db, owner: string(u.userID)}
}

// Get reads the Account's row. A missing row is ErrPreferencesMissing; stored
// data that fails the rules is a *CorruptPreferencesError. It never writes.
//
// Every column is scanned as a raw value and type-checked here rather than
// converted by database/sql: SQLite lets text satisfy an integer CHECK, and a
// conversion error would quote the stored value, which must never reach a log.
func (r *UserPreferences) Get(ctx context.Context) (preferences.Stored, error) {
	var raw [9]any
	dest := make([]any, len(raw))
	for i := range raw {
		dest[i] = &raw[i]
	}
	err := r.db.QueryRowContext(ctx, `SELECT version, default_horizon_minutes, members,
		blacklist_ids_json, min_profit_per_slot, min_net_margin, display_json,
		notifications_json, updated_at_ms
		FROM user_preferences WHERE user_id = ?`, r.owner).Scan(dest...)
	if errors.Is(err, sql.ErrNoRows) {
		return preferences.Stored{}, ErrPreferencesMissing
	}
	if err != nil {
		return preferences.Stored{}, fmt.Errorf("journal: read preferences: %w", err)
	}

	var out preferences.Stored
	version, ok1 := raw[0].(int64)
	horizon, ok2 := raw[1].(int64)
	members, ok3 := raw[2].(int64)
	blacklistJSON, ok4 := textValue(raw[3])
	minProfit, ok5 := raw[4].(int64)
	margin, ok6 := realValue(raw[5])
	displayJSON, ok7 := textValue(raw[6])
	notifiedJSON, ok8 := textValue(raw[7])
	updatedAt, ok9 := raw[8].(int64)
	if !(ok1 && ok2 && ok3 && ok4 && ok5 && ok6 && ok7 && ok8 && ok9) {
		return preferences.Stored{}, &CorruptPreferencesError{Reason: "a column holds the wrong type"}
	}
	if version < 1 || members < 0 || members > 1 || int64(int(horizon)) != horizon {
		return preferences.Stored{}, &CorruptPreferencesError{Reason: "a value is outside its rules"}
	}
	out.Version, out.UpdatedAtMS = version, updatedAt
	out.DefaultHorizonMinutes, out.Members = int(horizon), members == 1
	out.MinProfitPerSlot, out.MinNetMargin = minProfit, margin

	if err := decodeStrict(blacklistJSON, &out.BlacklistIDs); err != nil || out.BlacklistIDs == nil {
		return preferences.Stored{}, &CorruptPreferencesError{Reason: "blacklist_ids_json"}
	}
	var display struct {
		Theme    *string `json:"theme"`
		Timezone *string `json:"timezone"`
	}
	if err := decodeExactObject(displayJSON, map[string]any{"theme": &display.Theme, "timezone": &display.Timezone}); err != nil || display.Theme == nil || display.Timezone == nil {
		return preferences.Stored{}, &CorruptPreferencesError{Reason: "display_json"}
	}
	out.Display = preferences.Display{Theme: *display.Theme, Timezone: *display.Timezone}
	var notifications struct {
		Fills *bool `json:"fills"`
		Sound *bool `json:"sound"`
	}
	if err := decodeExactObject(notifiedJSON, map[string]any{"fills": &notifications.Fills, "sound": &notifications.Sound}); err != nil || notifications.Fills == nil || notifications.Sound == nil {
		return preferences.Stored{}, &CorruptPreferencesError{Reason: "notifications_json"}
	}
	out.Notifications = preferences.Notifications{Fills: *notifications.Fills, Sound: *notifications.Sound}

	if err := preferences.ValidateStored(out.Preferences); err != nil {
		return preferences.Stored{}, &CorruptPreferencesError{Reason: "a value is outside its rules"}
	}
	return out, nil
}

// ErrPreferencesVersionConflict reports a Replace whose expected version is not
// the row's current one. Nothing was changed.
var ErrPreferencesVersionConflict = errors.New("journal: Personal preferences version is not current")

// Replace is issue #140's write: it replaces every writable field of the
// Account's row with p and returns the committed row, but only when the row's
// version is still expectedVersion. The comparison and the replacement are one
// UPDATE, so a stale writer changes nothing (ErrPreferencesVersionConflict)
// and fields are never merged. Every success, including one whose values equal
// the stored ones, increments version by exactly one and sets updated_at_ms to
// nowMS. p must already satisfy preferences.Validate against the server's
// tiers; Replace re-checks only the tier-independent rules.
func (r *UserPreferences) Replace(ctx context.Context, expectedVersion int64, p preferences.Preferences, nowMS int64) (preferences.Stored, error) {
	if err := preferences.ValidateStored(p); err != nil {
		return preferences.Stored{}, err
	}
	blacklist, err := json.Marshal(p.BlacklistIDs)
	if err != nil {
		return preferences.Stored{}, err
	}
	display, err := json.Marshal(p.Display)
	if err != nil {
		return preferences.Stored{}, err
	}
	notifications, err := json.Marshal(p.Notifications)
	if err != nil {
		return preferences.Stored{}, err
	}
	res, err := r.db.ExecContext(ctx, `UPDATE user_preferences SET
		version = version + 1, default_horizon_minutes = ?, members = ?,
		blacklist_ids_json = ?, min_profit_per_slot = ?, min_net_margin = ?,
		display_json = ?, notifications_json = ?, updated_at_ms = ?
		WHERE user_id = ? AND version = ?`,
		p.DefaultHorizonMinutes, boolInt(p.Members), string(blacklist),
		p.MinProfitPerSlot, p.MinNetMargin, string(display), string(notifications), nowMS,
		r.owner, expectedVersion)
	if err != nil {
		return preferences.Stored{}, fmt.Errorf("journal: replace preferences: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return preferences.Stored{}, fmt.Errorf("journal: replace preferences: %w", err)
	}
	if n == 0 {
		// Either the version moved or the row does not exist; Get tells them
		// apart (ErrPreferencesMissing is an integrity error, not a conflict).
		if _, err := r.Get(ctx); err != nil {
			return preferences.Stored{}, err
		}
		return preferences.Stored{}, ErrPreferencesVersionConflict
	}
	return r.Get(ctx)
}

// textValue accepts a TEXT column; a BLOB in its place is corrupt even when
// its bytes would parse.
func textValue(v any) (string, bool) {
	t, ok := v.(string)
	return t, ok
}

// realValue accepts a REAL column; SQLite stores a whole-number REAL such as
// 0 or 1 as an integer, so an int64 is the same number.
func realValue(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		return t, true
	case int64:
		return float64(t), true
	}
	return 0, false
}

// decodeStrict unmarshals one JSON value, rejecting unknown object members and
// anything after the value.
func decodeStrict(raw string, v any) error {
	dec := json.NewDecoder(bytes.NewReader([]byte(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data")
	}
	return nil
}

// decodeExactObject checks member spelling and uniqueness before decoding each
// value. encoding/json's struct decoder accepts case variants and repeated
// keys, so DisallowUnknownFields alone cannot enforce the stored shape.
func decodeExactObject(raw string, fields map[string]any) error {
	dec := json.NewDecoder(strings.NewReader(raw))
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return errors.New("expected object")
	}
	seen := make(map[string]bool, len(fields))
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return err
		}
		name, ok := token.(string)
		if !ok || seen[name] {
			return errors.New("duplicate or invalid member")
		}
		dest, ok := fields[name]
		if !ok {
			return errors.New("unknown member")
		}
		seen[name] = true
		if err := dec.Decode(dest); err != nil {
			return err
		}
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim('}') || len(seen) != len(fields) {
		return errors.New("incomplete object")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data")
	}
	return nil
}
