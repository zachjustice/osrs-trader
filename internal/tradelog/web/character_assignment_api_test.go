package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// Assignment and Primary changes over one real journal shared by two server
// pools, on Accounts whose Characters were linked the way the Plugin and the
// confirmation page link them.

func assignmentPath(characterID string) string {
	return "/api/characters/" + characterID + "/assignment"
}

func putAssignment(t *testing.T, c *authClient, characterID, choice string) *httptest.ResponseRecorder {
	t.Helper()
	return c.do(http.MethodPut, assignmentPath(characterID), []byte(`{"choice":"`+choice+`"}`),
		map[string]string{"X-CSRF-Token": csrfFor(t, c), "Content-Type": "application/json"})
}

// freeReplace is a free replacement of the holder the caller previewed on the
// free slot.
func freeReplace(t *testing.T, c *authClient, characterID, holder string) *httptest.ResponseRecorder {
	t.Helper()
	return c.do(http.MethodPut, assignmentPath(characterID), []byte(`{"choice":"free_replace","replaces":"`+holder+`"}`),
		map[string]string{"X-CSRF-Token": csrfFor(t, c), "Content-Type": "application/json"})
}

func releaseAssignment(t *testing.T, c *authClient, characterID string) *httptest.ResponseRecorder {
	t.Helper()
	return c.do(http.MethodDelete, assignmentPath(characterID), nil, map[string]string{"X-CSRF-Token": csrfFor(t, c)})
}

func putPrimary(t *testing.T, c *authClient, characterID string) *httptest.ResponseRecorder {
	t.Helper()
	return c.do(http.MethodPut, "/api/me/primary-character", []byte(`{"character_id":"`+characterID+`"}`),
		map[string]string{"X-CSRF-Token": csrfFor(t, c), "Content-Type": "application/json"})
}

