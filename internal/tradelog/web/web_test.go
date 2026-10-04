package web

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/estimators"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

// -- test setup helpers ------------------------------------------------------

// newTestServer builds a Server over a fresh journal.db in a temp dir, with
// no plugin file (so startup import is a silent no-op) and no built SPA
// (so "/" 500s deterministically instead of depending on this checkout
// having run `npm run build`).
func newTestServer(t *testing.T, hooks Hooks, cfg *config.Config) *Server {
	t.Helper()
	dir := t.TempDir()
	journalPath := filepath.Join(dir, "journal.db")
	return mustNewServer(t, Config{
		JournalPath: journalPath,
		Cfg:         cfg,
		Hooks:       hooks,
	})
}

// testCSRFKey is the fixed 32-byte gorilla/csrf authentication key every
// test server gets by default (mustNewServer), so the ~50 call sites in
// this package that exercise unrelated handlers through the raw Handler()
// do not each need to name a key just to keep GET /api/auth/csrf usable.
// Tests about SecurityConfig/CSRF behavior itself (security_test.go,
// csrf_test.go) set their own.
var testCSRFKey = bytes.Repeat([]byte{0x42}, 32)

// testOwnerID is the Account every test server serves. The personal tables
// are Account-owned, so a server without one cannot read or write any of
// them -- which is why mustNewServer supplies an owner rather than leaving
// every test to. The one test about a server with NO owner
// (TestServerWithoutAnAccountServesNoPersonalData) calls NewServer directly
// to get past that default.
const testOwnerID = auth.UserID("77777777-7777-4777-8777-777777777777")

func mustNewServer(t *testing.T, cfg Config) *Server {
	t.Helper()
	if cfg.UserID == "" {
		cfg.UserID = testOwnerID
		seedAccount(t, cfg.JournalPath, testOwnerID)
	}
	if cfg.Security.CSRFKey == nil {
		cfg.Security.CSRFKey = testCSRFKey
	}
	s := NewServer(cfg)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// seedAccount creates the server's Account in the journal before the server
// opens it. It tolerates a journal it cannot open (one test deliberately
// stamps an unreadable schema version) because the server is expected to
// report that failure itself, per request, rather than at construction.
func seedAccount(t *testing.T, journalPath string, userID auth.UserID) {
	t.Helper()
	j, err := journal.Open(journalPath)
	if err != nil {
		return
	}
	defer j.Close()
	// The email is derived from the id rather than fixed: it is unique in
	// the schema, so a fixed one would silently seed only the FIRST account
	// a test asks for -- and a test about two Portfolios would then fail on
	// a foreign key rather than on what it meant to assert.
	email := string(userID) + "@example.com"
	db := openJournalFile(t, journalPath)
	if _, err := db.Exec(
		`INSERT OR IGNORE INTO users (user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
		 VALUES (?, ?, ?, 'Owner', 'active', 'user', 1, 1)`, string(userID), email, email,
	); err != nil {
		t.Fatalf("seed account: %v", err)
	}
}

// openJournalFile opens a test-owned connection to an already-created
// journal file, for the seeding these tests do outside internal/journal's
// repositories. internal/journal owns the pool the SERVER uses and hands out
// no raw handle, so a test that wants one opens its own.
//
// _foreign_keys=on is not optional: SQLite defaults the pragma OFF per
// connection, so a seed inserted through a bare connection would be accepted
// even when it names an owner that does not exist -- and the test would then
// assert against a row the real code could never have written.
func openJournalFile(t *testing.T, journalPath string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", journalPath+"?_foreign_keys=on&_busy_timeout=5000")
	if err != nil {
		t.Fatalf("open journal file: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// seedRun records one run for the test server's Account and returns the id
// the database allocated. Decision requests name that id: run identity is
// the database's to choose now, so a test cannot pick one in advance.
func seedRun(t *testing.T, s *Server) int64 {
	t.Helper()
	runID, err := ownerOf(t, s.journalPath).RecordRecommendation(journal.RecommendationRecord{
		CreatedAtMs: 1_000_000, Source: journal.SourceRecommendation,
		GitSHA: "sha", Semantics: 6, Config: map[string]any{},
	}, nil)
	if err != nil {
		t.Fatalf("seed run: %v", err)
	}
	return runID
}

// ownerOf returns the scoped repository for a test server's own Account, for
// assertions that read the journal directly.
func ownerOf(t *testing.T, journalPath string) *journal.UserJournal {
	t.Helper()
	u, err := openJournal(t, journalPath).ForUser(testOwnerID)
	if err != nil {
		t.Fatalf("ForUser: %v", err)
	}
	return u
}

// defaultShortlist is the cached liveShortlistState for the server's
// DEFAULT trade-horizon tier -- what these white-box tests used to read as
// the single s.liveShortlist field before the cache became tier-keyed. It
// does NOT take mu, exactly like the field read it replaces: every call
// site already holds it.
func (s *Server) defaultShortlist() liveShortlistState {
	return s.liveShortlists[s.cfg.DefaultTradeHorizonMinutes]
}

func seedOffers(t *testing.T, s *Server, records ...journal.OfferRecord) {
	t.Helper()
	scoped, err := s.journalHandle()
	if err != nil {
		t.Fatalf("journal handle: %v", err)
	}
	if _, err := scoped.Offers().UpsertOffers(records, 1_000_000); err != nil {
		t.Fatalf("seed offers: %v", err)
	}
}

// seedOffersFor writes records into an ARBITRARY Account's Portfolio on the
// server's journal, rather than the server's own Config.UserID. Tests about
// the owned Offer ledger (offers_api.go) need this because the Account a
// request is scoped to is the caller's Principal, which routinely is not --
// and, in a real deployment, never is -- the server's configured owner.
func seedOffersFor(t *testing.T, s *Server, owner auth.UserID, records ...journal.OfferRecord) {
	t.Helper()
	seedAccount(t, s.journalPath, owner)
	raw, err := s.rawJournal()
	if err != nil {
		t.Fatalf("open journal: %v", err)
	}
	scoped, err := raw.ForUser(owner)
	if err != nil {
		t.Fatalf("ForUser(%s): %v", owner, err)
	}
	if _, err := scoped.Offers().UpsertOffers(records, 1_000_000); err != nil {
		t.Fatalf("seed offers for %s: %v", owner, err)
	}
}

// asPrincipal returns req carrying the Principal an authenticated request
// would arrive with, for the raw, policy-free Handler() this package's
// handler-correctness suite drives (see policy.go's package doc comment on
// why that suite deliberately has no policy layer). Through SecureHandler
// the policy middleware attaches exactly this; here the test plays that
// part, so a handler's OWNER-SCOPING stays observable without standing up a
// login flow for every ledger assertion.
//
// The Account it names is active and verified, because every route that
// reads a Principal today is PolicyVerifiedBrowser.
func asPrincipal(req *http.Request, owner auth.UserID) *http.Request {
	return req.WithContext(withPrincipal(req.Context(), &journal.User{
		UserID:        owner,
		Email:         string(owner) + "@example.com",
		DisplayName:   "Owner",
		Status:        auth.StatusActive,
		Role:          auth.RoleUser,
		EmailVerified: true,
	}))
}

// ownedRequest builds a raw-Handler request for path already carrying
// owner's Principal -- the common case for the owned Offer ledger's tests.
func ownedRequest(method, path string, body []byte, owner auth.UserID) *http.Request {
	var req *http.Request
	if body == nil {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, newBodyReader(body))
	}
	return asPrincipal(req, owner)
}

// ownedCSRFRequest is ownedRequest for a route whose registered handler is
// CSRF-wrapped (PUT /api/overrides/{uuid}). The wrapper is part of the mux
// registration, not of SecureHandler's middleware stack (see csrf.go on why
// it is composed innermost), so even the raw Handler() enforces it -- these
// tests therefore establish real pre-authentication CSRF state through the
// public GET /api/auth/csrf and replay it, exactly as a browser would.
func ownedCSRFRequest(t *testing.T, s *Server, method, path string, body []byte, owner auth.UserID) *httptest.ResponseRecorder {
	t.Helper()
	req := ownedRequest(method, path, body, owner)
	attachCSRF(t, s, req)
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, req)
	return rr
}

// attachCSRF establishes real pre-authentication CSRF state through the
// public GET /api/auth/csrf and replays it on req, exactly as a browser
// would: the issued token as X-CSRF-Token, plus the cookie it was minted
// against.
func attachCSRF(t *testing.T, s *Server, req *http.Request) {
	t.Helper()
	tokenRR := httptest.NewRecorder()
	s.Handler().ServeHTTP(tokenRR, httptest.NewRequest(http.MethodGet, "/api/auth/csrf", nil))
	if tokenRR.Code != http.StatusOK {
		t.Fatalf("GET /api/auth/csrf = %d: %s", tokenRR.Code, tokenRR.Body.String())
	}
	req.Header.Set("X-CSRF-Token", decode[csrfTokenResponse](t, tokenRR.Body.Bytes()).CSRFToken)
	// gorilla/csrf v1.7 treats every request as HTTPS unless told otherwise,
	// so an unsafe method with no Origin header must carry a same-host
	// Referer. httptest.NewRequest's default Host is example.com.
	req.Header.Set("Referer", "https://"+req.Host+"/")
	for _, ck := range tokenRR.Result().Cookies() {
		req.AddCookie(&http.Cookie{Name: ck.Name, Value: ck.Value})
	}
}

func offerRecord(uuid string, isBuy bool, price, qtyFilled int64, state string, completedAtMs *int64, itemID int64, itemName string) journal.OfferRecord {
	return journal.OfferRecord{
		UUID: uuid, ItemID: itemID, ItemName: itemName, IsBuy: isBuy,
		Price: price, QtyFilled: qtyFilled, QtyTotal: qtyFilled, State: state,
		CompletedAtMs: completedAtMs,
	}
}

func i64(v int64) *int64 { return &v }

func decode[T any](t *testing.T, body []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("decode JSON: %v\nbody: %s", err, body)
	}
	return v
}

func newBodyReader(b []byte) *bytes.Reader {
	return bytes.NewReader(b)
}

// -- /api/tax-config ----------------------------------------------------

func TestTaxConfig(t *testing.T) {
	s := newTestServer(t, nil, nil)
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/tax-config", nil))
	if rr.Code != 200 {
		t.Fatalf("status = %d, body=%s", rr.Code, rr.Body.String())
	}
	got := decode[map[string]any](t, rr.Body.Bytes())
	if got["tax_rate"] != 0.02 {
		t.Errorf("tax_rate = %v, want 0.02", got["tax_rate"])
	}
	if got["tax_cap_per_item"] != float64(5_000_000) {
		t.Errorf("tax_cap_per_item = %v", got["tax_cap_per_item"])
	}
	if got["tax_min_price"] != float64(50) {
		t.Errorf("tax_min_price = %v", got["tax_min_price"])
	}
	ids, ok := got["exempt_item_ids"].([]any)
	if !ok || len(ids) == 0 {
		t.Errorf("exempt_item_ids missing/empty: %v", got["exempt_item_ids"])
	}
}

// -- /api/last-buy/{item_id} ----------------------------------------------

func TestLastBuy(t *testing.T) {
	s := newTestServer(t, nil, nil)
	seedOffers(t, s,
		offerRecord("b1", true, 100, 5, "BOUGHT", i64(1000), 1, "Fire rune"),
		offerRecord("b2", true, 200, 5, "BOUGHT", i64(2000), 1, "Fire rune"),
	)

	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, ownedRequest(http.MethodGet, "/api/last-buy/1", nil, testOwnerID))
	got := decode[map[string]any](t, rr.Body.Bytes())
	if got["last_buy_price"] != float64(200) {
		t.Errorf("last_buy_price = %v, want 200 (most recent by completed_at_ms)", got["last_buy_price"])
	}

	rr = httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, ownedRequest(http.MethodGet, "/api/last-buy/999", nil, testOwnerID))
	got = decode[map[string]any](t, rr.Body.Bytes())
	if got["last_buy_price"] != nil {
		t.Errorf("last_buy_price = %v, want null for an item never bought", got["last_buy_price"])
	}

	for _, raw := range []string{"abc", "0", "-1", "1.5", "01", "1abc", "%20"} {
		rr = httptest.NewRecorder()
		s.Handler().ServeHTTP(rr, ownedRequest(http.MethodGet, "/api/last-buy/"+raw, nil, testOwnerID))
		if rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("GET /api/last-buy/%q = %d, want 422 for a non-positive-integer path param: %s",
				raw, rr.Code, rr.Body.String())
		}
	}
}

