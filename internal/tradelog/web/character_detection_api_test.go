package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal/journaltest"
)

// Character detection over one real journal shared by two server pools, the
// way two `flip web` processes would share it.

// distinctiveHash is spelled so that any echo of it in a response or log line
// is unmistakable.
const distinctiveHash = "7364519283746501928"

type detectionServers struct {
	a, b *Server
	logs *bytes.Buffer
}

func newDetectionServers(t *testing.T) detectionServers {
	t.Helper()
	path := journaltest.Fresh(t, createFreshJournal)
	logs := &syncBuffer{}
	build := func() *Server {
		s := mustNewServer(t, Config{JournalPath: path, Logger: log.New(logs, "", 0)})
		s.security = SecurityConfig{Origin: "https://example.com", scheme: "https", host: "example.com",
			RecoveryKeys: testRecoveryKeys}
		return s
	}
	return detectionServers{a: build(), b: build(), logs: &logs.buf}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// detectionBearer registers a verified Account and returns a Plugin bearer
// for it, issued through server s.
func detectionBearer(t *testing.T, s *Server, userID auth.UserID, email, scope string) string {
	t.Helper()
	seedCredential(t, s.journalPath, userID, email, authTestPassword, "active", true)
	return issuePluginBearer(t, s, loginAs(t, s, email), scope)
}

func detectionBody(hash, name, membership string) string {
	nameJSON := "null"
	if name != "" {
		raw, _ := json.Marshal(name)
		nameJSON = string(raw)
	}
	return fmt.Sprintf(`{"account_hash":%q,"profile_type":"standard","display_name":%s,"membership":%q}`,
		hash, nameJSON, membership)
}

func postDetection(t *testing.T, s *Server, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := pluginRequest(http.MethodPost, "/api/character-detections", []byte(body), token)
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, req)
	return rr
}

func detectOK(t *testing.T, s *Server, token, body string) characterDetectionResponse {
	t.Helper()
	rr := postDetection(t, s, token, body)
	if rr.Code != http.StatusOK {
		t.Fatalf("POST /api/character-detections = %d: %s", rr.Code, rr.Body.String())
	}
	return decode[characterDetectionResponse](t, rr.Body.Bytes())
}

const (
	detectOwnerA = auth.UserID("71717171-7171-4171-8171-717171717171")
	detectOwnerB = auth.UserID("72727272-7272-4272-8272-727272727272")
)

func TestFirstDetectionLinksAssignsAndMakesThePrimaryCharacter(t *testing.T) {
	srv := newDetectionServers(t)
	token := detectionBearer(t, srv.a, detectOwnerA, "first-detect@example.com", "")

	first := detectOK(t, srv.a, token, detectionBody(distinctiveHash, "Zezima", "member"))
	if first.Outcome != "assigned" || first.Character == nil {
		t.Fatalf("first detection = %+v, want assigned with its Character", first)
	}
	c := first.Character
	if c.CharacterID == "" || c.DisplayLabel != "Zezima" || !c.IsPrimary || c.Access != "active" ||
		c.SlotKind == nil || *c.SlotKind != "free" || c.Membership != "member" || c.MembershipObservedAtMs == nil ||
		c.LinkedAtMs <= 0 {
		t.Errorf("first Character = %+v, want a linked, Primary, active member holding the free slot", c)
	}
	if first.WebsitePath != nil {
		t.Errorf("usable access carries a website action %q", *first.WebsitePath)
	}

	retry := detectOK(t, srv.b, token, detectionBody(distinctiveHash, "Zezima", "member"))
	if retry.Outcome != "assigned" || retry.Character == nil || retry.Character.CharacterID != c.CharacterID {
		t.Errorf("retry through the other pool = %+v, want the same assigned Character %s", retry, c.CharacterID)
	}
}

func TestADifferentLaterCharacterNeedsConfirmationAndLinksNothing(t *testing.T) {
	srv := newDetectionServers(t)
	token := detectionBearer(t, srv.a, detectOwnerA, "later-detect@example.com", "")
	main := detectOK(t, srv.a, token, detectionBody("1001", "Main", "member")).Character

	for range 2 {
		later := detectOK(t, srv.b, token, detectionBody("1002", "Alt", "f2p"))
		if later.Outcome != "confirmation_needed" || later.Character != nil || later.WebsitePath == nil {
			t.Fatalf("later Character = %+v, want confirmation_needed with a website action and no Character", later)
		}
	}
	again := detectOK(t, srv.a, token, detectionBody("1001", "Main", "member"))
	if again.Outcome != "assigned" || again.Character.CharacterID != main.CharacterID || !again.Character.IsPrimary {
		t.Errorf("the first Character after the refused one = %+v, want it still assigned and Primary", again)
	}
}

