package web

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/zachjustice/quality-flipping-algorithm/internal/access"
	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/ratelimit"
	"golang.org/x/time/rate"
)

const adviceBody = `{"active_offers":[],"gold":1000000,"slots":4,"membership":"member","f2p_world":false}`
const adviceQuery = "active_offers=[]&horizon=30&gold=1000000&slots=4&membership=member&f2p_world=false"

func pluginGetCharacter(s *Server, token, character, suffix string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, pluginRequest(http.MethodGet, "/api/characters/"+character+suffix, nil, token))
	return rr
}

func TestInactiveCharacterCannotGetOrReplayAdviceButKeepsEvidenceAndHistory(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	key := uuid.NewString()
	first := postRecsKeyed(f.a, key, adviceBody)
	if first.Code != http.StatusOK {
		t.Fatalf("first Recommendation = %d: %s", first.Code, first.Body.String())
	}
	firstAdvice := decodeRecs(t, first)
	if len(firstAdvice.Items) == 0 {
		t.Fatal("first Recommendation has no item for the Decision upload")
	}
	if rr := getQuote(f.a, recOutside, adviceQuery); rr.Code != http.StatusOK {
		t.Fatalf("Quote before assignment loss = %d: %s", rr.Code, rr.Body.String())
	}
	endAssignments(t, f, recOwnerA)
	refused := func(when string) {
		t.Helper()
		for name, rr := range map[string]*httptest.ResponseRecorder{
			"new Recommendation":      postRecs(f.a, adviceBody),
			"replayed Recommendation": postRecsKeyed(f.a, key, adviceBody),
			"Snapshot Quote":          getQuote(f.a, recFree, adviceQuery),
			"cached Quote":            getQuote(f.a, recOutside, adviceQuery),
		} {
			if rr.Code != http.StatusForbidden || decode[errorBody](t, rr.Body.Bytes()).Code != "character_inactive" {
				t.Errorf("%s %s = %d %s, want 403 character_inactive", name, when, rr.Code, rr.Body.String())
				continue
			}
			// The refusal says why, so a client holding advice can explain it.
			c := decode[characterInactiveBody](t, rr.Body.Bytes()).Character
			if c == nil || c.CharacterID != characterOf(recOwnerA) || c.AccessDecision.State != access.StateInactive ||
				c.AccessDecision.Reason == nil || *c.AccessDecision.Reason != access.ReasonUnassigned || c.SlotCapacity != 1 {
				t.Errorf("%s %s Character = %+v, want this unassigned Character and its capacity", name, when, c)
			}
		}
	}
	refused("after the assignment ended")
	for _, suffix := range []string{"/offers", "/flips", "/history", "/timeseries?tz=UTC", "/top-items", "/last-buy/101"} {
		if rr := f.a.do(http.MethodGet, f.a.char(suffix), nil, nil); rr.Code != http.StatusOK {
			t.Errorf("inactive GET %s = %d: %s", suffix, rr.Code, rr.Body.String())
		}
	}
	token := issuePluginBearer(t, f.s, f.a, "")
	for _, suffix := range []string{"/slots", "/last-buy/101", "/flips"} {
		rr := pluginGetCharacter(f.s, token, characterOf(recOwnerA), suffix)
		if rr.Code != http.StatusOK {
			t.Errorf("inactive Plugin GET %s = %d: %s", suffix, rr.Code, rr.Body.String())
		}
	}
	if rr := uploadAsPlugin(f.s, token, parentUploadBody(parentJSON("inactive-offer", "BUYING", 0))); rr.Code != http.StatusOK {
		t.Errorf("inactive Offer upload = %d: %s", rr.Code, rr.Body.String())
	}
	if rr := postObservationsAsPlugin(f.s, token, observationBatchBody("inactive-batch", nil, observationJSON("inactive-event", "inactive-offer", 0, 0, "BUYING", "snapshot"))); rr.Code != http.StatusOK {
		t.Errorf("inactive Observation upload = %d: %s", rr.Code, rr.Body.String())
	}
	decision := decisionJSON("inactive-decision", firstAdvice.RecommendationID, firstAdvice.Items[0], "skip")
	rr := f.a.do(http.MethodPost, f.a.char("/decisions"), []byte(decision), map[string]string{"X-CSRF-Token": csrfFor(t, f.a), "Content-Type": "application/json"})
	if rr.Code != http.StatusOK {
		t.Errorf("inactive Decision upload = %d: %s", rr.Code, rr.Body.String())
	}
	pluginDecision := decisionJSON("inactive-plugin-decision", firstAdvice.RecommendationID, firstAdvice.Items[0], "skip")
	pluginRR := httptest.NewRecorder()
	pluginReq := pluginRequest(http.MethodPost, bearerChar(token, "/decisions"), []byte(pluginDecision), token)
	pluginReq.Header.Set("Content-Type", "application/json")
	f.s.SecureHandler().ServeHTTP(pluginRR, pluginReq)
	if pluginRR.Code != http.StatusOK {
		t.Errorf("inactive Plugin Decision upload = %d: %s", pluginRR.Code, pluginRR.Body.String())
	}
	refused("after evidence uploads")
	if got := countRows(t, f.s.journalPath, "recommendations"); got != 1 {
		t.Errorf("inactive requests saved %d Recommendations, want 1", got)
	}
}

