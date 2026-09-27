package journal

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	_ "modernc.org/sqlite"
)

// -- two Accounts ------------------------------------------------------------

// TestRunsAndSuggestionsAreAccountScoped seeds two Accounts with the same
// item ids and overlapping times, and proves each read sees only its own.
func TestRunsAndSuggestionsAreAccountScoped(t *testing.T) {
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	bob := newTestAccount(t, j, "bob")

	aliceRun := mustRecordRun(t, alice, mkRun(1_000), mkSuggestion(554, "Fire rune"))
	bobRun := mustRecordRun(t, bob, mkRun(1_000), mkSuggestion(554, "Fire rune"), mkSuggestion(561, "Nature rune"))

	aliceRuns, err := alice.AllRuns()
	if err != nil {
		t.Fatalf("alice AllRuns: %v", err)
	}
	if len(aliceRuns) != 1 || aliceRuns[0].RunID != aliceRun {
		t.Fatalf("alice sees %+v, want only her own run %d", aliceRuns, aliceRun)
	}

	if run, err := alice.GetRun(bobRun); err != nil {
		t.Fatalf("alice GetRun(bob's run): %v", err)
	} else if run != nil {
		t.Errorf("alice read bob's run: %+v", run)
	}

	aliceSugs, err := alice.LoadSuggestions(nil, nil)
	if err != nil {
		t.Fatalf("alice LoadSuggestions: %v", err)
	}
	if len(aliceSugs) != 1 {
		t.Errorf("alice sees %d suggestions, want 1", len(aliceSugs))
	}
	bobSugs, err := bob.LoadSuggestions(nil, nil)
	if err != nil {
		t.Fatalf("bob LoadSuggestions: %v", err)
	}
	if len(bobSugs) != 2 {
		t.Errorf("bob sees %d suggestions, want 2", len(bobSugs))
	}
}

// TestRequestKeysAreIndependentAcrossAccounts pins user story 12 for the run
// table's idempotency key: one Account's chosen key must never block
// another's legitimate record, while a repeat within one Account is refused.
func TestRequestKeysAreIndependentAcrossAccounts(t *testing.T) {
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	bob := newTestAccount(t, j, "bob")

	rec := mkRun(1_000)
	rec.RequestKey = sp("shared-key")
	mustRecordRun(t, alice, rec)
	mustRecordRun(t, bob, rec)

	if _, err := alice.RecordRun(rec, nil); err == nil {
		t.Fatal("expected a repeated request key within one account to be refused")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "UNIQUE") {
		t.Errorf("expected a UNIQUE constraint error, got: %v", err)
	}

	// NULL request keys are not values and must never collide.
	mustRecordRun(t, alice, mkRun(1_000))
	mustRecordRun(t, alice, mkRun(1_000))
}

// TestCrossOwnerForeignKeysRejectRawSQL is the invariant the composite keys
// exist for: even hand-written SQL cannot attach one Account's record to
// another Account's parent. It forces a second physical pooled connection
// first, because PRAGMA foreign_keys is per-connection and a pool that
// grows mid-test must not quietly stop enforcing ownership.
func TestCrossOwnerForeignKeysRejectRawSQL(t *testing.T) {
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	bob := newTestAccount(t, j, "bob")

	aliceRun := mustRecordRun(t, alice, mkRun(1_000), mkSuggestion(554, "Fire rune"))
	seedOffer(t, j, "alice", "offer-a")
	seedOffer(t, j, "bob", "offer-b")
	seedDevice(t, j, "alice", "device-a")

	// Hold one connection busy so the statements below run on another.
	tx, err := j.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := tx.Exec("SELECT 1"); err != nil {
		t.Fatalf("exec on tx: %v", err)
	}
	defer tx.Rollback()

	cases := map[string]struct {
		query string
		args  []any
	}{
		"suggestion under another account's run": {
			`INSERT INTO suggestions (user_id, run_id, item_id, name, buy_price, sell_price, qty,
			                          net_unit, e_profit, p_buy, p_sell, q, horizon_hours)
			 VALUES ('bob', ?, 554, 'Fire rune', 100, 110, 10, 8, 80, 0.9, 0.9, 0.1, 4)`,
			[]any{aliceRun},
		},
		"decision under another account's run": {
			`INSERT INTO decisions (user_id, decided_at_ms, run_id, item_id, action, buy, sell, qty, net_unit, decision_id)
			 VALUES ('bob', 1, ?, 554, 'accept', 100, 110, 10, 8, 'd-1')`,
			[]any{aliceRun},
		},
		"decision linked to another account's offer": {
			`INSERT INTO decisions (user_id, decided_at_ms, run_id, item_id, action, buy, sell, qty, net_unit, offer_uuid, decision_id)
			 VALUES ('alice', 1, ?, 554, 'accept', 100, 110, 10, 8, 'offer-b', 'd-2')`,
			[]any{aliceRun},
		},
		"observation under another account's offer": {
			`INSERT INTO ge_offer_observations (user_id, event_id, offer_uuid, offer_seq, observed_at_ms,
			                                    qty_filled, state, kind, imported_at_ms)
			 VALUES ('bob', 'ev-1', 'offer-a', 0, 1, 0, 'BUYING', 'posted', 1)`,
			nil,
		},
		"override on another account's offer": {
			`INSERT INTO flip_overrides (user_id, uuid, override, updated_at_ms)
			 VALUES ('bob', 'offer-a', 'not_flip', 1)`,
			nil,
		},
		"notified fill on another account's offer": {
			`INSERT INTO notified_fills (user_id, uuid, notified_at_ms) VALUES ('bob', 'offer-a', 1)`,
			nil,
		},
		"offer attributed to another account's device": {
			`INSERT INTO ge_offers (user_id, uuid, device_id, item_id, item_name, is_buy, price,
			                        qty_filled, qty_total, state, imported_at_ms)
			 VALUES ('bob', 'offer-c', 'device-a', 554, 'Fire rune', 1, 100, 0, 10, 'BUYING', 1)`,
			nil,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := j.db.Exec(tc.query, tc.args...); err == nil {
				t.Fatal("expected the cross-owner insert to be rejected")
			} else if !strings.Contains(strings.ToUpper(err.Error()), "FOREIGN KEY") {
				t.Errorf("expected a foreign key error, got: %v", err)
			}
		})
	}
	_ = bob
}

// TestSameClientIdentifiersMayBeReusedAcrossAccounts pins user story 12 for
// the client-chosen identifiers: two Accounts trading at the same time with
// the same plugin build legitimately produce the same offer UUIDs and event
// ids, and neither may block the other.
func TestSameClientIdentifiersMayBeReusedAcrossAccounts(t *testing.T) {
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	newTestAccount(t, j, "bob")

	seedOffer(t, j, "alice", "shared-uuid")
	seedOffer(t, j, "bob", "shared-uuid")

	for _, owner := range []string{"alice", "bob"} {
		if _, err := j.db.Exec(
			`INSERT INTO ge_offer_observations (user_id, event_id, offer_uuid, offer_seq, observed_at_ms,
			                                    qty_filled, state, kind, imported_at_ms)
			 VALUES (?, 'shared-event', 'shared-uuid', 0, 1, 0, 'BUYING', 'posted', 1)`,
			owner,
		); err != nil {
			t.Fatalf("insert observation for %s: %v", owner, err)
		}
		if _, err := j.db.Exec(
			`INSERT INTO flip_overrides (user_id, uuid, override, updated_at_ms) VALUES (?, 'shared-uuid', 'not_flip', 1)`,
			owner,
		); err != nil {
			t.Fatalf("insert override for %s: %v", owner, err)
		}
		if _, err := j.db.Exec(
			`INSERT INTO notified_fills (user_id, uuid, notified_at_ms) VALUES (?, 'shared-uuid', 1)`,
			owner,
		); err != nil {
			t.Fatalf("insert notified fill for %s: %v", owner, err)
		}
	}
}

