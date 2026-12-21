package web

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// Pending Character connections over one real journal shared by two server
// pools: the Plugin's detection opens one, and the Account holder's verified
// Browser reads and confirms it.

const connectionPathPrefix = "/characters/confirm?connection="

// connectionAccount is one verified Account with a Plugin bearer and a
// Browser session on each pool, whose first Character "Main" is linked,
// Primary and holds the free slot.
type connectionAccount struct {
	owner    auth.UserID
	token    string
	browserA *authClient
	browserB *authClient
	main     *characterJSON
}

func newConnectionAccount(t *testing.T, srv detectionServers, owner auth.UserID, email string) connectionAccount {
	t.Helper()
	token := detectionBearer(t, srv.a, owner, email, "")
	main := detectOK(t, srv.a, token, detectionBody("1001", "Main", "member")).Character
	return connectionAccount{owner: owner, token: token, browserA: loginAs(t, srv.a, email), browserB: loginAs(t, srv.b, email), main: main}
}

// pendingConnection detects an identity the Account has not linked and
// returns the handle of the connection that opened.
func pendingConnection(t *testing.T, s *Server, token, hash, name, membership string) string {
	t.Helper()
	got := detectOK(t, s, token, detectionBody(hash, name, membership))
	if got.Outcome != "confirmation_needed" || got.ConnectionHandle == nil || got.WebsitePath == nil {
		t.Fatalf("detection of an unlinked identity = %+v, want confirmation_needed with a handle and a website action", got)
	}
	if want := connectionPathPrefix + *got.ConnectionHandle; *got.WebsitePath != want {
		t.Fatalf("website_path = %q, want the confirmation page with the handle %q", *got.WebsitePath, want)
	}
	return *got.ConnectionHandle
}

func getConnection(c *authClient, handle string) *httptest.ResponseRecorder {
	return c.do(http.MethodGet, "/api/character-connections/"+handle, nil, nil)
}

func confirmConnection(t *testing.T, c *authClient, handle string) *httptest.ResponseRecorder {
	t.Helper()
	return c.do(http.MethodPost, "/api/character-connections/"+handle+"/confirm", nil,
		map[string]string{"X-CSRF-Token": csrfFor(t, c)})
}

