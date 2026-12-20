package journal

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// The Character tables' guarantees that hold even for SQL that bypasses the
// repository. Detection behavior is covered at the HTTP seam
// (internal/tradelog/web/character_detection_api_test.go).

func detectFirst(t *testing.T, u *UserJournal, hash string) *Character {
	t.Helper()
	h, err := ParseAccountHash(hash)
	if err != nil {
		t.Fatal(err)
	}
	res, err := u.Characters().Detect(context.Background(), CharacterDetection{AccountHash: h, Membership: MembershipUnknown, NowMs: 10})
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if res.Outcome != DetectionAssigned || !res.Linked {
		t.Fatalf("first detection = %+v, want a new assigned link", res)
	}
	return res.Character
}

func TestInactiveCharacterUsesEarliestOccupiedBlockingDeadline(t *testing.T) {
	soon, later := int64(200), int64(300)
	state := slotState{nowMs: 100, freeExists: true, slots: []CharacterSlot{
		{Kind: SlotFree, CharacterID: "free-holder"},
		{Kind: SlotPurchased, CharacterID: "holder-one", LastCharacterID: "holder-one", CooldownEndsAtMs: &later},
		{Kind: SlotPurchased, CharacterID: "holder-two", LastCharacterID: "holder-two", CooldownEndsAtMs: &soon},
	}}
	access, deadline := state.access("previous-holder")
	if access != AccessNoCapacity || deadline == nil || *deadline != soon {
		t.Errorf("inactive access = %s, deadline %v; want no_capacity and %d", access, deadline, soon)
	}
}

func TestInactiveCharacterUsesEarliestBlockingDeadlineAcrossOpenAndOccupiedSlots(t *testing.T) {
	soon, later := int64(200), int64(300)
	state := slotState{nowMs: 100, freeExists: true, slots: []CharacterSlot{
		{Kind: SlotFree, CharacterID: "free-holder"},
		{Kind: SlotPurchased, LastCharacterID: "former-holder", CooldownEndsAtMs: &later},
		{Kind: SlotPurchased, CharacterID: "paid-holder", LastCharacterID: "paid-holder", CooldownEndsAtMs: &soon},
	}}
	access, deadline := state.access("previous-holder")
	if access != AccessCooldown || deadline == nil || *deadline != soon {
		t.Errorf("inactive access = %s, deadline %v; want cooldown and %d", access, deadline, soon)
	}
}

func TestCharacterTablesRefuseCrossAccountReferences(t *testing.T) {
	j := newTestJournal(t)
	a := newTestAccount(t, j, "acct-a")
	b := newTestAccount(t, j, "acct-b")
	charA := detectFirst(t, a, "1001")
	detectFirst(t, b, "2002")
	var slotB string
	if err := j.db.QueryRow(`SELECT slot_id FROM character_slots WHERE user_id = 'acct-b'`).Scan(&slotB); err != nil {
		t.Fatal(err)
	}

	for name, stmt := range map[string]string{
		"assign A's Character to B's slot": fmt.Sprintf(`INSERT INTO character_assignments
			(assignment_id, user_id, slot_id, character_id, assigned_at_ms) VALUES ('x', 'acct-b', '%s', '%s', 1)`, slotB, charA.CharacterID),
		"make A's Character B's Primary": fmt.Sprintf(`UPDATE primary_characters SET character_id = '%s' WHERE user_id = 'acct-b'`, charA.CharacterID),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := j.db.Exec(stmt); err == nil {
				t.Fatal("the schema accepted a reference across Accounts")
			}
		})
	}
}