// TestDeletingAnAccountRemovesItsRecordAndNobodyElses pins the cascade the
// ownership foreign keys install.
func TestDeletingAnAccountRemovesItsRecordAndNobodyElses(t *testing.T) {
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	bob := newTestAccount(t, j, "bob")
	mustRecordRun(t, alice, mkRun(1_000), mkSuggestion(554, "Fire rune"))
	bobRun := mustRecordRun(t, bob, mkRun(1_000), mkSuggestion(554, "Fire rune"))
	seedOffer(t, j, "alice", "offer-a")
	if _, err := j.db.Exec(
		`INSERT INTO flip_overrides (user_id, uuid, override, updated_at_ms) VALUES ('alice', 'offer-a', 'not_flip', 1)`,
	); err != nil {
		t.Fatalf("seed override: %v", err)
	}

	if _, err := j.db.Exec(`DELETE FROM users WHERE user_id = 'alice'`); err != nil {
		t.Fatalf("delete account: %v", err)
	}

	for _, table := range []string{"runs", "suggestions", "ge_offers", "flip_overrides"} {
		var n int
		if err := j.db.QueryRow(`SELECT count(*) FROM ` + table + ` WHERE user_id = 'alice'`).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if n != 0 {
			t.Errorf("%s kept %d rows after its owner was deleted", table, n)
		}
	}
	bobRuns, err := bob.AllRuns()
	if err != nil {
		t.Fatalf("bob AllRuns: %v", err)
	}
	if len(bobRuns) != 1 || bobRuns[0].RunID != bobRun {
		t.Errorf("bob's record did not survive another account's deletion: %+v", bobRuns)
	}
}

// TestDeletingAnOfferTakesOnlyItsOwnersDependentRows pins the other
// lifecycle the ownership keys install, one level down from the account.
//
// An offer's observations, override and notification row hang off it by a
// COMPOSITE key, so "delete this offer's dependents" and "leave that
// operator's identically-named offer alone" are the same statement: there
// is no ge_offers(uuid) key for a cascade to follow across the boundary.
// The two Accounts here hold the same uuid with a full set of dependents
// each, which is the only arrangement in which a cascade could get it wrong.
func TestDeletingAnOfferTakesOnlyItsOwnersDependentRows(t *testing.T) {
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	newTestAccount(t, j, "bob")

	for _, owner := range []string{"alice", "bob"} {
		seedOffer(t, j, owner, "shared-uuid")
		if _, err := j.db.Exec(
			`INSERT INTO ge_offer_observations (user_id, event_id, offer_uuid, offer_seq, observed_at_ms,
			                                    qty_filled, state, kind, imported_at_ms)
			 VALUES (?, 'shared-event', 'shared-uuid', 0, 1, 0, 'BUYING', 'posted', 1)`, owner,
		); err != nil {
			t.Fatalf("seed observation for %s: %v", owner, err)
		}
		if _, err := j.db.Exec(
			`INSERT INTO flip_overrides (user_id, uuid, override, updated_at_ms)
			 VALUES (?, 'shared-uuid', 'not_flip', 1)`, owner,
		); err != nil {
			t.Fatalf("seed override for %s: %v", owner, err)
		}
		if _, err := j.db.Exec(
			`INSERT INTO notified_fills (user_id, uuid, notified_at_ms) VALUES (?, 'shared-uuid', 1)`, owner,
		); err != nil {
			t.Fatalf("seed notified fill for %s: %v", owner, err)
		}
	}

	if _, err := j.db.Exec(`DELETE FROM ge_offers WHERE user_id = 'alice' AND uuid = 'shared-uuid'`); err != nil {
		t.Fatalf("delete offer: %v", err)
	}

	for _, table := range []string{"ge_offer_observations", "flip_overrides", "notified_fills"} {
		var alice, bob int
		if err := j.db.QueryRow(
			`SELECT count(*) FROM `+table+` WHERE user_id = ?`, "alice",
		).Scan(&alice); err != nil {
			t.Fatalf("count alice's %s: %v", table, err)
		}
		if err := j.db.QueryRow(
			`SELECT count(*) FROM `+table+` WHERE user_id = ?`, "bob",
		).Scan(&bob); err != nil {
			t.Fatalf("count bob's %s: %v", table, err)
		}
		if alice != 0 {
			t.Errorf("%s kept %d of alice's rows after her offer was deleted", table, alice)
		}
		if bob != 1 {
			t.Errorf("%s has %d of bob's rows, want the 1 he started with -- alice's delete reached his uuid", table, bob)
		}
	}
	var bobOffers int
	if err := j.db.QueryRow(`SELECT count(*) FROM ge_offers WHERE user_id = 'bob'`).Scan(&bobOffers); err != nil {
		t.Fatalf("count bob's offers: %v", err)
	}
	if bobOffers != 1 {
		t.Errorf("bob has %d offers, want his own 1", bobOffers)
	}
}

// -- schema shape and constraints -------------------------------------------

type columnSpec struct {
	name     string
	typeName string
	notNull  int
	primary  int
}

type foreignKeySpec struct {
	table    string
	from     string
	to       string
	onDelete string
}

