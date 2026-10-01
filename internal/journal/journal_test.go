package journal

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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
			                                    qty_filled, state, kind, received_at_ms)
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
		"offer paired as another account's duplicate": {
			`INSERT INTO ge_offers (user_id, uuid, item_id, item_name, is_buy, price,
			                        qty_filled, qty_total, state, imported_at_ms, pairing, duplicate_of)
			 VALUES ('bob', 'offer-d', 554, 'Fire rune', 1, 100, 0, 10, 'BUYING', 1, 'paired', 'offer-a')`,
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
			                                    qty_filled, state, kind, received_at_ms)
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

// TestSameEventAndSequenceMayBeReusedAcrossAccountsWithDevices extends the
// identifier-reuse guarantee to issue #119's device-scoped observation
// uniqueness: two Accounts, each with their OWN Linked device (device_id
// itself is a global identity -- plugin_devices' primary key -- so unlike an
// offer uuid or event id it is never reused across Accounts), each reporting
// the same event_id and offer_seq 0 against their own "shared-uuid" offer
// through their own device must not collide. The partial
// observations_user_device_offer_seq index is scoped by user_id first.
func TestSameEventAndSequenceMayBeReusedAcrossAccountsWithDevices(t *testing.T) {
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	newTestAccount(t, j, "bob")

	seedOffer(t, j, "alice", "shared-uuid")
	seedOffer(t, j, "bob", "shared-uuid")
	seedDevice(t, j, "alice", "alice-device")
	seedDevice(t, j, "bob", "bob-device")

	for owner, deviceID := range map[string]string{"alice": "alice-device", "bob": "bob-device"} {
		if _, err := j.db.Exec(
			`INSERT INTO ge_offer_observations (user_id, event_id, device_id, offer_uuid, offer_seq,
			                                    observed_at_ms, qty_filled, state, kind, received_at_ms)
			 VALUES (?, 'shared-event', ?, 'shared-uuid', 0, 1, 0, 'BUYING', 'posted', 1)`,
			owner, deviceID,
		); err != nil {
			t.Fatalf("insert device-scoped observation for %s: %v", owner, err)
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
			                                    qty_filled, state, kind, received_at_ms)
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
		{"origin", "TEXT", 1, 0},
		{"departed", "INTEGER", 1, 0},
		{"pairing", "TEXT", 1, 0},
		{"duplicate_of", "TEXT", 0, 0},
	},
	"ge_offer_observations": {
		{"user_id", "TEXT", 1, 1},
		{"event_id", "TEXT", 1, 2},
		{"device_id", "TEXT", 0, 0},
		{"offer_uuid", "TEXT", 1, 0},
		{"offer_seq", "INTEGER", 1, 0},
		{"observed_at_ms", "INTEGER", 1, 0},
		{"qty_filled", "INTEGER", 0, 0},
		{"spent", "INTEGER", 0, 0},
		{"state", "TEXT", 1, 0},
		{"kind", "TEXT", 1, 0},
		{"unresolved_reason", "TEXT", 0, 0},
		{"submitted_parent", "TEXT", 0, 0},
		{"received_at_ms", "INTEGER", 1, 0},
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
	"plugin_access_tokens": {
		{"token_hash", "TEXT", 1, 1},
		{"user_id", "TEXT", 1, 0},
		{"session_id", "TEXT", 1, 0},
		{"created_at_ms", "INTEGER", 1, 0},
		{"expires_at_ms", "INTEGER", 1, 0},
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
		{"ge_offers", "user_id", "user_id", "NO ACTION"},
		{"ge_offers", "duplicate_of", "uuid", "NO ACTION"},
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
	"plugin_sessions": {
		{"plugin_devices", "user_id", "user_id", "NO ACTION"},
		{"plugin_devices", "device_id", "device_id", "NO ACTION"},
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
	"runs_user_time":                        {"user_id", "created_at_ms", "run_id"},
	"runs_user_request":                     {"user_id", "request_key"},
	"decisions_user_decision":               {"user_id", "decision_id"},
	"decisions_user_run":                    {"user_id", "run_id"},
	"offers_user_item":                      {"user_id", "item_id", "completed_at_ms"},
	"observations_user_offer_time":          {"user_id", "offer_uuid", "observed_at_ms", "offer_seq"},
	"observations_user_device_offer_seq":    {"user_id", "device_id", "offer_uuid", "offer_seq"},
	"observations_user_offer_seq_no_device": {"user_id", "offer_uuid", "offer_seq"},
	"plugin_sessions_user_device":           {"user_id", "device_id"},
	"plugin_access_tokens_expiry":           {"expires_at_ms"},
	"plugin_authorizations_expiry":          {"request_expires_at_ms"},
	"plugin_authorizations_user_status":     {"user_id", "status"},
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
			observed_at_ms, qty_filled, state, kind, received_at_ms)
			VALUES ('alice', 'ev-bad', 'offer-a', 0, 1, 0, 'BUYING', 'guessed', 1)`,
		"negative observation sequence": `INSERT INTO ge_offer_observations (user_id, event_id, offer_uuid, offer_seq,
			observed_at_ms, qty_filled, state, kind, received_at_ms)
			VALUES ('alice', 'ev-bad2', 'offer-a', -1, 1, 0, 'BUYING', 'posted', 1)`,
		"override outside the enum": `INSERT INTO flip_overrides (user_id, uuid, override, updated_at_ms)
			VALUES ('alice', 'offer-a', 'maybe_flip', 1)`,
		"empty decision id": `INSERT INTO decisions (user_id, decided_at_ms, run_id, item_id, action, buy, sell, qty, net_unit, decision_id)
			VALUES ('alice', 1, ` + fmt.Sprint(runID) + `, 1, 'accept', 100, 110, 10, 8, '')`,
		"offer origin outside the enum": `INSERT INTO ge_offers (user_id, uuid, item_id, item_name, is_buy, price,
			qty_filled, qty_total, state, imported_at_ms, origin)
			VALUES ('alice', 'offer-bad-origin', 554, 'Fire rune', 1, 100, 0, 10, 'BUYING', 1, 'guessed')`,
		"offer departed outside the boolean domain": `INSERT INTO ge_offers (user_id, uuid, item_id, item_name, is_buy, price,
			qty_filled, qty_total, state, imported_at_ms, departed)
			VALUES ('alice', 'offer-bad-departed', 554, 'Fire rune', 1, 100, 0, 10, 'BUYING', 1, 2)`,
		"offer pairing outside the enum": `INSERT INTO ge_offers (user_id, uuid, item_id, item_name, is_buy, price,
			qty_filled, qty_total, state, imported_at_ms, pairing)
			VALUES ('alice', 'offer-bad-pairing', 554, 'Fire rune', 1, 100, 0, 10, 'BUYING', 1, 'guessed')`,
		"paired offer with no duplicate_of": `INSERT INTO ge_offers (user_id, uuid, item_id, item_name, is_buy, price,
			qty_filled, qty_total, state, imported_at_ms, pairing)
			VALUES ('alice', 'offer-paired-no-dup', 554, 'Fire rune', 1, 100, 0, 10, 'BUYING', 1, 'paired')`,
		"unpaired offer with a duplicate_of": `INSERT INTO ge_offers (user_id, uuid, item_id, item_name, is_buy, price,
			qty_filled, qty_total, state, imported_at_ms, pairing, duplicate_of)
			VALUES ('alice', 'offer-unpaired-with-dup', 554, 'Fire rune', 1, 100, 0, 10, 'BUYING', 1, 'none', 'offer-a')`,
		"observation unresolved_reason outside the enum": `INSERT INTO ge_offer_observations (user_id, event_id, offer_uuid, offer_seq,
			observed_at_ms, qty_filled, state, kind, received_at_ms, unresolved_reason)
			VALUES ('alice', 'ev-bad-reason', 'offer-a', 0, 1, 0, 'BUYING', 'posted', 1, 'guessed')`,
		"observation submitted_parent without an unresolved_reason": `INSERT INTO ge_offer_observations (user_id, event_id, offer_uuid, offer_seq,
			observed_at_ms, qty_filled, state, kind, received_at_ms, submitted_parent)
			VALUES ('alice', 'ev-bad-parent', 'offer-a', 0, 1, 0, 'BUYING', 'posted', 1, '{}')`,
		"observation submitted_parent that is not JSON": `INSERT INTO ge_offer_observations (user_id, event_id, offer_uuid, offer_seq,
			observed_at_ms, qty_filled, state, kind, received_at_ms, unresolved_reason, submitted_parent)
			VALUES ('alice', 'ev-bad-parent-json', 'offer-a', 0, 1, 0, 'BUYING', 'posted', 1, 'identity_mismatch', 'not json')`,
		"observation null qty_filled on a non-departed kind": `INSERT INTO ge_offer_observations (user_id, event_id, offer_uuid, offer_seq,
			observed_at_ms, qty_filled, state, kind, received_at_ms)
			VALUES ('alice', 'ev-null-qty', 'offer-a', 0, 1, NULL, 'BUYING', 'fill_change', 1)`,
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
			observed_at_ms, qty_filled, state, kind, received_at_ms)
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

// -- observation uniqueness ---------------------------------------------------

// TestObservationUniquenessRules pins issue #119's two partial unique
// indexes that replaced the pre-#119 single table-wide
// UNIQUE(user_id, offer_uuid, offer_seq): network evidence (device_id NOT
// NULL) is unique per Linked device, so two different devices may each
// report their own offer_seq 0 for the same Offer, while imported evidence
// (device_id NULL) keeps the old global-per-offer uniqueness because it has
// no device to partition by.
func TestObservationUniquenessRules(t *testing.T) {
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	seedOffer(t, j, "alice", "offer-a")
	seedDevice(t, j, "alice", "device-a")
	seedDevice(t, j, "alice", "device-b")

	insert := func(eventID, deviceID string, seq int64) error {
		_, err := j.db.Exec(
			`INSERT INTO ge_offer_observations (user_id, event_id, device_id, offer_uuid, offer_seq,
			                                    observed_at_ms, qty_filled, state, kind, received_at_ms)
			 VALUES ('alice', ?, ?, 'offer-a', ?, 1, 0, 'BUYING', 'posted', 1)`,
			eventID, sqlNullableString(deviceID), seq,
		)
		return err
	}

	if err := insert("ev-device-a-0", "device-a", 0); err != nil {
		t.Fatalf("seed device-a offer_seq 0: %v", err)
	}
	if err := insert("ev-device-b-0", "device-b", 0); err != nil {
		t.Fatalf("device-b reusing offer_seq 0 another device already used: %v", err)
	}
	if err := insert("ev-device-a-0-again", "device-a", 0); err == nil {
		t.Fatal("expected a repeated (device, offer_uuid, offer_seq) to be rejected")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "UNIQUE") {
		t.Errorf("expected a UNIQUE constraint error, got: %v", err)
	}

	if err := insert("ev-null-0", "", 0); err != nil {
		t.Fatalf("seed null-device offer_seq 0: %v", err)
	}
	if err := insert("ev-null-0-again", "", 0); err == nil {
		t.Fatal("expected a repeated null-device (offer_uuid, offer_seq) to be rejected")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "UNIQUE") {
		t.Errorf("expected a UNIQUE constraint error, got: %v", err)
	}
}

// sqlNullableString turns "" into a real NULL bind value and anything else
// into itself, so TestObservationUniquenessRules can express "no device" and
// "device-a" with the same helper.
func sqlNullableString(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// -- opening: fresh, proof-of-concept, too new -------------------------------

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

func TestSchemaVersionTooOldFailsWithoutChangingJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	j, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA user_version = 11"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Open(path)
	var versionErr *SchemaVersionError
	if !errors.As(err, &versionErr) || versionErr.StoredVersion != 11 {
		t.Fatalf("Open old journal = %v, want version 11 refusal", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(before, after) {
		t.Fatal("refused Open changed the old journal")
	}
}

// -- migrating v12 to v13 (issue #119's offer evidence ledger rebuild) -------

// legacyOfferSchemaV12 is the pre-#119 ge_offers/ge_offer_observations shape,
// kept here verbatim (rather than reused from production source) so this
// test fixture still describes exactly what a real v12 journal looked like
// even after ownedOfferSchema moves on to describe v13.
const legacyOfferSchemaV12 = `
CREATE TABLE ge_offers (
    user_id         TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    uuid            TEXT NOT NULL,
    device_id       TEXT,
    item_id         INTEGER NOT NULL,
    item_name       TEXT NOT NULL,
    is_buy          INTEGER NOT NULL CHECK (is_buy IN (0, 1)),
    price           INTEGER NOT NULL CHECK (price >= 0),
    qty_filled      INTEGER NOT NULL CHECK (qty_filled >= 0),
    qty_total       INTEGER NOT NULL CHECK (qty_total >= 0),
    slot            INTEGER,
    state           TEXT NOT NULL,
    completed_at_ms INTEGER CHECK (completed_at_ms IS NULL OR completed_at_ms >= 0),
    posted_at_ms    INTEGER CHECK (posted_at_ms IS NULL OR posted_at_ms >= 0),
    imported_at_ms  INTEGER NOT NULL CHECK (imported_at_ms >= 0),
    spent           INTEGER CHECK (spent IS NULL OR spent >= 0),
    PRIMARY KEY (user_id, uuid),
    FOREIGN KEY (user_id, device_id) REFERENCES plugin_devices (user_id, device_id)
) WITHOUT ROWID;

CREATE INDEX offers_user_item ON ge_offers (user_id, item_id, completed_at_ms);

CREATE TABLE ge_offer_observations (
    user_id        TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    event_id       TEXT NOT NULL,
    device_id      TEXT,
    offer_uuid     TEXT NOT NULL,
    offer_seq      INTEGER NOT NULL CHECK (offer_seq >= 0),
    observed_at_ms INTEGER NOT NULL CHECK (observed_at_ms >= 0),
    qty_filled     INTEGER NOT NULL CHECK (qty_filled >= 0),
    spent          INTEGER CHECK (spent IS NULL OR spent >= 0),
    state          TEXT NOT NULL,
    kind           TEXT NOT NULL CHECK (kind IN ('posted', 'fill_change', 'snapshot', 'terminal')),
    imported_at_ms INTEGER NOT NULL CHECK (imported_at_ms >= 0),
    PRIMARY KEY (user_id, event_id),
    UNIQUE (user_id, offer_uuid, offer_seq),
    FOREIGN KEY (user_id, offer_uuid) REFERENCES ge_offers (user_id, uuid) ON DELETE CASCADE,
    FOREIGN KEY (user_id, device_id) REFERENCES plugin_devices (user_id, device_id)
) WITHOUT ROWID;

CREATE INDEX observations_user_offer_time
    ON ge_offer_observations (user_id, offer_uuid, observed_at_ms, offer_seq);
`

// legacyDeviceSchemaV12 is the v12 device-grant and Plugin-credential shape,
// kept verbatim for the same reason as legacyOfferSchemaV12: v13 dropped
// device_authorizations, plugin_refresh_tokens and
// plugin_access_tokens.library_data_json, so pluginSessionSchema no longer
// describes what a real v12 journal held.
const legacyDeviceSchemaV12 = `
CREATE TABLE IF NOT EXISTS device_authorizations (
    authorization_id      TEXT NOT NULL PRIMARY KEY,
    device_code_hash      TEXT NOT NULL UNIQUE,
    user_code_hash        TEXT NOT NULL UNIQUE,
    client_id             TEXT NOT NULL,
    device_name           TEXT NOT NULL,
    scope                 TEXT NOT NULL,
    requested_device_id   TEXT,
    user_id               TEXT REFERENCES users(user_id) ON DELETE CASCADE,
    device_id             TEXT,
    status                TEXT NOT NULL CHECK (status IN ('pending', 'approved', 'denied', 'consumed')),
    created_at_ms         INTEGER NOT NULL CHECK (created_at_ms >= 0),
    expires_at_ms         INTEGER NOT NULL CHECK (expires_at_ms >= created_at_ms),
    poll_interval_seconds INTEGER NOT NULL CHECK (poll_interval_seconds > 0),
    last_polled_at_ms     INTEGER CHECK (last_polled_at_ms IS NULL OR last_polled_at_ms >= 0),
    consumed_at_ms        INTEGER CHECK (consumed_at_ms IS NULL OR consumed_at_ms >= 0),
    library_data_json     TEXT NOT NULL CHECK (json_valid(library_data_json)),
    CHECK ((user_id IS NULL) = (device_id IS NULL)),
    FOREIGN KEY (user_id, device_id) REFERENCES plugin_devices (user_id, device_id)
);

CREATE INDEX IF NOT EXISTS device_authorizations_expiry
    ON device_authorizations (expires_at_ms);

CREATE TABLE IF NOT EXISTS plugin_sessions (
    session_id      TEXT NOT NULL PRIMARY KEY,
    user_id         TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    device_id       TEXT NOT NULL,
    scope           TEXT NOT NULL,
    created_at_ms   INTEGER NOT NULL CHECK (created_at_ms >= 0),
    last_seen_at_ms INTEGER CHECK (last_seen_at_ms IS NULL OR last_seen_at_ms >= 0),
    expires_at_ms   INTEGER NOT NULL CHECK (expires_at_ms >= created_at_ms),
    revoked_at_ms   INTEGER CHECK (revoked_at_ms IS NULL OR revoked_at_ms >= 0),
    revoke_reason   TEXT CHECK (revoke_reason IS NULL OR revoked_at_ms IS NOT NULL),
    UNIQUE (user_id, session_id),
    FOREIGN KEY (user_id, device_id) REFERENCES plugin_devices (user_id, device_id)
);

CREATE INDEX IF NOT EXISTS plugin_sessions_user_device
    ON plugin_sessions (user_id, device_id);

CREATE TABLE IF NOT EXISTS plugin_refresh_tokens (
    token_hash        TEXT NOT NULL PRIMARY KEY,
    user_id           TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    session_id        TEXT NOT NULL,
    parent_token_hash TEXT,
    created_at_ms     INTEGER NOT NULL CHECK (created_at_ms >= 0),
    expires_at_ms     INTEGER NOT NULL CHECK (expires_at_ms >= created_at_ms),
    used_at_ms        INTEGER CHECK (used_at_ms IS NULL OR used_at_ms >= 0),
    revoked_at_ms     INTEGER CHECK (revoked_at_ms IS NULL OR revoked_at_ms >= 0),
    library_data_json TEXT NOT NULL CHECK (json_valid(library_data_json)),
    FOREIGN KEY (user_id, session_id) REFERENCES plugin_sessions (user_id, session_id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS plugin_refresh_tokens_user_session
    ON plugin_refresh_tokens (user_id, session_id);

CREATE TABLE IF NOT EXISTS plugin_access_tokens (
    token_hash        TEXT NOT NULL PRIMARY KEY,
    user_id           TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    session_id        TEXT NOT NULL,
    created_at_ms     INTEGER NOT NULL CHECK (created_at_ms >= 0),
    expires_at_ms     INTEGER NOT NULL CHECK (expires_at_ms >= created_at_ms),
    library_data_json TEXT NOT NULL CHECK (json_valid(library_data_json)),
    FOREIGN KEY (user_id, session_id) REFERENCES plugin_sessions (user_id, session_id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS plugin_access_tokens_expiry
    ON plugin_access_tokens (expires_at_ms);
`

// buildV12JournalFixture creates a journal.db at path stamped user_version=12
// with the pre-#119 schema, using a connection this helper owns and closes
// before returning -- Open (the function under test) must be the only thing
// that ever reopens the file afterward. foreignKeysOn lets
// TestMigrationFromV12RollsBackAnUnpreservableRow seed a row the real schema
// could never have produced (an observation naming an Offer that was never
// written) by building the fixture WITHOUT foreign key enforcement, exactly
// as a real file corrupted some other way would carry one.
func buildV12JournalFixture(t *testing.T, path string, foreignKeysOn bool, seed func(db *sql.DB)) {
	t.Helper()
	dsn := path
	if foreignKeysOn {
		dsn += "?_foreign_keys=on"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open v12 fixture: %v", err)
	}
	defer db.Close()
	for _, schema := range []string{identitySchema, ownedSchemaPart1, legacyOfferSchemaV12, ownedSchemaPart2,
		sessionSchema, actionSchema, legacyDeviceSchemaV12, pluginAuthorizationSchema} {
		if _, err := db.Exec(schema); err != nil {
			t.Fatalf("apply v12 fixture schema: %v", err)
		}
	}
	seed(db)
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", previousSchemaVersion)); err != nil {
		t.Fatalf("stamp v12 fixture: %v", err)
	}
}

// TestMigrationFromV12PreservesExistingOffersAndObservations is the core
// data-preservation contract: Open on a v12 journal must not refuse it, must
// land at the current SchemaVersion, and every existing row must carry
// forward with the exact facts issue #119 promises -- unchanged cumulative
// values and timestamps, origin='imported', pairing='none', and departed
// exactly when the offer's last-known state is terminal.
func TestMigrationFromV12PreservesExistingOffersAndObservations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	buildV12JournalFixture(t, path, true, func(db *sql.DB) {
		if _, err := db.Exec(`INSERT INTO users (user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
			VALUES ('alice', 'alice@example.com', 'alice@example.com', 'Alice', 'active', 'user', 1, 1)`); err != nil {
			t.Fatalf("seed v12 user: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO plugin_devices (device_id, user_id, name, created_at_ms)
			VALUES ('device-a', 'alice', 'RuneLite', 1)`); err != nil {
			t.Fatalf("seed v12 device: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO ge_offers
			(user_id, uuid, device_id, item_id, item_name, is_buy, price, qty_filled, qty_total,
			 slot, state, completed_at_ms, posted_at_ms, imported_at_ms, spent)
			VALUES
			('alice', 'offer-open', 'device-a', 561, 'Nature rune', 1, 100, 5, 10, 0, 'BUYING', NULL, 1000, 1000, 500),
			('alice', 'offer-bought', NULL, 554, 'Fire rune', 1, 50, 10, 10, NULL, 'BOUGHT', 2000, 1500, 2000, 495),
			('alice', 'offer-cancelled', NULL, 554, 'Fire rune', 0, 60, 3, 10, NULL, 'CANCELLED_SELL', 3000, 2500, 3000, 180)`,
		); err != nil {
			t.Fatalf("seed v12 offers: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO ge_offer_observations
			(user_id, event_id, device_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, spent, state, kind, imported_at_ms)
			VALUES
			('alice', 'ev-1', 'device-a', 'offer-open', 0, 1000, 0, NULL, 'BUYING', 'posted', 1001),
			('alice', 'ev-2', 'device-a', 'offer-open', 1, 1200, 5, 500, 'BUYING', 'fill_change', 1201),
			('alice', 'ev-3', NULL, 'offer-bought', 0, 1500, 10, 495, 'BOUGHT', 'terminal', 1600)`,
		); err != nil {
			t.Fatalf("seed v12 observations: %v", err)
		}
		// The three tables that reference ge_offers: two with ON DELETE
		// CASCADE (which DROP TABLE's implicit delete would fire) and one
		// without.
		if _, err := db.Exec(`INSERT INTO flip_overrides (user_id, uuid, override, updated_at_ms)
			VALUES ('alice', 'offer-bought', 'not_flip', 4000)`); err != nil {
			t.Fatalf("seed v12 flip override: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO notified_fills (user_id, uuid, notified_at_ms)
			VALUES ('alice', 'offer-cancelled', 5000)`); err != nil {
			t.Fatalf("seed v12 notified fill: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO runs (run_id, user_id, created_at_ms, source, git_sha, semantics, config_json)
			VALUES (7, 'alice', 900, 'cli', 'abc', 1, '{}')`); err != nil {
			t.Fatalf("seed v12 run: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO decisions
			(user_id, decided_at_ms, run_id, item_id, action, buy, sell, qty, net_unit, offer_uuid, decision_id)
			VALUES ('alice', 950, 7, 561, 'accept', 100, 110, 10, 8.5, 'offer-open', 'dec-1')`); err != nil {
			t.Fatalf("seed v12 decision: %v", err)
		}
	})

	j, err := Open(path)
	if err != nil {
		t.Fatalf("Open a v12 journal: %v", err)
	}
	defer j.Close()

	var override string
	var overrideAt int64
	if err := j.db.QueryRow(`SELECT override, updated_at_ms FROM flip_overrides
		WHERE user_id='alice' AND uuid='offer-bought'`).Scan(&override, &overrideAt); err != nil {
		t.Fatalf("flip_overrides row did not survive migration: %v", err)
	}
	if override != "not_flip" || overrideAt != 4000 {
		t.Errorf("flip_overrides row = (%q, %d), want (not_flip, 4000)", override, overrideAt)
	}
	var notifiedAt int64
	if err := j.db.QueryRow(`SELECT notified_at_ms FROM notified_fills
		WHERE user_id='alice' AND uuid='offer-cancelled'`).Scan(&notifiedAt); err != nil {
		t.Fatalf("notified_fills row did not survive migration: %v", err)
	}
	if notifiedAt != 5000 {
		t.Errorf("notified_fills notified_at_ms = %d, want 5000", notifiedAt)
	}
	var decisionRun int64
	var decisionOffer, decisionAction string
	if err := j.db.QueryRow(`SELECT run_id, offer_uuid, action FROM decisions
		WHERE user_id='alice' AND decision_id='dec-1'`).Scan(&decisionRun, &decisionOffer, &decisionAction); err != nil {
		t.Fatalf("decisions row did not survive migration: %v", err)
	}
	if decisionRun != 7 || decisionOffer != "offer-open" || decisionAction != "accept" {
		t.Errorf("decisions row = (%d, %q, %q), want (7, offer-open, accept)", decisionRun, decisionOffer, decisionAction)
	}
	fkRows, err := j.db.Query("PRAGMA foreign_key_check")
	if err != nil {
		t.Fatalf("foreign_key_check: %v", err)
	}
	defer fkRows.Close()
	for fkRows.Next() {
		var table, parent string
		var rowid sql.NullInt64
		var fkid int64
		if err := fkRows.Scan(&table, &rowid, &parent, &fkid); err != nil {
			t.Fatalf("scan foreign_key_check: %v", err)
		}
		t.Errorf("foreign_key_check violation after migration: %s -> %s (rowid %v, fk %d)", table, parent, rowid, fkid)
	}
	if err := fkRows.Err(); err != nil {
		t.Fatalf("read foreign_key_check: %v", err)
	}

	var stored int
	if err := j.db.QueryRow("PRAGMA user_version").Scan(&stored); err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	if stored != SchemaVersion {
		t.Errorf("user_version = %d, want %d after migration", stored, SchemaVersion)
	}

	type offerRow struct {
		uuid, state, origin, pairing   string
		deviceID, duplicateOf          sql.NullString
		qtyFilled, importedAtMs, spent int64
		departed                       int64
		hasSpent                       bool
	}
	rows, err := j.db.Query(`SELECT uuid, device_id, qty_filled, state, imported_at_ms, spent,
		origin, departed, pairing, duplicate_of FROM ge_offers WHERE user_id='alice' ORDER BY uuid`)
	if err != nil {
		t.Fatalf("query migrated offers: %v", err)
	}
	defer rows.Close()
	got := map[string]offerRow{}
	for rows.Next() {
		var r offerRow
		var spent sql.NullInt64
		if err := rows.Scan(&r.uuid, &r.deviceID, &r.qtyFilled, &r.state, &r.importedAtMs, &spent,
			&r.origin, &r.departed, &r.pairing, &r.duplicateOf); err != nil {
			t.Fatalf("scan migrated offer: %v", err)
		}
		if spent.Valid {
			r.spent, r.hasSpent = spent.Int64, true
		}
		got[r.uuid] = r
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read migrated offers: %v", err)
	}

	wantDeparted := map[string]int64{"offer-open": 0, "offer-bought": 1, "offer-cancelled": 1}
	for uuid, wantDep := range wantDeparted {
		r, ok := got[uuid]
		if !ok {
			t.Fatalf("migrated offers missing %s", uuid)
		}
		if r.origin != "imported" {
			t.Errorf("%s origin = %q, want imported", uuid, r.origin)
		}
		if r.pairing != "none" {
			t.Errorf("%s pairing = %q, want none", uuid, r.pairing)
		}
		if r.duplicateOf.Valid {
			t.Errorf("%s duplicate_of = %q, want NULL", uuid, r.duplicateOf.String)
		}
		if r.departed != wantDep {
			t.Errorf("%s departed = %d, want %d (state=%s)", uuid, r.departed, wantDep, r.state)
		}
	}
	if got["offer-open"].deviceID.String != "device-a" || !got["offer-open"].deviceID.Valid {
		t.Errorf("offer-open device_id = %+v, want device-a preserved", got["offer-open"].deviceID)
	}
	if got["offer-bought"].qtyFilled != 10 || !got["offer-bought"].hasSpent || got["offer-bought"].spent != 495 {
		t.Errorf("offer-bought cumulative values changed: %+v", got["offer-bought"])
	}

	type obsRow struct {
		eventID, offerUUID, state, kind string
		deviceID, unresolvedReason      sql.NullString
		offerSeq, observedAtMs          int64
		qtyFilled, receivedAtMs         int64
		submittedParent                 sql.NullString
	}
	oRows, err := j.db.Query(`SELECT event_id, offer_uuid, device_id, offer_seq, observed_at_ms,
		qty_filled, state, kind, unresolved_reason, submitted_parent, received_at_ms
		FROM ge_offer_observations WHERE user_id='alice' ORDER BY event_id`)
	if err != nil {
		t.Fatalf("query migrated observations: %v", err)
	}
	defer oRows.Close()
	gotObs := map[string]obsRow{}
	for oRows.Next() {
		var r obsRow
		if err := oRows.Scan(&r.eventID, &r.offerUUID, &r.deviceID, &r.offerSeq, &r.observedAtMs,
			&r.qtyFilled, &r.state, &r.kind, &r.unresolvedReason, &r.submittedParent, &r.receivedAtMs); err != nil {
			t.Fatalf("scan migrated observation: %v", err)
		}
		gotObs[r.eventID] = r
	}
	if err := oRows.Err(); err != nil {
		t.Fatalf("read migrated observations: %v", err)
	}

	ev2 := gotObs["ev-2"]
	if ev2.qtyFilled != 5 || ev2.observedAtMs != 1200 || ev2.receivedAtMs != 1201 {
		t.Errorf("ev-2 cumulative/time values changed: %+v", ev2)
	}
	if !ev2.deviceID.Valid || ev2.deviceID.String != "device-a" {
		t.Errorf("ev-2 device_id = %+v, want device-a preserved", ev2.deviceID)
	}
	if ev2.unresolvedReason.Valid || ev2.submittedParent.Valid {
		t.Errorf("ev-2 gained unresolved evidence it never had: %+v", ev2)
	}
	ev3 := gotObs["ev-3"]
	if ev3.deviceID.Valid {
		t.Errorf("ev-3 device_id = %q, want NULL preserved", ev3.deviceID.String)
	}
	if ev3.receivedAtMs != 1600 {
		t.Errorf("ev-3 received_at_ms = %d, want 1600 (its old imported_at_ms)", ev3.receivedAtMs)
	}
}

// TestMigrationFromV12RollsBackAnUnpreservableRow pins the other half of the
// migration contract: a row the new shape cannot carry forward blocks the
// whole migration, and the journal is left exactly as it was -- still at
// v12, still openable by a build that understands only that version. The
// fixture here is deliberately corrupt in a way the real schema's own
// foreign key could never have produced: an observation naming an Offer
// uuid that was never written, built with foreign key enforcement OFF
// specifically so this row could exist at all.
func TestMigrationFromV12RollsBackAnUnpreservableRow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	buildV12JournalFixture(t, path, false, func(db *sql.DB) {
		if _, err := db.Exec(`INSERT INTO users (user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
			VALUES ('alice', 'alice@example.com', 'alice@example.com', 'Alice', 'active', 'user', 1, 1)`); err != nil {
			t.Fatalf("seed v12 user: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO ge_offer_observations
			(user_id, event_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, spent, state, kind, imported_at_ms)
			VALUES ('alice', 'ev-orphan', 'no-such-offer', 0, 1000, 0, NULL, 'BUYING', 'posted', 1001)`,
		); err != nil {
			t.Fatalf("seed dangling v12 observation: %v", err)
		}
	})

	_, err := Open(path)
	if err == nil {
		t.Fatal("expected Open to refuse a migration that cannot preserve a dangling observation")
	}

	// The file must still be openable as the exact v12 it was before --
	// through a plain connection, the way an operator diagnosing the
	// failure would, not through Open (which would just refuse it again).
	// Open's own DSN switches a file into WAL mode as a side effect of
	// opening it AT ALL, independent of whether its migration transaction
	// commits (see Open's doc comment on _journal_mode=WAL), so a raw
	// byte-for-byte comparison of the file would fail even on a clean
	// rollback; asserting on the SCHEMA VERSION and the TABLE SHAPE below is
	// the content-level guarantee that actually matters here.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("reopen after failed migration: %v", err)
	}
	defer db.Close()
	var stored int
	if err := db.QueryRow("PRAGMA user_version").Scan(&stored); err != nil {
		t.Fatalf("read user_version after failed migration: %v", err)
	}
	if stored != previousSchemaVersion {
		t.Errorf("user_version after failed migration = %d, want unchanged %d", stored, previousSchemaVersion)
	}

	gotColumns := tableColumns(t, db, "ge_offers")
	for _, c := range gotColumns {
		if c.name == "origin" || c.name == "pairing" || c.name == "departed" {
			t.Fatalf("ge_offers already has v13 column %q after a rolled-back migration: %+v", c.name, gotColumns)
		}
	}

	var orphanCount int
	if err := db.QueryRow(
		`SELECT count(*) FROM ge_offer_observations WHERE user_id='alice' AND event_id='ev-orphan'`,
	).Scan(&orphanCount); err != nil {
		t.Fatalf("count the dangling observation after rollback: %v", err)
	}
	if orphanCount != 1 {
		t.Errorf("dangling observation count after rollback = %d, want 1 (unchanged)", orphanCount)
	}
}

// TestConcurrentOpenOnAFreshJournalAllSucceed covers what
// initializeWaitingOutContention exists for: the DSN's _busy_timeout does not
// cover its own `PRAGMA journal_mode=WAL`, so several openers racing to
// CREATE this file used to get a raw SQLITE_BUSY from the very first physical
// connection. Every opener must instead end up with a usable, fully initialized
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

// TestConcurrentOpenOnAV12JournalMigratesOnce pins that BEGIN IMMEDIATE plus
// re-reading user_version under the lock lets exactly one connection migrate
// a v12 journal while the others see the current version and skip: nothing is
// duplicated or cascaded away by a second migration attempt.
func TestConcurrentOpenOnAV12JournalMigratesOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	buildV12JournalFixture(t, path, true, func(db *sql.DB) {
		for _, q := range []string{
			`INSERT INTO users (user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
				VALUES ('alice', 'alice@example.com', 'alice@example.com', 'Alice', 'active', 'user', 1, 1)`,
			`INSERT INTO plugin_devices (device_id, user_id, name, created_at_ms)
				VALUES ('device-a', 'alice', 'RuneLite', 1)`,
			`INSERT INTO ge_offers
				(user_id, uuid, device_id, item_id, item_name, is_buy, price, qty_filled, qty_total,
				 slot, state, completed_at_ms, posted_at_ms, imported_at_ms, spent)
				VALUES
				('alice', 'offer-open', 'device-a', 561, 'Nature rune', 1, 100, 5, 10, 0, 'BUYING', NULL, 1000, 1000, 500),
				('alice', 'offer-bought', NULL, 554, 'Fire rune', 1, 50, 10, 10, NULL, 'BOUGHT', 2000, 1500, 2000, 495)`,
			`INSERT INTO ge_offer_observations
				(user_id, event_id, device_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, spent, state, kind, imported_at_ms)
				VALUES
				('alice', 'ev-1', 'device-a', 'offer-open', 0, 1000, 0, NULL, 'BUYING', 'posted', 1001),
				('alice', 'ev-2', 'device-a', 'offer-open', 1, 1200, 5, 500, 'BUYING', 'fill_change', 1201),
				('alice', 'ev-3', NULL, 'offer-bought', 0, 1500, 10, 495, 'BOUGHT', 'terminal', 1600)`,
			`INSERT INTO flip_overrides (user_id, uuid, override, updated_at_ms)
				VALUES ('alice', 'offer-bought', 'not_flip', 4000)`,
			`INSERT INTO notified_fills (user_id, uuid, notified_at_ms)
				VALUES ('alice', 'offer-bought', 5000)`,
		} {
			if _, err := db.Exec(q); err != nil {
				t.Fatalf("seed v12 fixture: %v", err)
			}
		}
	})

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

	j, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer j.Close()

	for table, want := range map[string]int{
		"ge_offers": 2, "ge_offer_observations": 3, "flip_overrides": 1, "notified_fills": 1,
	} {
		var n int
		if err := j.db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if n != want {
			t.Errorf("%s rows = %d, want %d", table, n, want)
		}
	}
	for uuid, want := range map[string]int64{"offer-open": 0, "offer-bought": 1} {
		var departed int64
		if err := j.db.QueryRow(`SELECT departed FROM ge_offers WHERE user_id='alice' AND uuid=?`, uuid).Scan(&departed); err != nil {
			t.Fatalf("read departed %s: %v", uuid, err)
		}
		if departed != want {
			t.Errorf("%s departed = %d, want %d", uuid, departed, want)
		}
	}
	for ev, want := range map[string]int64{"ev-2": 1201, "ev-3": 1600} {
		var received int64
		if err := j.db.QueryRow(`SELECT received_at_ms FROM ge_offer_observations WHERE user_id='alice' AND event_id=?`, ev).Scan(&received); err != nil {
			t.Fatalf("read received_at_ms %s: %v", ev, err)
		}
		if received != want {
			t.Errorf("%s received_at_ms = %d, want %d", ev, received, want)
		}
	}
	fkRows, err := j.db.Query("PRAGMA foreign_key_check")
	if err != nil {
		t.Fatalf("foreign_key_check: %v", err)
	}
	defer fkRows.Close()
	if fkRows.Next() {
		t.Error("foreign_key_check returned violations after concurrent migration")
	}
}

// TestBusyErrorClassifiesOnlyLockCodes pins the numeric classification
// initializeWaitingOutContention retries on. Reading the driver's result code
// rather than its message text is the point: a schema-version refusal or a
// constraint failure must never be mistaken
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

// TestMigrationFromV12MatchesTheFreshSchema pins that a migrated v12 journal
// lands on exactly the v13 shape a fresh journal gets -- the offer ledger
// rebuild plus v13's removal of the device-grant tables and
// plugin_access_tokens.library_data_json -- and that a live Plugin access
// credential survives the column drop.
func TestMigrationFromV12MatchesTheFreshSchema(t *testing.T) {
	dir := t.TempDir()
	migratedPath := filepath.Join(dir, "migrated.db")
	buildV12JournalFixture(t, migratedPath, true, func(db *sql.DB) {
		for _, stmt := range []string{
			`INSERT INTO users (user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
				VALUES ('alice', 'alice@example.com', 'alice@example.com', 'Alice', 'active', 'user', 1, 1)`,
			`INSERT INTO plugin_devices (device_id, user_id, name, created_at_ms)
				VALUES ('device-a', 'alice', 'RuneLite', 1)`,
			`INSERT INTO plugin_sessions (session_id, user_id, device_id, scope, created_at_ms, expires_at_ms)
				VALUES ('session-a', 'alice', 'device-a', 'offers:write', 10, 1000)`,
			`INSERT INTO plugin_refresh_tokens (token_hash, user_id, session_id, created_at_ms, expires_at_ms, library_data_json)
				VALUES ('refresh-hash', 'alice', 'session-a', 10, 1000, '{}')`,
			`INSERT INTO plugin_access_tokens (token_hash, user_id, session_id, created_at_ms, expires_at_ms, library_data_json)
				VALUES ('access-hash', 'alice', 'session-a', 10, 1000, '{}')`,
		} {
			if _, err := db.Exec(stmt); err != nil {
				t.Fatalf("seed v12 fixture: %v", err)
			}
		}
	})
	migrated, err := Open(migratedPath)
	if err != nil {
		t.Fatalf("Open a v12 journal: %v", err)
	}
	defer migrated.Close()
	fresh, err := Open(filepath.Join(dir, "fresh.db"))
	if err != nil {
		t.Fatalf("Open a fresh journal: %v", err)
	}
	defer fresh.Close()

	if got, want := schemaShape(t, migrated.db), schemaShape(t, fresh.db); !slices.Equal(got, want) {
		t.Errorf("migrated schema differs from fresh schema\nmigrated: %v\nfresh:    %v", got, want)
	}

	var sessionID string
	var expiresAt int64
	if err := migrated.db.QueryRow(`SELECT session_id, expires_at_ms FROM plugin_access_tokens
		WHERE token_hash='access-hash'`).Scan(&sessionID, &expiresAt); err != nil {
		t.Fatalf("plugin_access_tokens row did not survive migration: %v", err)
	}
	if sessionID != "session-a" || expiresAt != 1000 {
		t.Errorf("plugin_access_tokens row = (%q, %d), want (session-a, 1000)", sessionID, expiresAt)
	}
}

// schemaShape lists every table and index with its columns, in a stable
// order, so two journals' shapes compare without depending on the stored
// CREATE text (which DROP COLUMN rewrites).
func schemaShape(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT type, name, tbl_name FROM sqlite_master
		WHERE name NOT LIKE 'sqlite_%' ORDER BY type, name`)
	if err != nil {
		t.Fatalf("list schema: %v", err)
	}
	type object struct{ kind, name, table string }
	var objects []object
	for rows.Next() {
		var o object
		if err := rows.Scan(&o.kind, &o.name, &o.table); err != nil {
			t.Fatalf("scan schema: %v", err)
		}
		objects = append(objects, o)
	}
	rows.Close()
	var shape []string
	for _, o := range objects {
		pragma := "table_info"
		if o.kind == "index" {
			pragma = "index_info"
		}
		cols, err := db.Query(fmt.Sprintf("SELECT name FROM pragma_%s(%q)", pragma, o.name))
		if err != nil {
			t.Fatalf("%s %s: %v", pragma, o.name, err)
		}
		var names []string
		for cols.Next() {
			var name sql.NullString
			if err := cols.Scan(&name); err != nil {
				t.Fatalf("scan %s %s: %v", pragma, o.name, err)
			}
			names = append(names, name.String)
		}
		cols.Close()
		shape = append(shape, fmt.Sprintf("%s %s on %s %v", o.kind, o.name, o.table, names))
	}
	return shape
}