func TestCharacterCapacityInvariantsHoldInTheSchema(t *testing.T) {
	j := newTestJournal(t)
	a := newTestAccount(t, j, "acct-a")
	b := newTestAccount(t, j, "acct-b")
	first := detectFirst(t, a, "1001")
	if _, err := j.db.Exec(`INSERT INTO characters (character_id, user_id, account_hash, membership, linked_at_ms)
		VALUES ('second', 'acct-a', 1002, 'unknown', 2)`); err != nil {
		t.Fatal(err)
	}
	if _, err := j.db.Exec(`INSERT INTO character_slots (slot_id, user_id, kind, created_at_ms)
		VALUES ('bought', 'acct-a', 'purchased', 2)`); err != nil {
		t.Fatal(err)
	}
	var free string
	if err := j.db.QueryRow(`SELECT slot_id FROM character_slots WHERE user_id = 'acct-a' AND kind = 'free'`).Scan(&free); err != nil {
		t.Fatal(err)
	}

	refused := map[string]string{
		"a second effective assignment for one Character": fmt.Sprintf(`INSERT INTO character_assignments
			(assignment_id, user_id, slot_id, character_id, assigned_at_ms) VALUES ('x', 'acct-a', 'bought', '%s', 3)`, first.CharacterID),
		"a second Character on one slot": fmt.Sprintf(`INSERT INTO character_assignments
			(assignment_id, user_id, slot_id, character_id, assigned_at_ms) VALUES ('x', 'acct-a', '%s', 'second', 3)`, free),
		"a second free slot": `INSERT INTO character_slots (slot_id, user_id, kind, created_at_ms) VALUES ('free2', 'acct-a', 'free', 3)`,
		"the same binding twice in one Account": `INSERT INTO characters (character_id, user_id, account_hash, membership, linked_at_ms)
			VALUES ('dup', 'acct-a', 1001, 'unknown', 3)`,
		"the unavailable hash": `INSERT INTO characters (character_id, user_id, account_hash, membership, linked_at_ms)
			VALUES ('none', 'acct-a', -1, 'unknown', 3)`,
		"a known membership without its observation time": `INSERT INTO characters (character_id, user_id, account_hash, membership, linked_at_ms)
			VALUES ('m', 'acct-a', 1003, 'member', 3)`,
		"a cooldown on the free slot": fmt.Sprintf(`UPDATE character_slots SET cooldown_ends_at_ms = 99 WHERE slot_id = '%s'`, free),
		"retiring the free slot":      fmt.Sprintf(`UPDATE character_slots SET retired_at_ms = 99 WHERE slot_id = '%s'`, free),
	}
	for name, stmt := range refused {
		t.Run(name, func(t *testing.T) {
			if _, err := j.db.Exec(stmt); err == nil {
				t.Fatal("the schema accepted it")
			}
		})
	}

	t.Run("an ended assignment frees the Character and the slot", func(t *testing.T) {
		if _, err := j.db.Exec(`UPDATE character_assignments SET ended_at_ms = 20 WHERE user_id = 'acct-a'`); err != nil {
			t.Fatal(err)
		}
		if _, err := j.db.Exec(fmt.Sprintf(`INSERT INTO character_assignments
			(assignment_id, user_id, slot_id, character_id, assigned_at_ms) VALUES ('again', 'acct-a', '%s', 'second', 21)`, free)); err != nil {
			t.Fatalf("a slot whose assignment ended must take another Character: %v", err)
		}
	})

	t.Run("another Account may bind the same identity", func(t *testing.T) {
		if c := detectFirst(t, b, "1001"); c.CharacterID == first.CharacterID {
			t.Error("two Accounts share one Character")
		}
	})
}

func TestParseAccountHashAcceptsOnlyCanonicalLongs(t *testing.T) {
	for _, ok := range []string{"0", "1", "-2", "9223372036854775807", "-9223372036854775808"} {
		if _, err := ParseAccountHash(ok); err != nil {
			t.Errorf("ParseAccountHash(%q) = %v, want accepted", ok, err)
		}
	}
	for _, bad := range []string{"", "-1", "-0", "01", "+5", " 5", "5 ", "1e3", "0x10", "1.0",
		"9223372036854775808", "-9223372036854775809"} {
		if _, err := ParseAccountHash(bad); err == nil {
			t.Errorf("ParseAccountHash(%q) accepted a non-canonical or unavailable hash", bad)
		}
	}
}

func TestAccountHashNeverFormatsItsValue(t *testing.T) {
	h, err := ParseAccountHash("7364519283746501928")
	if err != nil {
		t.Fatal(err)
	}
	detection := CharacterDetection{AccountHash: h, DisplayName: "Zezima", Membership: MembershipMember}
	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		if out := fmt.Sprintf(format, detection); strings.Contains(out, "7364519283746501928") {
			t.Errorf("%s printed the hash: %s", format, out)
		}
	}
	if out, err := json.Marshal(detection); err == nil {
		t.Errorf("a detection carrying a hash serialized: %s", out)
	}
}