var expectedOwnedColumns = map[string][]columnSpec{
	"runs": {
		{"run_id", "INTEGER", 0, 1},
		{"user_id", "TEXT", 1, 0},
		{"created_at_ms", "INTEGER", 1, 0},
		{"score_generated_at_ms", "INTEGER", 0, 0},
		{"source", "TEXT", 1, 0},
		{"git_sha", "TEXT", 1, 0},
		{"semantics", "INTEGER", 1, 0},
		{"config_json", "TEXT", 1, 0},
		{"request_key", "TEXT", 0, 0},
		{"request_hash", "TEXT", 0, 0},
		{"response_json", "TEXT", 0, 0},
		{"preferences_version", "INTEGER", 0, 0},
	},
	"suggestions": {
		{"user_id", "TEXT", 1, 1},
		{"run_id", "INTEGER", 1, 2},
		{"item_id", "INTEGER", 1, 3},
		{"name", "TEXT", 1, 0},
		{"buy_price", "INTEGER", 1, 0},
		{"sell_price", "INTEGER", 1, 0},
		{"qty", "INTEGER", 1, 0},
		{"net_unit", "REAL", 1, 0},
		{"e_profit", "REAL", 1, 0},
		{"p_buy", "REAL", 1, 0},
		{"p_sell", "REAL", 1, 0},
		{"p_buy_lcb", "REAL", 0, 0},
		{"p_sell_lcb", "REAL", 0, 0},
		{"ess_buy", "REAL", 0, 0},
		{"ess_sell", "REAL", 0, 0},
		{"q", "REAL", 1, 0},
		{"horizon_hours", "REAL", 1, 0},
		{"sell_window_hours", "REAL", 0, 0},
		{"expected_hold_h", "REAL", 0, 0},
		{"expected_buy_wait_h", "REAL", 0, 0},
	},
	"decisions": {
		{"row_id", "INTEGER", 0, 1},
		{"user_id", "TEXT", 1, 0},
		{"device_id", "TEXT", 0, 0},
		{"decided_at_ms", "INTEGER", 1, 0},
		{"run_id", "INTEGER", 1, 0},
		{"item_id", "INTEGER", 1, 0},
		{"action", "TEXT", 1, 0},
		{"buy", "INTEGER", 1, 0},
		{"sell", "INTEGER", 1, 0},
		{"qty", "INTEGER", 1, 0},
		{"net_unit", "REAL", 1, 0},
		{"offer_uuid", "TEXT", 0, 0},
		{"decision_id", "TEXT", 1, 0},
	},
	"ge_offers": {
		{"user_id", "TEXT", 1, 1},
		{"uuid", "TEXT", 1, 2},
		{"device_id", "TEXT", 0, 0},
		{"item_id", "INTEGER", 1, 0},
		{"item_name", "TEXT", 1, 0},
		{"is_buy", "INTEGER", 1, 0},
		{"price", "INTEGER", 1, 0},
		{"qty_filled", "INTEGER", 1, 0},
		{"qty_total", "INTEGER", 1, 0},
		{"slot", "INTEGER", 0, 0},
		{"state", "TEXT", 1, 0},
		{"completed_at_ms", "INTEGER", 0, 0},
		{"posted_at_ms", "INTEGER", 0, 0},
		{"imported_at_ms", "INTEGER", 1, 0},
		{"spent", "INTEGER", 0, 0},
	},
	"ge_offer_observations": {
		{"user_id", "TEXT", 1, 1},
		{"event_id", "TEXT", 1, 2},
		{"device_id", "TEXT", 0, 0},
		{"offer_uuid", "TEXT", 1, 0},
		{"offer_seq", "INTEGER", 1, 0},
		{"observed_at_ms", "INTEGER", 1, 0},
		{"qty_filled", "INTEGER", 1, 0},
		{"spent", "INTEGER", 0, 0},
		{"state", "TEXT", 1, 0},
		{"kind", "TEXT", 1, 0},
		{"imported_at_ms", "INTEGER", 1, 0},
	},
	"flip_overrides": {
		{"user_id", "TEXT", 1, 1},
		{"uuid", "TEXT", 1, 2},
		{"override", "TEXT", 1, 0},
		{"updated_at_ms", "INTEGER", 1, 0},
	},
	"notified_fills": {
		{"user_id", "TEXT", 1, 1},
		{"uuid", "TEXT", 1, 2},
		{"notified_at_ms", "INTEGER", 1, 0},
	},
	"plugin_devices": {
		{"device_id", "TEXT", 1, 1},
		{"user_id", "TEXT", 1, 0},
		{"name", "TEXT", 1, 0},
		{"created_at_ms", "INTEGER", 1, 0},
		{"last_seen_at_ms", "INTEGER", 0, 0},
		{"revoked_at_ms", "INTEGER", 0, 0},
	},
	"device_authorizations": {
		{"authorization_id", "TEXT", 1, 1},
		{"device_code_hash", "TEXT", 1, 0},
		{"user_code_hash", "TEXT", 1, 0},
		{"client_id", "TEXT", 1, 0},
		{"device_name", "TEXT", 1, 0},
		{"scope", "TEXT", 1, 0},
		{"requested_device_id", "TEXT", 0, 0},
		{"user_id", "TEXT", 0, 0},
		{"device_id", "TEXT", 0, 0},
		{"status", "TEXT", 1, 0},
		{"created_at_ms", "INTEGER", 1, 0},
		{"expires_at_ms", "INTEGER", 1, 0},
		{"poll_interval_seconds", "INTEGER", 1, 0},
		{"last_polled_at_ms", "INTEGER", 0, 0},
		{"consumed_at_ms", "INTEGER", 0, 0},
		{"library_data_json", "TEXT", 1, 0},
	},
	"plugin_sessions": {
		{"session_id", "TEXT", 1, 1},
		{"user_id", "TEXT", 1, 0},
		{"device_id", "TEXT", 1, 0},
		{"scope", "TEXT", 1, 0},
		{"created_at_ms", "INTEGER", 1, 0},
		{"last_seen_at_ms", "INTEGER", 0, 0},
		{"expires_at_ms", "INTEGER", 1, 0},
		{"revoked_at_ms", "INTEGER", 0, 0},
		{"revoke_reason", "TEXT", 0, 0},
	},
	"plugin_refresh_tokens": {
		{"token_hash", "TEXT", 1, 1},
		{"user_id", "TEXT", 1, 0},
		{"session_id", "TEXT", 1, 0},
		{"parent_token_hash", "TEXT", 0, 0},
		{"created_at_ms", "INTEGER", 1, 0},
		{"expires_at_ms", "INTEGER", 1, 0},
		{"used_at_ms", "INTEGER", 0, 0},
		{"revoked_at_ms", "INTEGER", 0, 0},
		{"library_data_json", "TEXT", 1, 0},
	},
	"plugin_access_tokens": {
		{"token_hash", "TEXT", 1, 1},
		{"user_id", "TEXT", 1, 0},
		{"session_id", "TEXT", 1, 0},
		{"created_at_ms", "INTEGER", 1, 0},
		{"expires_at_ms", "INTEGER", 1, 0},
		{"library_data_json", "TEXT", 1, 0},
	},
	"plugin_authorizations": {
		{"request_id", "TEXT", 1, 1},
		{"client_id", "TEXT", 1, 0},
		{"redirect_uri", "TEXT", 1, 0},
		{"code_challenge", "TEXT", 1, 0},
		{"scope", "TEXT", 1, 0},
		{"state", "TEXT", 1, 0},
		{"device_name", "TEXT", 1, 0},
		{"requested_device_id", "TEXT", 0, 0},
		{"user_id", "TEXT", 0, 0},
		{"device_id", "TEXT", 0, 0},
		{"status", "TEXT", 1, 0},
		{"created_at_ms", "INTEGER", 1, 0},
		{"request_expires_at_ms", "INTEGER", 1, 0},
		{"decided_at_ms", "INTEGER", 0, 0},
		{"code_hash", "TEXT", 0, 0},
		{"code_expires_at_ms", "INTEGER", 0, 0},
		{"consumed_at_ms", "INTEGER", 0, 0},
	},
}

// expectedOwnedForeignKeys is deliberately spelled out per table rather than
// derived from the DDL: the whole point of the owned schema is that every
// personal relationship carries user_id at BOTH ends, and a test that read
// that fact back out of the same literal it is checking would prove nothing.
var expectedOwnedForeignKeys = map[string][]foreignKeySpec{
	"runs": {
		{"users", "user_id", "user_id", "CASCADE"},
	},
	"suggestions": {
		{"runs", "user_id", "user_id", "CASCADE"},
		{"runs", "run_id", "run_id", "CASCADE"},
		{"users", "user_id", "user_id", "CASCADE"},
	},
	"decisions": {
		{"plugin_devices", "user_id", "user_id", "NO ACTION"},
		{"plugin_devices", "device_id", "device_id", "NO ACTION"},
		{"ge_offers", "user_id", "user_id", "NO ACTION"},
		{"ge_offers", "offer_uuid", "uuid", "NO ACTION"},
		{"runs", "user_id", "user_id", "CASCADE"},
		{"runs", "run_id", "run_id", "CASCADE"},
		{"users", "user_id", "user_id", "CASCADE"},
	},
	"ge_offers": {
		{"plugin_devices", "user_id", "user_id", "NO ACTION"},
		{"plugin_devices", "device_id", "device_id", "NO ACTION"},
		{"users", "user_id", "user_id", "CASCADE"},
	},
	"ge_offer_observations": {
		{"plugin_devices", "user_id", "user_id", "NO ACTION"},
		{"plugin_devices", "device_id", "device_id", "NO ACTION"},
		{"ge_offers", "user_id", "user_id", "CASCADE"},
		{"ge_offers", "offer_uuid", "uuid", "CASCADE"},
		{"users", "user_id", "user_id", "CASCADE"},
	},
	"flip_overrides": {
		{"ge_offers", "user_id", "user_id", "CASCADE"},
		{"ge_offers", "uuid", "uuid", "CASCADE"},
		{"users", "user_id", "user_id", "CASCADE"},
	},
	"notified_fills": {
		{"ge_offers", "user_id", "user_id", "CASCADE"},
		{"ge_offers", "uuid", "uuid", "CASCADE"},
		{"users", "user_id", "user_id", "CASCADE"},
	},
	"plugin_devices": {
		{"users", "user_id", "user_id", "CASCADE"},
	},
	"device_authorizations": {
		{"plugin_devices", "user_id", "user_id", "NO ACTION"},
		{"plugin_devices", "device_id", "device_id", "NO ACTION"},
		{"users", "user_id", "user_id", "CASCADE"},
	},
	"plugin_sessions": {
		{"plugin_devices", "user_id", "user_id", "NO ACTION"},
		{"plugin_devices", "device_id", "device_id", "NO ACTION"},
		{"users", "user_id", "user_id", "CASCADE"},
	},
	"plugin_refresh_tokens": {
		{"plugin_sessions", "user_id", "user_id", "CASCADE"},
		{"plugin_sessions", "session_id", "session_id", "CASCADE"},
		{"users", "user_id", "user_id", "CASCADE"},
	},
	"plugin_access_tokens": {
		{"plugin_sessions", "user_id", "user_id", "CASCADE"},
		{"plugin_sessions", "session_id", "session_id", "CASCADE"},
		{"users", "user_id", "user_id", "CASCADE"},
	},
	"plugin_authorizations": {
		{"plugin_devices", "user_id", "user_id", "NO ACTION"},
		{"plugin_devices", "device_id", "device_id", "NO ACTION"},
		{"users", "user_id", "user_id", "CASCADE"},
	},
}