func assignmentOK(t *testing.T, rr *httptest.ResponseRecorder) characterAssignmentResponse {
	t.Helper()
	if rr.Code != http.StatusOK {
		t.Fatalf("assignment = %d: %s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	return decode[characterAssignmentResponse](t, rr.Body.Bytes())
}

// linkInactive confirms a detected identity on an Account without capacity,
// so it is linked and Inactive.
func linkInactive(t *testing.T, srv detectionServers, acct connectionAccount, hash, name string) characterJSON {
	t.Helper()
	got := connectionOK(t, confirmConnection(t, acct.browserA, pendingConnection(t, srv.a, acct.token, hash, name, "f2p")))
	if got.Outcome != "inactive" {
		t.Fatalf("confirming %s = %+v, want it linked and Inactive", name, got)
	}
	return *got.Character
}

// byID indexes the Account's Character list.
func byID(t *testing.T, c *authClient) (map[string]characterJSON, charactersResponse) {
	t.Helper()
	listed := listCharacters(t, c)
	out := map[string]characterJSON{}
	for _, ch := range listed.Characters {
		out[ch.CharacterID] = ch
	}
	return out, listed
}

func TestFreeReplacementSwapsTheFreeSlotInOneOperationWithoutACooldown(t *testing.T) {
	srv := newDetectionServers(t)
	acct := newConnectionAccount(t, srv, detectOwnerA, "free-replace@example.com")
	alt := linkInactive(t, srv, acct, "2001", "Alt")

	refused := putAssignment(t, acct.browserA, alt.CharacterID, "assign")
	if refused.Code != http.StatusConflict || decode[errorBody](t, refused.Body.Bytes()).Code != "no_capacity" {
		t.Fatalf("assigning without capacity = %d %s, want 409 no_capacity", refused.Code, refused.Body.String())
	}

	replaced := assignmentOK(t, freeReplace(t, acct.browserB, alt.CharacterID, acct.main.CharacterID))
	if replaced.Character.CharacterID != alt.CharacterID || replaced.Character.Access != "active" ||
		replaced.Character.SlotKind == nil || *replaced.Character.SlotKind != "free" ||
		replaced.Character.ReassignmentDeadlineMs != nil {
		t.Errorf("free replacement = %+v, want Alt active on the free slot with no cooldown", replaced.Character)
	}
	if replaced.ReplacedCharacterID == nil || *replaced.ReplacedCharacterID != acct.main.CharacterID {
		t.Errorf("replaced = %v, want Main", replaced.ReplacedCharacterID)
	}
	chars, listed := byID(t, acct.browserA)
	if main := chars[acct.main.CharacterID]; main.Access != "no_capacity" || !main.IsPrimary || listed.SlotsAssigned != 1 {
		t.Errorf("Main after the replacement = %+v (%d assigned), want it Inactive and still Primary", main, listed.SlotsAssigned)
	}

	// Replacing straight back is allowed at once: the free slot has no cooldown.
	back := assignmentOK(t, freeReplace(t, acct.browserA, acct.main.CharacterID, alt.CharacterID))
	if back.Character.Access != "active" || back.ReplacedCharacterID == nil || *back.ReplacedCharacterID != alt.CharacterID {
		t.Errorf("replacing back = %+v, want Main active again in place of Alt", back)
	}
	// A retry once the Character holds the slot changes nothing.
	retry := assignmentOK(t, freeReplace(t, acct.browserB, acct.main.CharacterID, alt.CharacterID))
	if retry.Character.Access != "active" || retry.ReplacedCharacterID != nil {
		t.Errorf("a repeated replacement = %+v, want the Character as it stands and nothing replaced", retry)
	}
	if n := countAssignments(t, srv.a, acct.owner); n != 3 {
		t.Errorf("assignment records = %d, want 3: the first link and two replacements", n)
	}
	if chars, _ := byID(t, acct.browserA); chars[alt.CharacterID].Access != "no_capacity" || chars[alt.CharacterID].ReassignmentDeadlineMs != nil {
		t.Errorf("Alt after replacing back = %+v, want Inactive without a deadline", chars[alt.CharacterID])
	}
}

func TestAssigningTakesAnOpenSlot(t *testing.T) {
	srv := newDetectionServers(t)
	acct := newConnectionAccount(t, srv, detectOwnerA, "assign-open@example.com")
	alt := linkInactive(t, srv, acct, "2001", "Alt")
	seedPurchasedSlot(t, srv.a, acct.owner, "bought")

	got := assignmentOK(t, putAssignment(t, acct.browserA, alt.CharacterID, "assign"))
	if got.Character.Access != "active" || got.Character.SlotKind == nil || *got.Character.SlotKind != "purchased" ||
		got.ReplacedCharacterID != nil {
		t.Errorf("assigning beside open capacity = %+v, want Alt on the purchased slot, nothing replaced", got)
	}
	if chars, _ := byID(t, acct.browserA); chars[acct.main.CharacterID].Access != "active" {
		t.Errorf("Main after assigning Alt = %+v, want it untouched", chars[acct.main.CharacterID])
	}
}

func TestPaidSwitchShowsPreviousHolderDeadlineInListAndDetection(t *testing.T) {
	srv := newDetectionServers(t)
	acct := newConnectionAccount(t, srv, detectOwnerA, "paid-deadline@example.com")
	seedPurchasedSlot(t, srv.a, acct.owner, "bought")
	alt := connectionOK(t, confirmConnection(t, acct.browserA, pendingConnection(t, srv.a, acct.token, "2001", "Alt", "member"))).Character
	third := linkInactive(t, srv, acct, "2002", "Third")
	rr := acct.browserA.do(http.MethodPut, assignmentPath(third.CharacterID),
		[]byte(`{"choice":"reassign","slot_id":"bought","replaces":"`+alt.CharacterID+`"}`),
		map[string]string{"X-CSRF-Token": csrfFor(t, acct.browserA), "Content-Type": "application/json"})
	switched := assignmentOK(t, rr)
	if switched.Character.ReassignmentDeadlineMs == nil {
		t.Fatal("the switched purchased slot has no deadline")
	}
	deadline := *switched.Character.ReassignmentDeadlineMs

	chars, listed := byID(t, acct.browserA)
	previous := chars[alt.CharacterID]
	if previous.Access != "no_capacity" || previous.ReassignmentDeadlineMs == nil ||
		*previous.ReassignmentDeadlineMs != deadline || listed.SlotsAssigned != 2 {
		t.Errorf("previous holder in Characters = %+v (%d assigned), want no_capacity with deadline %d", previous, listed.SlotsAssigned, deadline)
	}
	detected := detectOK(t, srv.b, acct.token, detectionBody("2001", "Alt", "member"))
	if detected.Outcome != "inactive" || detected.Character == nil ||
		detected.Character.Access != "no_capacity" || detected.Character.ReassignmentDeadlineMs == nil ||
		*detected.Character.ReassignmentDeadlineMs != deadline {
		t.Errorf("previous holder in Plugin detection = %+v, want inactive no_capacity with deadline %d", detected, deadline)
	}
}

func TestReleaseKeepsTheLinkAndHistoryAndDetectionRestoresNothing(t *testing.T) {
	srv := newDetectionServers(t)
	acct := newConnectionAccount(t, srv, detectOwnerA, "release@example.com")
	seedPurchasedSlot(t, srv.a, acct.owner, "bought")
	alt := connectionOK(t, confirmConnection(t, acct.browserA, pendingConnection(t, srv.a, acct.token, "2001", "Alt", "member"))).Character
	if alt.Access != "active" {
		t.Fatalf("Alt = %+v, want it on the purchased slot", alt)
	}
	assignments := countAssignments(t, srv.a, acct.owner)

	released := assignmentOK(t, releaseAssignment(t, acct.browserB, acct.main.CharacterID))
	if released.Character.Access != "unassigned" || released.Character.SlotKind != nil || !released.Character.IsPrimary ||
		released.ReplacedCharacterID != nil {
		t.Errorf("released Main = %+v, want it Inactive with capacity free, still Primary", released.Character)
	}
	if again := assignmentOK(t, releaseAssignment(t, acct.browserA, acct.main.CharacterID)); again.Character.Access != "unassigned" {
		t.Errorf("releasing again = %+v, want the same released Character", again.Character)
	}
	var lastHolder string
	if err := openJournalFile(t, srv.a.journalPath).QueryRow(`SELECT a.character_id FROM character_assignments a
		JOIN character_slots s ON s.user_id = a.user_id AND s.slot_id = a.slot_id
		WHERE a.user_id = ? AND s.kind = 'free' AND a.ended_at_ms IS NOT NULL`, string(acct.owner)).Scan(&lastHolder); err != nil {
		t.Fatalf("the free slot's last assignment: %v", err)
	}
	if lastHolder != acct.main.CharacterID || countAssignments(t, srv.a, acct.owner) != assignments {
		t.Errorf("the slot's record = %q with %d records, want Main's ended assignment kept among %d",
			lastHolder, countAssignments(t, srv.a, acct.owner), assignments)
	}

	for _, pool := range []*Server{srv.a, srv.b} {
		detected := detectOK(t, pool, acct.token, detectionBody("1001", "Main", "member"))
		if detected.Outcome != "inactive" || detected.Character.CharacterID != acct.main.CharacterID ||
			detected.Character.Access != "unassigned" {
			t.Errorf("detecting released Main = %+v, want it linked and Inactive", detected)
		}
	}
	chars, listed := byID(t, acct.browserA)
	if len(chars) != 2 || listed.SlotsAssigned != 1 || chars[alt.CharacterID].Access != "active" ||
		chars[acct.main.CharacterID].Access != "unassigned" {
		t.Errorf("after detecting released Main: %+v, want Alt still active and Main still released", listed)
	}
	if rr := acct.browserA.do(http.MethodGet, "/api/characters/"+acct.main.CharacterID+"/offers", nil, nil); rr.Code != http.StatusOK {
		t.Errorf("released Main's Portfolio = %d %s, want it still readable", rr.Code, rr.Body.String())
	}

	// Its own slot is still open, so the holder can take it back.
	back := assignmentOK(t, putAssignment(t, acct.browserA, acct.main.CharacterID, "assign"))
	if back.Character.Access != "active" || back.Character.SlotKind == nil || *back.Character.SlotKind != "free" {
		t.Errorf("reassigning Main = %+v, want it back on the free slot", back.Character)
	}
}

func TestRacingAssignmentsForTheLastSlotAssignExactlyOne(t *testing.T) {
	srv := newDetectionServers(t)
	for round := range 4 {
		owner := auth.UserID(fmt.Sprintf("76767676-7676-4676-8676-%012d", round))
		acct := newConnectionAccount(t, srv, owner, fmt.Sprintf("race-assign-%d@example.com", round))
		racers := []characterJSON{
			linkInactive(t, srv, acct, "3001", "Racer One"),
			linkInactive(t, srv, acct, "3002", "Racer Two"),
		}
		assignmentOK(t, releaseAssignment(t, acct.browserA, acct.main.CharacterID))
		tokens := []string{csrfFor(t, acct.browserA), csrfFor(t, acct.browserB)}

		results := make([]*httptest.ResponseRecorder, 2)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i, c := range []*authClient{acct.browserA, acct.browserB} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				results[i] = c.do(http.MethodPut, assignmentPath(racers[i].CharacterID), []byte(`{"choice":"assign"}`),
					map[string]string{"X-CSRF-Token": tokens[i], "Content-Type": "application/json"})
			}()
		}
		close(start)
		wg.Wait()

		codes := map[int]int{}
		for _, rr := range results {
			codes[rr.Code]++
			if rr.Code == http.StatusConflict && decode[errorBody](t, rr.Body.Bytes()).Code != "no_capacity" {
				t.Errorf("round %d: the losing claim = %s, want a clear no_capacity", round, rr.Body.String())
			}
		}
		if codes[http.StatusOK] != 1 || codes[http.StatusConflict] != 1 {
			t.Fatalf("round %d: statuses = %v, want exactly one 200 and one 409", round, codes)
		}
		if listed := listCharacters(t, acct.browserA); listed.SlotsAssigned != 1 || listed.SlotCapacity != 1 {
			t.Errorf("round %d: %d of %d slots assigned, want the one slot taken once", round, listed.SlotsAssigned, listed.SlotCapacity)
		}
	}
}

