package e2e

// POST /api/offers merges normalized Parent uploads
// monotonically, driven against the compiled `flip web` binary over HTTPS
// with real Plugin bearer credentials. internal/tradelog/web's
// offers_upload_test.go pins the grammar and merge rules in detail; this file
// pins what only the compiled process can: two Linked devices and two
// Accounts through one running server, delivery in either order, a
// revocation between two uploads, the shared upload budget, and that every
// accepted Offer survives a restart.

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

func e2eParent(uuid, state string, filled int64, overrides ...map[string]any) map[string]any {
	p := map[string]any{
		"uuid": uuid, "origin": "posted", "item_id": 561, "item_name": "Nature rune",
		"is_buy": true, "price": 145, "qty_filled": filled, "qty_total": 100,
		"slot": nil, "state": state, "completed_at_ms": nil, "posted_at_ms": nil,
	}
	for _, o := range overrides {
		for k, v := range o {
			p[k] = v
		}
	}
	return p
}

func e2eParentUploadBody(parents ...map[string]any) string {
	b, err := json.Marshal(map[string]any{"offers": parents})
	if err != nil {
		panic(err)
	}
	return string(b)
}

func postOffersAsPlugin(t *testing.T, proc *harness.WebProcess, token, body string) (int, string, http.Header) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, proc.BaseURL+scopedPortfolioPath(t, token, http.MethodPost, "/api/offers"), strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := independentWebClient(t).Do(req)
	if err != nil {
		t.Fatalf("POST /api/offers: %v", err)
	}
	return resp.StatusCode, readAndClose(t, resp), resp.Header
}

func mustUploadParents(t *testing.T, proc *harness.WebProcess, token string, parents ...map[string]any) map[string]float64 {
	t.Helper()
	status, body, _ := postOffersAsPlugin(t, proc, token, e2eParentUploadBody(parents...))
	if status != http.StatusOK {
		t.Fatalf("upload = %d: %s", status, body)
	}
	var result struct {
		CharacterID string  `json:"character_id"`
		Accepted    float64 `json:"accepted"`
		Unresolved  float64 `json:"unresolved"`
	}
	if err := json.Unmarshal([]byte(body), &result); err != nil || result.CharacterID == "" {
		t.Fatalf("upload body = %s (%v), want the Character's acknowledgement", body, err)
	}
	return map[string]float64{"accepted": result.Accepted, "unresolved": result.Unresolved}
}

// signedInBrowser logs email in once; the same session links several Plugin
// devices and reads the Account's ledger, because login is limited per
// address and these tests need many devices.
func signedInBrowser(t *testing.T, proc *harness.WebProcess, email string) *http.Client {
	t.Helper()
	browser := followingWebClient(t)
	resp := e2eLoginClient(t, browser, proc.BaseURL, email, loginFixturePassword)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login %s = %d: %s", email, resp.StatusCode, readAndClose(t, resp))
	}
	readAndClose(t, resp)
	return browser
}

func linkDevices(t *testing.T, proc *harness.WebProcess, browser *http.Client, email string, n int) []string {
	t.Helper()
	tokens := make([]string, n)
	for i := range tokens {
		tokens[i] = issuePluginBearerFrom(t, proc, browser, pluginBearerRequest{email: email})
	}
	return tokens
}

func browserLedger(t *testing.T, proc *harness.WebProcess, browser *http.Client) []map[string]any {
	t.Helper()
	resp, err := browser.Get(proc.BaseURL + scopedPortfolioPath(t, browser, http.MethodGet, "/api/offers"))
	if err != nil {
		t.Fatalf("GET /api/offers: %v", err)
	}
	body := readAndClose(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/offers = %d: %s", resp.StatusCode, body)
	}
	return e2eDecodeOffers(t, body)
}

// e2eMergedOffer reads one Offer from a Browser's ledger view without the
// server's own receipt stamp, which legitimately differs by delivery order.
func e2eMergedOffer(t *testing.T, proc *harness.WebProcess, browser *http.Client, uuid string) string {
	t.Helper()
	row := e2eOfferByUUID(browserLedger(t, proc, browser), uuid)
	if row == nil {
		t.Fatalf("no offer %s in the ledger", uuid)
	}
	delete(row, "imported_at_ms")
	b, _ := json.Marshal(row)
	return string(b)
}