var expectedOwnedIndexes = map[string][]string{
	"runs_user_time":                     {"user_id", "created_at_ms", "run_id"},
	"runs_user_request":                  {"user_id", "request_key"},
	"decisions_user_decision":            {"user_id", "decision_id"},
	"decisions_user_run":                 {"user_id", "run_id"},
	"offers_user_item":                   {"user_id", "item_id", "completed_at_ms"},
	"observations_user_offer_time":       {"user_id", "offer_uuid", "observed_at_ms", "offer_seq"},
	"device_authorizations_expiry":       {"expires_at_ms"},
	"plugin_sessions_user_device":        {"user_id", "device_id"},
	"plugin_refresh_tokens_user_session": {"user_id", "session_id"},
	"plugin_access_tokens_expiry":        {"expires_at_ms"},
	"plugin_authorizations_expiry":       {"request_expires_at_ms"},
	"plugin_authorizations_user_status":  {"user_id", "status"},
}

func TestFreshJournalCreatesTheOwnedSchema(t *testing.T) {
	j := newTestJournal(t)

	var stored int
	if err := j.db.QueryRow("PRAGMA user_version").Scan(&stored); err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	if stored != SchemaVersion {
		t.Errorf("user_version = %d, want %d", stored, SchemaVersion)
	}

	for table, wantColumns := range expectedOwnedColumns {
		gotColumns := tableColumns(t, j.db, table)
		if !slices.Equal(gotColumns, wantColumns) {
			t.Errorf("%s columns = %+v, want %+v", table, gotColumns, wantColumns)
		}
		gotFKs := tableForeignKeys(t, j.db, table)
		wantFKs := append([]foreignKeySpec(nil), expectedOwnedForeignKeys[table]...)
		sortForeignKeys(gotFKs)
		sortForeignKeys(wantFKs)
		if !slices.Equal(gotFKs, wantFKs) {
			t.Errorf("%s foreign keys = %+v, want %+v", table, gotFKs, wantFKs)
		}
	}

	for index, wantColumns := range expectedOwnedIndexes {
		gotColumns := indexColumns(t, j.db, index)
		if !slices.Equal(gotColumns, wantColumns) {
			t.Errorf("index %s columns = %v, want %v", index, gotColumns, wantColumns)
		}
	}

	// No run-id-only index: every lookup knows whose run it wants.
	rows, err := j.db.Query(`SELECT name FROM sqlite_master WHERE type='index' AND tbl_name='runs' AND sql IS NOT NULL`)
	if err != nil {
		t.Fatalf("inspect runs indexes: %v", err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan index name: %v", err)
		}
		names = append(names, name)
	}
	sort.Strings(names)
	if !slices.Equal(names, []string{"runs_user_request", "runs_user_time"}) {
		t.Errorf("explicit runs indexes = %v, want only the justified user/time and user/request ones", names)
	}
}

func tableColumns(t *testing.T, db *sql.DB, table string) []columnSpec {
	t.Helper()
	rows, err := db.Query(`SELECT name, type, "notnull", pk FROM pragma_table_info(?) ORDER BY cid`, table)
	if err != nil {
		t.Fatalf("inspect %s columns: %v", table, err)
	}
	defer rows.Close()
	var got []columnSpec
	for rows.Next() {
		var c columnSpec
		if err := rows.Scan(&c.name, &c.typeName, &c.notNull, &c.primary); err != nil {
			t.Fatalf("scan %s columns: %v", table, err)
		}
		got = append(got, c)
	}
	return got
}

func tableForeignKeys(t *testing.T, db *sql.DB, table string) []foreignKeySpec {
	t.Helper()
	rows, err := db.Query(`SELECT "table", "from", "to", on_delete FROM pragma_foreign_key_list(?)`, table)
	if err != nil {
		t.Fatalf("inspect %s foreign keys: %v", table, err)
	}
	defer rows.Close()
	var got []foreignKeySpec
	for rows.Next() {
		var fk foreignKeySpec
		if err := rows.Scan(&fk.table, &fk.from, &fk.to, &fk.onDelete); err != nil {
			t.Fatalf("scan %s foreign keys: %v", table, err)
		}
		got = append(got, fk)
	}
	return got
}

func sortForeignKeys(fks []foreignKeySpec) {
	sort.Slice(fks, func(i, j int) bool {
		if fks[i].table != fks[j].table {
			return fks[i].table < fks[j].table
		}
		return fks[i].from < fks[j].from
	})
}