func TestChangingThePrimaryCharacterLeavesAssignmentsAlone(t *testing.T) {
	srv := newDetectionServers(t)
	acct := newConnectionAccount(t, srv, detectOwnerA, "primary@example.com")
	other := newConnectionAccount(t, srv, detectOwnerB, "primary-other@example.com")
	alt := linkInactive(t, srv, acct, "2001", "Alt")
	before := countAssignments(t, srv.a, acct.owner)

	rr := putPrimary(t, acct.browserA, alt.CharacterID)
	if rr.Code != http.StatusOK || rr.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("choosing Alt = %d %s", rr.Code, rr.Body.String())
	}
	if got := decode[primaryCharacterResponse](t, rr.Body.Bytes()); got.CharacterID != alt.CharacterID {
		t.Errorf("response = %+v, want Alt", got)
	}
	chars, listed := byID(t, acct.browserB)
	if !chars[alt.CharacterID].IsPrimary || chars[acct.main.CharacterID].IsPrimary ||
		chars[alt.CharacterID].Access != "no_capacity" || chars[acct.main.CharacterID].Access != "active" ||
		listed.Characters[0].CharacterID != alt.CharacterID {
		t.Errorf("after choosing Alt: %+v, want Alt Primary and listed first, both assignments unchanged", listed)
	}
	if n := countAssignments(t, srv.a, acct.owner); n != before {
		t.Errorf("assignment records = %d, want %d", n, before)
	}
	if again := putPrimary(t, acct.browserA, alt.CharacterID); again.Code != http.StatusOK {
		t.Errorf("choosing the current Primary again = %d, want 200", again.Code)
	}

	unknown := putPrimary(t, acct.browserA, altCharacterID)
	foreign := putPrimary(t, acct.browserA, other.main.CharacterID)
	if unknown.Code != http.StatusNotFound || foreign.Code != unknown.Code || foreign.Body.String() != unknown.Body.String() {
		t.Errorf("unknown = %d %s, foreign = %d %s; want one byte-identical 404",
			unknown.Code, unknown.Body.String(), foreign.Code, foreign.Body.String())
	}
	if chars, _ := byID(t, other.browserA); !chars[other.main.CharacterID].IsPrimary {
		t.Error("the other Account's Primary changed")
	}
	for _, body := range []string{`{}`, `{"character_id":""}`, `{"character_id":"x","extra":1}`, `{"character_id":1}`} {
		rr := acct.browserA.do(http.MethodPut, "/api/me/primary-character", []byte(body),
			map[string]string{"X-CSRF-Token": csrfFor(t, acct.browserA), "Content-Type": "application/json"})
		if rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("body %s = %d, want 422", body, rr.Code)
		}
	}
	if rr := acct.browserA.do(http.MethodPut, "/api/me/primary-character", []byte(`{"character_id":"`+acct.main.CharacterID+`"}`),
		map[string]string{"Content-Type": "application/json"}); rr.Code != http.StatusForbidden {
		t.Errorf("without CSRF = %d, want 403", rr.Code)
	}
	if chars, _ := byID(t, acct.browserA); !chars[alt.CharacterID].IsPrimary {
		t.Error("a refused request changed the Primary character")
	}
}