func TestRacingFirstDetectionsConnectExactlyOne(t *testing.T) {
	srv := newDetectionServers(t)
	for round := range 5 {
		owner := auth.UserID(fmt.Sprintf("73737373-7373-4373-8373-%012d", round))
		token := detectionBearer(t, srv.a, owner, fmt.Sprintf("race-%d@example.com", round), "")

		outcomes := make([]characterDetectionResponse, 2)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i, s := range []*Server{srv.a, srv.b} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				req := pluginRequest(http.MethodPost, "/api/character-detections",
					[]byte(detectionBody(fmt.Sprint(5000+i), "", "unknown")), token)
				req.Header.Set("Content-Type", "application/json")
				rr := httptest.NewRecorder()
				s.SecureHandler().ServeHTTP(rr, req)
				if rr.Code == http.StatusOK {
					_ = json.Unmarshal(rr.Body.Bytes(), &outcomes[i])
				}
			}()
		}
		close(start)
		wg.Wait()

		got := map[string]int{}
		winner := -1
		for i, o := range outcomes {
			got[o.Outcome]++
			if o.Outcome == "assigned" {
				winner = i
			}
		}
		if got["assigned"] != 1 || got["confirmation_needed"] != 1 {
			t.Fatalf("round %d outcomes = %v, want exactly one assigned and one confirmation_needed", round, got)
		}
		loser := detectOK(t, srv.a, token, detectionBody(fmt.Sprint(5000+1-winner), "", "unknown"))
		if loser.Outcome != "confirmation_needed" {
			t.Errorf("round %d: the losing identity later = %q, want it still unlinked", round, loser.Outcome)
		}
	}
}

func TestDetectionRefreshesTheLabelAndMembershipOfOneCharacter(t *testing.T) {
	srv := newDetectionServers(t)
	token := detectionBearer(t, srv.a, detectOwnerA, "rename@example.com", "")

	unnamed := detectOK(t, srv.a, token, detectionBody("1001", "", "unknown")).Character
	if unnamed.DisplayLabel != "Unnamed character" || unnamed.Membership != "unknown" || unnamed.MembershipObservedAtMs != nil {
		t.Errorf("a Character first seen without a name or membership = %+v, want the neutral label and unknown membership", unnamed)
	}
	named := detectOK(t, srv.b, token, detectionBody("1001", "Zezima", "member")).Character
	renamed := detectOK(t, srv.a, token, detectionBody("1001", "Zezima Two", "f2p")).Character
	missing := detectOK(t, srv.b, token, detectionBody("1001", "", "unknown"))

	for _, c := range []*characterJSON{named, renamed, missing.Character} {
		if c.CharacterID != unnamed.CharacterID || c.Access != "active" || !c.IsPrimary {
			t.Fatalf("detection = %+v, want the one Character %s, still assigned and Primary", c, unnamed.CharacterID)
		}
	}
	if renamed.DisplayLabel != "Zezima Two" || renamed.Membership != "f2p" {
		t.Errorf("renamed = %+v, want the new label and the newly observed membership", renamed)
	}
	if missing.Character.DisplayLabel != "Zezima Two" || missing.Character.Membership != "f2p" ||
		*missing.Character.MembershipObservedAtMs != *renamed.MembershipObservedAtMs {
		t.Errorf("a missing name and unsettled membership = %+v, want the stored label and membership kept", missing.Character)
	}
}

