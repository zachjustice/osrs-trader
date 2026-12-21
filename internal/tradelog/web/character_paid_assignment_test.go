package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal/journaltest"
)

func paidReassign(t *testing.T, c *authClient, characterID, slotID, holder string) *httptest.ResponseRecorder {
	t.Helper()
	body := `{"choice":"reassign","slot_id":"` + slotID + `"`
	if holder != "" {
		body += `,"replaces":"` + holder + `"`
	}
	return c.do(http.MethodPut, assignmentPath(characterID), []byte(body+`}`),
		map[string]string{"X-CSRF-Token": csrfFor(t, c), "Content-Type": "application/json"})
}

func TestPurchasedSlotSwitchClockSurvivesReleaseAndRetirement(t *testing.T) {
	srv := newDetectionServers(t)
	acct := newConnectionAccount(t, srv, detectOwnerA, "paid-assign@example.com")
	alt := linkInactive(t, srv, acct, "2001", "Alt")
	third := linkInactive(t, srv, acct, "3001", "Third")
	fourth := linkInactive(t, srv, acct, "4001", "Fourth")
	db := openJournalFile(t, srv.a.journalPath)
	journaltest.SeedPurchasedSlot(t, db, acct.owner, "paid-one", 2)
	journaltest.SeedPurchasedSlot(t, db, acct.owner, "paid-two", 2)

	first := assignmentOK(t, paidReassign(t, acct.browserA, alt.CharacterID, "paid-one", ""))
	if first.Character.ReassignmentDeadlineMs != nil || first.Character.SlotKind == nil || *first.Character.SlotKind != "purchased" {
		t.Fatalf("initial assignment = %+v, want purchased without a clock", first.Character)
	}
	assignmentOK(t, paidReassign(t, acct.browserA, third.CharacterID, "paid-two", ""))

	before := time.Now().UnixMilli()
	switched := assignmentOK(t, paidReassign(t, acct.browserB, fourth.CharacterID, "paid-one", alt.CharacterID))
	deadline := switched.Character.ReassignmentDeadlineMs
	if deadline == nil || *deadline < before+journal.ReassignmentCooldownMs ||
		*deadline > time.Now().UnixMilli()+journal.ReassignmentCooldownMs {
		t.Fatalf("first switch deadline = %v, want 30 days after commit", deadline)
	}
	if switched.ReplacedCharacterID == nil || *switched.ReplacedCharacterID != alt.CharacterID {
		t.Fatalf("first switch replaced = %v, want Alt", switched.ReplacedCharacterID)
	}
	listed := listCharacters(t, acct.browserA)
	if listed.Slots[0].Kind != "free" || listed.Slots[0].CooldownEndsAtMs != nil ||
		listed.Slots[2].SlotID != "paid-two" || listed.Slots[2].CooldownEndsAtMs != nil {
		t.Fatalf("free and independent paid slot clocks = %+v", listed.Slots)
	}
	refused := paidReassign(t, acct.browserA, alt.CharacterID, "paid-one", fourth.CharacterID)
	if refused.Code != http.StatusConflict || decode[cooldownErrorBody](t, refused.Body.Bytes()).ReassignmentDeadlineMs != *deadline {
		t.Fatalf("switch during cooldown = %d %s", refused.Code, refused.Body.String())
	}
	assignmentOK(t, releaseAssignment(t, acct.browserA, fourth.CharacterID))
	reconnected := assignmentOK(t, paidReassign(t, acct.browserA, fourth.CharacterID, "paid-one", ""))
	if reconnected.Character.ReassignmentDeadlineMs == nil || *reconnected.Character.ReassignmentDeadlineMs != *deadline {
		t.Fatalf("reconnect deadline = %v, want %d", reconnected.Character.ReassignmentDeadlineMs, *deadline)
	}
	journaltest.RetireSlot(t, db, acct.owner, "paid-one", time.Now().UnixMilli())
	if got := listCharacters(t, acct.browserA); got.SlotCapacity != 2 {
		t.Fatalf("retired capacity = %d, want free and paid-two", got.SlotCapacity)
	}
	journaltest.RestoreSlot(t, db, acct.owner, "paid-one")
	refused = paidReassign(t, acct.browserA, alt.CharacterID, "paid-one", "")
	if refused.Code != http.StatusConflict || decode[cooldownErrorBody](t, refused.Body.Bytes()).ReassignmentDeadlineMs != *deadline {
		t.Fatalf("restored cooldown = %d %s", refused.Code, refused.Body.String())
	}
	if _, err := db.Exec(`UPDATE character_slots SET cooldown_ends_at_ms = ? WHERE slot_id = 'paid-one'`, time.Now().UnixMilli()-1); err != nil {
		t.Fatal(err)
	}
	later := assignmentOK(t, paidReassign(t, acct.browserA, alt.CharacterID, "paid-one", ""))
	if later.Character.ReassignmentDeadlineMs == nil || *later.Character.ReassignmentDeadlineMs < time.Now().UnixMilli()+journal.ReassignmentCooldownMs-1000 {
		t.Fatalf("later switch deadline = %v, want a restarted clock", later.Character.ReassignmentDeadlineMs)
	}
}

func TestConfirmationHonorsNamedPurchasedSlotWithOtherCapacityOpen(t *testing.T) {
	srv := newDetectionServers(t)
	acct := newConnectionAccount(t, srv, detectOwnerA, "paid-confirm@example.com")
	alt := linkInactive(t, srv, acct, "2001", "Alt")
	db := openJournalFile(t, srv.a.journalPath)
	journaltest.SeedPurchasedSlot(t, db, acct.owner, "paid-one", 2)
	journaltest.SeedPurchasedSlot(t, db, acct.owner, "paid-two", 2)
	assignmentOK(t, paidReassign(t, acct.browserA, alt.CharacterID, "paid-one", ""))
	handle := pendingConnection(t, srv.a, acct.token, "3001", "Third", "member")
	preview := connectionOK(t, acct.browserA.do(http.MethodGet, "/api/character-connections/"+handle, nil, nil))
	if preview.Slots[1].HolderLabel == nil || *preview.Slots[1].HolderLabel != "Alt" {
		t.Fatalf("paid slot preview = %+v, want Alt named as the holder", preview.Slots[1])
	}
	rr := acct.browserA.do(http.MethodPost, "/api/character-connections/"+handle+"/confirm",
		[]byte(`{"choice":"reassign","slot_id":"paid-one","replaces":"`+alt.CharacterID+`"}`),
		map[string]string{"X-CSRF-Token": csrfFor(t, acct.browserA), "Content-Type": "application/json"})
	got := connectionOK(t, rr)
	if got.Outcome != "assigned" || got.Character == nil || got.Character.ReassignmentDeadlineMs == nil {
		t.Fatalf("explicit paid confirmation = %+v, want a switched purchased slot with a clock", got)
	}
	listed := listCharacters(t, acct.browserA)
	if listed.Slots[1].CharacterID == nil || *listed.Slots[1].CharacterID != got.Character.CharacterID || listed.Slots[2].CharacterID != nil {
		t.Fatalf("paid slots after confirmation = %+v, want named paid-one taken and paid-two open", listed.Slots)
	}
}