func TestAssignmentRoutesResolveTheCharacterFirstAndNeedAVerifiedBrowserWithCSRF(t *testing.T) {
	srv := newDetectionServers(t)
	acct := newConnectionAccount(t, srv, detectOwnerA, "assignment-policy@example.com")
	other := newConnectionAccount(t, srv, detectOwnerB, "assignment-other@example.com")
	alt := linkInactive(t, srv, acct, "2001", "Alt")
	freeReplaceMain := `{"choice":"free_replace","replaces":"` + acct.main.CharacterID + `"}`
	csrf := func() map[string]string {
		return map[string]string{"X-CSRF-Token": csrfFor(t, acct.browserA), "Content-Type": "application/json"}
	}

	// Unknown and foreign Characters answer alike, before any body is read.
	notFound := acct.browserA.do(http.MethodPut, assignmentPath(altCharacterID), []byte(`{"choice":"assign"}`), csrf())
	if notFound.Code != http.StatusNotFound {
		t.Fatalf("unknown Character = %d %s, want 404", notFound.Code, notFound.Body.String())
	}
	for name, rr := range map[string]*httptest.ResponseRecorder{
		"foreign PUT":            acct.browserA.do(http.MethodPut, assignmentPath(other.main.CharacterID), []byte(`{"choice":"free_replace","replaces":"`+other.main.CharacterID+`"}`), csrf()),
		"foreign malformed PUT":  acct.browserA.do(http.MethodPut, assignmentPath(other.main.CharacterID), []byte(`not json`), csrf()),
		"unknown malformed PUT":  acct.browserA.do(http.MethodPut, assignmentPath(altCharacterID), []byte(`not json`), csrf()),
		"foreign DELETE":         acct.browserA.do(http.MethodDelete, assignmentPath(other.main.CharacterID), nil, csrf()),
		"foreign without CSRF":   acct.browserA.do(http.MethodDelete, assignmentPath(other.main.CharacterID), nil, nil),
		"malformed Character id": acct.browserA.do(http.MethodPut, assignmentPath("not-a-uuid"), []byte(`{"choice":"assign"}`), csrf()),
	} {
		if rr.Code != notFound.Code || rr.Body.String() != notFound.Body.String() {
			t.Errorf("%s = %d %s, want the unknown Character's byte-identical 404", name, rr.Code, rr.Body.String())
		}
	}
	if chars, _ := byID(t, other.browserA); chars[other.main.CharacterID].Access != "active" {
		t.Error("another Account's assignment changed")
	}

	for name, tc := range map[string]struct {
		method string
		path   string
		body   string
		header map[string]string
		want   int
	}{
		"PUT without CSRF":            {http.MethodPut, assignmentPath(alt.CharacterID), freeReplaceMain, map[string]string{"Content-Type": "application/json"}, http.StatusForbidden},
		"DELETE without CSRF":         {http.MethodDelete, assignmentPath(acct.main.CharacterID), "", nil, http.StatusForbidden},
		"unknown choice":              {http.MethodPut, assignmentPath(alt.CharacterID), `{"choice":"reassign"}`, csrf(), http.StatusUnprocessableEntity},
		"no choice":                   {http.MethodPut, assignmentPath(alt.CharacterID), `{}`, csrf(), http.StatusUnprocessableEntity},
		"extra field":                 {http.MethodPut, assignmentPath(alt.CharacterID), `{"choice":"assign","character_id":"x"}`, csrf(), http.StatusUnprocessableEntity},
		"two values":                  {http.MethodPut, assignmentPath(alt.CharacterID), `{"choice":"assign"}{}`, csrf(), http.StatusUnprocessableEntity},
		"query":                       {http.MethodPut, assignmentPath(alt.CharacterID) + "?choice=assign", freeReplaceMain, csrf(), http.StatusUnprocessableEntity},
		"replace naming no holder":    {http.MethodPut, assignmentPath(alt.CharacterID), `{"choice":"free_replace"}`, csrf(), http.StatusUnprocessableEntity},
		"replace naming an empty one": {http.MethodPut, assignmentPath(alt.CharacterID), `{"choice":"free_replace","replaces":""}`, csrf(), http.StatusUnprocessableEntity},
		"replace naming a number":     {http.MethodPut, assignmentPath(alt.CharacterID), `{"choice":"free_replace","replaces":1}`, csrf(), http.StatusUnprocessableEntity},
		"assign naming a holder":      {http.MethodPut, assignmentPath(alt.CharacterID), `{"choice":"assign","replaces":"` + acct.main.CharacterID + `"}`, csrf(), http.StatusUnprocessableEntity},
		"DELETE with a body":          {http.MethodDelete, assignmentPath(acct.main.CharacterID), `{}`, csrf(), http.StatusUnprocessableEntity},
	} {
		var body []byte
		if tc.body != "" {
			body = []byte(tc.body)
		}
		if rr := acct.browserA.do(tc.method, tc.path, body, tc.header); rr.Code != tc.want {
			t.Errorf("%s = %d %s, want %d", name, rr.Code, rr.Body.String(), tc.want)
		}
	}

	anonymous := newAuthClient(t, srv.a)
	seedCredential(t, srv.a.journalPath, "79797979-7979-4979-8979-797979797979", "assignment-pending@example.com", authTestPassword, "pending", false)
	pending := loginAs(t, srv.a, "assignment-pending@example.com")
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPut, assignmentPath(alt.CharacterID), freeReplaceMain},
		{http.MethodDelete, assignmentPath(acct.main.CharacterID), ""},
		{http.MethodPut, "/api/me/primary-character", `{"character_id":"` + alt.CharacterID + `"}`},
	} {
		var body []byte
		if tc.body != "" {
			body = []byte(tc.body)
		}
		if rr := anonymous.do(tc.method, tc.path, body, nil); rr.Code != http.StatusUnauthorized {
			t.Errorf("anonymous %s %s = %d, want 401", tc.method, tc.path, rr.Code)
		}
		if rr := pending.do(tc.method, tc.path, body, map[string]string{"X-CSRF-Token": csrfFor(t, pending)}); rr.Code != http.StatusForbidden ||
			!strings.Contains(rr.Body.String(), "email_verification_required") {
			t.Errorf("unverified %s %s = %d %s, want 403 email_verification_required", tc.method, tc.path, rr.Code, rr.Body.String())
		}
		bearer := httptest.NewRecorder()
		srv.a.SecureHandler().ServeHTTP(bearer, pluginRequest(tc.method, tc.path, body, acct.token))
		if bearer.Code != http.StatusUnauthorized {
			t.Errorf("Plugin bearer %s %s = %d, want 401: the website owns assignments", tc.method, tc.path, bearer.Code)
		}
	}
	chars, _ := byID(t, acct.browserA)
	if chars[acct.main.CharacterID].Access != "active" || chars[alt.CharacterID].Access != "no_capacity" || !chars[acct.main.CharacterID].IsPrimary {
		t.Errorf("refused requests changed the Account: %+v", chars)
	}
}

