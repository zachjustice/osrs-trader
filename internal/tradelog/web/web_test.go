package web

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/estimators"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/journal/journaltest"
)

// -- test setup helpers ------------------------------------------------------

// newTestServer builds a Server over a fresh journal.db in a temp dir, with
// no plugin file (so startup import is a silent no-op) and no built SPA
// (so "/" 500s deterministically instead of depending on this checkout
// having run `npm run build`).
func newTestServer(t *testing.T, market Market, cfg *config.Config) *Server {
	t.Helper()
	return mustNewServer(t, Config{
		JournalPath: journaltest.Fresh(t, createFreshJournal),
		Cfg:         cfg,
		Market:      market,
	})
}

// createFreshJournal is journaltest.Fresh's template recipe: what Open does
// with an empty path, closed so the file stands alone.
func createFreshJournal(path string) error {
	j, err := journal.Open(path)
	if err != nil {
		return err
	}
	return j.Close()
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

func mustNewServer(t testing.TB, cfg Config) *Server {
	t.Helper()
	seedCharacter(t, cfg.JournalPath, testOwnerID)
	if cfg.Security.CSRFKey == nil {
		cfg.Security.CSRFKey = testCSRFKey
	}
	// Every test server installs generations from a directory of its own,
	// which runCycle publishes into as flip scorer would.
	if cfg.GenerationDir == "" {
		cfg.GenerationDir = t.TempDir()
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
	insertSeedAccount(t, openJournalFile(t, journalPath), userID)
}

func insertSeedAccount(t testing.TB, db *sql.DB, userID auth.UserID) {
	t.Helper()
	// The email is derived from the id rather than fixed: it is unique in
	// the schema, so a fixed one would silently seed only the FIRST account
	// a test asks for -- and a test about two Portfolios would then fail on
	// a foreign key rather than on what it meant to assert.
	email := string(userID) + "@example.com"
	if _, err := db.Exec(
		`INSERT OR IGNORE INTO users (user_id, email, email_key, display_name, status, role, email_verified_at_ms, created_at_ms, updated_at_ms)
		 VALUES (?, ?, ?, 'Owner', 'active', 'user', 1, 1, 1)`, string(userID), email, email,
	); err != nil {
		t.Fatalf("seed account: %v", err)
	}
}

// characterOf is the Character seedCharacter links to owner. It is derived
// from the Account, so two Accounts never share one, and a test can name it
// before seeding.
func characterOf(owner auth.UserID) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("character:"+string(owner))).String()
}

// charPath is a Portfolio route under owner's seeded Character: suffix is
// what follows /api/characters/{character_id}, such as "/offers".
func charPath(owner auth.UserID, suffix string) string {
	return "/api/characters/" + characterOf(owner) + suffix
}

// seedCharacter links owner's one Character (characterOf) as its first
// detection would, as the Primary character on the free slot, and tolerates
// a journal it cannot open for the same reason seedAccount does. Seeding it
// again is a no-op.
func seedCharacter(t testing.TB, journalPath string, owner auth.UserID) {
	t.Helper()
	j, err := journal.Open(journalPath)
	if err != nil {
		return
	}
	_ = j.Close()
	db := openJournalFile(t, journalPath)
	insertSeedAccount(t, db, owner)
	character := characterOf(owner)
	for _, stmt := range []string{
		`INSERT OR IGNORE INTO characters (character_id, user_id, account_hash, display_name, membership, linked_at_ms)
			VALUES (?2, ?1, 1, 'Seeded', 'unknown', 1)`,
		`INSERT OR IGNORE INTO primary_characters (user_id, character_id) VALUES (?1, ?2)`,
		`INSERT OR IGNORE INTO character_slots (slot_id, user_id, kind, created_at_ms) VALUES ('free:' || ?1, ?1, 'free', 1)`,
		`INSERT INTO character_assignments (assignment_id, user_id, slot_id, character_id, assigned_at_ms)
			SELECT 'seeded:' || ?2, ?1, 'free:' || ?1, ?2, 1
			WHERE NOT EXISTS (SELECT 1 FROM character_assignments WHERE user_id = ?1 AND ended_at_ms IS NULL)`,
	} {
		if _, err := db.Exec(stmt, string(owner), character); err != nil {
			t.Fatalf("seed character for %s: %v", owner, err)
		}
	}
}

func alternateCharacterOf(owner auth.UserID) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("alternate:"+string(owner))).String()
}