// TestServerWithoutAnAccountServesNoPersonalData pins both halves of the
// "nobody is the default owner" rule on a server built with no
// Config.UserID -- the shape `flip web` actually runs in, since
// cmd/flip/web.go sets none.
//
// A route still scoped to Config.UserID (GET /api/flips, whose port to the
// caller's Principal belongs to issue #32) must fail loudly per request
// rather than fall back to "the operator", to the first account in the
// file, or to an unscoped read: that is the mistake a shared journal
// punishes hardest.
//
// The owned Offer ledger is scoped to the CALLER instead, so the same
// missing Config.UserID is irrelevant to it -- what it must refuse is a
// request that nothing authorized. Through SecureHandler the policy layer
// answers first; this drives the raw, policy-free Handler() directly to
// prove the handler itself fails closed rather than dereferencing a nil
// Principal or reaching for an owner of its own.
func TestServerWithoutAnAccountServesNoPersonalData(t *testing.T) {
	dir := t.TempDir()
	journalPath := filepath.Join(dir, "journal.db")
	// A real account and a real offer exist: the refusals below must come
	// from having no owner/caller, not from having no data to serve.
	seedAccount(t, journalPath, testOwnerID)

	s := NewServer(Config{
		JournalPath: journalPath,
		Security:    SecurityConfig{CSRFKey: testCSRFKey},
	})
	t.Cleanup(func() { _ = s.Close() })

	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/flips", nil))
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("GET /api/flips status = %d, want 500 from a server with no Account", rr.Code)
	}
	if !bytes.Contains(rr.Body.Bytes(), []byte("explicit account id")) {
		t.Errorf("GET /api/flips body = %s, want journal.ErrNoOwner's explanation", rr.Body.Bytes())
	}

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/offers"},
		{http.MethodGet, "/api/last-buy/1"},
		{http.MethodPut, "/api/overrides/some-uuid"},
	} {
		rr := httptest.NewRecorder()
		var body []byte
		if tc.method == http.MethodPut {
			body = []byte(`{"override":"not_flip"}`)
		}
		var req *http.Request
		if body == nil {
			req = httptest.NewRequest(tc.method, tc.path, nil)
		} else {
			req = httptest.NewRequest(tc.method, tc.path, newBodyReader(body))
			// A valid CSRF token, so the refusal below can only come from
			// the missing caller -- not from the CSRF wrapper answering
			// first and hiding what this test is about.
			attachCSRF(t, s, req)
		}
		s.Handler().ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Errorf("%s %s status = %d, want 401 with no authenticated caller: %s",
				tc.method, tc.path, rr.Code, rr.Body.String())
		}
		if got := decode[errorBody](t, rr.Body.Bytes()).Code; got != "authentication_required" {
			t.Errorf("%s %s code = %q, want authentication_required", tc.method, tc.path, got)
		}
	}
}

// -- POST /api/offers, GET /api/offers -------------------------------------

func TestPushAndGetOffers(t *testing.T) {
	s := newTestServer(t, nil, nil)

	payload := []any{
		map[string]any{"id": float64(554), "name": "Fire rune", "offer": map[string]any{
			"uuid": "push-1", "b": true, "p": float64(4), "cQIT": float64(100), "tQIT": float64(100),
			"st": "BOUGHT", "t": float64(1_000_000),
		}},
		map[string]any{"id": float64(561), "name": "Nature rune"}, // malformed: no offer
		map[string]any{"id": float64(561), "name": "Nature rune", "offer": "not an object"},
		"just a string",
		map[string]any{"id": float64(555), "name": "Water rune", "offer": map[string]any{
			"uuid": "push-2", "b": false, "p": float64(6), "cQIT": float64(50), "tQIT": float64(50),
			"st": "SOLD", "t": float64(1_000_001),
		}},
	}
	body, _ := json.Marshal(payload)
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, ownedRequest(http.MethodPost, "/api/offers", body, testOwnerID))
	if rr.Code != 200 {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	got := decode[map[string]any](t, rr.Body.Bytes())
	if got["accepted"] != float64(2) {
		t.Errorf("accepted = %v, want 2", got["accepted"])
	}

	rr = httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, ownedRequest(http.MethodGet, "/api/offers", nil, testOwnerID))
	offerRows := decode[[]map[string]any](t, rr.Body.Bytes())
	if len(offerRows) != 2 {
		t.Fatalf("expected 2 offers visible with no import step, got %d: %+v", len(offerRows), offerRows)
	}

	// Idempotent repost by uuid.
	repost := []any{map[string]any{"id": float64(554), "name": "Fire rune", "offer": map[string]any{
		"uuid": "push-1", "b": true, "p": float64(999), "cQIT": float64(100), "tQIT": float64(100),
		"st": "BOUGHT", "t": float64(1_000_000),
	}}}
	body, _ = json.Marshal(repost)
	rr = httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, ownedRequest(http.MethodPost, "/api/offers", body, testOwnerID))
	if rr.Code != 200 {
		t.Fatalf("repost status = %d", rr.Code)
	}
	rr = httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, ownedRequest(http.MethodGet, "/api/offers", nil, testOwnerID))
	offerRows = decode[[]map[string]any](t, rr.Body.Bytes())
	if len(offerRows) != 2 {
		t.Fatalf("repost must upsert, not duplicate: got %d rows", len(offerRows))
	}
	found := false
	for _, o := range offerRows {
		if o["uuid"] == "push-1" {
			found = true
			if o["price"] != float64(999) {
				t.Errorf("repost did not overwrite price: %v", o["price"])
			}
		}
	}
	if !found {
		t.Fatal("push-1 not found after repost")
	}

	// 422 on non-array body.
	rr = httptest.NewRecorder()
	badBody, _ := json.Marshal(map[string]any{"not": "an array"})
	s.Handler().ServeHTTP(rr, ownedRequest(http.MethodPost, "/api/offers", badBody, testOwnerID))
	if rr.Code != 422 {
		t.Errorf("status = %d, want 422 for a non-array body", rr.Code)
	}
}