func endAssignments(t *testing.T, f *recFixture, owner auth.UserID) {
	t.Helper()
	db := openJournalFile(t, f.s.journalPath)
	if _, err := db.Exec(`UPDATE character_assignments SET ended_at_ms = assigned_at_ms + 1 WHERE user_id = ?`, string(owner)); err != nil {
		t.Fatal(err)
	}
}

// A revoked Plugin session cannot collect advice it was already given: the
// replayed Recommendation and the cached Quote both need a live credential.
func TestRevokedPluginCannotReplayAdvice(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	token := issuePluginBearer(t, f.s, f.a, "")
	key := uuid.NewString()
	if rr := postRecsAsPluginKeyed(f.s, token, key, adviceBody); rr.Code != http.StatusOK {
		t.Fatalf("first Recommendation = %d: %s", rr.Code, rr.Body.String())
	}
	if rr := getQuoteAsPlugin(f.s, token, recOutside, adviceQuery); rr.Code != http.StatusOK {
		t.Fatalf("first Quote = %d: %s", rr.Code, rr.Body.String())
	}
	if rr := logoutAsPlugin(f.s, token); rr.Code != http.StatusNoContent {
		t.Fatalf("Plugin logout = %d: %s", rr.Code, rr.Body.String())
	}
	if rr := postRecsAsPluginKeyed(f.s, token, key, adviceBody); rr.Code != http.StatusUnauthorized {
		t.Errorf("replayed Recommendation after logout = %d, want 401", rr.Code)
	}
	if rr := getQuoteAsPlugin(f.s, token, recOutside, adviceQuery); rr.Code != http.StatusUnauthorized {
		t.Errorf("cached Quote after logout = %d, want 401", rr.Code)
	}
}

func assignExtraCharacter(t *testing.T, f *recFixture, character, hash, slot string) {
	t.Helper()
	db := openJournalFile(t, f.s.journalPath)
	if _, err := db.Exec(`INSERT INTO characters (character_id, user_id, account_hash, membership, linked_at_ms) VALUES (?, ?, ?, 'unknown', 2)`, character, string(recOwnerA), hash); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO character_slots (slot_id, user_id, kind, created_at_ms) VALUES (?, ?, 'purchased', 2)`, slot, string(recOwnerA)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO character_assignments (assignment_id, user_id, slot_id, character_id, assigned_at_ms) VALUES (?, ?, ?, ?, 2)`, "assignment:"+slot, string(recOwnerA), slot, character); err != nil {
		t.Fatal(err)
	}
}