func indexColumns(t *testing.T, db *sql.DB, index string) []string {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM pragma_index_info(?) ORDER BY seqno`, index)
	if err != nil {
		t.Fatalf("inspect %s columns: %v", index, err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan %s columns: %v", index, err)
		}
		got = append(got, name)
	}
	return got
}

// TestOwnedSchemaEnforcesDocumentedValueInvariants pins the CHECK half of
// the contract: the repository validates its inputs, and the database
// refuses the same values independently, so a row that arrived some other
// way is still refused.
func TestOwnedSchemaEnforcesDocumentedValueInvariants(t *testing.T) {
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	runID := mustRecordRun(t, alice, mkRun(1_000))
	seedOffer(t, j, "alice", "offer-a")

	cases := map[string]string{
		"run source outside the enum": `INSERT INTO runs (user_id, created_at_ms, source, git_sha, semantics, config_json)
			VALUES ('alice', 1, 'scheduler', 'sha', 1, '{}')`,
		"run config that is not JSON": `INSERT INTO runs (user_id, created_at_ms, source, git_sha, semantics, config_json)
			VALUES ('alice', 1, 'cli', 'sha', 1, 'not json')`,
		"run response that is not JSON": `INSERT INTO runs (user_id, created_at_ms, source, git_sha, semantics, config_json, response_json)
			VALUES ('alice', 1, 'cli', 'sha', 1, '{}', 'not json')`,
		"negative run time": `INSERT INTO runs (user_id, created_at_ms, source, git_sha, semantics, config_json)
			VALUES ('alice', -1, 'cli', 'sha', 1, '{}')`,
		"run id past the JSON safe range": `INSERT INTO runs (run_id, user_id, created_at_ms, source, git_sha, semantics, config_json)
			VALUES (9007199254740992, 'alice', 1, 'cli', 'sha', 1, '{}')`,
		"probability above one": `INSERT INTO suggestions (user_id, run_id, item_id, name, buy_price, sell_price, qty,
			net_unit, e_profit, p_buy, p_sell, q, horizon_hours)
			VALUES ('alice', ` + fmt.Sprint(runID) + `, 1, 'X', 100, 110, 10, 8, 80, 1.5, 0.9, 0.1, 4)`,
		"negative price": `INSERT INTO suggestions (user_id, run_id, item_id, name, buy_price, sell_price, qty,
			net_unit, e_profit, p_buy, p_sell, q, horizon_hours)
			VALUES ('alice', ` + fmt.Sprint(runID) + `, 2, 'X', -1, 110, 10, 8, 80, 0.9, 0.9, 0.1, 4)`,
		"decision action outside the enum": `INSERT INTO decisions (user_id, decided_at_ms, run_id, item_id, action, buy, sell, qty, net_unit, decision_id)
			VALUES ('alice', 1, ` + fmt.Sprint(runID) + `, 1, 'maybe', 100, 110, 10, 8, 'd-1')`,
		"is_buy outside the boolean domain": `INSERT INTO ge_offers (user_id, uuid, item_id, item_name, is_buy, price,
			qty_filled, qty_total, state, imported_at_ms)
			VALUES ('alice', 'offer-bad', 554, 'Fire rune', 2, 100, 0, 10, 'BUYING', 1)`,
		"observation kind outside the enum": `INSERT INTO ge_offer_observations (user_id, event_id, offer_uuid, offer_seq,
			observed_at_ms, qty_filled, state, kind, imported_at_ms)
			VALUES ('alice', 'ev-bad', 'offer-a', 0, 1, 0, 'BUYING', 'guessed', 1)`,
		"negative observation sequence": `INSERT INTO ge_offer_observations (user_id, event_id, offer_uuid, offer_seq,
			observed_at_ms, qty_filled, state, kind, imported_at_ms)
			VALUES ('alice', 'ev-bad2', 'offer-a', -1, 1, 0, 'BUYING', 'posted', 1)`,
		"override outside the enum": `INSERT INTO flip_overrides (user_id, uuid, override, updated_at_ms)
			VALUES ('alice', 'offer-a', 'maybe_flip', 1)`,
		"empty decision id": `INSERT INTO decisions (user_id, decided_at_ms, run_id, item_id, action, buy, sell, qty, net_unit, decision_id)
			VALUES ('alice', 1, ` + fmt.Sprint(runID) + `, 1, 'accept', 100, 110, 10, 8, '')`,
	}
	for name, statement := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := j.db.Exec(statement); err == nil {
				t.Fatal("expected the value to be refused by a CHECK constraint")
			} else if !strings.Contains(strings.ToUpper(err.Error()), "CHECK") {
				t.Errorf("expected a CHECK constraint error, got: %v", err)
			}
		})
	}
}

// TestEveryPersonalTableRequiresAnOwner pins that no personal row can exist
// without a user_id, whatever route it came in by.
func TestEveryPersonalTableRequiresAnOwner(t *testing.T) {
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	runID := mustRecordRun(t, alice, mkRun(1_000))
	seedOffer(t, j, "alice", "offer-a")

	cases := map[string]string{
		"runs": `INSERT INTO runs (user_id, created_at_ms, source, git_sha, semantics, config_json)
			VALUES (NULL, 1, 'cli', 'sha', 1, '{}')`,
		"suggestions": `INSERT INTO suggestions (user_id, run_id, item_id, name, buy_price, sell_price, qty,
			net_unit, e_profit, p_buy, p_sell, q, horizon_hours)
			VALUES (NULL, ` + fmt.Sprint(runID) + `, 1, 'X', 100, 110, 10, 8, 80, 0.9, 0.9, 0.1, 4)`,
		"decisions": `INSERT INTO decisions (user_id, decided_at_ms, run_id, item_id, action, buy, sell, qty, net_unit, decision_id)
			VALUES (NULL, 1, ` + fmt.Sprint(runID) + `, 1, 'accept', 100, 110, 10, 8, 'd-1')`,
		"ge_offers": `INSERT INTO ge_offers (user_id, uuid, item_id, item_name, is_buy, price,
			qty_filled, qty_total, state, imported_at_ms)
			VALUES (NULL, 'offer-x', 554, 'Fire rune', 1, 100, 0, 10, 'BUYING', 1)`,
		"ge_offer_observations": `INSERT INTO ge_offer_observations (user_id, event_id, offer_uuid, offer_seq,
			observed_at_ms, qty_filled, state, kind, imported_at_ms)
			VALUES (NULL, 'ev-x', 'offer-a', 0, 1, 0, 'BUYING', 'posted', 1)`,
		"flip_overrides": `INSERT INTO flip_overrides (user_id, uuid, override, updated_at_ms)
			VALUES (NULL, 'offer-a', 'not_flip', 1)`,
		"notified_fills": `INSERT INTO notified_fills (user_id, uuid, notified_at_ms) VALUES (NULL, 'offer-a', 1)`,
		"plugin_devices": `INSERT INTO plugin_devices (device_id, user_id, name, created_at_ms) VALUES ('d-x', NULL, 'RuneLite', 1)`,
	}
	for table, statement := range cases {
		t.Run(table, func(t *testing.T) {
			if _, err := j.db.Exec(statement); err == nil {
				t.Fatal("expected an ownerless row to be refused")
			} else if !strings.Contains(strings.ToUpper(err.Error()), "NOT NULL") {
				t.Errorf("expected a NOT NULL constraint error, got: %v", err)
			}
		})
	}
}

// TestForeignKeysEnforcedAcrossPooledConnections pins that PRAGMA
// foreign_keys is on for EVERY physical connection the pool opens, not just
// the first: it is per-connection in SQLite, and under the owned schema it
// is what separates two Accounts.
func TestForeignKeysEnforcedAcrossPooledConnections(t *testing.T) {
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")

	tx, err := j.db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := tx.Exec("SELECT 1"); err != nil {
		t.Fatalf("exec on tx: %v", err)
	}
	defer tx.Rollback()

	if _, err := j.db.Exec(
		`INSERT INTO suggestions (user_id, run_id, item_id, name, buy_price, sell_price, qty,
		                          net_unit, e_profit, p_buy, p_sell, q, horizon_hours)
		 VALUES ('alice', 999999, 1, 'Orphan', 100, 110, 10, 8, 80, 0.9, 0.9, 0.1, 4)`,
	); err == nil {
		t.Fatal("expected an orphan suggestion insert on a second pooled connection to be rejected")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "FOREIGN KEY") {
		t.Errorf("expected a foreign key error, got: %v", err)
	}
}

func TestOwnerMigrationTargetBlockersUseTypedCategory(t *testing.T) {
	p := &OwnerMigrationPreflight{Blockers: []OwnerMigrationBlocker{{
		Table: "runs", Key: "1", Reason: "human-facing text mentions target but is informational",
	}}}
	if hasTargetConstraintBlocker(p) {
		t.Fatal("human-facing blocker text classified a target-schema failure")
	}
	addTargetBlocker(p, "runs", "1", "wording without the category name")
	if !hasTargetConstraintBlocker(p) {
		t.Fatal("typed target-schema blocker was not classified")
	}
}

func TestOwnerMigrationDDLNormalizationPreservesLiteralSemantics(t *testing.T) {
	want := `CREATE TABLE IF NOT EXISTS "decisions" (
		action TEXT CHECK (action IN ('accept', 'skip'))
	)`
	equivalentFormatting := "create table decisions(action text check(action in('accept','skip')))"
	if normalizeMigrationDDL(want) != normalizeMigrationDDL(equivalentFormatting) {
		t.Fatal("formatting and identifier quotes changed the normalized schema")
	}
	for _, different := range []string{
		"create table decisions(action text check(action in('ACCEPT','SKIP')))",
		"create table decisions(action text check(action in('accept ','skip')))",
		"create table decisions(action text check(action in('[accept]','skip')))",
		`create table decisions(action text "if" "not" "exists" check(action in('accept','skip')))`,
	} {
		if normalizeMigrationDDL(want) == normalizeMigrationDDL(different) {
			t.Errorf("different literal semantics normalized as equal: %s", different)
		}
	}
}

func TestOwnerMigrationDDLNormalizationMatchesSQLiteASCIIIdentifierFolding(t *testing.T) {
	if normalizeMigrationDDL(`CREATE TABLE sample (kind TEXT)`) !=
		normalizeMigrationDDL(`CREATE TABLE SAMPLE (KIND TEXT)`) {
		t.Fatal("ASCII identifier case changed the normalized schema")
	}
	if normalizeMigrationDDL(`CREATE TABLE sample (kind TEXT)`) ==
		normalizeMigrationDDL(`CREATE TABLE sample (Kind TEXT)`) {
		t.Fatal("Unicode-distinct SQLite identifiers normalized as equal")
	}
}

func TestOwnerMigrationSchemaDefinitionsIncludeParsedColumnMetadata(t *testing.T) {
	open := func(t *testing.T, ddl string) *sql.DB {
		t.Helper()
		db, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		db.SetMaxOpenConns(1)
		if _, err := db.Exec(ddl); err != nil {
			t.Fatalf("create metadata fixture: %v", err)
		}
		return db
	}
	wantDB := open(t, `CREATE TABLE sample (x TEXT NOT NULL)`)
	differentDB := open(t, `CREATE TABLE sample (x TEXT "not" NULL)`)
	if normalizeMigrationDDL(`CREATE TABLE sample (x TEXT NOT NULL)`) !=
		normalizeMigrationDDL(`CREATE TABLE sample (x TEXT "not" NULL)`) {
		t.Fatal("fixture no longer exercises the quoted-token DDL ambiguity")
	}
	want, err := migrationSchemaDefinitions(t.Context(), wantDB)
	if err != nil {
		t.Fatal(err)
	}
	different, err := migrationSchemaDefinitions(t.Context(), differentDB)
	if err != nil {
		t.Fatal(err)
	}
	if want["table:sample"] == different["table:sample"] {
		t.Fatal("parsed column metadata accepted different type/nullability")
	}
}

func TestOwnerMigrationSchemaDefinitionsPreserveUnicodeDistinctColumnNames(t *testing.T) {
	open := func(t *testing.T, ddl string) *sql.DB {
		t.Helper()
		db, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		db.SetMaxOpenConns(1)
		if _, err := db.Exec(ddl); err != nil {
			t.Fatalf("create metadata fixture: %v", err)
		}
		return db
	}
	want, err := migrationSchemaDefinitions(t.Context(), open(t, `CREATE TABLE sample (kind TEXT)`))
	if err != nil {
		t.Fatal(err)
	}
	different, err := migrationSchemaDefinitions(t.Context(), open(t, `CREATE TABLE sample (Kind TEXT)`))
	if err != nil {
		t.Fatal(err)
	}
	if want["table:sample"] == different["table:sample"] {
		t.Fatal("table_xinfo normalized Unicode-distinct SQLite column names as equal")
	}
}

func TestOwnerMigrationSchemaDefinitionsMatchSQLiteASCIIObjectFolding(t *testing.T) {
	open := func(t *testing.T, ddl string) *sql.DB {
		t.Helper()
		db, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		db.SetMaxOpenConns(1)
		if _, err := db.Exec(ddl); err != nil {
			t.Fatalf("create metadata fixture: %v", err)
		}
		return db
	}
	want, err := migrationSchemaDefinitions(t.Context(), open(t, `CREATE TABLE sample (kind TEXT)`))
	if err != nil {
		t.Fatal(err)
	}
	got, err := migrationSchemaDefinitions(t.Context(), open(t, `CREATE TABLE SAMPLE (KIND TEXT)`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("ASCII-cased SQLite schema definitions differ:\nwant=%#v\ngot=%#v", want, got)
	}
}

func TestOwnerMigrationDiagnosticReferencesDoNotRenderUnrestrictedText(t *testing.T) {
	const hostile = "PRIVATE\n\x1b[31moperator@example.com"
	for name, got := range map[string]string{
		"record key":  safeDiagnosticText(hostile),
		"Decision ID": safeDecisionIDReference(hostile),
	} {
		if strings.Contains(got, "PRIVATE") || strings.ContainsAny(got, "\n\x1b") {
			t.Errorf("%s rendered unrestricted text: %q", name, got)
		}
		if !strings.HasPrefix(got, "sha256:") {
			t.Errorf("%s = %q, want a stable digest reference", name, got)
		}
	}
	if got := safeDiagnosticText("offer-123_ok"); got != "offer-123_ok" {
		t.Errorf("safe record key = %q", got)
	}
	const id = "AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA"
	if got := safeDecisionIDReference(id); got != id {
		t.Errorf("valid Decision UUID reference = %q", got)
	}
}

func TestOwnerMigrationStoragePlanAccountsForTargetAndEveryMapping(t *testing.T) {
	p := &OwnerMigrationPreflight{
		SourceBytes:      100,
		TargetBytes:      400,
		RunMappings:      make([]OwnerMigrationRunMapping, 2),
		DecisionMappings: make([]OwnerMigrationDecisionMapping, 3),
	}
	planOwnerMigrationStorageRequirements(p)
	wantReport := ownerMigrationSpaceMarginBytes + 5*ownerMigrationReportMappingUpperBound
	if p.ReportRequiredBytes != wantReport {
		t.Errorf("report allowance = %d, want %d", p.ReportRequiredBytes, wantReport)
	}
	if want := p.SourceBytes + wantReport; p.BackupRequiredBytes != want {
		t.Errorf("backup requirement = %d, want %d", p.BackupRequiredBytes, want)
	}
	if want := ownerMigrationSpaceMarginBytes + p.SourceBytes + 2*p.TargetBytes; p.SourceWorkBytes != want {
		t.Errorf("source work = %d, want %d", p.SourceWorkBytes, want)
	}
	if p.RequiredFreeBytes != p.BackupRequiredBytes+p.SourceWorkBytes {
		t.Errorf("combined requirement = %d, components total %d", p.RequiredFreeBytes, p.BackupRequiredBytes+p.SourceWorkBytes)
	}
}

// -- opening: fresh, proof-of-concept, too new -------------------------------

// v6Schema is the proof-of-concept personal schema exactly as version 6 left
// it: every column its ALTER TABLE migrations ever added, in the shape a
// real operator's journal is in today. It is a fixture for the REFUSAL path
// only -- this code no longer reads it, and the converter that does lives
// with the migration tooling.
const v6Schema = `
CREATE TABLE runs (
    run_id      INTEGER PRIMARY KEY,
    git_sha     TEXT NOT NULL,
    semantics   INTEGER NOT NULL,
    config_json TEXT NOT NULL
);
CREATE TABLE suggestions (
    run_id        INTEGER NOT NULL REFERENCES runs(run_id),
    item_id       INTEGER NOT NULL,
    name          TEXT NOT NULL,
    buy_price     INTEGER NOT NULL,
    sell_price    INTEGER NOT NULL,
    qty           INTEGER NOT NULL,
    net_unit      REAL NOT NULL,
    e_profit      REAL NOT NULL,
    p_buy         REAL NOT NULL,
    p_sell        REAL NOT NULL,
    p_buy_lcb     REAL,
    p_sell_lcb    REAL,
    ess_buy       REAL,
    ess_sell      REAL,
    q             REAL NOT NULL,
    horizon_hours REAL NOT NULL,
    sell_window_hours REAL,
    expected_hold_h   REAL,
    expected_buy_wait_h REAL,
    PRIMARY KEY (run_id, item_id)
) WITHOUT ROWID;
CREATE TABLE decisions (
    decided_at  INTEGER NOT NULL,
    run_id      INTEGER NOT NULL REFERENCES runs(run_id),
    item_id     INTEGER NOT NULL,
    action      TEXT NOT NULL CHECK (action IN ('accept', 'skip')),
    buy         INTEGER NOT NULL,
    sell        INTEGER NOT NULL,
    qty         INTEGER NOT NULL,
    net_unit    REAL NOT NULL,
    offer_uuid  TEXT,
    decision_id TEXT
);
CREATE TABLE ge_offers (
    uuid              TEXT PRIMARY KEY,
    item_id           INTEGER NOT NULL,
    item_name         TEXT NOT NULL,
    is_buy            INTEGER NOT NULL,
    price             INTEGER NOT NULL,
    qty_filled        INTEGER NOT NULL,
    qty_total         INTEGER NOT NULL,
    slot              INTEGER,
    state             TEXT NOT NULL,
    completed_at_ms   INTEGER,
    posted_at_ms      INTEGER,
    imported_at       INTEGER NOT NULL,
    spent             INTEGER
) WITHOUT ROWID;
CREATE TABLE flip_overrides (
    uuid        TEXT PRIMARY KEY,
    override    TEXT NOT NULL CHECK (override IN ('not_flip', 'force_flip')),
    updated_at  INTEGER NOT NULL
) WITHOUT ROWID;
CREATE TABLE notified_fills (
    uuid          TEXT PRIMARY KEY,
    notified_at   INTEGER NOT NULL
) WITHOUT ROWID;
CREATE TABLE ge_offer_observations (
    event_id       TEXT PRIMARY KEY,
    offer_uuid     TEXT NOT NULL REFERENCES ge_offers(uuid),
    offer_seq      INTEGER NOT NULL CHECK (offer_seq >= 0),
    observed_at_ms INTEGER NOT NULL CHECK (observed_at_ms >= 0),
    qty_filled     INTEGER NOT NULL CHECK (qty_filled >= 0),
    spent          INTEGER,
    state          TEXT NOT NULL,
    kind           TEXT NOT NULL CHECK (kind IN ('posted', 'fill_change', 'snapshot', 'terminal')),
    imported_at    INTEGER NOT NULL,
    UNIQUE (offer_uuid, offer_seq)
) WITHOUT ROWID;
CREATE INDEX ge_offer_observations_offer_time
    ON ge_offer_observations (offer_uuid, observed_at_ms, offer_seq);`

// seedProofOfConceptJournal builds a journal in the given proof-of-concept
// version's shape, with real rows in every personal table, and returns its
// path.
func seedProofOfConceptJournal(t *testing.T, version int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "journal.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open for seeding: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec("PRAGMA foreign_keys = ON"); err != nil {
		t.Fatalf("enable foreign keys: %v", err)
	}
	if _, err := db.Exec(v6Schema); err != nil {
		t.Fatalf("apply v6 schema: %v", err)
	}
	if version >= 7 {
		if _, err := db.Exec(identitySchema); err != nil {
			t.Fatalf("apply identity schema: %v", err)
		}
		if _, err := db.Exec(
			`INSERT INTO users (user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
			 VALUES ('legacy-owner', 'op@example.com', 'op@example.com', 'Operator', 'pending', 'admin', 1, 1)`,
		); err != nil {
			t.Fatalf("seed legacy user: %v", err)
		}
	}
	statements := []string{
		`INSERT INTO runs (run_id, git_sha, semantics, config_json) VALUES (1700000000, 'old-sha', 6, '{"gold":1000}')`,
		`INSERT INTO suggestions (run_id, item_id, name, buy_price, sell_price, qty, net_unit, e_profit,
			p_buy, p_sell, q, horizon_hours) VALUES (1700000000, 554, 'Fire rune', 4, 5, 1000, 0.5, 500, 0.9, 0.8, 0.2, 4)`,
		`INSERT INTO decisions (decided_at, run_id, item_id, action, buy, sell, qty, net_unit)
			VALUES (1700000000000, 1700000000, 554, 'accept', 4, 5, 1000, 0.5)`,
		`INSERT INTO ge_offers (uuid, item_id, item_name, is_buy, price, qty_filled, qty_total, state, imported_at)
			VALUES ('legacy-offer', 554, 'Fire rune', 1, 4, 500, 1000, 'BUYING', 1700000000)`,
		`INSERT INTO ge_offer_observations (event_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, state, kind, imported_at)
			VALUES ('legacy-event', 'legacy-offer', 0, 1700000000000, 500, 'BUYING', 'snapshot', 1700000000)`,
		`INSERT INTO flip_overrides (uuid, override, updated_at) VALUES ('legacy-offer', 'not_flip', 1700000000)`,
		`INSERT INTO notified_fills (uuid, notified_at) VALUES ('legacy-offer', 1700000000)`,
		fmt.Sprintf("PRAGMA user_version = %d", version),
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed proof-of-concept journal (%s): %v", statement, err)
		}
	}
	return path
}

// snapshotJournalFile records everything a refusal must leave untouched: the
// stored version, every schema object, and every row, in SQLite's own
// quote() representation so NULL/integer/real/text identity survives the
// comparison.
func snapshotJournalFile(t *testing.T, path string) string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open for snapshot: %v", err)
	}
	defer db.Close()

	snapshot := map[string]any{}
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	snapshot["user_version"] = version
	var mode string
	if err := db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil {
		t.Fatalf("read journal_mode: %v", err)
	}
	snapshot["journal_mode"] = mode

	objectRows, err := db.Query(`SELECT type, name, COALESCE(sql, '') FROM sqlite_master ORDER BY type, name`)
	if err != nil {
		t.Fatalf("read sqlite_master: %v", err)
	}
	var objects []string
	var tables []string
	for objectRows.Next() {
		var objectType, name, ddl string
		if err := objectRows.Scan(&objectType, &name, &ddl); err != nil {
			objectRows.Close()
			t.Fatalf("scan sqlite_master: %v", err)
		}
		objects = append(objects, objectType+" "+name+" "+ddl)
		if objectType == "table" && !strings.HasPrefix(name, "sqlite_") {
			tables = append(tables, name)
		}
	}
	objectRows.Close()
	snapshot["objects"] = objects

	rowsByTable := map[string][]string{}
	for _, table := range tables {
		columns := tableColumns(t, db, table)
		quoted := make([]string, len(columns))
		for i, c := range columns {
			quoted[i] = `quote("` + strings.ReplaceAll(c.name, `"`, `""`) + `")`
		}
		rows, err := db.Query(`SELECT ` + strings.Join(quoted, ", ") + ` FROM "` + table + `"`)
		if err != nil {
			t.Fatalf("snapshot %s: %v", table, err)
		}
		for rows.Next() {
			values := make([]string, len(columns))
			dest := make([]any, len(columns))
			for i := range values {
				dest[i] = &values[i]
			}
			if err := rows.Scan(dest...); err != nil {
				rows.Close()
				t.Fatalf("scan %s snapshot: %v", table, err)
			}
			rowsByTable[table] = append(rowsByTable[table], strings.Join(values, "|"))
		}
		rows.Close()
		sort.Strings(rowsByTable[table])
	}
	snapshot["rows"] = rowsByTable

	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("encode snapshot: %v", err)
	}
	return string(encoded)
}