func TestWebOfferUploadMergesTwoDevicesTwoAccountsInEitherOrderAcrossARestart(t *testing.T) {
	t.Parallel()
	w := seedPreviewPortfolioWorkdir(t)
	proc := w.StartWeb(t, nil)

	browserA := signedInBrowser(t, proc, previewMailA)
	browserB := signedInBrowser(t, proc, previewMailB)
	devicesA := linkDevices(t, proc, browserA, previewMailA, 2)
	devicesB := linkDevices(t, proc, browserB, previewMailB, 2)
	a1, a2, b1, b2 := devicesA[0], devicesA[1], devicesB[0], devicesB[1]

	posted := e2eParent("flip-1", "BUYING", 0, map[string]any{"posted_at_ms": 100, "slot": 1})
	mid := e2eParent("flip-1", "BUYING", 30, map[string]any{"spent": 4350})
	done := e2eParent("flip-1", "BOUGHT", 100, map[string]any{"spent": 14500, "completed_at_ms": 900})

	// Account A: oldest-first, alternating devices. Account B: newest-first.
	mustUploadParents(t, proc, a1, posted)
	mustUploadParents(t, proc, a2, mid)
	mustUploadParents(t, proc, a1, done)
	mustUploadParents(t, proc, b2, done)
	mustUploadParents(t, proc, b1, mid)
	mustUploadParents(t, proc, b2, posted)

	// Stale and contradictory evidence from the other device.
	if got := mustUploadParents(t, proc, a2, mid); got["accepted"] != 1 || got["unresolved"] != 0 {
		t.Errorf("stale upload counts = %v", got)
	}
	got := mustUploadParents(t, proc, a2,
		e2eParent("flip-1", "CANCELLED_BUY", 100),
		e2eParent("flip-1", "BOUGHT", 100, map[string]any{"price": 1}),
	)
	if got["accepted"] != 0 || got["unresolved"] != 2 {
		t.Errorf("contradictory upload counts = %v", got)
	}

	wantA := e2eMergedOffer(t, proc, browserA, "flip-1")
	wantB := e2eMergedOffer(t, proc, browserB, "flip-1")
	if wantA != wantB {
		t.Fatalf("delivery order changed the Offer:\n A=%s\n B=%s", wantA, wantB)
	}
	for _, field := range []string{`"state":"BOUGHT"`, `"qty_filled":100`, `"spent":14500`, `"slot":1`, `"posted_at_ms":100`, `"completed_at_ms":900`} {
		if !strings.Contains(wantA, field) {
			t.Errorf("merged offer %s lacks %s", wantA, field)
		}
	}

	proc.Stop()
	proc = w.StartWeb(t, nil)
	browserA = signedInBrowser(t, proc, previewMailA)
	if got := e2eMergedOffer(t, proc, browserA, "flip-1"); got != wantA {
		t.Errorf("Offer after restart = %s, want %s", got, wantA)
	}
	// Merging continues from the persisted state after the restart.
	a3 := linkDevices(t, proc, browserA, previewMailA, 1)[0]
	if got := mustUploadParents(t, proc, a3, mid); got["accepted"] != 1 || got["unresolved"] != 0 {
		t.Errorf("stale upload after restart counts = %v", got)
	}
	if got := e2eMergedOffer(t, proc, browserA, "flip-1"); got != wantA {
		t.Errorf("stale upload after restart changed the Offer: %s", got)
	}

	// The latest-writer device is the one whose evidence last CHANGED the row.
	db := harness.OpenJournalDBAsIs(t, w.JournalPath())
	defer db.Close()
	var deviceOwner string
	if err := db.QueryRow(`SELECT d.user_id FROM ge_offers o
		JOIN plugin_devices d ON d.device_id = o.device_id AND d.user_id = o.user_id
		WHERE o.uuid = 'flip-1' AND o.user_id = ?`, previewOwnerA).Scan(&deviceOwner); err != nil {
		t.Fatalf("latest-writer device of A's offer: %v", err)
	}
	var bOffers int
	if err := db.QueryRow(`SELECT count(*) FROM ge_offers WHERE uuid = 'flip-1'`).Scan(&bOffers); err != nil || bOffers != 2 {
		t.Fatalf("flip-1 rows = %d (%v), want one per Account", bOffers, err)
	}
}