func seedAlternateCharacter(t *testing.T, journalPath string, owner auth.UserID) string {
	t.Helper()
	seedCharacter(t, journalPath, owner)
	id := alternateCharacterOf(owner)
	if _, err := openJournalFile(t, journalPath).Exec(`INSERT OR IGNORE INTO characters
		(character_id, user_id, account_hash, display_name, membership, linked_at_ms)
		VALUES (?, ?, 2, 'Alt', 'unknown', 2)`, id, string(owner)); err != nil {
		t.Fatal(err)
	}
	return id
}

func seedOffersForCharacter(t *testing.T, s *Server, owner auth.UserID, character string, records ...journal.OfferRecord) {
	t.Helper()
	raw, err := s.rawJournal()
	if err != nil {
		t.Fatal(err)
	}
	u, err := raw.ForUser(owner)
	if err != nil {
		t.Fatal(err)
	}
	pf, err := u.CharacterPortfolio(context.Background(), character)
	if err != nil {
		t.Fatal(err)
	}
	mergeSeedOffers(t, pf.Offers(), records)
}

// mergeSeedOffers writes records through the Offer History File import, which
// validates each one as an upload does; a record it refuses fails the test.
func mergeSeedOffers(t *testing.T, offers *journal.Offers, records []journal.OfferRecord) {
	t.Helper()
	result, err := offers.MergeImported(context.Background(), records, 1_000_000)
	if err != nil {
		t.Fatalf("seed offers: %v", err)
	}
	if result.Unresolved != 0 {
		t.Fatalf("seed offers: unresolved %q", result.Reasons)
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
func openJournalFile(t testing.TB, journalPath string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", journalPath+"?_foreign_keys=on&_busy_timeout=5000")
	if err != nil {
		t.Fatalf("open journal file: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// mustTestPortfolio resolves the single Character seeded by the fixture.
func mustTestPortfolio(t *testing.T, u *journal.UserJournal) *journal.Portfolio {
	t.Helper()
	pf, err := u.SelectCharacter(context.Background(), "--character", "")
	if err != nil {
		t.Fatal(err)
	}
	return pf
}

// seedRun records one run for the test server's Account and returns the id
// the database allocated. Decision requests name that id: run identity is
// the database's to choose now, so a test cannot pick one in advance.
func seedRun(t *testing.T, s *Server) int64 {
	t.Helper()
	runID, err := mustTestPortfolio(t, ownerOf(t, s.journalPath)).RecordRecommendation(journal.RecommendationRecord{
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

func openJournal(t *testing.T, journalPath string) *journal.Journal {
	t.Helper()
	j, err := journal.Open(journalPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Close() })
	return j
}

// seedOffers writes records into the test Account's (testOwnerID) Portfolio.
func seedOffers(t *testing.T, s *Server, records ...journal.OfferRecord) {
	t.Helper()
	seedOffersFor(t, s, testOwnerID, records...)
}

// seedOffersFor writes records into an ARBITRARY Account's Portfolio on the
// server's journal. Tests about the owned Offer ledger (offers_api.go) need
// this because the Account a request is scoped to is the caller's Principal;
// the server itself has no owner.
func seedOffersFor(t *testing.T, s *Server, owner auth.UserID, records ...journal.OfferRecord) {
	t.Helper()
	seedCharacter(t, s.journalPath, owner)
	raw, err := s.rawJournal()
	if err != nil {
		t.Fatalf("open journal: %v", err)
	}
	scoped, err := raw.ForUser(owner)
	if err != nil {
		t.Fatalf("ForUser(%s): %v", owner, err)
	}
	mergeSeedOffers(t, mustTestPortfolio(t, scoped).Offers(), records)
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

func decode[T any](t testing.TB, body []byte) T {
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
	s.Handler().ServeHTTP(rr, ownedRequest(http.MethodGet, charPath(testOwnerID, "/last-buy/1"), nil, testOwnerID))
	got := decode[map[string]any](t, rr.Body.Bytes())
	if got["last_buy_price"] != float64(200) {
		t.Errorf("last_buy_price = %v, want 200 (most recent by completed_at_ms)", got["last_buy_price"])
	}

	rr = httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, ownedRequest(http.MethodGet, charPath(testOwnerID, "/last-buy/999"), nil, testOwnerID))
	got = decode[map[string]any](t, rr.Body.Bytes())
	if got["last_buy_price"] != nil {
		t.Errorf("last_buy_price = %v, want null for an item never bought", got["last_buy_price"])
	}

	for _, raw := range []string{"abc", "0", "-1", "1.5", "01", "1abc", "%20"} {
		rr = httptest.NewRecorder()
		s.Handler().ServeHTTP(rr, ownedRequest(http.MethodGet, charPath(testOwnerID, "/last-buy/")+raw, nil, testOwnerID))
		if rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("GET /api/last-buy/%q = %d, want 422 for a non-positive-integer path param: %s",
				raw, rr.Code, rr.Body.String())
		}
	}
}

// TestServerWithoutAnAccountServesNoPersonalData pins the "nobody is the
// default owner" rule: the server has no owner of its own, and every personal
// route is scoped to the CALLER, so what it must refuse is a request that
// nothing authorized. Through SecureHandler the policy layer answers first;
// this drives the raw, policy-free Handler() directly to prove each handler
// itself fails closed rather than dereferencing a nil Principal or reaching
// for an owner of its own -- the derived-history reads included.
func TestServerWithoutAnAccountServesNoPersonalData(t *testing.T) {
	dir := t.TempDir()
	journalPath := filepath.Join(dir, "journal.db")
	// A real account and a real offer exist: the refusals below must come
	// from having no owner/caller, not from having no data to serve.
	seedCharacter(t, journalPath, testOwnerID)

	s := NewServer(Config{
		JournalPath: journalPath,
		Security:    SecurityConfig{CSRFKey: testCSRFKey},
	})
	t.Cleanup(func() { _ = s.Close() })

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, charPath(testOwnerID, "/offers")},
		{http.MethodGet, charPath(testOwnerID, "/last-buy/1")},
		{http.MethodPut, charPath(testOwnerID, "/overrides/some-uuid")},
		{http.MethodGet, charPath(testOwnerID, "/flips")},
		{http.MethodGet, charPath(testOwnerID, "/timeseries")},
		{http.MethodGet, charPath(testOwnerID, "/top-items")},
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

// -- request body limits ------------------------------------------------

// TestWriteEndpointsCapBodySize pins that the endpoints which decode a
// request body refuse an oversized one instead of allocating for it. The
// Plugin upload routes have their own, much smaller caps (offers_upload_test.go
// and observations_upload_test.go).
func TestWriteEndpointsCapBodySize(t *testing.T) {
	s := newTestServer(t, nil, nil)

	// PUT /api/overrides/{uuid} names an offer this Account really holds:
	// its ownership gate runs BEFORE the body is read at all (offers_api.go),
	// so an unowned uuid would answer 404 and never reach the cap under test.
	seedOffers(t, s, offerRecord("owned-1", true, 100, 10, "BOUGHT", i64(1000), 1, "Fire rune"))

	huge := append(bytes.Repeat([]byte(" "), maxOverrideBodyBytes+1024), []byte(`{"override":null}`)...)
	rr := ownedCSRFRequest(t, s, http.MethodPut, charPath(testOwnerID, "/overrides/owned-1"), huge, testOwnerID)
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
}

// -- /api/flips, /api/timeseries, /api/top-items ---------------------------

func TestFlipsFIFOAndTax(t *testing.T) {
	s := newTestServer(t, nil, nil)
	seedOffers(t, s,
		offerRecord("buy-1", true, 100, 10, "BOUGHT", i64(1_000_000), 1, "Fire rune"),
		offerRecord("sell-1", false, 300, 10, "SOLD", i64(2_000_000), 1, "Fire rune"),
	)
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, ownedRequest(http.MethodGet, charPath(testOwnerID, "/flips"), nil, testOwnerID))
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

	// item is an exact name: the full name selects the lot, a
	// case-folded substring (the retired lookup) selects nothing.
	for _, tc := range []struct {
		query string
		want  int
	}{{"item=Fire+rune", 1}, {"item=fire", 0}, {"item=Fire", 0}, {"item=1", 0}} {
		rr = httptest.NewRecorder()
		s.Handler().ServeHTTP(rr, ownedRequest(http.MethodGet, charPath(testOwnerID, "/flips?")+tc.query, nil, testOwnerID))
		if rr.Code != http.StatusOK {
			t.Fatalf("%s: status = %d body=%s", tc.query, rr.Code, rr.Body.String())
		}
		got2 := decode[map[string]any](t, rr.Body.Bytes())
		if items, _ := got2["items"].([]any); len(items) != tc.want {
			t.Errorf("%s: %d items, want %d: %+v", tc.query, len(items), tc.want, got2)
		}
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
	s.Handler().ServeHTTP(rr, ownedRequest(http.MethodGet, charPath(testOwnerID, "/flips"), nil, testOwnerID))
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
	s.Handler().ServeHTTP(rr, ownedRequest(http.MethodGet, charPath(testOwnerID, "/timeseries?start_ms=1&end_ms=2&tz=America/New_York"), nil, testOwnerID))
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
	s.Handler().ServeHTTP(rr, ownedRequest(http.MethodGet, charPath(testOwnerID, "/top-items"), nil, testOwnerID))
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
		rr := ownedCSRFRequest(t, s, http.MethodPut, charPath(testOwnerID, "/overrides/")+uuid, b, testOwnerID)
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