// TestOpenRefusesTheProofOfConceptSchemaWithoutMutating is the heart of the
// ownership cutover: a journal whose personal rows have no owner is not
// silently upgraded, not partially owned, and not touched at all. The
// operator is told exactly which command converts it.
func TestOpenRefusesTheProofOfConceptSchemaWithoutMutating(t *testing.T) {
	for _, version := range []int{6, 7} {
		t.Run(fmt.Sprintf("version %d", version), func(t *testing.T) {
			path := seedProofOfConceptJournal(t, version)
			before := snapshotJournalFile(t, path)

			j, err := Open(path)
			if err == nil {
				j.Close()
				t.Fatal("expected Open to refuse a proof-of-concept journal")
			}
			var ownerErr *OwnerMigrationRequiredError
			if !errors.As(err, &ownerErr) {
				t.Fatalf("expected an *OwnerMigrationRequiredError, got %T: %v", err, err)
			}
			if ownerErr.StoredVersion != version {
				t.Errorf("StoredVersion = %d, want %d", ownerErr.StoredVersion, version)
			}
			if !strings.Contains(err.Error(), "accounts migrate-owner") {
				t.Errorf("expected the refusal to name the conversion command, got: %v", err)
			}
			if !strings.Contains(err.Error(), "--backup") {
				t.Errorf("expected the refusal to mention the required backup, got: %v", err)
			}

			if after := snapshotJournalFile(t, path); after != before {
				t.Errorf("a refused Open changed the journal.\nbefore: %s\nafter:  %s", before, after)
			}
		})
	}
}