// TestOfferObservationBatchAPI pins the loopback adapter's shipped
// durable-outbox contract (handleLegacyOfferObservations, reached through the
// raw Handler with no Plugin Principal) over the HTTP boundary: normalized parents and several offers share one transaction, only
// committed/already-present IDs are acknowledged, malformed events are named,
// and retrying a response-lost batch neither duplicates nor rewrites history.
func TestOfferObservationBatchAPI(t *testing.T) {
	s := newTestServer(t, nil, nil)
	payload := map[string]any{
		"batch_id":   "batch-1",
		"sent_at_ms": int64(5_000),
		"offers": []map[string]any{
			{"uuid": "offer-a", "item_id": 561, "item_name": "Nature rune", "is_buy": true, "price": 145, "qty_filled": 40, "qty_total": 100, "slot": 0, "state": "BUYING", "posted_at_ms": 1_000},
			{"uuid": "offer-b", "item_id": 554, "item_name": "Fire rune", "is_buy": false, "price": 6, "qty_filled": 50, "qty_total": 50, "slot": 1, "state": "SOLD", "completed_at_ms": 4_000, "posted_at_ms": 1_500, "spent": 300},
		},
		"observations": []map[string]any{
			{"event_id": "event-a", "offer_uuid": "offer-a", "offer_seq": 0, "observed_at_ms": 1_000, "qty_filled": 0, "state": "BUYING", "kind": "posted"},
			{"event_id": "event-b", "offer_uuid": "offer-b", "offer_seq": 2, "observed_at_ms": 4_000, "qty_filled": 50, "spent": 300, "state": "SOLD", "kind": "terminal"},
			{"event_id": "too-many", "offer_uuid": "offer-a", "offer_seq": 1, "observed_at_ms": 2_000, "qty_filled": 101, "state": "BUYING", "kind": "fill_change"},
			{"event_id": "wrong-type", "offer_uuid": "offer-a", "offer_seq": 2, "observed_at_ms": 3_000, "qty_filled": "forty", "state": "BUYING", "kind": "fill_change"},
		},
	}
	body, _ := json.Marshal(payload)
	post := func() map[string]any {
		t.Helper()
		rr := httptest.NewRecorder()
		s.Handler().ServeHTTP(rr, ownedRequest(http.MethodPost, "/api/offer-observations", body, testOwnerID))
		if rr.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
		}
		return decode[map[string]any](t, rr.Body.Bytes())
	}

	for attempt := 1; attempt <= 2; attempt++ {
		got := post()
		if got["batch_id"] != "batch-1" {
			t.Errorf("attempt %d batch_id=%v", attempt, got["batch_id"])
		}
		acknowledged := got["acknowledged_event_ids"].([]any)
		if len(acknowledged) != 2 || acknowledged[0] != "event-a" || acknowledged[1] != "event-b" {
			t.Errorf("attempt %d acknowledged=%v, want [event-a event-b]", attempt, acknowledged)
		}
		rejected := got["rejected_events"].([]any)
		if len(rejected) != 2 || rejected[0].(map[string]any)["event_id"] != "wrong-type" ||
			rejected[1].(map[string]any)["event_id"] != "too-many" {
			t.Errorf("attempt %d rejected=%v, want wrong-type and too-many", attempt, rejected)
		}
	}

	aRows, err := ownerOf(t, s.journalPath).Offers().ObservationsForOffer("offer-a")
	if err != nil || len(aRows) != 1 || aRows[0].EventID != "event-a" {
		t.Fatalf("offer-a committed observations=%+v err=%v", aRows, err)
	}
	bRows, err := ownerOf(t, s.journalPath).Offers().ObservationsForOffer("offer-b")
	if err != nil || len(bRows) != 1 || bRows[0].EventID != "event-b" || bRows[0].Spent == nil || *bRows[0].Spent != 300 {
		t.Fatalf("offer-b committed observations=%+v err=%v", bRows, err)
	}

	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, ownedRequest(http.MethodGet, "/api/offers", nil, testOwnerID))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/offers status=%d body=%s", rr.Code, rr.Body.String())
	}
	rows := decode[[]map[string]any](t, rr.Body.Bytes())
	if len(rows) != 2 {
		t.Fatalf("normalized parent offers were not upserted before observations: %+v", rows)
	}
}

func TestOfferObservationBatchRejectsUnparseableEnvelopeWithoutAcknowledgements(t *testing.T) {
	s := newTestServer(t, nil, nil)
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, ownedRequest(
		http.MethodPost,
		"/api/offer-observations",
		[]byte(`{"batch_id":"broken","observations":[`),
		testOwnerID,
	))
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status=%d, want 422; body=%s", rr.Code, rr.Body.String())
	}
	got := decode[map[string]any](t, rr.Body.Bytes())
	if _, present := got["acknowledged_event_ids"]; present {
		t.Errorf("unparseable envelope returned acknowledgements: %v", got)
	}
}

func TestOfferObservationBatchDoesNotAckAndRejectSameEventID(t *testing.T) {
	parent := `{"uuid":"offer-a","item_id":561,"item_name":"Nature rune","is_buy":true,"price":145,"qty_total":100,"state":"BUYING"}`
	malformed := `{"event_id":"same-event","offer_uuid":"offer-a","offer_seq":0,"observed_at_ms":1000,"qty_filled":"bad","state":"BUYING","kind":"posted"}`
	valid := `{"event_id":"same-event","offer_uuid":"offer-a","offer_seq":0,"observed_at_ms":1000,"qty_filled":0,"state":"BUYING","kind":"posted"}`
	for _, tc := range []struct {
		name             string
		observations     string
		wantAcknowledged int
		wantRejected     int
	}{
		{"malformed first", malformed + "," + valid, 0, 1},
		{"valid first", valid + "," + malformed, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestServer(t, nil, nil)
			payload := fmt.Sprintf(
				`{"batch_id":"duplicate-event","sent_at_ms":5000,"offers":[%s],"observations":[%s]}`,
				parent, tc.observations,
			)
			rr := httptest.NewRecorder()
			s.Handler().ServeHTTP(rr, ownedRequest(http.MethodPost, "/api/offer-observations", []byte(payload), testOwnerID))
			if rr.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
			}
			got := decode[offerObservationBatchResponse](t, rr.Body.Bytes())
			if len(got.AcknowledgedEventIDs) != tc.wantAcknowledged {
				t.Errorf("acknowledged=%v, want %d", got.AcknowledgedEventIDs, tc.wantAcknowledged)
			}
			if len(got.RejectedEvents) != tc.wantRejected {
				t.Fatalf("rejected=%v, want %d", got.RejectedEvents, tc.wantRejected)
			}
			if tc.wantRejected == 1 && got.RejectedEvents[0].EventID != "same-event" {
				t.Errorf("rejected=%v, want one same-event rejection", got.RejectedEvents)
			}
		})
	}
}

// -- POST /api/decisions ------------------------------------------------

// decisionBody builds a well-formed POST /api/decisions payload.
func decisionBody(runID, itemID int64, action string, buy, sell, qty int64, netUnit float64) map[string]any {
	return map[string]any{
		"run_id": runID, "item_id": itemID, "action": action,
		"buy": buy, "sell": sell, "qty": qty, "net_unit": netUnit,
	}
}

// TestDecisionsWritesRowWithOnScreenNumbers pins Change 7's core promise:
// POST /api/decisions writes one `decisions` row carrying exactly the
// numbers the request sent (the numbers that were on screen at the moment
// of the operator's choice), foreign-keyed to a `recommendations` row that must
// already exist.
func TestDecisionsWritesRowWithOnScreenNumbers(t *testing.T) {
	s := newTestServer(t, nil, nil)
	runID := seedRun(t, s)
	owner := ownerOf(t, s.journalPath)

	body, _ := json.Marshal(decisionBody(runID, 561, "accept", 145, 149, 1000, 3.5))
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/decisions", newBodyReader(body)))
	if rr.Code != 200 {
		t.Fatalf("status = %d, body=%s", rr.Code, rr.Body.String())
	}

	decisions, err := owner.AllDecisions()
	if err != nil {
		t.Fatalf("AllDecisions: %v", err)
	}
	if len(decisions) != 1 {
		t.Fatalf("expected 1 decision row, got %d: %+v", len(decisions), decisions)
	}
	d := decisions[0]
	if d.RecommendationID != runID || d.ItemID != 561 || d.Action != "accept" {
		t.Errorf("decision identity = %+v, want run_id=%d item_id=561 action=accept", d, runID)
	}
	if d.Buy != 145 || d.Sell != 149 || d.Qty != 1000 || d.NetUnit != 3.5 {
		t.Errorf("decision numbers = %+v, want the exact on-screen numbers sent (145/149/1000/3.5)", d)
	}
	if d.OfferUUID != nil {
		t.Errorf("expected offer_uuid to start NULL, got %v", *d.OfferUUID)
	}
	if d.DecidedAtMs <= 0 {
		t.Errorf("expected decided_at to be stamped by the server, got %d", d.DecidedAtMs)
	}

	// A skip decision round-trips the same way.
	skipBody, _ := json.Marshal(decisionBody(runID, 554, "skip", 4, 5, 2000, 0.4))
	rr = httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/decisions", newBodyReader(skipBody)))
	if rr.Code != 200 {
		t.Fatalf("skip status = %d, body=%s", rr.Code, rr.Body.String())
	}
	decisions, err = owner.AllDecisions()
	if err != nil {
		t.Fatalf("AllDecisions: %v", err)
	}
	if len(decisions) != 2 {
		t.Fatalf("expected 2 decision rows after a skip, got %d", len(decisions))
	}
}

