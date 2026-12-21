package e2e

// The server behavior the Offer ledger page at /history relies
// on, against the compiled `flip web` over real HTTPS -- and the producer of
// web/tests/fixtures/ledger-responses.json, which web/tests/ledger.pw.js
// imports instead of hand-written literals (page_fixtures_test.go).
// Regenerate the file with
//
//	cd e2e && go test . -run TestWebLedgerPage -update
//
// What the page needs from the server, pinned here:
//   - anonymous navigation to /history is a 303 to sign-in carrying the
//     page as its return path, and a pending Account gets the shell (for the
//     client's verification guidance) but a 403 from GET /api/offers;
//   - GET /api/offers lists exactly the caller's Offers -- two Accounts hold
//     the same uuid with different contents and conflicting overrides, and
//     neither ever sees the other's row -- with every nullable member present
//     as null and every timestamp in Unix milliseconds;
//   - PUT /api/overrides/{uuid} needs CSRF, sets and clears the caller's own
//     override, and a following GET /api/offers reflects it, while the other
//     Account's judgment on the same uuid is untouched; a uuid only another
//     Account holds is a 404;
//   - an Account with no Offers reads a 200 [] -- a valid, empty Portfolio.
//
// The ledger reads no market data, so the journey needs no wiki. Every id and
// time is fixed; only the CSRF token varies between runs. One item's name is
// markup on purpose: the Playwright suite renders this live value and
// asserts it stays text.