// seedOwnedV8Journal builds a database in the v8 owned shape (identitySchema
// + ownedSchema, stamped user_version=8, no browser_sessions) with one real
// account and one owned run -- what a real operator's journal looked like
// after the issue #27 cutover, before issue #29's v9 sessionSchema existed.
// It deliberately does NOT go through Open/migrate, the same way
// seedProofOfConceptJournal doesn't: this is the fixture Open's own upgrade
// path is tested against, so it must be built independently of that path.
func seedOwnedV8Journal(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "journal.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open for seeding: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec("PRAGMA foreign_keys = ON"); err != nil {
		t.Fatalf("enable foreign keys: %v", err)
	}
	if _, err := db.Exec(identitySchema); err != nil {
		t.Fatalf("apply identity schema: %v", err)
	}
	if _, err := db.Exec(ownedSchema); err != nil {
		t.Fatalf("apply owned schema: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO users (user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
		 VALUES ('owned-owner', 'op@example.com', 'op@example.com', 'Operator', 'active', 'user', 1, 1)`,
	); err != nil {
		t.Fatalf("seed v8 user: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO runs (run_id, user_id, created_at_ms, source, git_sha, semantics, config_json)
		 VALUES (1, 'owned-owner', 1700000000000, 'cli', 'old-sha', 6, '{}')`,
	); err != nil {
		t.Fatalf("seed v8 run: %v", err)
	}
	if _, err := db.Exec("PRAGMA user_version = 8"); err != nil {
		t.Fatalf("stamp v8: %v", err)
	}
	return path
}