// TestDecisionsMalformedBodyRejected covers the shape checks: a non-object
// body, a missing required field, and an invalid action value must all 422
// rather than write a partial/garbage row.
func TestDecisionsMalformedBodyRejected(t *testing.T) {
	s := newTestServer(t, nil, nil)
	runID := seedRun(t, s)
	owner := ownerOf(t, s.journalPath)

	cases := []struct {
		name string
		body any
	}{
		{"non-object body", []int{1, 2, 3}},
		{"missing run_id", map[string]any{"item_id": 561, "action": "accept", "buy": 1, "sell": 2, "qty": 1, "net_unit": 0.1}},
		{"missing item_id", map[string]any{"run_id": runID, "action": "accept", "buy": 1, "sell": 2, "qty": 1, "net_unit": 0.1}},
		{"invalid action", map[string]any{"run_id": runID, "item_id": 561, "action": "maybe", "buy": 1, "sell": 2, "qty": 1, "net_unit": 0.1}},
		{"missing action", map[string]any{"run_id": runID, "item_id": 561, "buy": 1, "sell": 2, "qty": 1, "net_unit": 0.1}},
		{"missing buy", map[string]any{"run_id": runID, "item_id": 561, "action": "accept", "sell": 2, "qty": 1, "net_unit": 0.1}},
		{"missing sell", map[string]any{"run_id": runID, "item_id": 561, "action": "accept", "buy": 1, "qty": 1, "net_unit": 0.1}},
		{"missing qty", map[string]any{"run_id": runID, "item_id": 561, "action": "accept", "buy": 1, "sell": 2, "net_unit": 0.1}},
		{"missing net_unit", map[string]any{"run_id": runID, "item_id": 561, "action": "accept", "buy": 1, "sell": 2, "qty": 1}},
		{"bool for run_id", map[string]any{"run_id": true, "item_id": 561, "action": "accept", "buy": 1, "sell": 2, "qty": 1, "net_unit": 0.1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body, _ := json.Marshal(tc.body)
			rr := httptest.NewRecorder()
			s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/decisions", newBodyReader(body)))
			if rr.Code != 422 {
				t.Errorf("status = %d, want 422, body=%s", rr.Code, rr.Body.String())
			}
		})
	}

	decisions, err := owner.AllDecisions()
	if err != nil {
		t.Fatalf("AllDecisions: %v", err)
	}
	if len(decisions) != 0 {
		t.Errorf("expected no rows written from any malformed request, got %d: %+v", len(decisions), decisions)
	}
}

// TestDecisionsUnknownRecommendationIDIsNonFatal pins the missing-runs-row hazard's
// web-layer behavior: a run_id that never appears must not panic or hang
// the handler -- it 500s (nothing was recorded) rather than silently
// pretending success or blocking indefinitely.
func TestDecisionsUnknownRecommendationIDIsNonFatal(t *testing.T) {
	s := newTestServer(t, nil, nil)
	body, _ := json.Marshal(decisionBody(999999, 561, "skip", 1, 2, 1, 0.1))
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/decisions", newBodyReader(body)))
	if rr.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500 for a run_id that never appears", rr.Code)
	}

	decisions, err := ownerOf(t, s.journalPath).AllDecisions()
	if err != nil {
		t.Fatalf("AllDecisions: %v", err)
	}
	if len(decisions) != 0 {
		t.Errorf("expected no decision row written, got %+v", decisions)
	}
}

// -- POST /api/offers backfills accept decisions' offer_uuid --------------

// TestPushOffersBackfillsAcceptDecisionOfferUUID exercises Change 7's third
// step end-to-end through the real HTTP handler: after an accept decision
// is recorded, pushing the resulting BUY offer must fill its offer_uuid;
// a SELL push for the same item must not.
func TestPushOffersBackfillsAcceptDecisionOfferUUID(t *testing.T) {
	s := newTestServer(t, nil, nil)
	runID := seedRun(t, s)
	owner := ownerOf(t, s.journalPath)
	acceptBody, _ := json.Marshal(decisionBody(runID, 561, "accept", 145, 149, 1000, 3.5))
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/decisions", newBodyReader(acceptBody)))
	if rr.Code != 200 {
		t.Fatalf("seed decision status = %d, body=%s", rr.Code, rr.Body.String())
	}

	// A SELL offer for the same item must never backfill an accept row --
	// accept always means a BUY was placed.
	sellPush := []any{map[string]any{"id": float64(561), "name": "Nature rune", "offer": map[string]any{
		"uuid": "sell-not-a-match", "b": false, "p": float64(149), "cQIT": float64(1000), "tQIT": float64(1000),
		"st": "SOLD", "t": float64(1_000_000),
	}}}
	body, _ := json.Marshal(sellPush)
	rr = httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, ownedRequest(http.MethodPost, "/api/offers", body, testOwnerID))
	if rr.Code != 200 {
		t.Fatalf("sell push status = %d", rr.Code)
	}
	decisions, err := owner.AllDecisions()
	if err != nil {
		t.Fatalf("AllDecisions: %v", err)
	}
	if decisions[0].OfferUUID != nil {
		t.Fatalf("a SELL offer push must not backfill the accept row, got offer_uuid=%v", *decisions[0].OfferUUID)
	}

	// The matching BUY offer fills it.
	buyPush := []any{map[string]any{"id": float64(561), "name": "Nature rune", "offer": map[string]any{
		"uuid": "buy-1", "b": true, "p": float64(145), "cQIT": float64(1000), "tQIT": float64(1000),
		"st": "BOUGHT", "t": float64(1_000_001),
	}}}
	body, _ = json.Marshal(buyPush)
	rr = httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, ownedRequest(http.MethodPost, "/api/offers", body, testOwnerID))
	if rr.Code != 200 {
		t.Fatalf("buy push status = %d", rr.Code)
	}
	decisions, err = owner.AllDecisions()
	if err != nil {
		t.Fatalf("AllDecisions: %v", err)
	}
	if decisions[0].OfferUUID == nil || *decisions[0].OfferUUID != "buy-1" {
		t.Errorf("expected the accept row's offer_uuid to be filled with buy-1, got %v", decisions[0].OfferUUID)
	}

	// GET /api/offers's row for buy-1 exists -- confirms the plan's own
	// acceptance check ("the join must return one row") holds through the
	// real HTTP surface.
	rr = httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, ownedRequest(http.MethodGet, "/api/offers", nil, testOwnerID))
	offerRows := decode[[]map[string]any](t, rr.Body.Bytes())
	found := false
	for _, o := range offerRows {
		if o["uuid"] == "buy-1" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected GET /api/offers to include uuid=buy-1: %+v", offerRows)
	}
}

// -- request body limits ------------------------------------------------

// TestWriteEndpointsCapBodySize pins that the endpoints which decode a
// request body refuse an oversized one instead of allocating for it.
// /api/offers is the one that matters: it decodes into []any, so without a
// cap a plugin build stuck in a push loop could make the server allocate
// without bound.
func TestWriteEndpointsCapBodySize(t *testing.T) {
	s := newTestServer(t, nil, nil)

	// PUT /api/overrides/{uuid} names an offer this Account really holds:
	// its ownership gate runs BEFORE the body is read at all (offers_api.go),
	// so an unowned uuid would answer 404 and never reach the cap under test.
	seedOffers(t, s, offerRecord("owned-1", true, 100, 10, "BOUGHT", i64(1000), 1, "Fire rune"))

	for _, tc := range []struct{ method, path, validBody string }{
		{http.MethodPost, "/api/offers", `[]`},
		{http.MethodPost, "/api/offer-observations", `{}`},
		{http.MethodPut, "/api/overrides/owned-1", `{"override":null}`},
		{http.MethodPost, "/api/decisions", `{}`},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			huge := append(bytes.Repeat([]byte(" "), maxRequestBody+1024), []byte(tc.validBody)...)
			rr := httptest.NewRecorder()
			if tc.method == http.MethodPut {
				rr = ownedCSRFRequest(t, s, tc.method, tc.path, huge, testOwnerID)
			} else {
				// POST /api/offers and POST /api/offer-observations are
				// Plugin-Principal-scoped since issue #93 (ownedJournal runs
				// before the body is even read, exactly like the PUT case
				// above), so this raw-Handler() request needs one attached
				// or it would 401 before ever reaching the body cap under
				// test. POST /api/decisions is unaffected -- it is not a
				// Principal-scoped route.
				s.Handler().ServeHTTP(rr, ownedRequest(tc.method, tc.path, huge, testOwnerID))
			}
			if rr.Code != http.StatusRequestEntityTooLarge {
				t.Errorf("status = %d, want 413 for a body over the cap", rr.Code)
			}
			var response errorBody
			if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
				t.Fatalf("decode error response: %v; body=%s", err, rr.Body.String())
			}
			if response.Code != "payload_too_large" {
				t.Errorf("code=%q, want %q", response.Code, "payload_too_large")
			}
		})
	}
}