import (
	"net/http"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

const (
	ledgerUser         = "18818818-8188-4188-8188-000000000188"
	ledgerEmail        = "ledger-a@example.com"
	ledgerOtherUser    = "18818818-8188-4188-8188-0000000001b8"
	ledgerOtherEmail   = "ledger-b@example.com"
	ledgerEmptyUser    = "18818818-8188-4188-8188-0000000001c8"
	ledgerEmptyEmail   = "ledger-empty@example.com"
	ledgerPendingUser  = "18818818-8188-4188-8188-0000000001d8"
	ledgerPendingEmail = "ledger-pending@example.com"
	ledgerMarkupName   = `Law <img src=x onerror=alert(188)> rune`
	// ledgerShared is held by both Accounts, with different contents.
	ledgerShared  = "ledger-shared"
	ledgerForeign = "ledger-foreign"
)

func TestWebLedgerPageServesWhatThePageReliesOn(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedLoginFixture(t, w, ledgerUser, ledgerEmail, "active", true)
	seedLoginFixture(t, w, ledgerOtherUser, ledgerOtherEmail, "active", true)
	seedLoginFixture(t, w, ledgerEmptyUser, ledgerEmptyEmail, "active", true)
	w.SeedCharacter(t, ledgerEmptyUser)
	seedLoginFixture(t, w, ledgerPendingUser, ledgerPendingEmail, "pending", false)

	const imported = int64(1_780_000_000_123)
	at := func(ms int64) *int64 { return &ms }
	w.SeedOffers(t, []harness.GEOffer{
		// Account A: a completed buy, an open partially filled sell, a
		// cancelled buy with no spend observed, and the shared uuid with
		// every nullable member null.
		{Owner: ledgerUser, UUID: "ledger-buy", ItemID: 554, ItemName: "Fire rune", IsBuy: true,
			Price: 100, QtyFilled: 10, QtyTotal: 10, Slot: intPtr(0), State: "BOUGHT",
			CompletedAtMs: at(1_780_000_360_789), PostedAtMs: at(1_780_000_000_456), ImportedAtMs: imported, Spent: at(950)},
		{Owner: ledgerUser, UUID: "ledger-sell-open", ItemID: 561, ItemName: "Nature rune",
			Price: 260, QtyFilled: 2, QtyTotal: 5, Slot: intPtr(3), State: "SELLING",
			PostedAtMs: at(1_780_000_720_001), ImportedAtMs: imported, Spent: at(510)},
		{Owner: ledgerUser, UUID: "ledger-cancelled", ItemID: 560, ItemName: "Death rune", IsBuy: true,
			Price: 180, QtyFilled: 0, QtyTotal: 100, Slot: intPtr(7), State: "CANCELLED_BUY",
			CompletedAtMs: at(1_780_000_500_000), PostedAtMs: at(1_780_000_400_000), ImportedAtMs: imported, Spent: at(0)},
		{Owner: ledgerUser, UUID: ledgerShared, ItemID: 563, ItemName: ledgerMarkupName, IsBuy: true,
			Price: 40, QtyFilled: 3, QtyTotal: 3, State: "BOUGHT", ImportedAtMs: imported},

		// Account B: the same uuid with other contents, and one of its own.
		{Owner: ledgerOtherUser, UUID: ledgerShared, ItemID: 564, ItemName: "Cosmic rune", IsBuy: true,
			Price: 999, QtyFilled: 1, QtyTotal: 1, State: "BOUGHT", ImportedAtMs: imported},
		{Owner: ledgerOtherUser, UUID: ledgerForeign, ItemID: 565, ItemName: "Blood rune",
			Price: 400, QtyFilled: 7, QtyTotal: 7, Slot: intPtr(1), State: "SOLD",
			CompletedAtMs: at(1_780_000_900_000), ImportedAtMs: imported},
	})
	w.SeedOverrides(t, []harness.FlipOverride{
		{Owner: ledgerUser, UUID: "ledger-cancelled", Override: "not_flip", UpdatedAt: 1_780_000_000_000},
		{Owner: ledgerOtherUser, UUID: ledgerShared, Override: "not_flip", UpdatedAt: 1_780_000_000_000},
	})
	proc := w.StartWeb(t, nil)
	live := newPageFixtures("ledger-responses.json", map[string]string{"csrf_token": "fixture-csrf-token"})

	const html = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"
	const data = "application/json"
	request := func(client *http.Client, method, path, accept, csrf string, body []byte) (int, http.Header, string) {
		t.Helper()
		path = scopedPortfolioPath(t, client, method, path)
		return sessionShellRequest(t, client, method, proc.BaseURL+path, accept, csrf, body)
	}
	offers := func(client *http.Client) (int, string, []map[string]any) {
		t.Helper()
		status, header, raw := request(client, http.MethodGet, "/api/offers", data, "", nil)
		if status == http.StatusOK && header.Get("Cache-Control") != "no-store" {
			t.Errorf("GET /api/offers Cache-Control = %q, want no-store", header.Get("Cache-Control"))
		}
		var rows []map[string]any
		if status == http.StatusOK {
			rows = e2eDecodeOffers(t, raw)
		}
		return status, raw, rows
	}
	byUUID := func(rows []map[string]any) map[string]map[string]any {
		out := map[string]map[string]any{}
		for _, row := range rows {
			out[row["uuid"].(string)] = row
		}
		return out
	}

	// -- anonymous: the page redirects to sign-in, the API is a JSON 401 -----
	anonymous := independentWebClient(t)
	status, header, body := request(anonymous, http.MethodGet, "/history", html, "", nil)
	if status != http.StatusSeeOther || header.Get("Location") != "/login?return_to=%2Fhistory" {
		t.Fatalf("anonymous navigate /history = %d Location %q, want 303 to /login?return_to=%%2Fhistory: %s", status, header.Get("Location"), body)
	}
	if status, _, body = request(anonymous, http.MethodGet, "/api/offers", html, "", nil); status != http.StatusUnauthorized ||
		!strings.Contains(body, `"code":"authentication_required"`) {
		t.Fatalf("anonymous GET /api/offers = %d %s, want a JSON 401", status, body)
	}

	// -- pending: the shell loads for its guidance; the ledger stays closed ---
	pending := loggedInClient(t, proc, ledgerPendingEmail)
	status, _, body = request(pending, http.MethodGet, "/api/me", data, "", nil)
	if status != http.StatusOK || !strings.Contains(body, `"status":"pending"`) {
		t.Fatalf("pending GET /api/me = %d %s", status, body)
	}
	live.record(t, "me_pending", status, body)
	if status, _, body = request(pending, http.MethodGet, "/history", html, "", nil); status != http.StatusOK || !strings.Contains(body, `id="root"`) {
		t.Fatalf("pending navigate /history = %d %s, want the app shell", status, body)
	}
	if status, raw, _ := offers(pending); status != http.StatusForbidden || !strings.Contains(raw, `"code":"email_verification_required"`) {
		t.Fatalf("pending GET /api/offers = %d %s, want 403 email_verification_required", status, raw)
	}

	// -- Account A: its own ledger, every nullable member present ------------
	owner := loggedInClient(t, proc, ledgerEmail)
	status, _, body = request(owner, http.MethodGet, "/api/me", data, "", nil)
	if status != http.StatusOK || !strings.Contains(body, `"user_id":"`+ledgerUser+`"`) {
		t.Fatalf("GET /api/me = %d %s", status, body)
	}
	live.record(t, "me", status, body)
	if status, _, body = request(owner, http.MethodGet, "/history", html, "", nil); status != http.StatusOK || !strings.Contains(body, `id="root"`) {
		t.Fatalf("verified navigate /history = %d %s, want the app shell", status, body)
	}
	status, _, body = request(owner, http.MethodGet, "/api/auth/csrf", data, "", nil)
	if status != http.StatusOK {
		t.Fatalf("GET /api/auth/csrf = %d %s", status, body)
	}
	live.record(t, "csrf", status, body)
	csrf := e2eCSRFToken(t, owner, proc.BaseURL)

	status, raw, rows := offers(owner)
	if status != http.StatusOK {
		t.Fatalf("GET /api/offers = %d %s", status, raw)
	}
	live.record(t, "offers", status, raw)
	mine := byUUID(rows)
	if len(rows) != 4 || len(mine) != 4 {
		t.Fatalf("Account A's ledger = %s, want exactly its four Offers", raw)
	}
	if _, foreign := mine[ledgerForeign]; foreign {
		t.Fatalf("Account A's ledger holds Account B's Offer: %s", raw)
	}
	shared := mine[ledgerShared]
	if shared["item_name"] != ledgerMarkupName || shared["price"] != float64(40) || shared["override"] != nil {
		t.Fatalf("Account A's shared Offer = %v, want its own row with no override", shared)
	}
	for _, member := range []string{"slot", "completed_at_ms", "posted_at_ms", "spent", "override"} {
		if value, present := shared[member]; !present || value != nil {
			t.Errorf("shared Offer %s = %v (present %v), want an explicit null", member, value, present)
		}
	}
	if got := mine["ledger-buy"]["posted_at_ms"]; got != float64(1_780_000_000_456) {
		t.Errorf("posted_at_ms = %v, want the millisecond value as stored", got)
	}
	if got := mine["ledger-cancelled"]["override"]; got != "not_flip" {
		t.Errorf("seeded override = %v, want not_flip", got)
	}

	// -- overrides: CSRF required, set, read back, clear ---------------------
	put := func(uuid, token, value string) (int, string) {
		t.Helper()
		status, _, body := request(owner, http.MethodPut, "/api/overrides/"+uuid, data, token, []byte(`{"override":`+value+`}`))
		return status, body
	}
	if status, body = put(ledgerShared, "", `"force_flip"`); status != http.StatusForbidden || !strings.Contains(body, `"code":"csrf_invalid"`) {
		t.Fatalf("override without CSRF = %d %s, want 403 csrf_invalid", status, body)
	}
	if _, after, _ := offers(owner); after != raw {
		t.Fatalf("a refused override changed the ledger:\n before %s\n after  %s", raw, after)
	}
	status, body = put(ledgerShared, csrf, `"force_flip"`)
	if status != http.StatusOK || body != `{"character_id":"`+harness.CharacterOf(ledgerUser)+`","uuid":"ledger-shared","override":"force_flip"}`+"\n" {
		t.Fatalf("set override = %d %q", status, body)
	}
	live.record(t, "override_set", status, body)
	status, setRaw, setRows := offers(owner)
	if status != http.StatusOK || byUUID(setRows)[ledgerShared]["override"] != "force_flip" {
		t.Fatalf("ledger after setting = %d %s, want ledger-shared force_flip", status, setRaw)
	}
	live.record(t, "offers_after_set", status, setRaw)

	status, body = put(ledgerShared, csrf, `null`)
	if status != http.StatusOK || body != `{"character_id":"`+harness.CharacterOf(ledgerUser)+`","uuid":"ledger-shared","override":null}`+"\n" {
		t.Fatalf("clear override = %d %q", status, body)
	}
	live.record(t, "override_cleared", status, body)
	if status, cleared, _ := offers(owner); status != http.StatusOK || cleared != raw {
		t.Fatalf("ledger after clearing = %d %s, want the original ledger %s", status, cleared, raw)
	}

	status, body = put(ledgerForeign, csrf, `"not_flip"`)
	if status != http.StatusNotFound || !strings.Contains(body, `"code":"not_found"`) {
		t.Fatalf("override on Account B's Offer = %d %s, want 404", status, body)
	}
	live.record(t, "override_not_found", status, body)

	// -- Account B: its own row under the shared uuid, its judgment intact ---
	other := loggedInClient(t, proc, ledgerOtherEmail)
	status, otherRaw, otherRows := offers(other)
	if status != http.StatusOK || len(otherRows) != 2 {
		t.Fatalf("Account B's ledger = %d %s, want its two Offers", status, otherRaw)
	}
	theirs := byUUID(otherRows)[ledgerShared]
	if theirs["item_name"] != "Cosmic rune" || theirs["override"] != "not_flip" {
		t.Fatalf("Account B's shared Offer = %v, want Cosmic rune still not_flip", theirs)
	}
	live.record(t, "offers_other", status, otherRaw)

	// -- an Account with no Offers: an empty Portfolio is a 200 [] -----------
	empty := loggedInClient(t, proc, ledgerEmptyEmail)
	status, emptyRaw, _ := offers(empty)
	if status != http.StatusOK || len(e2eDecodeOffers(t, emptyRaw)) != 0 {
		t.Fatalf("empty Character's ledger = %d %q, want 200 with no Offers", status, emptyRaw)
	}
	live.record(t, "offers_empty", status, emptyRaw)

	live.require(t)
}