// TestOpenTreatsAnOlderOwnedSchemaAsAnOrdinaryUpgrade is the regression this
// package's version-bump history found the hard way: a v8 journal (the
// owned schema issue #27 shipped) reuses the SAME seven table names the
// v1..v6 proof-of-concept schema used (see hasLegacyPersonalSchema's doc
// comment), so a naive "stored < SchemaVersion -> check for legacy names"
// gate would misreport a real, already-converted operator journal as
// needing `accounts migrate-owner` all over again the moment SchemaVersion
// advances past its first owned value. Open must instead apply v9's purely
// additive sessionSchema and move on, preserving every existing row.
func TestOpenTreatsAnOlderOwnedSchemaAsAnOrdinaryUpgrade(t *testing.T) {
	path := seedOwnedV8Journal(t)

	j, err := Open(path)
	if err != nil {
		t.Fatalf("Open on a v8 owned journal returned an error, want an ordinary upgrade: %v", err)
	}
	defer j.Close()

	var stored int
	if err := j.db.QueryRow("PRAGMA user_version").Scan(&stored); err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	if stored != SchemaVersion {
		t.Errorf("user_version = %d, want %d", stored, SchemaVersion)
	}

	for _, table := range []string{
		"browser_sessions", "account_actions", "device_authorizations",
		"plugin_sessions", "plugin_refresh_tokens", "plugin_access_tokens",
	} {
		var count int
		if err := j.db.QueryRow(
			`SELECT count(*) FROM sqlite_master WHERE type='table' AND name = ?`, table,
		).Scan(&count); err != nil {
			t.Fatalf("check for %s: %v", table, err)
		}
		if count != 1 {
			t.Errorf("%s was not created by the ordinary owned-schema upgrade", table)
		}
	}

	var email string
	if err := j.db.QueryRow(`SELECT email FROM users WHERE user_id = 'owned-owner'`).Scan(&email); err != nil {
		t.Fatalf("read pre-existing v8 user: %v", err)
	}
	if email != "op@example.com" {
		t.Errorf("email = %q, want the pre-existing v8 account preserved", email)
	}
	var runCount int
	if err := j.db.QueryRow(`SELECT count(*) FROM runs WHERE user_id = 'owned-owner'`).Scan(&runCount); err != nil {
		t.Fatalf("count runs: %v", err)
	}
	if runCount != 1 {
		t.Errorf("runs for owned-owner = %d, want 1 (pre-existing row preserved)", runCount)
	}
}

// TestOpenAcceptsAnEmptyFileFromAnUnstampedJournal covers the ordinary
// fresh-install case that must NOT be mistaken for a legacy journal: an
// empty file (created by Open itself, or by a wrapper that touched the path
// first) has no personal tables to own.
func TestOpenAcceptsAnEmptyFileFromAnUnstampedJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("touch journal: %v", err)
	}
	j, err := Open(path)
	if err != nil {
		t.Fatalf("Open on an empty file: %v", err)
	}
	defer j.Close()
	var stored int
	if err := j.db.QueryRow("PRAGMA user_version").Scan(&stored); err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	if stored != SchemaVersion {
		t.Errorf("user_version = %d, want %d", stored, SchemaVersion)
	}
}

// TestSchemaVersionTooNewFails pins the downgrade guard: an old binary
// opening a journal.db stamped with a HIGHER user_version than it
// understands must fail loudly with *SchemaVersionError, never silently
// read a partial/mismatched view.
func TestSchemaVersionTooNewFails(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "journal.db")

	j, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := j.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open for stamping: %v", err)
	}
	if _, err := db.Exec("PRAGMA user_version = 999"); err != nil {
		t.Fatalf("stamp user_version=999: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close stamping connection: %v", err)
	}

	_, err = Open(dbPath)
	if err == nil {
		t.Fatalf("expected Open to fail when user_version(999) > SchemaVersion(%d)", SchemaVersion)
	}
	var schemaErr *SchemaVersionError
	if !errors.As(err, &schemaErr) {
		t.Fatalf("expected a *SchemaVersionError, got %T: %v", err, err)
	}
	if schemaErr.StoredVersion != 999 {
		t.Errorf("expected StoredVersion=999, got %d", schemaErr.StoredVersion)
	}
	if !strings.Contains(err.Error(), "999") {
		t.Errorf("expected the error message to mention 999, got: %v", err)
	}
}

// TestConcurrentOpenOnAFreshJournalAllSucceed covers what
// migrateWaitingOutContention exists for: the DSN's _busy_timeout does not
// cover its own `PRAGMA journal_mode=WAL`, so several openers racing to
// CREATE this file used to get a raw SQLITE_BUSY from the very first physical
// connection. Every opener must instead end up with a usable, fully migrated
// journal.
func TestConcurrentOpenOnAFreshJournalAllSucceed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")

	const openers = 8
	var start sync.WaitGroup
	start.Add(1)
	var done sync.WaitGroup
	errs := make([]error, openers)
	versions := make([]int, openers)
	for i := range openers {
		done.Add(1)
		go func() {
			defer done.Done()
			start.Wait()
			j, err := Open(path)
			if err != nil {
				errs[i] = err
				return
			}
			defer j.Close()
			errs[i] = j.db.QueryRow("PRAGMA user_version").Scan(&versions[i])
		}()
	}
	start.Done()
	done.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("opener %d: %v", i, err)
			continue
		}
		if versions[i] != SchemaVersion {
			t.Errorf("opener %d saw user_version %d, want %d", i, versions[i], SchemaVersion)
		}
	}
}

// TestBusyErrorClassifiesOnlyLockCodes pins the numeric classification
// migrateWaitingOutContention retries on. Reading the driver's result code
// rather than its message text is the point: a schema-version refusal, an
// owner-migration refusal, or a constraint failure must never be mistaken
// for contention and retried.
func TestBusyErrorClassifiesOnlyLockCodes(t *testing.T) {
	cases := map[string]struct {
		err  error
		want bool
	}{
		"SQLITE_BUSY":                  {codedError{code: 5}, true},
		"SQLITE_LOCKED":                {codedError{code: 6}, true},
		"SQLITE_BUSY_SNAPSHOT":         {codedError{code: 5 | 2<<8}, true},
		"SQLITE_CONSTRAINT":            {codedError{code: 19}, false},
		"SQLITE_ERROR":                 {codedError{code: 1}, false},
		"wrapped SQLITE_BUSY":          {fmt.Errorf("journal: apply schema: %w", codedError{code: 5}), true},
		"uncoded error":                {errors.New("database is locked"), false},
		"schema version refusal":       {&SchemaVersionError{StoredVersion: SchemaVersion + 1}, false},
		"owner migration refusal":      {&OwnerMigrationRequiredError{StoredVersion: SchemaVersion - 1}, false},
		"doubly wrapped SQLITE_LOCKED": {fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", codedError{code: 6})), true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := busyError(tc.err); got != tc.want {
				t.Errorf("busyError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// codedError mimics the driver's error shape (an Error() plus a numeric
// Code()) without importing modernc.org/sqlite, matching how busyError
// itself refuses to depend on the concrete driver type.
type codedError struct{ code int }

func (e codedError) Error() string { return fmt.Sprintf("sqlite error %d", e.code) }
func (e codedError) Code() int     { return e.code }

// TestOpenCreatesAPrivateJournalAndLeavesAnExistingModeAlone covers both
// halves of journalFileMode's rule. journal.db holds
// password_credentials.password_hash and, since the owned schema, several
// Accounts' trading records, so a file this package brings into existence
// must not be world-readable -- but an operator's existing journal.db is
// theirs, and silently re-permissioning it is not Open's call.
func TestOpenCreatesAPrivateJournalAndLeavesAnExistingModeAlone(t *testing.T) {
	t.Run("a created journal is private", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "journal.db")
		j, err := Open(path)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		defer j.Close()

		// The -wal and -shm files carry the credential's bytes too: SQLite
		// derives their mode from the main database file, and this asserts
		// that it actually did.
		for _, suffix := range []string{"", "-wal", "-shm"} {
			info, err := os.Stat(path + suffix)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				t.Fatalf("stat %s: %v", path+suffix, err)
			}
			if got := info.Mode().Perm(); got != journalFileMode {
				t.Errorf("%s mode = %04o, want %04o", path+suffix, got, journalFileMode)
			}
		}
	})

	t.Run("an existing journal keeps its own mode", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "journal.db")
		first, err := Open(path)
		if err != nil {
			t.Fatalf("first Open: %v", err)
		}
		first.Close()
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatalf("chmod: %v", err)
		}

		second, err := Open(path)
		if err != nil {
			t.Fatalf("second Open: %v", err)
		}
		defer second.Close()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat: %v", err)
		}
		if got := info.Mode().Perm(); got != 0o644 {
			t.Errorf("mode = %04o, want the operator's own 0644 untouched", got)
		}
	})
}