func TestCharacterConnectionsRefuseCrossAccountAndHalfConfirmedRows(t *testing.T) {
	j := newTestJournal(t)
	a := newTestAccount(t, j, "acct-a")
	b := newTestAccount(t, j, "acct-b")
	charA := detectFirst(t, a, "1001")
	detectFirst(t, b, "2002")

	for name, stmt := range map[string]string{
		"confirm B's connection as A's Character": fmt.Sprintf(`INSERT INTO character_connections
			(handle_digest, user_id, account_hash, membership, created_at_ms, expires_at_ms, confirmed_at_ms, character_id, outcome)
			VALUES ('d1', 'acct-b', 3003, 'unknown', 1, 2, 1, '%s', 'inactive')`, charA.CharacterID),
		"a confirmation without its outcome": fmt.Sprintf(`INSERT INTO character_connections
			(handle_digest, user_id, account_hash, membership, created_at_ms, expires_at_ms, confirmed_at_ms, character_id)
			VALUES ('d2', 'acct-a', 3003, 'unknown', 1, 2, 1, '%s')`, charA.CharacterID),
		"an outcome without a confirmation": `INSERT INTO character_connections
			(handle_digest, user_id, account_hash, membership, created_at_ms, expires_at_ms, outcome)
			VALUES ('d3', 'acct-a', 3003, 'unknown', 1, 2, 'assigned')`,
		"the unavailable hash": `INSERT INTO character_connections
			(handle_digest, user_id, account_hash, membership, created_at_ms, expires_at_ms)
			VALUES ('d4', 'acct-a', -1, 'unknown', 1, 2)`,
		"no owner": `INSERT INTO character_connections
			(handle_digest, user_id, account_hash, membership, created_at_ms, expires_at_ms)
			VALUES ('d5', NULL, 3003, 'unknown', 1, 2)`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := j.db.Exec(stmt); err == nil {
				t.Fatal("the schema accepted it")
			}
		})
	}
}

func TestRetiredSlotRefusesAnOpenAssignment(t *testing.T) {
	j := newTestJournal(t)
	a := newTestAccount(t, j, "acct-a")
	detectFirst(t, a, "1001")
	if _, err := j.db.Exec(`INSERT INTO characters (character_id, user_id, account_hash, membership, linked_at_ms)
		VALUES ('second', 'acct-a', 1002, 'unknown', 2)`); err != nil {
		t.Fatal(err)
	}
	if _, err := j.db.Exec(`INSERT INTO character_slots (slot_id, user_id, kind, created_at_ms, retired_at_ms)
		VALUES ('retired', 'acct-a', 'purchased', 2, 5)`); err != nil {
		t.Fatal(err)
	}
	if _, err := j.db.Exec(`INSERT INTO character_assignments
		(assignment_id, user_id, slot_id, character_id, assigned_at_ms, ended_at_ms) VALUES ('history', 'acct-a', 'retired', 'second', 3, 5)`); err != nil {
		t.Fatalf("a retired slot must keep its ended assignment history: %v", err)
	}

	for name, stmt := range map[string]string{
		"a new open assignment": `INSERT INTO character_assignments
			(assignment_id, user_id, slot_id, character_id, assigned_at_ms) VALUES ('open', 'acct-a', 'retired', 'second', 6)`,
		"reopening an ended assignment": `UPDATE character_assignments SET ended_at_ms = NULL WHERE assignment_id = 'history'`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := j.db.Exec(stmt); err == nil {
				t.Fatal("the schema accepted an open assignment on a retired slot")
			}
		})
	}

	t.Run("a restored slot takes an assignment again", func(t *testing.T) {
		if _, err := j.db.Exec(`UPDATE character_slots SET retired_at_ms = NULL WHERE slot_id = 'retired'`); err != nil {
			t.Fatal(err)
		}
		if _, err := j.db.Exec(`INSERT INTO character_assignments
			(assignment_id, user_id, slot_id, character_id, assigned_at_ms) VALUES ('open', 'acct-a', 'retired', 'second', 6)`); err != nil {
			t.Fatalf("a restored slot must take an assignment: %v", err)
		}
	})

	t.Run("retiring a slot with an open assignment", func(t *testing.T) {
		if _, err := j.db.Exec(`UPDATE character_slots SET retired_at_ms = 7 WHERE slot_id = 'retired'`); err == nil {
			t.Fatal("the schema retired a slot that still has an open assignment")
		}
	})

	t.Run("retiring a slot after ending its assignment", func(t *testing.T) {
		tx, err := j.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err := tx.Exec(`UPDATE character_assignments SET ended_at_ms = 7 WHERE assignment_id = 'open'`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`UPDATE character_slots SET retired_at_ms = 7 WHERE slot_id = 'retired'`); err != nil {
			t.Fatalf("a slot whose assignment ended must retire: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	})
}