func TestConfirmingWithAFreeReplacementTakesTheFreeSlot(t *testing.T) {
	srv := newDetectionServers(t)
	acct := newConnectionAccount(t, srv, detectOwnerA, "confirm-replace@example.com")
	handle := pendingConnection(t, srv.a, acct.token, "2001", "Alt", "f2p")

	preview := connectionOK(t, getConnection(acct.browserA, handle))
	if preview.Outcome != "inactive" || preview.FreeSlotCharacter == nil ||
		preview.FreeSlotCharacter.CharacterID != acct.main.CharacterID || preview.FreeSlotCharacter.DisplayLabel != "Main" {
		t.Fatalf("preview = %+v, want inactive and naming Main as the free slot's holder", preview)
	}
	path := "/api/character-connections/" + handle + "/confirm"
	headers := func() map[string]string {
		return map[string]string{"X-CSRF-Token": csrfFor(t, acct.browserA), "Content-Type": "application/json"}
	}
	replaceMain := `{"choice":"free_replace","replaces":"` + acct.main.CharacterID + `"}`
	for _, body := range []string{`{"choice":"assign"}`, `{"choice":"free_replace"}`, `{"choice":"free_replace","replaces":""}`,
		`{"choice":"free_replace","replaces":"` + acct.main.CharacterID + `","x":1}`, `{"replaces":"` + acct.main.CharacterID + `"}`, `{}`} {
		if rr := acct.browserA.do(http.MethodPost, path, []byte(body), headers()); rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("confirm body %s = %d, want 422", body, rr.Code)
		}
	}
	rr := acct.browserA.do(http.MethodPost, path, []byte(replaceMain), headers())
	confirmed := connectionOK(t, rr)
	if confirmed.Outcome != "assigned" || confirmed.Character.Access != "active" ||
		*confirmed.Character.SlotKind != "free" || confirmed.FreeSlotCharacter != nil {
		t.Fatalf("confirmed with a free replacement = %+v, want Alt on the free slot", confirmed)
	}
	chars, _ := byID(t, acct.browserA)
	if main := chars[acct.main.CharacterID]; main.Access != "no_capacity" || !main.IsPrimary {
		t.Errorf("Main = %+v, want it Inactive and still Primary", main)
	}
	if retry := confirmConnection(t, acct.browserB, handle); retry.Body.String() != rr.Body.String() {
		t.Errorf("a retry = %s, want the original %s", retry.Body.String(), rr.Body.String())
	}
	if n := countAssignments(t, srv.a, acct.owner); n != 2 {
		t.Errorf("assignment records = %d, want Main's ended one and Alt's", n)
	}
}