func TestALinkedInactiveCharacterGetsItsAccessStateAndAssignmentsStay(t *testing.T) {
	srv := newDetectionServers(t)
	token := detectionBearer(t, srv.a, detectOwnerA, "inactive@example.com", "")
	main := detectOK(t, srv.a, token, detectionBody("1001", "Main", "member")).Character
	db := openJournalFile(t, srv.a.journalPath)
	if _, err := db.Exec(`INSERT INTO characters (character_id, user_id, account_hash, display_name, membership, linked_at_ms)
		VALUES ('11111111-1111-4111-8111-111111111111', ?, 1002, 'Alt', 'unknown', 1)`, string(detectOwnerA)); err != nil {
		t.Fatal(err)
	}

	alt := detectOK(t, srv.b, token, detectionBody("1002", "Alt", "f2p"))
	if alt.Outcome != "inactive" || alt.Character == nil || alt.Character.Access != "no_capacity" ||
		alt.Character.SlotKind != nil || alt.Character.IsPrimary || alt.WebsitePath == nil {
		t.Fatalf("a linked Character without capacity = %+v, want inactive, no_capacity, a website action", alt)
	}
	if again := detectOK(t, srv.a, token, detectionBody("1001", "Main", "member")); again.Outcome != "assigned" ||
		again.Character.CharacterID != main.CharacterID {
		t.Errorf("after the inactive detection the first Character = %+v, want its assignment untouched", again)
	}

	// A released assignment stays released, and the free slot it left is
	// not taken by whichever Character is detected next.
	if _, err := db.Exec(`UPDATE character_assignments SET ended_at_ms = assigned_at_ms + 1 WHERE user_id = ?`,
		string(detectOwnerA)); err != nil {
		t.Fatal(err)
	}
	for _, hash := range []string{"1001", "1002", "1001"} {
		got := detectOK(t, srv.b, token, detectionBody(hash, "", "unknown"))
		if got.Outcome != "inactive" || got.Character.Access != "unassigned" || got.WebsitePath == nil {
			t.Errorf("detection of %s after the release = %+v, want inactive and unassigned", hash, got)
		}
	}
}

func TestDetectionRefusesUnavailableAndNonCanonicalHashes(t *testing.T) {
	srv := newDetectionServers(t)
	token := detectionBearer(t, srv.a, detectOwnerA, "bad-hash@example.com", "")
	// Alternating pools keeps the refusals inside each pool's own burst.
	for i, raw := range []string{`"-1"`, `"01"`, `"-0"`, `"+7"`, `" 7"`, `"1e3"`, `""`,
		`"9223372036854775808"`, `"-9223372036854775809"`, `7364519283746501928`, `null`} {
		body := fmt.Sprintf(`{"account_hash":%s,"profile_type":"standard","display_name":"Zezima","membership":"member"}`, raw)
		rr := postDetection(t, []*Server{srv.a, srv.b}[i%2], token, body)
		if rr.Code != http.StatusUnprocessableEntity || decode[errorBody](t, rr.Body.Bytes()).Code != "invalid_account_hash" {
			t.Errorf("account_hash %s = %d %s, want 422 invalid_account_hash", raw, rr.Code, rr.Body.String())
		}
		if trimmed := strings.Trim(raw, `"`); len(trimmed) > 2 && strings.Contains(rr.Body.String(), trimmed) {
			t.Errorf("the refusal echoes the presented hash: %s", rr.Body.String())
		}
	}
	if first := detectOK(t, srv.a, token, detectionBody("1001", "Zezima", "member")); first.Outcome != "assigned" {
		t.Errorf("a valid detection after the refusals = %q, want it to be the Account's first link", first.Outcome)
	}
}

func TestDetectionRefusesEveryProfileTypeButStandard(t *testing.T) {
	srv := newDetectionServers(t)
	token := detectionBearer(t, srv.a, detectOwnerA, "profile@example.com", "")
	for _, profile := range []string{`"deadman"`, `"seasonal"`, `"beta"`, `"STANDARD"`, `""`, `null`} {
		body := fmt.Sprintf(`{"account_hash":"1001","profile_type":%s,"display_name":"Zezima","membership":"member"}`, profile)
		rr := postDetection(t, srv.a, token, body)
		if rr.Code != http.StatusUnprocessableEntity || decode[errorBody](t, rr.Body.Bytes()).Code != "unsupported_profile_type" {
			t.Errorf("profile_type %s = %d %s, want 422 unsupported_profile_type", profile, rr.Code, rr.Body.String())
		}
	}
	if first := detectOK(t, srv.a, token, detectionBody("1001", "Zezima", "member")); first.Outcome != "assigned" {
		t.Errorf("a standard detection after the refusals = %q, want it to be the Account's first link", first.Outcome)
	}
}