func connectionOK(t *testing.T, rr *httptest.ResponseRecorder) characterConnectionResponse {
	t.Helper()
	if rr.Code != http.StatusOK {
		t.Fatalf("connection = %d: %s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	return decode[characterConnectionResponse](t, rr.Body.Bytes())
}

func listCharacters(t *testing.T, c *authClient) charactersResponse {
	t.Helper()
	rr := c.do(http.MethodGet, "/api/characters", nil, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/characters = %d: %s", rr.Code, rr.Body.String())
	}
	return decode[charactersResponse](t, rr.Body.Bytes())
}

// seedPurchasedSlot gives owner one purchased Character slot no Character
// has held, the way the paid-access stage will.
func seedPurchasedSlot(t *testing.T, s *Server, owner auth.UserID, slot string) {
	t.Helper()
	if _, err := openJournalFile(t, s.journalPath).Exec(`INSERT INTO character_slots (slot_id, user_id, kind, created_at_ms)
		VALUES (?, ?, 'purchased', 2)`, slot, string(owner)); err != nil {
		t.Fatal(err)
	}
}

func countAssignments(t *testing.T, s *Server, owner auth.UserID) int {
	t.Helper()
	var n int
	if err := openJournalFile(t, s.journalPath).QueryRow(`SELECT count(*) FROM character_assignments WHERE user_id = ?`,
		string(owner)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDetectingAnotherCharacterOpensAPendingConnectionStoredOnlyAsADigest(t *testing.T) {
	srv := newDetectionServers(t)
	acct := newConnectionAccount(t, srv, detectOwnerA, "pending-connection@example.com")

	first := pendingConnection(t, srv.b, acct.token, distinctiveHash, "Alt", "f2p")
	second := pendingConnection(t, srv.a, acct.token, distinctiveHash, "Alt", "f2p")
	if first == second {
		t.Error("two detections share one handle")
	}
	db := openJournalFile(t, srv.a.journalPath)
	var stored, plaintext int
	digest := sha256.Sum256([]byte(first))
	if err := db.QueryRow(`SELECT count(*) FROM character_connections WHERE handle_digest = ?`,
		hex.EncodeToString(digest[:])).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM character_connections WHERE handle_digest = ?1 OR display_name = ?1`,
		first).Scan(&plaintext); err != nil {
		t.Fatal(err)
	}
	if stored != 1 || plaintext != 0 {
		t.Errorf("stored digests = %d, plaintext handles = %d; want only the digest", stored, plaintext)
	}
	if got := listCharacters(t, acct.browserA); len(got.Characters) != 1 {
		t.Errorf("detection alone linked a Character: %+v", got.Characters)
	}
}

func TestConfirmingWithoutCapacityLinksTheCharacterAsInactiveAndARetryChangesNothing(t *testing.T) {
	srv := newDetectionServers(t)
	acct := newConnectionAccount(t, srv, detectOwnerA, "confirm-inactive@example.com")
	handle := pendingConnection(t, srv.b, acct.token, distinctiveHash, "Alt", "f2p")

	preview := connectionOK(t, getConnection(acct.browserA, handle))
	if preview.Status != "pending" || preview.DisplayLabel != "Alt" || preview.Membership != "f2p" ||
		preview.Outcome != "inactive" || preview.Character != nil || preview.SlotCapacity != 1 || preview.SlotsAssigned != 1 {
		t.Errorf("pending connection = %+v, want Alt, f2p, inactive for lack of capacity, no Character yet", preview)
	}

	rr := confirmConnection(t, acct.browserB, handle)
	confirmed := connectionOK(t, rr)
	alt := confirmed.Character
	if confirmed.Status != "confirmed" || confirmed.Outcome != "inactive" || alt == nil {
		t.Fatalf("confirmation = %+v, want a confirmed, inactive Character", confirmed)
	}
	if alt.DisplayLabel != "Alt" || alt.Access != "no_capacity" || alt.IsPrimary || alt.SlotKind != nil ||
		alt.Membership != "f2p" || alt.MembershipObservedAtMs == nil || alt.CharacterID == acct.main.CharacterID {
		t.Errorf("confirmed Character = %+v, want a new, linked, inactive, non-Primary f2p Character", alt)
	}
	listed := listCharacters(t, acct.browserA)
	if len(listed.Characters) != 2 || listed.Characters[0].CharacterID != acct.main.CharacterID ||
		listed.Characters[0].Access != "active" || !listed.Characters[0].IsPrimary {
		t.Errorf("Characters after confirming = %+v, want Main still active and Primary beside Alt", listed.Characters)
	}

	assignments := countAssignments(t, srv.a, acct.owner)
	for _, c := range []*authClient{acct.browserA, acct.browserB} {
		retry := confirmConnection(t, c, handle)
		if retry.Code != http.StatusOK || retry.Body.String() != rr.Body.String() {
			t.Errorf("retried confirmation = %d %s, want the original %s", retry.Code, retry.Body.String(), rr.Body.String())
		}
	}
	if got := connectionOK(t, getConnection(acct.browserA, handle)); got.Status != "confirmed" || got.Character.CharacterID != alt.CharacterID {
		t.Errorf("reading a confirmed connection = %+v, want its Character", got)
	}
	if n := len(listCharacters(t, acct.browserA).Characters); n != 2 || countAssignments(t, srv.a, acct.owner) != assignments {
		t.Errorf("retries left %d Characters and %d assignments, want 2 and %d", n, countAssignments(t, srv.a, acct.owner), assignments)
	}
	if again := detectOK(t, srv.a, acct.token, detectionBody(distinctiveHash, "Alt", "f2p")); again.Outcome != "inactive" ||
		again.Character.CharacterID != alt.CharacterID || again.ConnectionHandle != nil {
		t.Errorf("detecting the confirmed Character = %+v, want it linked and inactive with no new connection", again)
	}
	for _, body := range []string{rr.Body.String(), srv.logs.String()} {
		if strings.Contains(body, distinctiveHash) || strings.Contains(body, handle) {
			t.Errorf("the account hash or the handle leaked: %s", body)
		}
	}
}

func TestAConfirmationForANeverEnablesBWhateverTheWindowPlaysNow(t *testing.T) {
	srv := newDetectionServers(t)
	acct := newConnectionAccount(t, srv, detectOwnerA, "a-not-b@example.com")
	seedPurchasedSlot(t, srv.a, acct.owner, "bought-1")
	handleA := pendingConnection(t, srv.a, acct.token, "2001", "Alpha", "member")
	// The same RuneLite window has since logged into B.
	pendingConnection(t, srv.b, acct.token, "2002", "Bravo", "member")

	preview := connectionOK(t, getConnection(acct.browserA, handleA))
	if preview.DisplayLabel != "Alpha" || preview.Outcome != "assigned" {
		t.Errorf("A's pending connection = %+v, want Alpha, assigned the open slot", preview)
	}
	confirmed := connectionOK(t, confirmConnection(t, acct.browserA, handleA))
	if confirmed.Outcome != "assigned" || confirmed.Character.DisplayLabel != "Alpha" || confirmed.Character.Access != "active" ||
		confirmed.Character.SlotKind == nil || *confirmed.Character.SlotKind != "purchased" {
		t.Fatalf("confirming A = %+v, want Alpha assigned the purchased slot", confirmed)
	}
	if b := detectOK(t, srv.b, acct.token, detectionBody("2002", "Bravo", "member")); b.Outcome != "confirmation_needed" {
		t.Errorf("B after A's confirmation = %q, want it still unlinked", b.Outcome)
	}
	for _, c := range listCharacters(t, acct.browserB).Characters {
		if c.DisplayLabel == "Bravo" {
			t.Errorf("confirming A linked B: %+v", c)
		}
	}
}

func TestRacingConfirmationsForTheLastSlotAssignExactlyOne(t *testing.T) {
	srv := newDetectionServers(t)
	for round := range 4 {
		owner := auth.UserID(fmt.Sprintf("74747474-7474-4474-8474-%012d", round))
		acct := newConnectionAccount(t, srv, owner, fmt.Sprintf("last-slot-%d@example.com", round))
		seedPurchasedSlot(t, srv.a, owner, fmt.Sprintf("bought-%d", round))
		handles := []string{
			pendingConnection(t, srv.a, acct.token, "3001", "Racer One", "member"),
			pendingConnection(t, srv.b, acct.token, "3002", "Racer Two", "member"),
		}
		tokens := []string{csrfFor(t, acct.browserA), csrfFor(t, acct.browserB)}

		results := make([]*httptest.ResponseRecorder, 2)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i, c := range []*authClient{acct.browserA, acct.browserB} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				results[i] = c.do(http.MethodPost, "/api/character-connections/"+handles[i]+"/confirm", nil,
					map[string]string{"X-CSRF-Token": tokens[i]})
			}()
		}
		close(start)
		wg.Wait()

		outcomes := map[string]int{}
		for _, rr := range results {
			got := connectionOK(t, rr)
			outcomes[got.Outcome]++
			if got.Outcome == "inactive" && got.Character.Access != "no_capacity" {
				t.Errorf("round %d: the losing claim = %+v, want a clear no_capacity state", round, got.Character)
			}
		}
		if outcomes["assigned"] != 1 || outcomes["inactive"] != 1 {
			t.Fatalf("round %d outcomes = %v, want exactly one assigned and one inactive", round, outcomes)
		}
		if listed := listCharacters(t, acct.browserA); len(listed.Characters) != 3 || listed.SlotsAssigned != 2 || listed.SlotCapacity != 2 {
			t.Errorf("round %d: %d Characters on %d of %d slots, want 3 Characters filling both slots",
				round, len(listed.Characters), listed.SlotsAssigned, listed.SlotCapacity)
		}
	}
}

func TestConcurrentConfirmationsOfOneConnectionLinkOnce(t *testing.T) {
	srv := newDetectionServers(t)
	acct := newConnectionAccount(t, srv, detectOwnerA, "double-click@example.com")
	seedPurchasedSlot(t, srv.a, acct.owner, "bought")
	handle := pendingConnection(t, srv.a, acct.token, "4001", "Twice", "unknown")
	tokens := []string{csrfFor(t, acct.browserA), csrfFor(t, acct.browserB)}

	results := make([]*httptest.ResponseRecorder, 2)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i, c := range []*authClient{acct.browserA, acct.browserB} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results[i] = c.do(http.MethodPost, "/api/character-connections/"+handle+"/confirm", nil,
				map[string]string{"X-CSRF-Token": tokens[i]})
		}()
	}
	close(start)
	wg.Wait()
	if results[0].Code != http.StatusOK || results[0].Body.String() != results[1].Body.String() {
		t.Fatalf("concurrent confirmations = %d %s / %d %s, want one identical outcome",
			results[0].Code, results[0].Body.String(), results[1].Code, results[1].Body.String())
	}
	if n := len(listCharacters(t, acct.browserA).Characters); n != 2 || countAssignments(t, srv.a, acct.owner) != 2 {
		t.Errorf("after a double confirmation: %d Characters, %d assignments; want 2 and 2", n, countAssignments(t, srv.a, acct.owner))
	}
}

func TestConnectionsRefuseAnotherAccountExpiryAndConflictingReuse(t *testing.T) {
	srv := newDetectionServers(t)
	a := newConnectionAccount(t, srv, detectOwnerA, "owner-a@example.com")
	b := newConnectionAccount(t, srv, detectOwnerB, "owner-b@example.com")
	handle := pendingConnection(t, srv.a, a.token, "5001", "Alt", "member")
	// The same identity detected again, by another window, before either is confirmed.
	stale := pendingConnection(t, srv.b, a.token, "5001", "Alt", "member")
	unknown, err := auth.NewConnectionHandle()
	if err != nil {
		t.Fatal(err)
	}

	unavailable := getConnection(b.browserA, string(unknown))
	if unavailable.Code != http.StatusNotFound || decode[errorBody](t, unavailable.Body.Bytes()).Code != "connection_unavailable" {
		t.Fatalf("an unknown handle = %d %s, want 404 connection_unavailable", unavailable.Code, unavailable.Body.String())
	}
	sameRefusal := func(name string, rr *httptest.ResponseRecorder) {
		t.Helper()
		if rr.Code != unavailable.Code || rr.Body.String() != unavailable.Body.String() {
			t.Errorf("%s = %d %s, want the unknown handle's byte-identical %s", name, rr.Code, rr.Body.String(), unavailable.Body.String())
		}
	}
	sameRefusal("another Account reading it", getConnection(b.browserB, handle))
	sameRefusal("another Account confirming it", confirmConnection(t, b.browserA, handle))
	sameRefusal("a malformed handle", getConnection(a.browserA, "not-a-handle"))
	sameRefusal("confirming an unknown handle", confirmConnection(t, a.browserA, string(unknown)))
	if got := listCharacters(t, b.browserA); len(got.Characters) != 1 {
		t.Errorf("B's refused confirmation linked a Character to B: %+v", got.Characters)
	}

	// The owner can still use what the other Account was refused.
	firstUse := confirmConnection(t, a.browserA, handle)
	if connectionOK(t, firstUse).Character.DisplayLabel != "Alt" {
		t.Fatalf("the owner's confirmation after B's refusal = %s", firstUse.Body.String())
	}

	// The other connection for the identity just linked conflicts and links nothing.
	for name, rr := range map[string]*httptest.ResponseRecorder{
		"reading":    getConnection(a.browserA, stale),
		"confirming": confirmConnection(t, a.browserB, stale),
	} {
		if rr.Code != http.StatusConflict || decode[errorBody](t, rr.Body.Bytes()).Code != "connection_conflict" {
			t.Errorf("%s a connection for an identity already linked = %d %s, want 409 connection_conflict", name, rr.Code, rr.Body.String())
		}
	}
	if retry := confirmConnection(t, a.browserB, handle); retry.Body.String() != firstUse.Body.String() {
		t.Errorf("the completed confirmation after the conflict = %s, want its original %s", retry.Body.String(), firstUse.Body.String())
	}

	expiring := pendingConnection(t, srv.a, a.token, "5003", "Late", "member")
	db := openJournalFile(t, srv.a.journalPath)
	if _, err := db.Exec(`UPDATE character_connections SET created_at_ms = 1, expires_at_ms = 2
		WHERE handle_digest = ?`, auth.ConnectionHandle(expiring).Hash()); err != nil {
		t.Fatal(err)
	}
	sameRefusal("reading an expired connection", getConnection(a.browserA, expiring))
	sameRefusal("confirming an expired connection", confirmConnection(t, a.browserA, expiring))
	if got := listCharacters(t, a.browserA); len(got.Characters) != 2 {
		t.Errorf("refusals linked a Character: %+v", got.Characters)
	}
}

func TestConnectionRoutesNeedAVerifiedBrowserAndConfirmationNeedsCSRF(t *testing.T) {
	srv := newDetectionServers(t)
	acct := newConnectionAccount(t, srv, detectOwnerA, "connection-policy@example.com")
	handle := pendingConnection(t, srv.a, acct.token, "6001", "Alt", "member")
	read := "/api/character-connections/" + handle
	confirm := read + "/confirm"

	anonymous := newAuthClient(t, srv.a)
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		path := read
		if method == http.MethodPost {
			path = confirm
		}
		if rr := anonymous.do(method, path, nil, nil); rr.Code != http.StatusUnauthorized {
			t.Errorf("anonymous %s = %d, want 401", method, rr.Code)
		}
		bearer := httptest.NewRecorder()
		srv.a.SecureHandler().ServeHTTP(bearer, pluginRequest(method, path, nil, acct.token))
		if bearer.Code != http.StatusUnauthorized {
			t.Errorf("Plugin bearer %s = %d, want 401: a Plugin never confirms its own Character", method, bearer.Code)
		}
	}

	seedCredential(t, srv.a.journalPath, "75757575-7575-4575-8575-757575757575", "connection-pending@example.com", authTestPassword, "pending", false)
	pending := loginAs(t, srv.a, "connection-pending@example.com")
	if rr := getConnection(pending, handle); rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "email_verification_required") {
		t.Errorf("a pending Account = %d %s, want 403 email_verification_required", rr.Code, rr.Body.String())
	}

	if rr := acct.browserA.do(http.MethodPost, confirm, nil, nil); rr.Code != http.StatusForbidden {
		t.Errorf("confirmation without a CSRF token = %d, want 403", rr.Code)
	}
	if rr := acct.browserA.do(http.MethodGet, read+"?outcome=assigned", nil, nil); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("a query = %d, want 422", rr.Code)
	}
	if rr := acct.browserA.do(http.MethodPost, confirm, []byte(`{"character_id":"x"}`),
		map[string]string{"X-CSRF-Token": csrfFor(t, acct.browserA), "Content-Type": "application/json"}); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("a body = %d, want 422: nothing in a request can name the Character", rr.Code)
	}
	if got := listCharacters(t, acct.browserA); len(got.Characters) != 1 {
		t.Errorf("refused requests linked a Character: %+v", got.Characters)
	}
	if got := connectionOK(t, confirmConnection(t, acct.browserA, handle)); got.Character.DisplayLabel != "Alt" {
		t.Errorf("the owner's confirmation after the refusals = %+v", got)
	}
}