func TestAFreeReplacementOfAHolderNoLongerOnTheFreeSlotChangesNothing(t *testing.T) {
	srv := newDetectionServers(t)
	acct := newConnectionAccount(t, srv, detectOwnerA, "stale-replace@example.com")
	alt := linkInactive(t, srv, acct, "2001", "Alt")
	bravo := linkInactive(t, srv, acct, "2002", "Bravo")
	handle := pendingConnection(t, srv.a, acct.token, "2003", "Charlie", "f2p")
	if preview := connectionOK(t, getConnection(acct.browserA, handle)); preview.FreeSlotCharacter == nil ||
		preview.FreeSlotCharacter.CharacterID != acct.main.CharacterID {
		t.Fatalf("preview = %+v, want Main named on the free slot", preview)
	}

	// Both previews named Main; another tab then puts Bravo on the free slot.
	assignmentOK(t, freeReplace(t, acct.browserB, bravo.CharacterID, acct.main.CharacterID))
	before := countAssignments(t, srv.a, acct.owner)
	beforeChars := len(listCharacters(t, acct.browserA).Characters)

	stale := freeReplace(t, acct.browserA, alt.CharacterID, acct.main.CharacterID)
	confirm := acct.browserA.do(http.MethodPost, "/api/character-connections/"+handle+"/confirm",
		[]byte(`{"choice":"free_replace","replaces":"`+acct.main.CharacterID+`"}`),
		map[string]string{"X-CSRF-Token": csrfFor(t, acct.browserA), "Content-Type": "application/json"})
	for name, rr := range map[string]*httptest.ResponseRecorder{"PUT assignment": stale, "confirm": confirm} {
		if rr.Code != http.StatusConflict || decode[errorBody](t, rr.Body.Bytes()).Code != "free_slot_changed" ||
			rr.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("stale %s = %d %s, want 409 free_slot_changed", name, rr.Code, rr.Body.String())
		}
	}
	chars, listed := byID(t, acct.browserA)
	if chars[bravo.CharacterID].Access != "active" || chars[alt.CharacterID].Access != "no_capacity" ||
		len(listed.Characters) != beforeChars || countAssignments(t, srv.a, acct.owner) != before {
		t.Errorf("after the stale replacements: %+v, want Bravo still on the free slot and nothing linked or assigned", listed)
	}
	if got := connectionOK(t, getConnection(acct.browserA, handle)); got.Status != "pending" ||
		got.FreeSlotCharacter == nil || got.FreeSlotCharacter.CharacterID != bravo.CharacterID {
		t.Errorf("the connection after its refusal = %+v, want it pending and naming Bravo", got)
	}

	// Reviewed again, the replacement names the holder now on the slot.
	if got := assignmentOK(t, freeReplace(t, acct.browserA, alt.CharacterID, bravo.CharacterID)); got.ReplacedCharacterID == nil ||
		*got.ReplacedCharacterID != bravo.CharacterID {
		t.Errorf("replacing the reviewed holder = %+v, want Bravo replaced", got)
	}
}
