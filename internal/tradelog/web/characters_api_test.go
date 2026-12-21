package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

// GET /api/characters over the same shared journal detection writes to.

const altCharacterID = "11111111-1111-4111-8111-111111111111"

func getCharacters(t *testing.T, c *authClient) charactersResponse {
	t.Helper()
	rr := c.do(http.MethodGet, "/api/characters", nil, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/characters = %d: %s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	return decode[charactersResponse](t, rr.Body.Bytes())
}

func TestListCharactersIsEmptyWithFreeCapacityForAnAccountWithNone(t *testing.T) {
	srv := newDetectionServers(t)
	seedCredential(t, srv.a.journalPath, detectOwnerA, "list-empty@example.com", authTestPassword, "active", true)

	rr := loginAs(t, srv.a, "list-empty@example.com").do(http.MethodGet, "/api/characters", nil, nil)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"characters":[]`) {
		t.Fatalf("GET /api/characters = %d %s, want 200 with an empty list rather than null", rr.Code, rr.Body.String())
	}
	got := decode[charactersResponse](t, rr.Body.Bytes())
	if got.SlotCapacity != 1 || got.SlotsAssigned != 0 {
		t.Errorf("capacity/assigned = %d/%d, want the unlinked free slot as 1/0", got.SlotCapacity, got.SlotsAssigned)
	}
}

func TestListCharactersReturnsTheCharacterDTOWithCapacityAndOccupancy(t *testing.T) {
	srv := newDetectionServers(t)
	token := detectionBearer(t, srv.a, detectOwnerA, "list-a@example.com", "")
	main := detectOK(t, srv.a, token, detectionBody(distinctiveHash, "Main", "member")).Character
	db := openJournalFile(t, srv.a.journalPath)
	if _, err := db.Exec(`INSERT INTO characters (character_id, user_id, account_hash, membership, linked_at_ms)
		VALUES (?, ?, 1002, 'unknown', ?)`, altCharacterID, string(detectOwnerA), main.LinkedAtMs+1); err != nil {
		t.Fatal(err)
	}

	got := getCharacters(t, loginAs(t, srv.b, "list-a@example.com"))
	if len(got.Characters) != 2 || got.SlotCapacity != 1 || got.SlotsAssigned != 1 {
		t.Fatalf("list = %+v, want two Characters on one slot, assigned", got)
	}
	first, second := got.Characters[0], got.Characters[1]
	if first.AccessDecision.State != "free" || !first.AccessDecision.AllowsAdvice() ||
		second.AccessDecision.State != "inactive" || second.AccessDecision.Reason == nil || *second.AccessDecision.Reason != "no_capacity" || second.AccessDecision.AllowsAdvice() {
		t.Errorf("policy decisions = %+v and %+v, want free advice and inactive no_capacity", first.AccessDecision, second.AccessDecision)
	}
	if first.CharacterID != main.CharacterID || first.DisplayLabel != "Main" || !first.IsPrimary ||
		first.Access != "active" || first.SlotKind == nil || *first.SlotKind != "free" ||
		first.Membership != "member" || first.MembershipObservedAtMs == nil || first.ReassignmentDeadlineMs != nil {
		t.Errorf("Primary Character = %+v, want the active, Primary member on the free slot", first)
	}
	if second.CharacterID != altCharacterID || second.DisplayLabel != journal.NeutralCharacterLabel || second.IsPrimary ||
		second.Access != "no_capacity" || second.SlotKind != nil || second.Membership != "unknown" ||
		second.MembershipObservedAtMs != nil {
		t.Errorf("second Character = %+v, want the unnamed, inactive Character without capacity", second)
	}
}

func TestListCharactersCountsPurchasedCapacity(t *testing.T) {
	srv := newDetectionServers(t)
	token := detectionBearer(t, srv.a, detectOwnerA, "list-paid@example.com", "")
	detectOK(t, srv.a, token, detectionBody("1001", "Main", "member"))
	db := openJournalFile(t, srv.a.journalPath)
	if _, err := db.Exec(`INSERT INTO character_slots (slot_id, user_id, kind, created_at_ms)
		VALUES ('bought', ?, 'purchased', 1)`, string(detectOwnerA)); err != nil {
		t.Fatal(err)
	}
	// The second Character is released, so it is inactive with capacity free.
	if _, err := db.Exec(`INSERT INTO characters (character_id, user_id, account_hash, membership, linked_at_ms)
		VALUES (?, ?, 1002, 'unknown', 1)`, altCharacterID, string(detectOwnerA)); err != nil {
		t.Fatal(err)
	}

	got := getCharacters(t, loginAs(t, srv.a, "list-paid@example.com"))
	if got.SlotCapacity != 2 || got.SlotsAssigned != 1 {
		t.Errorf("capacity/assigned = %d/%d, want 2/1", got.SlotCapacity, got.SlotsAssigned)
	}
	for _, c := range got.Characters {
		if c.CharacterID == altCharacterID && c.Access != "unassigned" {
			t.Errorf("inactive Character beside open capacity = %q, want unassigned", c.Access)
		}
	}
}

func TestListCharactersNeverShowsAnotherAccountsCharacters(t *testing.T) {
	srv := newDetectionServers(t)
	tokenA := detectionBearer(t, srv.a, detectOwnerA, "own-a@example.com", "")
	tokenB := detectionBearer(t, srv.a, detectOwnerB, "own-b@example.com", "")
	a := detectOK(t, srv.a, tokenA, detectionBody(distinctiveHash, "Alpha", "member")).Character
	b := detectOK(t, srv.a, tokenB, detectionBody(distinctiveHash, "Bravo", "f2p")).Character

	for _, tc := range []struct {
		email string
		want  string
		other string
	}{{"own-a@example.com", a.CharacterID, b.CharacterID}, {"own-b@example.com", b.CharacterID, a.CharacterID}} {
		rr := loginAs(t, srv.b, tc.email).do(http.MethodGet, "/api/characters", nil, nil)
		got := decode[charactersResponse](t, rr.Body.Bytes())
		if len(got.Characters) != 1 || got.Characters[0].CharacterID != tc.want {
			t.Errorf("%s sees %+v, want only its own Character %s", tc.email, got.Characters, tc.want)
		}
		if strings.Contains(rr.Body.String(), tc.other) || strings.Contains(rr.Body.String(), distinctiveHash) {
			t.Errorf("%s response leaks another Account's Character or the account hash: %s", tc.email, rr.Body.String())
		}
	}
}

func TestListCharactersRequiresAVerifiedBrowser(t *testing.T) {
	srv := newDetectionServers(t)
	token := detectionBearer(t, srv.a, detectOwnerA, "list-policy@example.com", "")
	pendingID := auth.UserID("c4c4c4c4-c4c4-4c4c-8c4c-c4c4c4c4c4c4")
	seedCredential(t, srv.a.journalPath, pendingID, "list-pending@example.com", authTestPassword, "pending", false)

	unauthenticated := newAuthClient(t, srv.a)
	if rr := unauthenticated.do(http.MethodGet, "/api/characters", nil, nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("unauthenticated = %d, want 401", rr.Code)
	}
	if rr := loginAs(t, srv.a, "list-pending@example.com").do(http.MethodGet, "/api/characters", nil, nil); rr.Code != http.StatusForbidden {
		t.Errorf("unverified Account = %d, want 403", rr.Code)
	}
	if rr := loginAs(t, srv.a, "list-policy@example.com").do(http.MethodGet, "/api/characters?all=1", nil, nil); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("query string = %d, want 422", rr.Code)
	}
	req := pluginRequest(http.MethodGet, "/api/characters", nil, token)
	rr := httptest.NewRecorder()
	srv.a.SecureHandler().ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("Plugin bearer = %d, want 401", rr.Code)
	}
}