func TestSeveralCharactersShareOneDeviceAndAccountBudget(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	// Hold refill still while HTTP requests show that another Character cannot
	// create another Account allowance.
	slowQuotes, slowRecommendations := quoteLimiterConfig, recommendationLimiterConfig
	slowQuotes.Rate, slowRecommendations.Rate = rate.Every(time.Hour), rate.Every(time.Hour)
	f.s.limits.quotes = ratelimit.NewRegistry(slowQuotes)
	f.s.limits.recommend = ratelimit.NewRegistry(slowRecommendations)
	characters := []string{characterOf(recOwnerA), uuid.NewString(), uuid.NewString()}
	assignExtraCharacter(t, f, characters[1], "2", "slot:2")
	assignExtraCharacter(t, f, characters[2], "3", "slot:3")
	token := issuePluginBearer(t, f.s, f.a, "")
	for i := 0; i < 12; i++ {
		character := characters[i%len(characters)]
		body := parentUploadBody(parentJSON(fmt.Sprintf("offer-%d", i), "BUYING", 0))
		rr := httptest.NewRecorder()
		f.s.SecureHandler().ServeHTTP(rr, pluginRequest(http.MethodPost, "/api/characters/"+character+"/offers", []byte(body), token))
		if rr.Code != http.StatusOK {
			t.Fatalf("device upload %d for Character %s = %d: %s", i+1, character, rr.Code, rr.Body.String())
		}
	}
	deviceLimit := httptest.NewRecorder()
	f.s.SecureHandler().ServeHTTP(deviceLimit, pluginRequest(http.MethodPost, "/api/characters/"+characters[1]+"/offers", []byte(parentUploadBody()), token))
	if deviceLimit.Code != http.StatusTooManyRequests {
		t.Errorf("thirteenth upload on the same device = %d: %s, want shared 429", deviceLimit.Code, deviceLimit.Body.String())
	}
	for i := 0; i < quoteLimiterConfig.Burst; i++ {
		character := characters[i%len(characters)]
		rr := pluginGetCharacter(f.s, token, character, fmt.Sprintf("/quote/%d?%s", recOutside, adviceQuery))
		if rr.Code != http.StatusOK {
			t.Fatalf("Quote %d for Character %s = %d: %s", i+1, character, rr.Code, rr.Body.String())
		}
	}
	if rr := pluginGetCharacter(f.s, token, characters[2], fmt.Sprintf("/quote/%d?%s", recOutside, adviceQuery)); rr.Code != http.StatusTooManyRequests {
		t.Errorf("Quote past shared Account burst = %d: %s, want 429", rr.Code, rr.Body.String())
	}
	for i := 0; i < recommendationLimiterConfig.Burst; i++ {
		character := characters[i%len(characters)]
		rr := httptest.NewRecorder()
		req := pluginRequest(http.MethodPost, "/api/characters/"+character+"/recommendations", []byte(adviceBody), token)
		req.Header.Set(idempotencyKeyHeader, uuid.NewString())
		req.Header.Set("Content-Type", "application/json")
		f.s.SecureHandler().ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("Recommendation %d for Character %s = %d: %s", i+1, character, rr.Code, rr.Body.String())
		}
	}
	tooMany := httptest.NewRecorder()
	request := pluginRequest(http.MethodPost, "/api/characters/"+characters[2]+"/recommendations", []byte(adviceBody), token)
	request.Header.Set(idempotencyKeyHeader, uuid.NewString())
	request.Header.Set("Content-Type", "application/json")
	f.s.SecureHandler().ServeHTTP(tooMany, request)
	if tooMany.Code != http.StatusTooManyRequests {
		t.Errorf("Recommendation past shared Account burst = %d: %s, want 429", tooMany.Code, tooMany.Body.String())
	}
}