// -- /api/flips, /api/timeseries, /api/top-items ---------------------------

func TestFlipsFIFOAndTax(t *testing.T) {
	s := newTestServer(t, nil, nil)
	seedOffers(t, s,
		offerRecord("buy-1", true, 100, 10, "BOUGHT", i64(1_000_000), 1, "Fire rune"),
		offerRecord("sell-1", false, 300, 10, "SOLD", i64(2_000_000), 1, "Fire rune"),
	)
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/flips", nil))
	if rr.Code != 200 {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	got := decode[struct {
		Items []struct {
			ItemID int `json:"item_id"`
			Lots   []struct {
				Tax    int64 `json:"tax"`
				Profit int64 `json:"profit"`
			} `json:"lots"`
		} `json:"items"`
	}](t, rr.Body.Bytes())
	if len(got.Items) != 1 || len(got.Items[0].Lots) != 1 {
		t.Fatalf("expected 1 item with 1 lot, got %+v", got)
	}
	// tax = floor(300*0.02) = 6/unit * 10 = 60; profit = (300*10-60) - 100*10 = 2940-1000=1940
	lot := got.Items[0].Lots[0]
	if lot.Tax != 60 || lot.Profit != 1940 {
		t.Errorf("lot = %+v, want tax=60 profit=1940", lot)
	}

	// item filter substring
	rr = httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/flips?item=fire", nil))
	got2 := decode[map[string]any](t, rr.Body.Bytes())
	items, _ := got2["items"].([]any)
	if len(items) != 1 {
		t.Errorf("case-insensitive substring filter failed: %+v", got2)
	}
}

func TestFlipsReflectsRealFillPrice(t *testing.T) {
	s := newTestServer(t, nil, nil)
	// buy-spent: offer price=100, actual spent=800 => fill price=80/unit
	// sell-spent: offer price=300, actual spent=3000 => fill price=300/unit
	// profit = (300*10 - tax) - (80*10) = (3000 - 60) - 800 = 2140
	buy := offerRecord("buy-spent", true, 100, 10, "BOUGHT", i64(1_000_000), 1, "Fire rune")
	buySpent := int64(800)
	buy.Spent = &buySpent
	sell := offerRecord("sell-spent", false, 300, 10, "SOLD", i64(2_000_000), 1, "Fire rune")
	sellSpent := int64(3000)
	sell.Spent = &sellSpent
	seedOffers(t, s, buy, sell)

	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/flips", nil))
	if rr.Code != 200 {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	got := decode[struct {
		Items []struct {
			ItemID int `json:"item_id"`
			Lots   []struct {
				BuyPrice  int64 `json:"buy_price"`
				SellPrice int64 `json:"sell_price"`
				Tax       int64 `json:"tax"`
				Profit    int64 `json:"profit"`
			} `json:"lots"`
		} `json:"items"`
	}](t, rr.Body.Bytes())
	if len(got.Items) != 1 || len(got.Items[0].Lots) != 1 {
		t.Fatalf("expected 1 item with 1 lot, got %+v", got)
	}
	lot := got.Items[0].Lots[0]
	// BuyPrice and SellPrice should be rounded fill prices, not offer prices
	if lot.BuyPrice != 80 {
		t.Errorf("BuyPrice = %d, want 80 (spent 800 / qty 10)", lot.BuyPrice)
	}
	if lot.SellPrice != 300 {
		t.Errorf("SellPrice = %d, want 300 (spent 3000 / qty 10)", lot.SellPrice)
	}
	// tax = floor(300*0.02) = 6/unit * 10 = 60
	// profit = (300*10 - 60) - (80*10) = 2940 - 800 = 2140
	if lot.Tax != 60 {
		t.Errorf("Tax = %d, want 60", lot.Tax)
	}
	if lot.Profit != 2140 {
		t.Errorf("Profit = %d, want 2140 (calculated from fill prices, not offer prices)", lot.Profit)
	}
}

func TestTimeseriesUnrecognizedAllTime(t *testing.T) {
	s := newTestServer(t, nil, nil)
	seedOffers(t, s, offerRecord("unk-sell", false, 500, 3, "SOLD", nil, 9, "Weird item"))

	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/timeseries?start=1&end=2", nil))
	got := decode[map[string]any](t, rr.Body.Bytes())
	wantNet := float64(500*3 - (500*2/100)*3)
	if got["unrecognized_income"] != wantNet {
		t.Errorf("unrecognized_income = %v, want %v", got["unrecognized_income"], wantNet)
	}
}

func TestTopItems(t *testing.T) {
	s := newTestServer(t, nil, nil)
	seedOffers(t, s,
		offerRecord("t-buy-1", true, 100, 20, "BOUGHT", i64(1_000_000), 1, "Fire rune"),
		offerRecord("t-sell-1", false, 200, 20, "SOLD", i64(1_500_000), 1, "Fire rune"),
	)
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/top-items", nil))
	got := decode[struct {
		Items []struct {
			ItemID  int      `json:"item_id"`
			Qty     int64    `json:"qty"`
			Profit  int64    `json:"profit"`
			ROI     *float64 `json:"roi"`
			BuyCost int64    `json:"buy_cost"`
		} `json:"items"`
	}](t, rr.Body.Bytes())
	if len(got.Items) != 1 {
		t.Fatalf("expected 1 item, got %+v", got)
	}
	item := got.Items[0]
	if item.Qty != 20 || item.BuyCost != 2000 {
		t.Errorf("item = %+v", item)
	}
	if item.ROI == nil {
		t.Error("roi must not be null when buy_cost > 0")
	}
}

// -- PUT /api/overrides/{uuid} ---------------------------------------------

func TestOverrides(t *testing.T) {
	s := newTestServer(t, nil, nil)
	seedOffers(t, s, offerRecord("b1", true, 100, 10, "BOUGHT", i64(1000), 1, "Fire rune"))

	set := func(uuid string, body any) (int, map[string]any) {
		b, _ := json.Marshal(body)
		rr := ownedCSRFRequest(t, s, http.MethodPut, "/api/overrides/"+uuid, b, testOwnerID)
		if rr.Code >= 300 {
			return rr.Code, nil
		}
		return rr.Code, decode[map[string]any](t, rr.Body.Bytes())
	}

	code, got := set("b1", map[string]any{"override": "not_flip"})
	if code != 200 || got["override"] != "not_flip" {
		t.Fatalf("set: code=%d got=%v", code, got)
	}

	code, got = set("b1", map[string]any{"override": nil})
	if code != 200 || got["override"] != nil {
		t.Fatalf("clear: code=%d got=%v", code, got)
	}

	code, _ = set("does-not-exist", map[string]any{"override": "not_flip"})
	if code != 404 {
		t.Errorf("code = %d, want 404 for unknown uuid", code)
	}

	code, _ = set("b1", map[string]any{})
	if code != 422 {
		t.Errorf("code = %d, want 422 for missing override key", code)
	}

	code, _ = set("b1", map[string]any{"override": "bogus"})
	if code != 422 {
		t.Errorf("code = %d, want 422 for invalid override value", code)
	}

	// Ownership is resolved BEFORE the body is read, so an invalid override
	// against a uuid this Account does not hold answers 404, not 422. The
	// inverse order would tell a caller which uuids exist in somebody else's
	// Portfolio by the status code alone -- see offers_api.go's doc comment.
	code, _ = set("also-does-not-exist", map[string]any{"override": "bogus"})
	if code != 404 {
		t.Errorf("code = %d, want 404 (ownership before body validation)", code)
	}
}

// -- quote with nil Hooks ---------------------------------------------------

func TestQuote503WithoutHooks(t *testing.T) {
	s := newTestServer(t, nil, nil)
	rr := httptest.NewRecorder()
	// No horizon param: the nil-Hooks 503 is decided before the handler
	// ever looks at the query string, which is the point of this case.
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/quote/561", nil))
	if rr.Code != 503 {
		t.Errorf("status = %d, want 503 with no Hooks", rr.Code)
	}
}

// -- GET / -----------------------------------------------------------------

// TestRootPathServesTheDataFreeShell pins the page handler independently of
// policy. Authorization is covered through SecureHandler in policy_test.go;
// this raw-handler test proves an admitted caller receives the built shell.
func TestRootPathServesTheDataFreeShell(t *testing.T) {
	s := securePageTestServer(t)
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "flip shell") {
		t.Errorf("status = %d, want built shell: %s", rr.Code, rr.Body.String())
	}
}

// -- fakeHooks: a minimal Hooks for exercising /api/quote and the scheduler
// without a real wiki/evaluate pipeline. ------------------------------------

type fakeHooks struct {
	evals          map[string]*evaluate.Evaluation
	remainingGold  int64
	remainingSlots int
	summary        LiveRemainingSummary
	pipelineEvals  []evaluate.Evaluation
	pipelinePicks  []evaluate.Pick

	// mu guards the fields a test mutates between calls while another
	// goroutine is parked inside LiveRemaining.
	mu sync.Mutex
	// onLiveRemaining, when set, is called at the top of every
	// LiveRemaining with that call's 1-based sequence number, and is where
	// a test parks one caller to force a deterministic interleaving.
	// Called without mu held, so the callback may drive the Server.
	onLiveRemaining func(call int)
	liveRemainCalls int
}

// RunPipelineTiers returns the SAME evaluated set for every requested
// tier. These tests exercise the server's tier bookkeeping (per-tier
// publish, per-tier journal rows, per-tier re-allocation), not the
// estimator's response to a different window -- that belongs to
// internal/evaluate's own fixtures and to the e2e suite, which runs a real
// pipeline.
func (f *fakeHooks) RunPipelineTiers(ctx context.Context, remainingGold int64, remainingSlots int,
	recentBuys map[int64]int64, tiers []int) (map[int]TierScored, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[int]TierScored, len(tiers))
	for _, tier := range tiers {
		out[tier] = TierScored{Evaluated: f.pipelineEvals, Picks: f.pipelinePicks}
	}
	return out, nil
}