func TestDetectionRefusesMalformedBodies(t *testing.T) {
	srv := newDetectionServers(t)
	token := detectionBearer(t, srv.a, detectOwnerA, "malformed@example.com", "")
	for name, body := range map[string]string{
		"unknown member":      `{"account_hash":"1","profile_type":"standard","display_name":null,"membership":"member","user_id":"x"}`,
		"missing membership":  `{"account_hash":"1","profile_type":"standard","display_name":null}`,
		"unknown membership":  `{"account_hash":"1","profile_type":"standard","display_name":null,"membership":"gold"}`,
		"name too long":       detectionBody("1", strings.Repeat("n", 65), "member"),
		"control in the name": detectionBody("1", "Zez\u0007ima", "member"),
		"repeated member":     `{"account_hash":"1","account_hash":"2","profile_type":"standard","display_name":null,"membership":"member"}`,
		"trailing data":       detectionBody("1", "", "member") + "{}",
		"not an object":       `[]`,
	} {
		if rr := postDetection(t, srv.a, token, body); rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s = %d %s, want 422", name, rr.Code, rr.Body.String())
		}
	}
	if first := detectOK(t, srv.a, token, detectionBody("1", "", "unknown")); !first.Character.IsPrimary {
		t.Error("a refused body linked a Character")
	}
}

func TestDetectionIsPluginOnlyAndNeedsNoCapabilityScope(t *testing.T) {
	srv := newDetectionServers(t)
	seedCredential(t, srv.a.journalPath, detectOwnerA, "policy@example.com", authTestPassword, "active", true)
	browser := loginAs(t, srv.a, "policy@example.com")
	body := detectionBody("1001", "Zezima", "member")

	rr := httptest.NewRecorder()
	unauthenticated := secureRequest(http.MethodPost, "/api/character-detections")
	srv.a.SecureHandler().ServeHTTP(rr, unauthenticated)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("unauthenticated = %d, want 401", rr.Code)
	}
	if rr := browser.postCSRF("/api/character-detections", []byte(body)); rr.Code != http.StatusUnauthorized ||
		decode[errorBody](t, rr.Body.Bytes()).Code != "authentication_required" {
		t.Errorf("verified Browser session with CSRF = %d %s, want 401", rr.Code, rr.Body.String())
	}

	readOnly := issuePluginBearer(t, srv.a, browser, "trades:read")
	if got := detectOK(t, srv.b, readOnly, body); got.Outcome != "assigned" {
		t.Errorf("a Plugin session with an unrelated scope = %q, want detection to resolve the caller", got.Outcome)
	}

	db := openJournalFile(t, srv.a.journalPath)
	if _, err := db.Exec(`UPDATE users SET status = 'disabled' WHERE user_id = ?`, string(detectOwnerA)); err != nil {
		t.Fatal(err)
	}
	if rr := postDetection(t, srv.a, readOnly, body); rr.Code != http.StatusUnauthorized {
		t.Errorf("a Plugin session of a disabled Account = %d, want 401", rr.Code)
	}
}

func TestTheHashNeverLeavesTheServer(t *testing.T) {
	srv := newDetectionServers(t)
	tokenA := detectionBearer(t, srv.a, detectOwnerA, "leak-a@example.com", "")
	tokenB := detectionBearer(t, srv.a, detectOwnerB, "leak-b@example.com", "")
	bodies := []string{}
	record := func(rr *httptest.ResponseRecorder) { bodies = append(bodies, rr.Body.String()) }

	record(postDetection(t, srv.a, tokenA, detectionBody(distinctiveHash, "", "member")))   // assigned
	record(postDetection(t, srv.b, tokenA, detectionBody("1002", "Alt", "f2p")))            // confirmation needed
	record(postDetection(t, srv.a, tokenB, detectionBody(distinctiveHash, "Other", "f2p"))) // another Account's first
	db := openJournalFile(t, srv.a.journalPath)
	if _, err := db.Exec(`UPDATE character_assignments SET ended_at_ms = assigned_at_ms + 1`); err != nil {
		t.Fatal(err)
	}
	record(postDetection(t, srv.b, tokenA, detectionBody(distinctiveHash, "", "unknown"))) // inactive
	record(postDetection(t, srv.a, tokenA, `{"account_hash":"`+distinctiveHash+`","profile_type":"deadman","display_name":null,"membership":"member"}`))
	record(postDetection(t, srv.a, tokenA, `{"account_hash":"0`+distinctiveHash+`","profile_type":"standard","display_name":null,"membership":"member"}`))

	for _, body := range bodies {
		if strings.Contains(body, distinctiveHash) {
			t.Errorf("a response carries the account hash: %s", body)
		}
	}
	if strings.Contains(srv.logs.String(), distinctiveHash) {
		t.Errorf("a log line carries the account hash:\n%s", srv.logs.String())
	}
}