func TestWebOfferUploadValidationWritesNothing(t *testing.T) {
	t.Parallel()
	w := seedPreviewPortfolioWorkdir(t)
	proc := w.StartWeb(t, nil)
	browserA := signedInBrowser(t, proc, previewMailA)
	browserB := signedInBrowser(t, proc, previewMailB)
	devices := linkDevices(t, proc, browserA, previewMailA, 3)
	token := devices[0]

	many := make([]map[string]any, 1001)
	for i := range many {
		many[i] = e2eParent("bulk-"+strconv.Itoa(i), "BUYING", 0)
	}
	sent := 0
	for name, tc := range map[string]struct {
		body   string
		status int
	}{
		"shipped format":   {`[{"id":561,"name":"Nature rune","offer":{"uuid":"x","b":true,"p":145,"cQIT":100,"tQIT":100,"st":"BOUGHT","t":1}}]`, 422},
		"owner field":      {`{"offers":[],"user_id":"` + previewOwnerB + `"}`, 422},
		"device field":     {e2eParentUploadBody(e2eParent("x", "BUYING", 0, map[string]any{"device_id": "d"})), 422},
		"alias":            {e2eParentUploadBody(e2eParent("x", "BUYING", 0, map[string]any{"cQIT": 1})), 422},
		"fill over total":  {e2eParentUploadBody(e2eParent("x", "BUYING", 101)), 422},
		"fractional price": {strings.Replace(e2eParentUploadBody(e2eParent("x", "BUYING", 0)), `"price":145`, `"price":1.5`, 1), 422},
		"1001 parents":     {e2eParentUploadBody(many...), 422},
		"over 1 MiB":       {e2eParentUploadBody(e2eParent("x", "BUYING", 0, map[string]any{"item_name": strings.Repeat("y", 1<<20)})), 413},
	} {
		// The per-device budget is not under test: rotate devices.
		fresh := devices[1+sent/4]
		sent++
		if status, body, _ := postOffersAsPlugin(t, proc, fresh, tc.body); status != tc.status {
			t.Errorf("%s: status = %d, want %d: %.200s", name, status, tc.status, body)
		}
	}
	req, err := http.NewRequest(http.MethodPost, proc.BaseURL+scopedPortfolioPath(t, token, http.MethodPost, "/api/offers?user_id="+previewOwnerB),
		strings.NewReader(e2eParentUploadBody()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := independentWebClient(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("query string: status = %d, want 422: %s", resp.StatusCode, body)
	}

	for _, browser := range []*http.Client{browserA, browserB} {
		if rows := browserLedger(t, proc, browser); len(rows) != 0 {
			t.Errorf("ledger = %+v, want nothing written by rejected uploads", rows)
		}
	}
}

func TestWebOfferUploadRefusesTheShippedFormat(t *testing.T) {
	t.Parallel()
	w := seedPreviewPortfolioWorkdir(t)
	proc := w.StartWeb(t, nil)
	token := issuePluginBearer(t, proc, previewMailA, "")
	shipped := `[{"id":561,"name":"Nature rune","offer":{"uuid":"shipped","b":true,"p":145,"cQIT":100,"tQIT":100,"st":"BOUGHT","t":1000000}}]`
	if status, body, _ := postOffersAsPlugin(t, proc, token, shipped); status != http.StatusUnprocessableEntity {
		t.Fatalf("shipped format on the authenticated route = %d, want 422: %s", status, body)
	}
	if rows := getOffersAsBrowser(t, proc, previewMailA); len(rows) != 0 {
		t.Fatalf("ledger = %+v, want empty", rows)
	}
}

func TestWebOfferUploadRevocationBetweenUploadsStopsTheDevice(t *testing.T) {
	t.Parallel()
	w := seedPreviewPortfolioWorkdir(t)
	proc := w.StartWeb(t, nil)
	revoked := issuePluginBearer(t, proc, previewMailA, "")
	other := issuePluginBearer(t, proc, previewMailA, "")

	mustUploadParents(t, proc, revoked, e2eParent("race", "BUYING", 10))

	req, err := http.NewRequest(http.MethodGet, proc.BaseURL+"/api/me", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+revoked)
	resp, err := independentWebClient(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var me struct {
		DeviceID string `json:"device_id"`
	}
	if err := json.Unmarshal([]byte(readAndClose(t, resp)), &me); err != nil || me.DeviceID == "" {
		t.Fatalf("GET /api/me device_id = %q (%v)", me.DeviceID, err)
	}
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	if _, err := db.Exec(`UPDATE plugin_devices SET revoked_at_ms = 1 WHERE user_id = ? AND device_id = ?`,
		previewOwnerA, me.DeviceID); err != nil {
		t.Fatalf("revoke device: %v", err)
	}
	if status, body, _ := postOffersAsPlugin(t, proc, revoked, e2eParentUploadBody(e2eParent("race", "BUYING", 90))); status != http.StatusUnauthorized {
		t.Fatalf("upload from a revoked device = %d, want 401: %s", status, body)
	}
	// The Account's other device is unaffected, and the revoked upload left
	// no trace.
	mustUploadParents(t, proc, other, e2eParent("race", "BUYING", 20))
	row := e2eOfferByUUID(getOffersAsBrowser(t, proc, previewMailA), "race")
	if row == nil || row["qty_filled"] != float64(20) {
		t.Fatalf("offer after revocation = %v, want qty_filled 20", row)
	}
}

func TestWebOfferUploadBudgetsAnswer429WithRetryAfter(t *testing.T) {
	t.Parallel()
	w := seedPreviewPortfolioWorkdir(t)
	proc := w.StartWeb(t, nil)
	token := issuePluginBearer(t, proc, previewMailA, "")
	other := issuePluginBearer(t, proc, previewMailA, "")

	// The device burst of 12 fits several Characters' uploads from one
	// RuneLite installation; extra Characters never add to it.
	for i := 0; i < 12; i++ {
		mustUploadParents(t, proc, token, e2eParent("budget", "BUYING", int64(i)))
	}
	status, body, header := postOffersAsPlugin(t, proc, token, e2eParentUploadBody())
	if status != http.StatusTooManyRequests || header.Get("Retry-After") == "" {
		t.Fatalf("thirteenth upload from one device = %d Retry-After=%q: %s", status, header.Get("Retry-After"), body)
	}
	// A second device on the same Account still has its own budget.
	mustUploadParents(t, proc, other, e2eParent("budget", "BUYING", 9))
}