func (f *fakeHooks) LiveRemaining(ctx context.Context, _ *journal.UserJournal) (int64, int, LiveRemainingSummary, error) {
	f.mu.Lock()
	f.liveRemainCalls++
	call := f.liveRemainCalls
	cb := f.onLiveRemaining
	f.mu.Unlock()

	if cb != nil {
		cb(call)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	return f.remainingGold, f.remainingSlots, f.summary, nil
}

func (f *fakeHooks) setPipeline(evals []evaluate.Evaluation, picks []evaluate.Pick) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pipelineEvals, f.pipelinePicks = evals, picks
}

func (f *fakeHooks) EvaluateItem(ctx context.Context, query string, horizonMinutes int) (*evaluate.Evaluation, error) {
	return f.evals[query], nil
}

func makeEval(itemID int64, name string, limit int64, buy, sell, qty int) evaluate.Evaluation {
	q := evaluate.Quote{
		Buy: buy, Sell: sell, NetUnit: float64(sell - buy), Qty: qty,
		PBuy:        estimators.Estimate{P: 0.95, NEff: 100},
		RT:          estimators.RoundTripResult{Est: estimators.Estimate{P: 0.9, NEff: 100}},
		HorizonH:    2.0,
		SellWindowH: 2.0,
		FullFlow:    float64(qty),
	}
	return evaluate.Evaluation{
		Item:   evaluate.ItemMeta{ID: itemID, Name: name, Limit: limit},
		Best:   &q,
		Checks: []evaluate.Check{{Name: "min_profit", Passed: true}},
	}
}

func TestQuote404UnknownItem(t *testing.T) {
	hooks := &fakeHooks{evals: map[string]*evaluate.Evaluation{}}
	cfg := config.Default()
	s := newTestServer(t, hooks, &cfg)
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/quote/999999999?horizon="+strconv.Itoa(cfg.DefaultTradeHorizonMinutes), nil))
	if rr.Code != 404 {
		t.Errorf("status = %d, want 404, body=%s", rr.Code, rr.Body.String())
	}
}