func TestRecommendationKeyAndHistoryCursorBelongToOneCharacter(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	alt := seedAlternateCharacter(t, f.s.journalPath, recOwnerA)
	db := openJournalFile(t, f.s.journalPath)
	if _, err := db.Exec(`INSERT INTO character_slots (slot_id, user_id, kind, created_at_ms) VALUES ('second', ?, 'purchased', 2)`, string(recOwnerA)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO character_assignments (assignment_id, user_id, slot_id, character_id, assigned_at_ms) VALUES ('second-assignment', ?, 'second', ?, 2)`, string(recOwnerA), alt); err != nil {
		t.Fatal(err)
	}
	key := uuid.NewString()
	first := postRecsKeyed(f.a, key, adviceBody)
	if first.Code != http.StatusOK {
		t.Fatalf("first = %d: %s", first.Code, first.Body.String())
	}
	headers := map[string]string{"X-CSRF-Token": csrfFor(t, f.a), "Content-Type": "application/json", idempotencyKeyHeader: key}
	second := f.a.do(http.MethodPost, "/api/characters/"+alt+"/recommendations", []byte(adviceBody), headers)
	if second.Code != http.StatusOK || strings.Contains(second.Body.String(), characterOf(recOwnerA)) {
		t.Fatalf("second = %d: %s", second.Code, second.Body.String())
	}
	if first.Body.String() == second.Body.String() {
		t.Fatal("same key replayed the first Character's response")
	}
	mainHistory := readSnapshot(t, f.s, recOwnerA, "?range=all")
	altHistory := f.a.do(http.MethodGet, "/api/characters/"+alt+"/history?range=all", nil, nil)
	if altHistory.Code != http.StatusOK {
		t.Fatalf("alt History = %d: %s", altHistory.Code, altHistory.Body.String())
	}
	if got := decode[snapshotRead](t, altHistory.Body.Bytes()); got.SnapshotID == mainHistory.SnapshotID {
		t.Fatal("empty Character Portfolios share a snapshot id")
	}
	cursor := f.s.makeHistoryCursor(characterOf(recOwnerA), mainHistory.SnapshotID, "completed_at", "desc", historyPageSize, mainHistory.GeneratedAtMs)
	rr := f.a.do(http.MethodGet, "/api/characters/"+alt+"/history?range=all&cursor="+url.QueryEscape(*cursor), nil, nil)
	if rr.Code != http.StatusUnprocessableEntity || decode[errorBody](t, rr.Body.Bytes()).Code != "cursor_mismatch" {
		t.Errorf("other Character's cursor = %d: %s, want 422 cursor_mismatch", rr.Code, rr.Body.String())
	}
}

// A replay is served only under the decision its bytes were committed with.
func TestReplayRechecksTheCommittedAccessDecision(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	db := openJournalFile(t, f.s.journalPath)
	for _, tc := range []struct {
		name   string
		stored string
		want   int
	}{
		{"changed decision", `json_set(response_json, '$.access_decision.state', 'paid')`, http.StatusConflict},
		{"no recorded decision", `json_remove(response_json, '$.access_decision')`, http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := uuid.NewString()
			first := postRecsKeyed(f.a, key, adviceBody)
			if first.Code != http.StatusOK {
				t.Fatalf("first Recommendation = %d: %s", first.Code, first.Body.String())
			}
			id := decodeRecs(t, first).RecommendationID
			if _, err := db.Exec(`UPDATE recommendations SET response_json = `+tc.stored+` WHERE recommendation_id = ?`, id); err != nil {
				t.Fatal(err)
			}
			replay := postRecsKeyed(f.a, key, adviceBody)
			if replay.Code != tc.want {
				t.Fatalf("replay = %d %s, want %d", replay.Code, replay.Body.String(), tc.want)
			}
			if tc.want == http.StatusConflict && decode[errorBody](t, replay.Body.Bytes()).Code != "access_changed" {
				t.Errorf("replay code = %s, want access_changed", replay.Body.String())
			}
		})
	}
}

func TestLegacyRecommendationCannotReplayAfterUseTen(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	start := time.Now().UnixMilli()
	setNowMs(t, start)
	key := uuid.NewString()
	first := postRecsKeyed(f.a, key, adviceBody)
	if first.Code != http.StatusOK {
		t.Fatalf("first Recommendation = %d: %s", first.Code, first.Body.String())
	}
	id := decodeRecs(t, first).RecommendationID
	db := openJournalFile(t, f.s.journalPath)
	if _, err := db.Exec(`UPDATE recommendations SET response_json = json_remove(response_json, '$.access_decision') WHERE recommendation_id = ?`, id); err != nil {
		t.Fatal(err)
	}
	seedUses(t, f.s.journalPath, recOwnerA, characterOf(recOwnerA), start, 100)
	replay := postRecsKeyed(f.a, key, adviceBody)
	if replay.Code != http.StatusConflict || decode[errorBody](t, replay.Body.Bytes()).Code != "access_changed" {
		t.Fatalf("legacy replay after 100 uses = %d %s, want 409 access_changed", replay.Code, replay.Body.String())
	}
}

// Advice is checked again once it is served: whatever happened to the
// Character while the request waited decides the response, as the first
// check would have.
func TestAdviceRechecksAccessAfterServing(t *testing.T) {
	type change struct {
		name  string
		apply func(t *testing.T, f *recFixture, start int64)
		want  func(t *testing.T, rr *httptest.ResponseRecorder)
	}
	inactive := func(reason access.Reason) func(*testing.T, *httptest.ResponseRecorder) {
		return func(t *testing.T, rr *httptest.ResponseRecorder) {
			t.Helper()
			if rr.Code != http.StatusForbidden || decode[errorBody](t, rr.Body.Bytes()).Code != "character_inactive" {
				t.Fatalf("= %d %s, want 403 character_inactive", rr.Code, rr.Body.String())
			}
			c := decode[characterInactiveBody](t, rr.Body.Bytes()).Character
			if c == nil || c.CharacterID != characterOf(recOwnerA) || c.AccessDecision.State != access.StateInactive ||
				c.AccessDecision.Reason == nil || *c.AccessDecision.Reason != reason {
				t.Errorf("Character = %+v, want this Character inactive with %s", c, reason)
			}
		}
	}
	coded := func(status int, code string) func(*testing.T, *httptest.ResponseRecorder) {
		return func(t *testing.T, rr *httptest.ResponseRecorder) {
			t.Helper()
			if rr.Code != status || decode[errorBody](t, rr.Body.Bytes()).Code != code {
				t.Fatalf("= %d %s, want %d %s", rr.Code, rr.Body.String(), status, code)
			}
		}
	}
	changes := []change{
		{"released", func(t *testing.T, f *recFixture, _ int64) { endAssignments(t, f, recOwnerA) }, inactive(access.ReasonUnassigned)},
		{"reassigned", func(t *testing.T, f *recFixture, _ int64) {
			alt := seedAlternateCharacter(t, f.s.journalPath, recOwnerA)
			endAssignments(t, f, recOwnerA)
			if _, err := openJournalFile(t, f.s.journalPath).Exec(`INSERT INTO character_assignments
				(assignment_id, user_id, slot_id, character_id, assigned_at_ms) VALUES ('reassigned', ?1, 'free:' || ?1, ?2, 3)`,
				string(recOwnerA), alt); err != nil {
				t.Fatal(err)
			}
		}, inactive(access.ReasonNoCapacity)},
		{"deleted", func(t *testing.T, f *recFixture, _ int64) {
			// Deletion bypasses the foreign keys of the Character's history.
			db, err := sql.Open("sqlite", f.s.journalPath+"?_busy_timeout=5000")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(`DELETE FROM characters WHERE character_id = ?`, characterOf(recOwnerA)); err != nil {
				t.Fatal(err)
			}
		}, coded(http.StatusNotFound, "not_found")},
		{"allowance used up", func(t *testing.T, f *recFixture, start int64) {
			seedUses(t, f.s.journalPath, recOwnerA, characterOf(recOwnerA), start, access.FreeAllowanceLimit)
		}, coded(http.StatusConflict, "access_changed")},
	}
	routes := map[string]func(f *recFixture) *httptest.ResponseRecorder{
		"Recommendation": func(f *recFixture) *httptest.ResponseRecorder { return postRecs(f.a, adviceBody) },
		"Quote":          func(f *recFixture) *httptest.ResponseRecorder { return getQuote(f.a, recFree, adviceQuery) },
	}
	for route, send := range routes {
		for _, c := range changes {
			t.Run(route+"/"+c.name, func(t *testing.T) {
				f := newRecFixture(t)
				f.tick(t)
				start := time.Now().UnixMilli()
				setNowMs(t, start)
				f.s.adviceAfterServe = func() { c.apply(t, f, start) }
				c.want(t, send(f))
			})
		}
	}
}

// An assignment that changes while a Recommendation is built settles the
// request before anything is saved or metered: the Character's current
// access answers it, and the unused key later serves fresh advice under the
// new assignment.
func TestRecommendationSettlesAnAssignmentChangedDuringTheBuild(t *testing.T) {
	changes := []struct {
		name  string
		apply func(t *testing.T, f *recFixture)
		want  int
		code  string
		retry int
	}{
		{"free to inactive", func(t *testing.T, f *recFixture) { endAssignments(t, f, recOwnerA) },
			http.StatusForbidden, "character_inactive", http.StatusForbidden},
		{"free to paid", func(t *testing.T, f *recFixture) {
			endAssignments(t, f, recOwnerA)
			db := openJournalFile(t, f.s.journalPath)
			if _, err := db.Exec(`INSERT INTO character_slots (slot_id, user_id, kind, created_at_ms) VALUES ('paid', ?, 'purchased', 3)`, string(recOwnerA)); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`INSERT INTO character_assignments (assignment_id, user_id, slot_id, character_id, assigned_at_ms) VALUES ('paid', ?, 'paid', ?, 3)`,
				string(recOwnerA), characterOf(recOwnerA)); err != nil {
				t.Fatal(err)
			}
		}, http.StatusConflict, "access_changed", http.StatusOK},
	}
	for _, c := range changes {
		t.Run(c.name, func(t *testing.T) {
			f := newRecFixture(t)
			f.tick(t)
			setNowMs(t, time.Now().UnixMilli())
			builds := 0
			f.s.recommendationAbsent = func() {
				builds++
				if builds == 1 {
					c.apply(t, f)
				}
			}
			key := uuid.NewString()
			rr := postRecsKeyed(f.a, key, adviceBody)
			if rr.Code != c.want || decode[errorBody](t, rr.Body.Bytes()).Code != c.code {
				t.Fatalf("= %d %s, want %d %s", rr.Code, rr.Body.String(), c.want, c.code)
			}
			if builds != 1 {
				t.Errorf("builds = %d, want the one under the old assignment", builds)
			}
			for _, table := range []string{"recommendations", "usage_windows", "usage_ideas"} {
				if n := countRows(t, f.s.journalPath, table); n != 0 {
					t.Errorf("%s = %d rows, want none from the invalidated build", table, n)
				}
			}
			retry := postRecsKeyed(f.a, key, adviceBody)
			if retry.Code != c.retry {
				t.Fatalf("retry = %d %s, want %d", retry.Code, retry.Body.String(), c.retry)
			}
			if c.retry != http.StatusOK {
				return
			}
			if got := decodeRecs(t, retry); got.AccessDecision.State != access.StatePaid || got.Allowance != nil {
				t.Errorf("retry = %+v, want paid advice without an allowance", got)
			}
			if n := countRows(t, f.s.journalPath, "usage_ideas"); n != 0 {
				t.Errorf("paid retry metered %d ideas", n)
			}
			if replay := postRecsKeyed(f.a, key, adviceBody); replay.Code != http.StatusOK || replay.Body.String() != retry.Body.String() {
				t.Errorf("replay under the paid assignment = %d %s, want the stored bytes", replay.Code, replay.Body.String())
			}
		})
	}
}

// The serving transaction's assignment must be the one the request checked:
// advice is never shaped for a decision the gate no longer supports.
func TestGatedDecisionRefusesAnotherAssignment(t *testing.T) {
	free, err := access.Decide(access.Input{Assignment: access.AssignmentFree, Allowance: &access.Allowance{Limit: access.FreeAllowanceLimit}})
	if err != nil {
		t.Fatal(err)
	}
	paid, err := access.Decide(access.Input{Assignment: access.AssignmentPurchased})
	if err != nil {
		t.Fatal(err)
	}
	freeGate := journal.AdviceGate{Assignment: journal.AdviceAssignment{State: journal.AdviceFree, ID: "f"}, FreeUsage: &journal.FreeUsage{}}
	paidGate := journal.AdviceGate{Assignment: journal.AdviceAssignment{State: journal.AdvicePaid, ID: "p"}}
	inactiveGate := journal.AdviceGate{Assignment: journal.AdviceAssignment{State: journal.AdviceInactive}}
	for name, c := range map[string]struct {
		checked access.Contract
		gate    journal.AdviceGate
		want    access.State
	}{
		"free under free":         {free, freeGate, access.StateFree},
		"paid under paid":         {paid, paidGate, access.StatePaid},
		"paid under inactive":     {paid, inactiveGate, ""},
		"free under paid":         {free, paidGate, ""},
		"paid under free":         {paid, freeGate, ""},
		"paid under another paid": {paid, journal.AdviceGate{Assignment: journal.AdviceAssignment{State: journal.AdvicePaid, ID: "other"}}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := gatedDecision(c.checked, map[access.State]string{access.StatePaid: "p", access.StateFree: "f"}[c.checked.AccessDecision.State], c.gate)
			if c.want == "" {
				if !errors.Is(err, journal.ErrAdviceAssignmentChanged) {
					t.Fatalf("gatedDecision = %+v, %v; want ErrAdviceAssignmentChanged", got, err)
				}
				return
			}
			if err != nil || got.AccessDecision.State != c.want {
				t.Errorf("gatedDecision = %+v, %v; want %s", got, err, c.want)
			}
		})
	}
}

// Moving between purchased slots after preflight must not let advice shaped
// under the old assignment commit through a same-kind gate.
func TestAdviceRejectsPaidSlotChangeBeforeGateRead(t *testing.T) {
	for _, route := range []string{"Recommendation", "Quote"} {
		t.Run(route, func(t *testing.T) {
			f := newRecFixture(t)
			f.tick(t)
			reassign := paidSlotReassignment(t, f)
			f.s.adviceAfterPreflight = func() {
				f.s.adviceAfterPreflight = nil
				reassign()
			}
			key := uuid.NewString()
			send := func() *httptest.ResponseRecorder {
				if route == "Recommendation" {
					return postRecsKeyed(f.a, key, adviceBody)
				}
				return getQuote(f.a, recFree, adviceQuery)
			}
			first := send()
			if first.Code != http.StatusConflict || decode[errorBody](t, first.Body.Bytes()).Code != "access_changed" {
				t.Fatalf("first = %d %s, want 409 access_changed", first.Code, first.Body.String())
			}
			for _, table := range []string{"recommendations", "usage_windows", "usage_ideas"} {
				if n := countRows(t, f.s.journalPath, table); n != 0 {
					t.Errorf("%s = %d rows after invalidated request, want none", table, n)
				}
			}
			retry := send()
			if retry.Code != http.StatusOK {
				t.Fatalf("retry under paid-b = %d %s", retry.Code, retry.Body.String())
			}
			if route == "Recommendation" {
				replay := send()
				if replay.Code != http.StatusOK || replay.Body.String() != retry.Body.String() {
					t.Errorf("same-assignment replay = %d %s, want %s", replay.Code, replay.Body.String(), retry.Body.String())
				}
			}
		})
	}
}

// paidSlotReassignment prepares a Character on a purchased slot and returns
// the transition to a different purchased slot.
func paidSlotReassignment(t *testing.T, f *recFixture) func() {
	t.Helper()
	endAssignments(t, f, recOwnerA)
	db := openJournalFile(t, f.s.journalPath)
	for _, slot := range []string{"paid-a", "paid-b"} {
		if _, err := db.Exec(`INSERT INTO character_slots (slot_id, user_id, kind, created_at_ms) VALUES (?, ?, 'purchased', 3)`, slot, string(recOwnerA)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO character_assignments (assignment_id, user_id, slot_id, character_id, assigned_at_ms) VALUES ('assignment-a', ?, 'paid-a', ?, 3)`, string(recOwnerA), characterOf(recOwnerA)); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if _, err := db.Exec(`UPDATE character_assignments SET ended_at_ms = 4 WHERE assignment_id = 'assignment-a'`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO character_assignments (assignment_id, user_id, slot_id, character_id, assigned_at_ms) VALUES ('assignment-b', ?, 'paid-b', ?, 5)`, string(recOwnerA), characterOf(recOwnerA)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAdviceRejectsPaidSlotChangeAfterServing(t *testing.T) {
	for _, route := range []string{"Recommendation", "Quote"} {
		t.Run(route, func(t *testing.T) {
			f := newRecFixture(t)
			f.tick(t)
			reassign := paidSlotReassignment(t, f)
			f.s.adviceAfterServe = func() {
				f.s.adviceAfterServe = nil
				reassign()
			}
			var rr *httptest.ResponseRecorder
			if route == "Recommendation" {
				rr = postRecs(f.a, adviceBody)
			} else {
				rr = getQuote(f.a, recFree, adviceQuery)
			}
			if rr.Code != http.StatusConflict || decode[errorBody](t, rr.Body.Bytes()).Code != "access_changed" {
				t.Fatalf("response = %d %s, want 409 access_changed", rr.Code, rr.Body.String())
			}
		})
	}
}

func TestRecommendationReplayRejectsAnotherPaidAssignment(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	reassign := paidSlotReassignment(t, f)
	key := uuid.NewString()
	first := postRecsKeyed(f.a, key, adviceBody)
	if first.Code != http.StatusOK {
		t.Fatalf("first = %d %s", first.Code, first.Body.String())
	}
	replay := postRecsKeyed(f.a, key, adviceBody)
	if replay.Code != http.StatusOK || replay.Body.String() != first.Body.String() {
		t.Fatalf("same-assignment replay = %d %s, want stored bytes", replay.Code, replay.Body.String())
	}
	reassign()
	replay = postRecsKeyed(f.a, key, adviceBody)
	if replay.Code != http.StatusConflict || decode[errorBody](t, replay.Body.Bytes()).Code != "access_changed" {
		t.Fatalf("replay under another paid assignment = %d %s, want 409 access_changed", replay.Code, replay.Body.String())
	}
	if n := countRows(t, f.s.journalPath, "recommendations"); n != 1 {
		t.Fatalf("Recommendations = %d, want only the first commit", n)
	}
	if fresh := postRecs(f.a, adviceBody); fresh.Code != http.StatusOK {
		t.Fatalf("fresh request under current assignment = %d %s", fresh.Code, fresh.Body.String())
	}
}

func TestAdviceSettlesGraceExpiryBeforeCommit(t *testing.T) {
	for _, route := range []string{"Recommendation", "Quote"} {
		t.Run(route, func(t *testing.T) {
			f := newRecFixture(t)
			f.tick(t)
			paidSlotReassignment(t, f)
			start := nowMS()
			deadline := start + 1000
			setNowMs(t, start)
			db := openJournalFile(t, f.s.journalPath)
			if _, err := db.Exec(`INSERT INTO billing_accounts(user_id,customer_id,subscription_id,subscription_status,interval,capacity,period_end_ms,stripe_period_end_ms,stripe_invoice_created,stripe_invoice_id,stripe_stage,grace_period_end_ms,grace_deadline_ms)
				VALUES(?1,'cus_advice','sub_advice','past_due','monthly',1,?2,?2,100,'in_advice',1,?2,?3)`,
				string(recOwnerA), start-1000, deadline); err != nil {
				t.Fatal(err)
			}
			expire := func() { setNowMs(t, deadline) }
			served := false
			f.s.adviceAfterServe = func() { served = true }
			key := uuid.NewString()
			var rr *httptest.ResponseRecorder
			if route == "Recommendation" {
				f.s.recommendationAbsent = expire
				rr = postRecsKeyed(f.a, key, adviceBody)
				f.s.recommendationAbsent = nil
			} else {
				f.s.adviceAfterPreflight = expire
				rr = getQuote(f.a, recFree, adviceQuery)
				f.s.adviceAfterPreflight = nil
			}
			if rr.Code != http.StatusConflict || decode[errorBody](t, rr.Body.Bytes()).Code != "access_changed" {
				t.Fatalf("response = %d %s, want 409 access_changed", rr.Code, rr.Body.String())
			}
			f.s.adviceAfterServe = nil
			if served {
				t.Fatal("advice was served after its assignment expired")
			}
			for _, table := range []string{"recommendations", "usage_windows", "usage_ideas"} {
				if n := countRows(t, f.s.journalPath, table); n != 0 {
					t.Fatalf("%s = %d rows, want nothing committed after the deadline", table, n)
				}
			}
			// The due grace has settled through the refusal. The original key
			// was unused, so a new build on Free access can use it.
			if route == "Recommendation" {
				retry := postRecsKeyed(f.a, key, adviceBody)
				if retry.Code != http.StatusOK || decodeRecs(t, retry).AccessDecision.State != access.StateFree {
					t.Fatalf("retry = %d %s, want Free advice", retry.Code, retry.Body.String())
				}
			}
		})
	}
}
