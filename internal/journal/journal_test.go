package journal

import (
	"context"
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

	aliceRun := mustRecordRecommendation(t, alice, mkRun(1_000), mkSuggestion(554, "Fire rune"))
	bobRun := mustRecordRecommendation(t, bob, mkRun(1_000), mkSuggestion(554, "Fire rune"), mkSuggestion(561, "Nature rune"))

	aliceRuns, err := portfolioOf(t, alice).AllRecommendations()
	if err != nil {
		t.Fatalf("alice AllRecommendations: %v", err)
	}
	if len(aliceRuns) != 1 || aliceRuns[0].RecommendationID != aliceRun {
		t.Fatalf("alice sees %+v, want only her own run %d", aliceRuns, aliceRun)
	}

	if run, err := portfolioOf(t, alice).GetRecommendation(bobRun); err != nil {
		t.Fatalf("alice GetRecommendation(bob's run): %v", err)
	} else if run != nil {
		t.Errorf("alice read bob's run: %+v", run)
	}

	aliceSugs, err := portfolioOf(t, alice).LoadSuggestions(nil, nil)
	if err != nil {
		t.Fatalf("alice LoadSuggestions: %v", err)
	}
	if len(aliceSugs) != 1 {
		t.Errorf("alice sees %d suggestions, want 1", len(aliceSugs))
	}
	bobSugs, err := portfolioOf(t, bob).LoadSuggestions(nil, nil)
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

	ctx := context.Background()
	for _, u := range []*UserJournal{alice, bob} {
		if _, err := portfolioOf(t, u).RecordServedRecommendation(ctx, mkServedKeyed(1_000, "shared-key", "hash"), nil, renderID); err != nil {
			t.Fatalf("%s RecordServedRecommendation: %v", u.UserID(), err)
		}
	}
	if _, err := portfolioOf(t, alice).RecordServedRecommendation(ctx, mkServedKeyed(1_000, "shared-key", "other"), nil, renderID); !errors.Is(err, ErrRequestKeyConflict) {
		t.Fatalf("a repeated request key within one account = %v, want ErrRequestKeyConflict", err)
	}

	// NULL request keys are not values and must never collide.
	mustRecordRecommendation(t, alice, mkRun(1_000))
	mustRecordRecommendation(t, alice, mkRun(1_000))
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

	aliceRun := mustRecordRecommendation(t, alice, mkRun(1_000), mkSuggestion(554, "Fire rune"))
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
			`INSERT INTO suggestions (user_id, character_id, recommendation_id, item_id, name, buy_price, sell_price, qty,
			                          net_unit, e_profit, p_buy, p_sell, q, horizon_hours)
			 VALUES ('bob', 'bob-main', ?, 554, 'Fire rune', 100, 110, 10, 8, 80, 0.9, 0.9, 0.1, 4)`,
			[]any{aliceRun},
		},
		"decision under another account's run": {
			`INSERT INTO decisions (user_id, character_id, decided_at_ms, recommendation_id, item_id, action, buy, sell, qty, net_unit, decision_id)
			 VALUES ('bob', 'bob-main', 1, ?, 554, 'accept', 100, 110, 10, 8, 'd-1')`,
			[]any{aliceRun},
		},
		"decision linked to another account's offer": {
			`INSERT INTO decisions (user_id, character_id, decided_at_ms, recommendation_id, item_id, action, buy, sell, qty, net_unit, offer_uuid, decision_id)
			 VALUES ('alice', 'alice-main', 1, ?, 554, 'accept', 100, 110, 10, 8, 'offer-b', 'd-2')`,
			[]any{aliceRun},
		},
		"observation under another account's offer": {
			`INSERT INTO ge_offer_observations (user_id, character_id, event_id, offer_uuid, offer_seq, observed_at_ms,
			                                    qty_filled, state, kind, received_at_ms)
			 VALUES ('bob', 'bob-main', 'ev-1', 'offer-a', 0, 1, 0, 'BUYING', 'posted', 1)`,
			nil,
		},
		"override on another account's offer": {
			`INSERT INTO flip_overrides (user_id, character_id, uuid, override, updated_at_ms)
			 VALUES ('bob', 'bob-main', 'offer-a', 'not_flip', 1)`,
			nil,
		},
		"notified fill on another account's offer": {
			`INSERT INTO notified_fills (user_id, character_id, uuid, notified_at_ms) VALUES ('bob', 'bob-main', 'offer-a', 1)`,
			nil,
		},
		"offer attributed to another account's device": {
			`INSERT INTO ge_offers (user_id, character_id, uuid, device_id, item_id, item_name, is_buy, price,
			                        qty_filled, qty_total, state, imported_at_ms)
			 VALUES ('bob', 'bob-main', 'offer-c', 'device-a', 554, 'Fire rune', 1, 100, 0, 10, 'BUYING', 1)`,
			nil,
		},
		"offer paired as another account's duplicate": {
			`INSERT INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price,
			                        qty_filled, qty_total, state, imported_at_ms, pairing, duplicate_of)
			 VALUES ('bob', 'bob-main', 'offer-d', 554, 'Fire rune', 1, 100, 0, 10, 'BUYING', 1, 'paired', 'offer-a')`,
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
			`INSERT INTO ge_offer_observations (user_id, character_id, event_id, offer_uuid, offer_seq, observed_at_ms,
			                                    qty_filled, state, kind, received_at_ms)
			 VALUES (?, ?1 || '-main', 'shared-event', 'shared-uuid', 0, 1, 0, 'BUYING', 'posted', 1)`,
			owner,
		); err != nil {
			t.Fatalf("insert observation for %s: %v", owner, err)
		}
		if _, err := j.db.Exec(
			`INSERT INTO flip_overrides (user_id, character_id, uuid, override, updated_at_ms) VALUES (?, ?1 || '-main', 'shared-uuid', 'not_flip', 1)`,
			owner,
		); err != nil {
			t.Fatalf("insert override for %s: %v", owner, err)
		}
		if _, err := j.db.Exec(
			`INSERT INTO notified_fills (user_id, character_id, uuid, notified_at_ms) VALUES (?, ?1 || '-main', 'shared-uuid', 1)`,
			owner,
		); err != nil {
			t.Fatalf("insert notified fill for %s: %v", owner, err)
		}
	}
}