func TestQuoteHappyPathAndCapping(t *testing.T) {
	ev := makeEval(561, "Nature rune", 18000, 145, 149, 11929)
	hooks := &fakeHooks{
		evals:          map[string]*evaluate.Evaluation{"561": &ev},
		remainingGold:  100_000, // 100000/145 ~= 689, far below full_qty
		remainingSlots: 8,
		summary:        LiveRemainingSummary{RecentBuys: map[int64]int64{}, OpenOffers: 0},
	}
	cfg := config.Default()
	cfg.MinProfitPerSlot = 0
	s := newTestServer(t, hooks, &cfg)

	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/quote/561?horizon="+strconv.Itoa(cfg.DefaultTradeHorizonMinutes), nil))
	if rr.Code != 200 {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	got := decode[map[string]any](t, rr.Body.Bytes())
	if got["live_capped"] != true {
		t.Errorf("live_capped = %v, want true (gold-capped)", got["live_capped"])
	}
	qty, _ := got["qty"].(float64)
	full, _ := got["full_qty"].(float64)
	if !(qty > 0 && qty < full) {
		t.Errorf("expected 0 < qty(%v) < full_qty(%v)", qty, full)
	}
	if got["buy"] == nil || got["sell"] == nil || got["net_unit"] == nil {
		t.Errorf("buy/sell/net_unit must remain raw fitted values: %+v", got)
	}
}

func TestQuoteNoFreeSlotsForcesZero(t *testing.T) {
	ev := makeEval(561, "Nature rune", 18000, 145, 149, 11929)
	hooks := &fakeHooks{
		evals:          map[string]*evaluate.Evaluation{"561": &ev},
		remainingGold:  50_000_000,
		remainingSlots: 0,
		summary:        LiveRemainingSummary{RecentBuys: map[int64]int64{}, OpenOffers: 8},
	}
	cfg := config.Default()
	s := newTestServer(t, hooks, &cfg)

	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/quote/561?horizon="+strconv.Itoa(cfg.DefaultTradeHorizonMinutes), nil))
	got := decode[map[string]any](t, rr.Body.Bytes())
	if got["qty"] != float64(0) || got["e_profit"] != float64(0) || got["score"] != float64(0) {
		t.Errorf("expected qty/e_profit/score all 0 with no free slots, got %+v", got)
	}
	if got["live_capped"] != true {
		t.Errorf("live_capped should be true, got %v", got["live_capped"])
	}
	if got["buy"] == nil || got["sell"] == nil || got["net_unit"] == nil {
		t.Errorf("buy/sell/net_unit must stay raw values: %+v", got)
	}
}

func TestQuoteBuyLimitCapping(t *testing.T) {
	ev := makeEval(561, "Nature rune", 18000, 145, 149, 11929)
	hooks := &fakeHooks{
		evals:          map[string]*evaluate.Evaluation{"561": &ev},
		remainingGold:  50_000_000,
		remainingSlots: 8,
		summary:        LiveRemainingSummary{RecentBuys: map[int64]int64{561: 17990}, OpenOffers: 0},
	}
	cfg := config.Default()
	cfg.MinProfitPerSlot = 0
	s := newTestServer(t, hooks, &cfg)

	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/quote/561?horizon="+strconv.Itoa(cfg.DefaultTradeHorizonMinutes), nil))
	got := decode[map[string]any](t, rr.Body.Bytes())
	if got["remaining_buy_limit"] != float64(10) {
		t.Fatalf("remaining_buy_limit = %v, want 10", got["remaining_buy_limit"])
	}
	qty, _ := got["qty"].(float64)
	if qty > 10 {
		t.Errorf("qty(%v) must not exceed remaining_buy_limit(10)", qty)
	}
	if got["live_capped"] != true {
		t.Errorf("live_capped should be true (buy-limit capped)")
	}
}

func TestQuoteRejectedItemStillPriced(t *testing.T) {
	ev := makeEval(554, "Fire rune", 25000, 4, 5, 5319)
	ev.Checks = []evaluate.Check{{Name: "min_profit", Passed: false, Detail: "too low"}}
	hooks := &fakeHooks{
		evals:          map[string]*evaluate.Evaluation{"554": &ev},
		remainingGold:  50_000_000,
		remainingSlots: 8,
		summary:        LiveRemainingSummary{RecentBuys: map[int64]int64{}, OpenOffers: 0},
	}
	cfg := config.Default()
	s := newTestServer(t, hooks, &cfg)

	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/quote/554?horizon="+strconv.Itoa(cfg.DefaultTradeHorizonMinutes), nil))
	got := decode[map[string]any](t, rr.Body.Bytes())
	if got["rejected"] == nil {
		t.Fatalf("expected rejected to be set, got %+v", got)
	}
	if got["buy"] == nil || got["sell"] == nil || got["qty"] == nil {
		t.Errorf("a rejected item must still be priced: %+v", got)
	}
}

// -- scheduler / RunPipelineTick / RefreshLiveBudget ------------------------

// TestRunPipelineTickAndRefreshLiveBudget pins RunPipelineTick's publish and
// refreshLiveBudget's later re-fit of the SAME cached state
// (Server.liveShortlists) -- read directly here (this is an in-package,
// white-box test), since no HTTP route currently exposes it (see
// policy.go: every route that would is denied). refreshLiveBudget itself is
// triggered here by calling it directly, the same way an offer push
// (POST /api/offers) or import would in production.
func TestRunPipelineTickAndRefreshLiveBudget(t *testing.T) {
	ev := makeEval(561, "Nature rune", 18000, 145, 149, 100)
	hooks := &fakeHooks{
		remainingGold:  50_000_000,
		remainingSlots: 8,
		summary:        LiveRemainingSummary{RecentBuys: map[int64]int64{}, OpenOffers: 0},
		pipelineEvals:  []evaluate.Evaluation{ev},
		pipelinePicks:  []evaluate.Pick{{Eval: ev, Quote: *ev.Best}},
	}
	cfg := config.Default()
	s := newTestServer(t, hooks, &cfg)

	if err := s.RunPipelineTick(context.Background()); err != nil {
		t.Fatalf("RunPipelineTick: %v", err)
	}

	s.mu.Lock()
	beforeRecommendationID := s.defaultShortlist().RecommendationID
	beforeItems := s.defaultShortlist().Items
	s.mu.Unlock()
	if beforeRecommendationID == nil {
		t.Fatal("expected run_id to be populated after a tick")
	}
	if len(beforeItems) != 1 {
		t.Fatalf("expected 1 cached shortlist item, got %+v", beforeItems)
	}

	// A budget-only refresh (e.g. triggered by an offer push) must re-fit
	// remaining_gold WITHOUT changing run_id.
	hooks.remainingGold = 111
	s.refreshLiveBudget()

	s.mu.Lock()
	afterRecommendationID := s.defaultShortlist().RecommendationID
	afterGold := s.defaultShortlist().RemainingGold
	s.mu.Unlock()
	if afterRecommendationID == nil || *afterRecommendationID != *beforeRecommendationID {
		t.Errorf("run_id changed after a budget-only refresh: %v -> %v", beforeRecommendationID, afterRecommendationID)
	}
	if afterGold == nil || *afterGold != 111 {
		t.Errorf("remaining_gold = %v, want 111", afterGold)
	}
}

// cachedShortlistItemIDs reads the item ids RunPipelineTick/refreshLiveBudget
// last published to the internal Server.liveShortlists cache. White-box
// (same package) on purpose: no HTTP route currently exposes this cache
// (see policy.go), but the ordering guard it exists to protect (see
// TestRefreshLiveBudgetCannotPublishOverANewerTick) is still worth pinning
// directly.
func cachedShortlistItemIDs(s *Server) []int64 {
	s.mu.Lock()
	items := s.defaultShortlist().Items
	s.mu.Unlock()
	out := make([]int64, 0, len(items))
	for _, it := range items {
		out = append(out, it.ItemID)
	}
	return out
}

// TestRefreshLiveBudgetCannotPublishOverANewerTick pins the ordering guard
// between the two publishers of the live shortlist. A budget refresh reads
// the cached picks, then spends a LiveRemaining call and a serialize pass
// outside any lock. If a full pipeline tick starts and finishes in that
// window, the tick's evaluated set is strictly newer -- so the refresh has
// to drop its own result rather than pair the tick's fresh
// run_id/generated_at with items re-fitted from the previous run. The
// plugin resets its skip pointer on a run_id change, so publishing that
// pairing would reset the operator onto stale rows.
func TestRefreshLiveBudgetCannotPublishOverANewerTick(t *testing.T) {
	oldEval := makeEval(561, "Nature rune", 18000, 145, 149, 100)
	newEval := makeEval(554, "Fire rune", 18000, 4, 6, 100)
	hooks := &fakeHooks{
		remainingGold:  50_000_000,
		remainingSlots: 8,
		summary:        LiveRemainingSummary{RecentBuys: map[int64]int64{}, OpenOffers: 0},
		pipelineEvals:  []evaluate.Evaluation{oldEval},
		pipelinePicks:  []evaluate.Pick{{Eval: oldEval, Quote: *oldEval.Best}},
	}
	cfg := config.Default()
	s := newTestServer(t, hooks, &cfg)

	// Tick 1 publishes the old item and populates the pick cache the
	// refresh below re-fits.
	if err := s.RunPipelineTick(context.Background()); err != nil {
		t.Fatalf("first tick: %v", err)
	}
	if ids := cachedShortlistItemIDs(s); len(ids) != 1 || ids[0] != 561 {
		t.Fatalf("after first tick: item ids = %v, want [561]", ids)
	}

	// Park the refresh inside LiveRemaining (call 2), run a full tick to
	// completion from inside that pause, then let the refresh finish. The
	// refresh's own re-fit can only ever produce the OLD item, since that
	// is what the pick cache held when it started.
	release := make(chan struct{})
	tickDone := make(chan error, 1)
	hooks.mu.Lock()
	hooks.onLiveRemaining = func(call int) {
		if call != 2 {
			return
		}
		hooks.setPipeline(
			[]evaluate.Evaluation{newEval},
			[]evaluate.Pick{{Eval: newEval, Quote: *newEval.Best}},
		)
		tickDone <- s.RunPipelineTick(context.Background())
		<-release
	}
	hooks.mu.Unlock()

	refreshDone := make(chan struct{})
	go func() {
		defer close(refreshDone)
		s.refreshLiveBudget()
	}()

	if err := <-tickDone; err != nil {
		t.Fatalf("overtaking tick: %v", err)
	}
	close(release)
	<-refreshDone

	if ids := cachedShortlistItemIDs(s); len(ids) != 1 || ids[0] != 554 {
		t.Errorf("item ids = %v, want [554]: a budget refresh that started before "+
			"the newer tick published the previous run's items over it", ids)
	}
}

// -- RunPipelineTick journals the live path (Change 5) ----------------------

// newJournalingTestServer is like newTestServer but also sets GitSHA/
// Semantics, since journalScoreRun (shortlist.go) stamps every `recommendations` row
// it writes with both, and newTestServer's many other callers don't care
// about either.
func newJournalingTestServer(t *testing.T, hooks Hooks, cfg *config.Config) *Server {
	t.Helper()
	dir := t.TempDir()
	journalPath := filepath.Join(dir, "journal.db")
	return mustNewServer(t, Config{
		JournalPath: journalPath,
		Cfg:         cfg,
		Hooks:       hooks,
		Logger:      log.New(io.Discard, "", 0),
		GitSHA:      "test-sha-123",
		Semantics:   6,
	})
}

// openJournal opens journalPath read/write for assertions and registers a
// cleanup Close.
func openJournal(t *testing.T, journalPath string) *journal.Journal {
	t.Helper()
	j, err := journal.Open(journalPath)
	if err != nil {
		t.Fatalf("journal.Open: %v", err)
	}
	t.Cleanup(func() { _ = j.Close() })
	return j
}

// TestRunPipelineTickJournalsScoreNotSize pins Change 5's core promise: a
// tick journals ONE `recommendations` row plus one `suggestions` row per item that
// cleared every evaluate() gate (the SAME set RunPipelineTick calls
// `passed`), stamped with the run_id it just published as
// s.defaultShortlist().RecommendationID. A rejected item must never appear in
// `suggestions`.
//
// Critically, the journaled qty/buy/sell come from Evaluation.Best -- the
// buy-limit-bound but budget-UNCAPPED quote evaluate() itself picked (the
// SCORE) -- never from this tick's own allocated Pick.Quote (the SIZE,
// capped to whatever gold/slots this one tick happened to resolve). The
// test forces these to diverge (a Best.Qty of 11929 vs an allocated qty of
// 50) so a regression that journals the allocated pick instead would be
// caught, not accidentally pass because the two numbers happened to match.
func TestRunPipelineTickJournalsScoreNotSize(t *testing.T) {
	passEval := makeEval(561, "Nature rune", 18000, 145, 149, 11929)
	rejectEval := makeEval(554, "Fire rune", 25000, 4, 5, 5319)
	rejectEval.Checks = []evaluate.Check{{Name: "min_profit", Passed: false, Detail: "too low"}}

	cappedQuote := *passEval.Best
	cappedQuote.Qty = 50 // this tick's own allocation-capped size
	hooks := &fakeHooks{
		remainingGold:  50_000_000,
		remainingSlots: 8,
		summary:        LiveRemainingSummary{RecentBuys: map[int64]int64{}, OpenOffers: 0},
		pipelineEvals:  []evaluate.Evaluation{passEval, rejectEval},
		pipelinePicks:  []evaluate.Pick{{Eval: passEval, Quote: cappedQuote}},
	}
	cfg := config.Default()
	s := newJournalingTestServer(t, hooks, &cfg)

	if err := s.RunPipelineTick(context.Background()); err != nil {
		t.Fatalf("RunPipelineTick: %v", err)
	}

	s.mu.Lock()
	publishedRecommendationIDPtr := s.defaultShortlist().RecommendationID
	s.mu.Unlock()
	if publishedRecommendationIDPtr == nil {
		t.Fatal("expected a populated run_id after a tick")
	}
	publishedRecommendationID := *publishedRecommendationIDPtr

	owner := ownerOf(t, s.journalPath)
	runs, err := owner.AllRecommendations()
	if err != nil {
		t.Fatalf("AllRecommendations: %v", err)
	}
	// One `recommendations` row PER TIER, each with its own database-allocated id and
	// all of them stamped with the SAME created_at_ms: they were scored off
	// one market snapshot (see RunPipelineTick).
	if len(runs) != len(cfg.TradeHorizonMinutes) {
		t.Fatalf("expected exactly %d recommendations rows (one per configured tier), got %d: %+v",
			len(cfg.TradeHorizonMinutes), len(runs), runs)
	}
	seenRecommendationIDs := map[int64]bool{}
	seenWindows := map[float64]bool{}
	for _, r := range runs {
		if seenRecommendationIDs[r.RecommendationID] {
			t.Errorf("duplicate run_id %d across tiers", r.RecommendationID)
		}
		seenRecommendationIDs[r.RecommendationID] = true
		h, _ := r.Config["horizon_hours"].(float64)
		seenWindows[h] = true
		if r.CreatedAtMs != runs[0].CreatedAtMs {
			t.Errorf("tier runs disagree on created_at_ms (%d vs %d); one snapshot is one moment",
				r.CreatedAtMs, runs[0].CreatedAtMs)
		}
		if r.Source != journal.SourceRecommendation {
			t.Errorf("recommendations.source = %q, want %q", r.Source, journal.SourceRecommendation)
		}
		if r.ScoreGeneratedAtMs == nil || *r.ScoreGeneratedAtMs != r.CreatedAtMs {
			t.Errorf("recommendations.score_generated_at_ms = %v, want the tick's own snapshot time", r.ScoreGeneratedAtMs)
		}
	}
	if len(seenWindows) != len(cfg.TradeHorizonMinutes) {
		t.Errorf("each tier's Recommendation row must record its OWN horizon_hours in config_json, got %v", seenWindows)
	}
	var run journal.Recommendation
	for _, r := range runs {
		if r.RecommendationID == int64(publishedRecommendationID) {
			run = r
		}
	}
	if run.RecommendationID != int64(publishedRecommendationID) {
		t.Errorf("no Recommendation row carries the published shortlist's legacy run_id %v; got %+v", publishedRecommendationID, runs)
	}
	if run.GitSHA != "test-sha-123" {
		t.Errorf("recommendations.git_sha = %q, want %q", run.GitSHA, "test-sha-123")
	}
	if run.Semantics != 6 {
		t.Errorf("recommendations.semantics = %d, want 6", run.Semantics)
	}
	if _, ok := run.Config["available_gold"]; !ok {
		t.Errorf("recommendations.config_json missing available_gold (expected the full resolved operator config): %+v", run.Config)
	}

	sugs, err := owner.LoadSuggestions(nil, nil)
	if err != nil {
		t.Fatalf("LoadSuggestions: %v", err)
	}
	if len(sugs) != len(cfg.TradeHorizonMinutes) {
		t.Fatalf("expected one suggestion row per tier (only the item that PASSED), got %d: %+v", len(sugs), sugs)
	}
	sug := sugs[0]
	if sug.ItemID != 561 {
		t.Errorf("suggestions.item_id = %d, want 561 (the passing item); the rejected item 554 must be absent", sug.ItemID)
	}
	if sug.Qty != 11929 {
		t.Errorf("suggestions.qty = %d, want 11929 (Evaluation.Best's uncapped qty -- the SCORE), "+
			"not %d (this tick's own allocation-capped qty -- the SIZE)", sug.Qty, cappedQuote.Qty)
	}
	if sug.BuyPrice != 145 || sug.SellPrice != 149 {
		t.Errorf("suggestions buy/sell = %d/%d, want 145/149", sug.BuyPrice, sug.SellPrice)
	}
}

// TestJournalScoreRunSwallowsFailure pins the contract RunPipelineTick
// depends on structurally: journalScoreRun must never propagate a journal
// write failure back to its caller -- it has no error return value for
// RunPipelineTick to even inspect, so a failure inside it can only ever be
// logged and swallowed.
//
// The handle is now owned by Server and passed in, so this test injects an
// already-closed *Journal to make RecordRecommendation fail deterministically without
// disturbing the server-owned pool used by the rest of the test.
func TestJournalScoreRunSwallowsFailure(t *testing.T) {
	ev := makeEval(561, "Nature rune", 18000, 145, 149, 100)
	cfg := config.Default()
	s := newJournalingTestServer(t, &fakeHooks{}, &cfg)

	var logBuf bytes.Buffer
	s.logger = log.New(&logBuf, "", 0)

	closedPath := filepath.Join(t.TempDir(), "journal.db")
	seedAccount(t, closedPath, testOwnerID)
	j, err := journal.Open(closedPath)
	if err != nil {
		t.Fatalf("open journal: %v", err)
	}
	closed, err := j.ForUser(testOwnerID)
	if err != nil {
		t.Fatalf("ForUser: %v", err)
	}
	if err := j.Close(); err != nil {
		t.Fatalf("close journal: %v", err)
	}

	// Must not panic, and must report no run id rather than an error --
	// journalScoreRun's only failure channel is the log.
	if runID := s.journalScoreRun(closed, 12345, cfg.DefaultTradeHorizonMinutes, []evaluate.Pick{{Eval: ev}}); runID != nil {
		t.Errorf("journalScoreRun returned run id %d after a failed write", *runID)
	}

	if !bytes.Contains(logBuf.Bytes(), []byte("flip web:")) {
		t.Errorf("expected the journal write failure to be logged, got: %q", logBuf.String())
	}
}

// TestRunPipelineTickSupersededDoesNotJournal pins the ordering decision
// against the SAME tickGen staleness guard RefreshLiveBudget already uses
// (see TestRefreshLiveBudgetCannotPublishOverANewerTick): journalScoreRun
// is only ever called AFTER RunPipelineTick's tickGen check has confirmed
// this tick is the one being published, so a tick a newer one overtakes
// must never write a `recommendations` row for its own (by-then-discarded) evaluated
// set, even though it started first.
//
// FLIP_NOW pins tick 1 and tick 2 to distinct, known run_ids (rather than
// relying on real-clock timestamps, which two ticks executed microseconds
// apart in a unit test could plausibly share) so the assertion below -- at
// most 1 Recommendation row, and it must be tick 2's -- is deterministic rather than
// a coin flip on whether the two ticks' unix-second timestamps collided.
func TestRunPipelineTickSupersededDoesNotJournal(t *testing.T) {
	oldEval := makeEval(561, "Nature rune", 18000, 145, 149, 100)
	newEval := makeEval(554, "Fire rune", 18000, 4, 6, 100)
	hooks := &fakeHooks{
		remainingGold:  50_000_000,
		remainingSlots: 8,
		summary:        LiveRemainingSummary{RecentBuys: map[int64]int64{}, OpenOffers: 0},
		pipelineEvals:  []evaluate.Evaluation{oldEval},
		pipelinePicks:  []evaluate.Pick{{Eval: oldEval, Quote: *oldEval.Best}},
	}
	cfg := config.Default()
	s := newJournalingTestServer(t, hooks, &cfg)
	defer os.Unsetenv("FLIP_NOW")

	// Park tick 1 inside its own first LiveRemaining call. From inside that
	// pause, run tick 2 to completion under FLIP_NOW=2000000000, then set
	// FLIP_NOW=1000000000 before releasing tick 1 -- so by the time tick 1
	// resumes and computes ITS OWN run_id, it lands on a value strictly
	// distinct from tick 2's.
	release := make(chan struct{})
	tick2Done := make(chan error, 1)
	hooks.mu.Lock()
	hooks.onLiveRemaining = func(call int) {
		if call != 1 {
			return
		}
		hooks.setPipeline(
			[]evaluate.Evaluation{newEval},
			[]evaluate.Pick{{Eval: newEval, Quote: *newEval.Best}},
		)
		os.Setenv("FLIP_NOW", "2000000000")
		tick2Done <- s.RunPipelineTick(context.Background())
		os.Setenv("FLIP_NOW", "1000000000")
		<-release
	}
	hooks.mu.Unlock()

	tick1Done := make(chan error, 1)
	go func() {
		tick1Done <- s.RunPipelineTick(context.Background())
	}()

	if err := <-tick2Done; err != nil {
		t.Fatalf("tick 2 (the overtaking tick): %v", err)
	}
	close(release)
	if err := <-tick1Done; err != nil {
		t.Fatalf("tick 1 (the superseded tick): %v", err)
	}

	if ids := cachedShortlistItemIDs(s); len(ids) != 1 || ids[0] != 554 {
		t.Fatalf("published shortlist item ids = %v, want [554]: tick 2 must win publication", ids)
	}

	runs, err := ownerOf(t, s.journalPath).AllRecommendations()
	if err != nil {
		t.Fatalf("AllRecommendations: %v", err)
	}
	if len(runs) != len(cfg.TradeHorizonMinutes) {
		t.Fatalf("expected exactly %d recommendations rows -- one per tier for the WINNING tick only; the superseded tick 1 must not journal at all -- got %d: %+v",
			len(cfg.TradeHorizonMinutes), len(runs), runs)
	}
	// Run ids are opaque now, so the tick a row belongs to is read from its
	// created_at_ms -- which is exactly the separation this schema exists
	// for. Tick 2 ran under FLIP_NOW=2000000000.
	for _, r := range runs {
		if r.CreatedAtMs != 2000000000_000 {
			t.Errorf("Recommendation row created_at_ms = %d, want tick 2's 2000000000000; "+
				"the superseded tick 1 must never journal", r.CreatedAtMs)
		}
	}
}