// TestSameEventAndSequenceMayBeReusedAcrossAccountsWithDevices extends the
// identifier-reuse guarantee to the device-scoped observation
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
			`INSERT INTO ge_offer_observations (user_id, character_id, event_id, device_id, offer_uuid, offer_seq,
			                                    observed_at_ms, qty_filled, state, kind, received_at_ms)
			 VALUES (?, ?1 || '-main', 'shared-event', ?, 'shared-uuid', 0, 1, 0, 'BUYING', 'posted', 1)`,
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
	mustRecordRecommendation(t, alice, mkRun(1_000), mkSuggestion(554, "Fire rune"))
	bobRun := mustRecordRecommendation(t, bob, mkRun(1_000), mkSuggestion(554, "Fire rune"))
	seedOffer(t, j, "alice", "offer-a")
	if _, err := j.db.Exec(
		`INSERT INTO flip_overrides (user_id, character_id, uuid, override, updated_at_ms) VALUES ('alice', 'alice-main', 'offer-a', 'not_flip', 1)`,
	); err != nil {
		t.Fatalf("seed override: %v", err)
	}

	if _, err := j.db.Exec(`DELETE FROM users WHERE user_id = 'alice'`); err != nil {
		t.Fatalf("delete account: %v", err)
	}

	for _, table := range []string{"recommendations", "suggestions", "ge_offers", "flip_overrides"} {
		var n int
		if err := j.db.QueryRow(`SELECT count(*) FROM ` + table + ` WHERE user_id = 'alice'`).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if n != 0 {
			t.Errorf("%s kept %d rows after its owner was deleted", table, n)
		}
	}
	bobRuns, err := portfolioOf(t, bob).AllRecommendations()
	if err != nil {
		t.Fatalf("bob AllRecommendations: %v", err)
	}
	if len(bobRuns) != 1 || bobRuns[0].RecommendationID != bobRun {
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
			`INSERT INTO ge_offer_observations (user_id, character_id, event_id, offer_uuid, offer_seq, observed_at_ms,
			                                    qty_filled, state, kind, received_at_ms)
			 VALUES (?, ?1 || '-main', 'shared-event', 'shared-uuid', 0, 1, 0, 'BUYING', 'posted', 1)`, owner,
		); err != nil {
			t.Fatalf("seed observation for %s: %v", owner, err)
		}
		if _, err := j.db.Exec(
			`INSERT INTO flip_overrides (user_id, character_id, uuid, override, updated_at_ms)
			 VALUES (?, ?1 || '-main', 'shared-uuid', 'not_flip', 1)`, owner,
		); err != nil {
			t.Fatalf("seed override for %s: %v", owner, err)
		}
		if _, err := j.db.Exec(
			`INSERT INTO notified_fills (user_id, character_id, uuid, notified_at_ms) VALUES (?, ?1 || '-main', 'shared-uuid', 1)`, owner,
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
	"recommendations": {
		{"recommendation_id", "INTEGER", 0, 1},
		{"user_id", "TEXT", 1, 0},
		{"character_id", "TEXT", 1, 0},
		{"created_at_ms", "INTEGER", 1, 0},
		{"score_generated_at_ms", "INTEGER", 0, 0},
		{"source", "TEXT", 1, 0},
		{"git_sha", "TEXT", 1, 0},
		{"semantics", "INTEGER", 1, 0},
		{"config_json", "TEXT", 1, 0},
		{"request_key", "TEXT", 0, 0},
		{"request_hash", "TEXT", 0, 0},
		{"response_json", "TEXT", 0, 0},
		{"served_assignment_id", "TEXT", 0, 0},
	},
	"suggestions": {
		{"user_id", "TEXT", 1, 1},
		{"character_id", "TEXT", 1, 2},
		{"recommendation_id", "INTEGER", 1, 3},
		{"item_id", "INTEGER", 1, 4},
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
		{"character_id", "TEXT", 1, 0},
		{"device_id", "TEXT", 0, 0},
		{"decided_at_ms", "INTEGER", 1, 0},
		{"recommendation_id", "INTEGER", 1, 0},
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
		{"character_id", "TEXT", 1, 2},
		{"uuid", "TEXT", 1, 3},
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
		{"first_state", "TEXT", 0, 0},
		{"first_qty_filled", "INTEGER", 0, 0},
	},
	"ge_offer_observations": {
		{"user_id", "TEXT", 1, 1},
		{"character_id", "TEXT", 1, 2},
		{"event_id", "TEXT", 1, 3},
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
		{"character_id", "TEXT", 1, 2},
		{"uuid", "TEXT", 1, 3},
		{"override", "TEXT", 1, 0},
		{"updated_at_ms", "INTEGER", 1, 0},
	},
	"notified_fills": {
		{"user_id", "TEXT", 1, 1},
		{"character_id", "TEXT", 1, 2},
		{"uuid", "TEXT", 1, 3},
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
	"recommendations": {
		{"characters", "character_id", "character_id", "NO ACTION"},
		{"characters", "user_id", "user_id", "NO ACTION"},
		{"users", "user_id", "user_id", "CASCADE"},
	},
	"suggestions": {
		{"recommendations", "character_id", "character_id", "CASCADE"},
		{"recommendations", "user_id", "user_id", "CASCADE"},
		{"recommendations", "recommendation_id", "recommendation_id", "CASCADE"},
		{"users", "user_id", "user_id", "CASCADE"},
	},
	"decisions": {
		{"ge_offers", "character_id", "character_id", "NO ACTION"},
		{"recommendations", "character_id", "character_id", "CASCADE"},
		{"plugin_devices", "user_id", "user_id", "NO ACTION"},
		{"plugin_devices", "device_id", "device_id", "NO ACTION"},
		{"ge_offers", "user_id", "user_id", "NO ACTION"},
		{"ge_offers", "offer_uuid", "uuid", "NO ACTION"},
		{"recommendations", "user_id", "user_id", "CASCADE"},
		{"recommendations", "recommendation_id", "recommendation_id", "CASCADE"},
		{"users", "user_id", "user_id", "CASCADE"},
	},
	"ge_offers": {
		{"ge_offers", "character_id", "character_id", "NO ACTION"},
		{"characters", "character_id", "character_id", "NO ACTION"},
		{"characters", "user_id", "user_id", "NO ACTION"},
		{"plugin_devices", "user_id", "user_id", "NO ACTION"},
		{"plugin_devices", "device_id", "device_id", "NO ACTION"},
		{"ge_offers", "user_id", "user_id", "NO ACTION"},
		{"ge_offers", "duplicate_of", "uuid", "NO ACTION"},
		{"users", "user_id", "user_id", "CASCADE"},
	},
	"ge_offer_observations": {
		{"ge_offers", "character_id", "character_id", "CASCADE"},
		{"plugin_devices", "user_id", "user_id", "NO ACTION"},
		{"plugin_devices", "device_id", "device_id", "NO ACTION"},
		{"ge_offers", "user_id", "user_id", "CASCADE"},
		{"ge_offers", "offer_uuid", "uuid", "CASCADE"},
		{"users", "user_id", "user_id", "CASCADE"},
	},
	"flip_overrides": {
		{"ge_offers", "character_id", "character_id", "CASCADE"},
		{"ge_offers", "user_id", "user_id", "CASCADE"},
		{"ge_offers", "uuid", "uuid", "CASCADE"},
		{"users", "user_id", "user_id", "CASCADE"},
	},
	"notified_fills": {
		{"ge_offers", "character_id", "character_id", "CASCADE"},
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
	"recommendations_character_time":             {"user_id", "character_id", "created_at_ms", "recommendation_id"},
	"recommendations_character_request":          {"user_id", "character_id", "request_key"},
	"decisions_character_decision":               {"user_id", "character_id", "decision_id"},
	"decisions_character_recommendation":         {"user_id", "character_id", "recommendation_id"},
	"offers_character_item":                      {"user_id", "character_id", "item_id", "completed_at_ms"},
	"observations_character_offer_time":          {"user_id", "character_id", "offer_uuid", "observed_at_ms", "offer_seq"},
	"observations_character_device_offer_seq":    {"user_id", "character_id", "device_id", "offer_uuid", "offer_seq"},
	"observations_character_offer_seq_no_device": {"user_id", "character_id", "offer_uuid", "offer_seq"},
	"plugin_sessions_user_device":                {"user_id", "device_id"},
	"plugin_access_tokens_expiry":                {"expires_at_ms"},
	"plugin_authorizations_expiry":               {"request_expires_at_ms"},
	"plugin_authorizations_user_status":          {"user_id", "status"},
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
		gotColumns := tableColumns(t, j.db.DB, table)
		if !slices.Equal(gotColumns, wantColumns) {
			t.Errorf("%s columns = %+v, want %+v", table, gotColumns, wantColumns)
		}
		gotFKs := tableForeignKeys(t, j.db.DB, table)
		wantFKs := append([]foreignKeySpec(nil), expectedOwnedForeignKeys[table]...)
		sortForeignKeys(gotFKs)
		sortForeignKeys(wantFKs)
		if !slices.Equal(gotFKs, wantFKs) {
			t.Errorf("%s foreign keys = %+v, want %+v", table, gotFKs, wantFKs)
		}
	}

	for index, wantColumns := range expectedOwnedIndexes {
		gotColumns := indexColumns(t, j.db.DB, index)
		if !slices.Equal(gotColumns, wantColumns) {
			t.Errorf("index %s columns = %v, want %v", index, gotColumns, wantColumns)
		}
	}

	// No run-id-only index: every lookup knows whose run it wants.
	rows, err := j.db.Query(`SELECT name FROM sqlite_master WHERE type='index' AND tbl_name='recommendations' AND sql IS NOT NULL`)
	if err != nil {
		t.Fatalf("inspect recommendations indexes: %v", err)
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
	if !slices.Equal(names, []string{"recommendations_character_request", "recommendations_character_time"}) {
		t.Errorf("explicit recommendations indexes = %v, want only the justified user/time and user/request ones", names)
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
	runID := mustRecordRecommendation(t, alice, mkRun(1_000))
	seedOffer(t, j, "alice", "offer-a")

	cases := map[string]string{
		"run source outside the enum": `INSERT INTO recommendations (user_id, character_id, created_at_ms, source, git_sha, semantics, config_json)
			VALUES ('alice', 'alice-main', 1, 'scheduler', 'sha', 1, '{}')`,
		"run config that is not JSON": `INSERT INTO recommendations (user_id, character_id, created_at_ms, source, git_sha, semantics, config_json)
			VALUES ('alice', 'alice-main', 1, 'cli', 'sha', 1, 'not json')`,
		"run response that is not JSON": `INSERT INTO recommendations (user_id, character_id, created_at_ms, source, git_sha, semantics, config_json, response_json)
			VALUES ('alice', 'alice-main', 1, 'cli', 'sha', 1, '{}', 'not json')`,
		"negative run time": `INSERT INTO recommendations (user_id, character_id, created_at_ms, source, git_sha, semantics, config_json)
			VALUES ('alice', 'alice-main', -1, 'cli', 'sha', 1, '{}')`,
		"run id past the JSON safe range": `INSERT INTO recommendations (recommendation_id, user_id, character_id, created_at_ms, source, git_sha, semantics, config_json)
			VALUES (9007199254740992, 'alice', 'alice-main', 1, 'cli', 'sha', 1, '{}')`,
		"probability above one": `INSERT INTO suggestions (user_id, character_id, recommendation_id, item_id, name, buy_price, sell_price, qty,
			net_unit, e_profit, p_buy, p_sell, q, horizon_hours)
			VALUES ('alice', 'alice-main', ` + fmt.Sprint(runID) + `, 1, 'X', 100, 110, 10, 8, 80, 1.5, 0.9, 0.1, 4)`,
		"negative price": `INSERT INTO suggestions (user_id, character_id, recommendation_id, item_id, name, buy_price, sell_price, qty,
			net_unit, e_profit, p_buy, p_sell, q, horizon_hours)
			VALUES ('alice', 'alice-main', ` + fmt.Sprint(runID) + `, 2, 'X', -1, 110, 10, 8, 80, 0.9, 0.9, 0.1, 4)`,
		"decision action outside the enum": `INSERT INTO decisions (user_id, character_id, decided_at_ms, recommendation_id, item_id, action, buy, sell, qty, net_unit, decision_id)
			VALUES ('alice', 'alice-main', 1, ` + fmt.Sprint(runID) + `, 1, 'maybe', 100, 110, 10, 8, 'd-1')`,
		"is_buy outside the boolean domain": `INSERT INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price,
			qty_filled, qty_total, state, imported_at_ms)
			VALUES ('alice', 'alice-main', 'offer-bad', 554, 'Fire rune', 2, 100, 0, 10, 'BUYING', 1)`,
		"observation kind outside the enum": `INSERT INTO ge_offer_observations (user_id, character_id, event_id, offer_uuid, offer_seq,
			observed_at_ms, qty_filled, state, kind, received_at_ms)
			VALUES ('alice', 'alice-main', 'ev-bad', 'offer-a', 0, 1, 0, 'BUYING', 'guessed', 1)`,
		"negative observation sequence": `INSERT INTO ge_offer_observations (user_id, character_id, event_id, offer_uuid, offer_seq,
			observed_at_ms, qty_filled, state, kind, received_at_ms)
			VALUES ('alice', 'alice-main', 'ev-bad2', 'offer-a', -1, 1, 0, 'BUYING', 'posted', 1)`,
		"override outside the enum": `INSERT INTO flip_overrides (user_id, character_id, uuid, override, updated_at_ms)
			VALUES ('alice', 'alice-main', 'offer-a', 'maybe_flip', 1)`,
		"empty decision id": `INSERT INTO decisions (user_id, character_id, decided_at_ms, recommendation_id, item_id, action, buy, sell, qty, net_unit, decision_id)
			VALUES ('alice', 'alice-main', 1, ` + fmt.Sprint(runID) + `, 1, 'accept', 100, 110, 10, 8, '')`,
		"offer origin outside the enum": `INSERT INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price,
			qty_filled, qty_total, state, imported_at_ms, origin)
			VALUES ('alice', 'alice-main', 'offer-bad-origin', 554, 'Fire rune', 1, 100, 0, 10, 'BUYING', 1, 'guessed')`,
		"offer departed outside the boolean domain": `INSERT INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price,
			qty_filled, qty_total, state, imported_at_ms, departed)
			VALUES ('alice', 'alice-main', 'offer-bad-departed', 554, 'Fire rune', 1, 100, 0, 10, 'BUYING', 1, 2)`,
		"offer pairing outside the enum": `INSERT INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price,
			qty_filled, qty_total, state, imported_at_ms, pairing)
			VALUES ('alice', 'alice-main', 'offer-bad-pairing', 554, 'Fire rune', 1, 100, 0, 10, 'BUYING', 1, 'guessed')`,
		"paired offer with no duplicate_of": `INSERT INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price,
			qty_filled, qty_total, state, imported_at_ms, pairing)
			VALUES ('alice', 'alice-main', 'offer-paired-no-dup', 554, 'Fire rune', 1, 100, 0, 10, 'BUYING', 1, 'paired')`,
		"unpaired offer with a duplicate_of": `INSERT INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price,
			qty_filled, qty_total, state, imported_at_ms, pairing, duplicate_of)
			VALUES ('alice', 'alice-main', 'offer-unpaired-with-dup', 554, 'Fire rune', 1, 100, 0, 10, 'BUYING', 1, 'none', 'offer-a')`,
		"adopted offer with no establishing progress": `INSERT INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price,
			qty_filled, qty_total, state, imported_at_ms, origin)
			VALUES ('alice', 'alice-main', 'offer-adopted-no-first', 554, 'Fire rune', 1, 100, 0, 10, 'BUYING', 1, 'adopted')`,
		"posted offer with an establishing progress": `INSERT INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price,
			qty_filled, qty_total, state, imported_at_ms, origin, first_state, first_qty_filled)
			VALUES ('alice', 'alice-main', 'offer-posted-first', 554, 'Fire rune', 1, 100, 0, 10, 'BUYING', 1, 'posted', 'BUYING', 0)`,
		"adopted offer with half an establishing progress": `INSERT INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price,
			qty_filled, qty_total, state, imported_at_ms, origin, first_state)
			VALUES ('alice', 'alice-main', 'offer-adopted-half', 554, 'Fire rune', 1, 100, 0, 10, 'BUYING', 1, 'adopted', 'BUYING')`,
		"observation unresolved_reason outside the enum": `INSERT INTO ge_offer_observations (user_id, character_id, event_id, offer_uuid, offer_seq,
			observed_at_ms, qty_filled, state, kind, received_at_ms, unresolved_reason)
			VALUES ('alice', 'alice-main', 'ev-bad-reason', 'offer-a', 0, 1, 0, 'BUYING', 'posted', 1, 'guessed')`,
		"observation submitted_parent without an unresolved_reason": `INSERT INTO ge_offer_observations (user_id, character_id, event_id, offer_uuid, offer_seq,
			observed_at_ms, qty_filled, state, kind, received_at_ms, submitted_parent)
			VALUES ('alice', 'alice-main', 'ev-bad-parent', 'offer-a', 0, 1, 0, 'BUYING', 'posted', 1, '{}')`,
		"observation submitted_parent that is not JSON": `INSERT INTO ge_offer_observations (user_id, character_id, event_id, offer_uuid, offer_seq,
			observed_at_ms, qty_filled, state, kind, received_at_ms, unresolved_reason, submitted_parent)
			VALUES ('alice', 'alice-main', 'ev-bad-parent-json', 'offer-a', 0, 1, 0, 'BUYING', 'posted', 1, 'identity_mismatch', 'not json')`,
		"observation submitted_parent over 4096 bytes": `INSERT INTO ge_offer_observations (user_id, character_id, event_id, offer_uuid, offer_seq,
			observed_at_ms, qty_filled, state, kind, received_at_ms, unresolved_reason, submitted_parent)
			VALUES ('alice', 'alice-main', 'ev-big-parent', 'offer-a', 0, 1, 0, 'BUYING', 'posted', 1, 'identity_mismatch',
			        '"' || hex(zeroblob(2048)) || '"')`,
		"observation null qty_filled on a non-departed kind": `INSERT INTO ge_offer_observations (user_id, character_id, event_id, offer_uuid, offer_seq,
			observed_at_ms, qty_filled, state, kind, received_at_ms)
			VALUES ('alice', 'alice-main', 'ev-null-qty', 'offer-a', 0, 1, NULL, 'BUYING', 'fill_change', 1)`,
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

// TestOfferPairingTargetIsADistinctCountedOffer pins the schema rule that a
// paired Offer names another, counted Offer: raw SQL cannot link an Offer to
// itself or build a chain in either direction, and a valid pairing still
// stores.
func TestOfferPairingTargetIsADistinctCountedOffer(t *testing.T) {
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	for _, uuid := range []string{"counted", "duplicate", "ambiguous", "fresh", "other"} {
		seedOffer(t, j, "alice", uuid)
	}
	for _, step := range []string{
		`UPDATE ge_offers SET pairing = 'paired', duplicate_of = 'counted' WHERE uuid = 'duplicate'`,
		`UPDATE ge_offers SET pairing = 'ambiguous' WHERE uuid = 'ambiguous'`,
		`INSERT INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price,
			qty_filled, qty_total, state, imported_at_ms, pairing, duplicate_of)
			VALUES ('alice', 'alice-main', 'inserted-duplicate', 554, 'Fire rune', 1, 100, 0, 10, 'BUYING', 1, 'paired', 'other')`,
	} {
		if _, err := j.db.Exec(step); err != nil {
			t.Fatalf("valid pairing %q refused: %v", step, err)
		}
	}

	insert := func(uuid, target string) string {
		return `INSERT INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price,
			qty_filled, qty_total, state, imported_at_ms, pairing, duplicate_of)
			VALUES ('alice', 'alice-main', '` + uuid + `', 554, 'Fire rune', 1, 100, 0, 10, 'BUYING', 1, 'paired', '` + target + `')`
	}
	replace := func(uuid, pairing, duplicateOf string) string {
		return `INSERT OR REPLACE INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price,
			qty_filled, qty_total, state, imported_at_ms, pairing, duplicate_of)
			VALUES ('alice', 'alice-main', '` + uuid + `', 554, 'Fire rune', 1, 100, 0, 10, 'BUYING', 1, '` + pairing + `', ` + duplicateOf + `)`
	}
	const target, counted = "needs a distinct counted Offer", "stays counted"
	cases := map[string]struct{ statement, refusal string }{
		"pair an Offer with itself": {
			`UPDATE ge_offers SET pairing = 'paired', duplicate_of = 'fresh' WHERE uuid = 'fresh'`, target},
		"insert an Offer paired with itself":      {insert("self", "self"), target},
		"pair an Offer with a duplicate":          {`UPDATE ge_offers SET pairing = 'paired', duplicate_of = 'duplicate' WHERE uuid = 'fresh'`, target},
		"insert an Offer paired with a duplicate": {insert("chained", "duplicate"), target},
		"pair an Offer with an ambiguous Offer":   {`UPDATE ge_offers SET pairing = 'paired', duplicate_of = 'ambiguous' WHERE uuid = 'fresh'`, target},
		"pair a counted target with another Offer": {
			`UPDATE ge_offers SET pairing = 'paired', duplicate_of = 'fresh' WHERE uuid = 'counted'`, counted},
		"mark a counted target ambiguous": {
			`UPDATE ge_offers SET pairing = 'ambiguous' WHERE uuid = 'counted'`, counted},
		"replace a counted target as ambiguous": {
			replace("counted", "ambiguous", "NULL"), counted},
		"replace a counted target as counted": {
			replace("counted", "none", "NULL"), "cannot be replaced"},
		"replace an established pair as counted": {
			replace("duplicate", "none", "NULL"), "pairing is set once"},
		"replace an established pair with another target": {
			replace("duplicate", "paired", "'other'"), "pairing is set once"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := j.db.Exec(tc.statement); err == nil {
				t.Fatal("expected the pairing to be refused by a trigger")
			} else if !strings.Contains(err.Error(), tc.refusal) {
				t.Errorf("expected %q, got: %v", tc.refusal, err)
			}
		})
	}
	if got := dumpRows(t, j, `SELECT uuid, pairing, COALESCE(duplicate_of, '-') FROM ge_offers ORDER BY uuid`); got !=
		"ambiguous ambiguous -|counted none -|duplicate paired counted|fresh none -|inserted-duplicate paired other|other none -" {
		t.Errorf("offers = %q, want every refused pairing to leave its rows unchanged", got)
	}
}

func TestOfferKeyMoveIntoVacatedPairingTarget(t *testing.T) {
	for _, tc := range []struct{ name, move string }{
		{"self link", "uuid='b'"},
		{"chain", "uuid='c'"},
		{"ambiguous target from another character", "character_id='alice-second'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := newTestJournal(t)
			alice := newTestAccount(t, j, "alice")
			characterPortfolio(t, alice, "alice-second")
			for _, uuid := range []string{"a", "b", "c", "d"} {
				seedOffer(t, j, "alice", uuid)
			}
			seedOfferFor(t, j, "alice", "alice-second", "a")
			if _, err := j.db.Exec(`UPDATE ge_offers SET pairing='paired',
				duplicate_of=CASE uuid WHEN 'b' THEN 'a' ELSE 'd' END WHERE uuid IN ('b','c');
				UPDATE ge_offers SET pairing='ambiguous' WHERE character_id='alice-second'`); err != nil {
				t.Fatal(err)
			}

			// Vacate the target first, then move a non-counted Offer into its key.
			_, err := j.db.Exec(`UPDATE ge_offers SET character_id='alice-main',
				uuid=CASE WHEN character_id='alice-main' AND uuid='a' THEN 'z' ELSE 'a' END
				WHERE CASE WHEN character_id='alice-main' AND uuid='a' THEN 1 ELSE ` + tc.move + " END")
			if err == nil || !strings.Contains(err.Error(), "stays counted") {
				t.Fatalf("move into referenced key = %v, want pairing guard refusal", err)
			}
		})
	}
}

// TestOfferKeyReplacementPreservesPairingFacts covers UPDATE OR REPLACE,
// whose conflicting row is deleted without running the INSERT pairing guards.
func TestOfferKeyReplacementPreservesPairingFacts(t *testing.T) {
	for _, tc := range []struct {
		name, replacement string
	}{
		{"referenced counted target", `UPDATE OR REPLACE ge_offers SET uuid='target', pairing='paired', duplicate_of='other' WHERE uuid='source'`},
		{"established pair", `UPDATE OR REPLACE ge_offers SET uuid='duplicate' WHERE uuid='source'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := newTestJournal(t)
			newTestAccount(t, j, "alice")
			for _, uuid := range []string{"target", "duplicate", "source", "other"} {
				seedOffer(t, j, "alice", uuid)
			}
			if _, err := j.db.Exec(`UPDATE ge_offers SET pairing='paired', duplicate_of='target' WHERE uuid='duplicate'`); err != nil {
				t.Fatal(err)
			}
			if tc.name == "referenced counted target" {
				if _, err := j.db.Exec(`UPDATE ge_offers SET pairing='paired', duplicate_of='other' WHERE uuid='source'`); err != nil {
					t.Fatal(err)
				}
			}
			ctx := context.Background()
			conn, err := j.db.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			var foreignKeys int
			if err := conn.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&foreignKeys); err != nil || foreignKeys != 1 {
				t.Fatalf("foreign_keys = %d, %v; want enabled", foreignKeys, err)
			}
			if _, err := conn.ExecContext(ctx, tc.replacement); err == nil || !strings.Contains(err.Error(), "pairing target or established pair cannot be replaced") {
				t.Fatalf("key replacement = %v; want pairing guard refusal", err)
			}
			want := "duplicate paired target|other none -|source none -|target none -"
			if tc.name == "referenced counted target" {
				want = "duplicate paired target|other none -|source paired other|target none -"
			}
			if got := dumpRows(t, j, `SELECT uuid, pairing, COALESCE(duplicate_of, '-') FROM ge_offers ORDER BY uuid`); got != want {
				t.Fatalf("offers after refused replacement = %q, want %q", got, want)
			}
			var violation string
			if err := conn.QueryRowContext(ctx, `PRAGMA foreign_key_check`).Scan(&violation); err != sql.ErrNoRows {
				t.Fatalf("foreign_key_check = %q, %v; want no violations", violation, err)
			}
		})
	}
}

// TestPairedOfferOwnershipMoveRequiresCountedTarget exercises raw SQL moves
// after pairing was established, including a move across Accounts.
func TestPairedOfferOwnershipMoveRequiresCountedTarget(t *testing.T) {
	for _, tc := range []struct {
		name, destinationUser, destinationCharacter string
		destinationPairing                          string
		accepted                                    bool
	}{
		{"character with ambiguous target", "alice", "alice-alt", "ambiguous", false},
		{"account with ambiguous target", "bob", "bob-main", "ambiguous", false},
		{"character with counted target", "alice", "alice-alt", "none", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := newTestJournal(t)
			alice := newTestAccount(t, j, "alice")
			characterPortfolio(t, alice, "alice-alt")
			newTestAccount(t, j, "bob")
			seedOfferFor(t, j, "alice", "alice-main", "target")
			seedOfferFor(t, j, "alice", "alice-main", "duplicate")
			if _, err := j.db.Exec(`UPDATE ge_offers SET pairing='paired', duplicate_of='target'
                WHERE user_id='alice' AND character_id='alice-main' AND uuid='duplicate'`); err != nil {
				t.Fatal(err)
			}
			seedOfferFor(t, j, tc.destinationUser, tc.destinationCharacter, "target")
			if tc.destinationPairing == "ambiguous" {
				if _, err := j.db.Exec(`UPDATE ge_offers SET pairing='ambiguous'
                    WHERE user_id=? AND character_id=? AND uuid='target'`, tc.destinationUser, tc.destinationCharacter); err != nil {
					t.Fatal(err)
				}
			}
			_, err := j.db.Exec(`UPDATE ge_offers SET user_id=?, character_id=?
                WHERE user_id='alice' AND character_id='alice-main' AND uuid='duplicate'`, tc.destinationUser, tc.destinationCharacter)
			if tc.accepted {
				if err != nil {
					t.Fatalf("valid paired Offer move refused: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "needs a distinct counted Offer") {
				t.Fatalf("invalid paired Offer move = %v, want pairing target refusal", err)
			}
			wantUser, wantCharacter := "alice", "alice-main"
			if tc.accepted {
				wantUser, wantCharacter = tc.destinationUser, tc.destinationCharacter
			}
			var user, character, pairing, duplicateOf string
			if err := j.db.QueryRow(`SELECT user_id, character_id, pairing, duplicate_of FROM ge_offers WHERE uuid='duplicate'`).
				Scan(&user, &character, &pairing, &duplicateOf); err != nil {
				t.Fatal(err)
			}
			if user != wantUser || character != wantCharacter || pairing != "paired" || duplicateOf != "target" {
				t.Fatalf("moved Offer = %s/%s %s/%s, want %s/%s paired/target", user, character, pairing, duplicateOf, wantUser, wantCharacter)
			}
			var violation string
			if err := j.db.QueryRow(`PRAGMA foreign_key_check`).Scan(&violation); err != sql.ErrNoRows {
				t.Fatalf("foreign_key_check = %q, %v; want no violations", violation, err)
			}
		})
	}
}

// TestOfferEvidenceFactsMoveOneWay pins the schema triggers behind
// immutable origin, one-way departed and set-once pairing, and the
// immutable observation ledger: raw SQL that reverses one is refused, and
// the forward moves the merge needs still succeed.
func TestOfferEvidenceFactsMoveOneWay(t *testing.T) {
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	seedOffer(t, j, "alice", "offer-a")
	seedOffer(t, j, "alice", "offer-b")
	seedOffer(t, j, "alice", "offer-c")
	if _, err := j.db.Exec(`INSERT INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price,
		qty_filled, qty_total, state, imported_at_ms, origin, first_state, first_qty_filled)
		VALUES ('alice', 'alice-main', 'offer-d', 554, 'Fire rune', 1, 100, 5, 10, 'BUYING', 1, 'adopted', 'BUYING', 2)`); err != nil {
		t.Fatalf("seed adopted offer: %v", err)
	}

	// Forward moves run in order, since later refusals depend on them.
	for _, step := range []struct{ name, statement string }{
		{"rewrite origin to its own value", `UPDATE ge_offers SET origin = 'imported' WHERE uuid = 'offer-a'`},
		{"depart an Offer", `UPDATE ge_offers SET departed = 1 WHERE uuid = 'offer-a'`},
		{"re-assert departed", `UPDATE ge_offers SET departed = 1 WHERE uuid = 'offer-a'`},
		{"pair an Offer", `UPDATE ge_offers SET pairing = 'paired', duplicate_of = 'offer-a' WHERE uuid = 'offer-b'`},
		{"mark an Offer ambiguous", `UPDATE ge_offers SET pairing = 'ambiguous' WHERE uuid = 'offer-c'`},
		{"update a paired Offer's progress", `UPDATE ge_offers SET qty_filled = 5 WHERE uuid = 'offer-b'`},
		{"advance an adopted Offer's row", `UPDATE ge_offers SET qty_filled = 8 WHERE uuid = 'offer-d'`},
		{"re-assert establishing progress", `UPDATE ge_offers SET first_state = 'BUYING', first_qty_filled = 2 WHERE uuid = 'offer-d'`},
	} {
		if _, err := j.db.Exec(step.statement); err != nil {
			t.Fatalf("%s: expected the forward move to succeed, got: %v", step.name, err)
		}
	}
	if _, err := j.db.Exec(`INSERT INTO ge_offer_observations (user_id, character_id, event_id, offer_uuid, offer_seq,
		observed_at_ms, qty_filled, state, kind, received_at_ms)
		VALUES ('alice', 'alice-main', 'ev-1', 'offer-a', 0, 1, 0, 'BUYING', 'posted', 1),
		       ('alice', 'alice-main', 'ev-2', 'offer-c', 0, 1, 0, 'BUYING', 'posted', 1)`); err != nil {
		t.Fatalf("seed observations: %v", err)
	}

	cases := map[string]struct{ statement, refusal string }{
		"change origin": {
			`UPDATE ge_offers SET origin = 'posted' WHERE uuid = 'offer-a'`,
			"origin is immutable"},
		"clear departed": {
			`UPDATE ge_offers SET departed = 0 WHERE uuid = 'offer-a'`,
			"departed cannot be cleared"},
		"unpair a paired Offer": {
			`UPDATE ge_offers SET pairing = 'none', duplicate_of = NULL WHERE uuid = 'offer-b'`,
			"pairing is set once"},
		"repoint a paired Offer's duplicate_of": {
			`UPDATE ge_offers SET duplicate_of = 'offer-c' WHERE uuid = 'offer-b'`,
			"pairing is set once"},
		"resolve an ambiguous Offer": {
			`UPDATE ge_offers SET pairing = 'paired', duplicate_of = 'offer-a' WHERE uuid = 'offer-c'`,
			"pairing is set once"},
		"rewrite establishing fill": {
			`UPDATE ge_offers SET first_qty_filled = 8 WHERE uuid = 'offer-d'`,
			"first_progress is set once"},
		"rewrite establishing state": {
			`UPDATE ge_offers SET first_state = 'BOUGHT' WHERE uuid = 'offer-d'`,
			"first_progress is set once"},
		"rewrite an observation": {
			`UPDATE ge_offer_observations SET qty_filled = 3 WHERE event_id = 'ev-1'`,
			"rows are immutable"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := j.db.Exec(tc.statement); err == nil {
				t.Fatal("expected the update to be refused by a trigger")
			} else if !strings.Contains(err.Error(), tc.refusal) {
				t.Errorf("expected %q, got: %v", tc.refusal, err)
			}
		})
	}

	// An Offer's cascade still removes its observations: the ledger is
	// immutable, not undeletable.
	if _, err := j.db.Exec(`DELETE FROM ge_offers WHERE user_id = 'alice' AND uuid = 'offer-c'`); err != nil {
		t.Fatalf("delete offer-c: %v", err)
	}
	var remaining int
	if err := j.db.QueryRow(`SELECT COUNT(*) FROM ge_offer_observations
		WHERE user_id = 'alice' AND offer_uuid = 'offer-c'`).Scan(&remaining); err != nil {
		t.Fatalf("count offer-c observations: %v", err)
	}
	if remaining != 0 {
		t.Errorf("offer-c observations after delete = %d, want 0", remaining)
	}
}

// TestEveryPersonalTableRequiresAnOwner pins that no personal row can exist
// without a user_id, whatever route it came in by.
func TestEveryPersonalTableRequiresAnOwner(t *testing.T) {
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	runID := mustRecordRecommendation(t, alice, mkRun(1_000))
	seedOffer(t, j, "alice", "offer-a")

	cases := map[string]string{
		"recommendations": `INSERT INTO recommendations (user_id, character_id, created_at_ms, source, git_sha, semantics, config_json)
			VALUES (NULL, 'nobody-main', 1, 'cli', 'sha', 1, '{}')`,
		"suggestions": `INSERT INTO suggestions (user_id, character_id, recommendation_id, item_id, name, buy_price, sell_price, qty,
			net_unit, e_profit, p_buy, p_sell, q, horizon_hours)
			VALUES (NULL, 'nobody-main', ` + fmt.Sprint(runID) + `, 1, 'X', 100, 110, 10, 8, 80, 0.9, 0.9, 0.1, 4)`,
		"decisions": `INSERT INTO decisions (user_id, character_id, decided_at_ms, recommendation_id, item_id, action, buy, sell, qty, net_unit, decision_id)
			VALUES (NULL, 'nobody-main', 1, ` + fmt.Sprint(runID) + `, 1, 'accept', 100, 110, 10, 8, 'd-1')`,
		"ge_offers": `INSERT INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price,
			qty_filled, qty_total, state, imported_at_ms)
			VALUES (NULL, 'nobody-main', 'offer-x', 554, 'Fire rune', 1, 100, 0, 10, 'BUYING', 1)`,
		"ge_offer_observations": `INSERT INTO ge_offer_observations (user_id, character_id, event_id, offer_uuid, offer_seq,
			observed_at_ms, qty_filled, state, kind, received_at_ms)
			VALUES (NULL, 'nobody-main', 'ev-x', 'offer-a', 0, 1, 0, 'BUYING', 'posted', 1)`,
		"flip_overrides": `INSERT INTO flip_overrides (user_id, character_id, uuid, override, updated_at_ms)
			VALUES (NULL, 'nobody-main', 'offer-a', 'not_flip', 1)`,
		"notified_fills": `INSERT INTO notified_fills (user_id, character_id, uuid, notified_at_ms) VALUES (NULL, 'nobody-main', 'offer-a', 1)`,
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
		`INSERT INTO suggestions (user_id, character_id, recommendation_id, item_id, name, buy_price, sell_price, qty,
		                          net_unit, e_profit, p_buy, p_sell, q, horizon_hours)
		 VALUES ('alice', 'alice-main', 999999, 1, 'Orphan', 100, 110, 10, 8, 80, 0.9, 0.9, 0.1, 4)`,
	); err == nil {
		t.Fatal("expected an orphan suggestion insert on a second pooled connection to be rejected")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "FOREIGN KEY") {
		t.Errorf("expected a foreign key error, got: %v", err)
	}
}

// -- observation uniqueness ---------------------------------------------------

// TestObservationUniquenessRules pins the two partial unique
// indexes that stand in for a single table-wide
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

	insert := func(eventID string, deviceID any, seq int64) error {
		_, err := j.db.Exec(
			`INSERT INTO ge_offer_observations (user_id, character_id, event_id, device_id, offer_uuid, offer_seq,
			                                    observed_at_ms, qty_filled, state, kind, received_at_ms)
			 VALUES ('alice', 'alice-main', ?, ?, 'offer-a', ?, 1, 0, 'BUYING', 'posted', 1)`,
			eventID, deviceID, seq,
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

	if err := insert("ev-null-0", nil, 0); err != nil {
		t.Fatalf("seed null-device offer_seq 0: %v", err)
	}
	if err := insert("ev-null-0-again", nil, 0); err == nil {
		t.Fatal("expected a repeated null-device (offer_uuid, offer_seq) to be rejected")
	} else if !strings.Contains(strings.ToUpper(err.Error()), "UNIQUE") {
		t.Errorf("expected a UNIQUE constraint error, got: %v", err)
	}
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

func TestReadOnlySnapshotRejectsWALChangeDuringCopy(t *testing.T) {
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	path := j.JournalPath
	dbBefore, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	walBefore, err := os.Stat(path + "-wal")
	if err != nil {
		t.Fatal(err)
	}
	copyFile := func(src, dst string) error {
		if err := copyReadOnlyFile(src, dst); err != nil {
			return err
		}
		if src == path {
			_, err := j.db.Exec(`UPDATE users SET display_name='changed during copy' WHERE user_id='alice'`)
			return err
		}
		return nil
	}
	if _, _, err := stageReadOnlyJournal(path, dbBefore, walBefore, copyFile); err == nil || !strings.Contains(err.Error(), "changed during preview copy") {
		t.Fatalf("stage after source WAL changed = %v, want retry error", err)
	}
}
