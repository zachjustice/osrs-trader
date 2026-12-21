package web

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/billing/stripefake"
)

func TestBillingContextBudgetFollowsTrustedClient(t *testing.T) {
	t.Setenv("FLIP_NOW", "1700000000")
	s, _ := newBillingContextServer(t)
	s.security.TrustedProxies = mustPrefixes(t, "192.0.2.0/24")
	c := newAuthClient(t, s)
	const path = "/api/billing/contexts"
	body := []byte(`{"characters":3,"interval":"annual"}`)
	const proxy = "192.0.2.1:1234"
	c.remoteAddr = proxy
	token := c.csrfToken()
	post := func(forwarded string) *httptest.ResponseRecorder {
		return c.do(http.MethodPost, path, body, map[string]string{
			"Content-Type": "application/json", "X-CSRF-Token": token, "X-Forwarded-For": forwarded,
		})
	}

	if rr := c.do(http.MethodPost, path, body, map[string]string{"Content-Type": "application/json"}); rr.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF proof = %d %s", rr.Code, rr.Body)
	}
	const caller = "203.0.113.5"
	for i := range 10 {
		if rr := post(caller); rr.Code != http.StatusOK {
			t.Fatalf("choice %d = %d %s", i+1, rr.Code, rr.Body)
		}
	}
	limited := func(forwarded, retry string) {
		t.Helper()
		rr := post(forwarded)
		if rr.Code != http.StatusTooManyRequests || rr.Header().Get("Retry-After") != retry || decode[errorBody](t, rr.Body.Bytes()).Code != "rate_limited" {
			t.Fatalf("expected 429 retry in %ss, got %d %v %s", retry, rr.Code, rr.Header(), rr.Body)
		}
	}
	limited("203.0.113.6, "+caller+", 192.0.2.2", "6")
	if rr := post("203.0.113.6"); rr.Code != http.StatusOK {
		t.Fatalf("second address behind proxy = %d %s", rr.Code, rr.Body)
	}
	if rr := post("malformed"); rr.Code != http.StatusBadRequest {
		t.Fatalf("malformed forwarding = %d %s", rr.Code, rr.Body)
	}
	c.remoteAddr = caller + ":2222"
	t.Setenv("FLIP_NOW", "1700000005.5")
	limited("203.0.113.7", "1")
	t.Setenv("FLIP_NOW", "1700000006")
	if rr := post(""); rr.Code != http.StatusOK {
		t.Fatalf("after refill = %d %s", rr.Code, rr.Body)
	}
	var rows int
	if err := openJournalFile(t, s.journalPath).QueryRow("SELECT count(*) FROM billing_contexts").Scan(&rows); err != nil || rows != 12 {
		t.Fatalf("stored %d choices, want only the 12 admitted: %v", rows, err)
	}
}

func TestBillingContextStorageLimitAppliesToPublicAndPluginWrites(t *testing.T) {
	t.Setenv("FLIP_NOW", "1700000000")
	s, _ := newBillingContextServer(t)
	owner := verifiedRenewalClient(t, s)
	token := issuePluginBearer(t, s, owner, "")
	client := newAuthClient(t, s)
	post := func() *httptest.ResponseRecorder {
		return client.postJSONCSRF("/api/billing/contexts", []byte(`{"characters":1,"interval":"monthly"}`))
	}
	plugin := func() *httptest.ResponseRecorder {
		return postBillingContext(s, token, bearerChar(token, "/billing-contexts"))
	}
	db := openJournalFile(t, s.journalPath)
	if _, err := db.Exec(`WITH RECURSIVE seq(i) AS (
		VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i < 9999
	) INSERT INTO billing_contexts(handle_digest,characters,interval,expires_at_ms)
		SELECT CAST(printf('%032d',i) AS BLOB),1,'monthly',? FROM seq`, nowMS()+1500); err != nil {
		t.Fatal(err)
	}
	if rr := post(); rr.Code != http.StatusOK {
		t.Fatalf("public choice in the last slot = %d %s", rr.Code, rr.Body)
	}
	for _, create := range []func() *httptest.ResponseRecorder{plugin, post} {
		if rr := create(); rr.Code != http.StatusTooManyRequests || rr.Header().Get("Retry-After") != "2" {
			t.Fatalf("full journal = %d %v %s", rr.Code, rr.Header(), rr.Body)
		}
	}
	t.Setenv("FLIP_NOW", "1700000001.5")
	if rr := plugin(); rr.Code != http.StatusOK {
		t.Fatalf("plugin request after expiry = %d %s", rr.Code, rr.Body)
	}
	var rows int
	if err := db.QueryRow("SELECT count(*) FROM billing_contexts").Scan(&rows); err != nil || rows != 9937 {
		t.Fatalf("after one Plugin cleanup batch and insert: %d choices, %v", rows, err)
	}
}

func TestBillingContextSurvivesCleanupAndSignInUntilOriginalExpiry(t *testing.T) {
	s, fake := newBillingContextServer(t)
	at := func(seconds int64) {
		t.Setenv("FLIP_NOW", strconv.FormatInt(seconds, 10))
		fake.SetNow(time.Unix(seconds, 0))
	}
	const start = 1_700_000_000
	visitor := newAuthClient(t, s)
	choose := func(target string) string {
		t.Helper()
		rr := visitor.postJSONCSRF("/api/billing/contexts", []byte(`{"characters":3,"interval":"annual","target_character_id":"`+target+`"}`))
		if rr.Code != http.StatusOK {
			t.Fatalf("anonymous choice = %d %s", rr.Code, rr.Body)
		}
		return decode[purchaseContextResponse](t, rr.Body.Bytes()).Context
	}
	at(start)
	stale := choose("")
	at(start + 1)
	target := characterOf(testOwnerID)
	live := choose(target)
	other := auth.UserID("another-buyer")
	seedCharacter(t, s.journalPath, other)
	foreign := choose(characterOf(other))

	at(start + 1800)
	client := verifiedRenewalClient(t, s)
	read := func(handle string) *httptest.ResponseRecorder {
		return client.do(http.MethodGet, "/api/billing/contexts/"+handle, nil, nil)
	}
	checkout := func(handle string) *httptest.ResponseRecorder {
		return client.postJSONCSRF("/api/billing/checkout", []byte(`{"context":"`+handle+`","mutation_key":"buy-three"}`))
	}
	if rr := checkout(stale); rr.Code != http.StatusNotFound {
		t.Fatalf("expired Checkout before cleanup = %d %s", rr.Code, rr.Body)
	}
	choose("") // Collect the expired choice while the other two remain valid.
	if rr := read(stale); rr.Code != http.StatusNotFound {
		t.Fatalf("expired choice after cleanup = %d %s", rr.Code, rr.Body)
	}
	if rr := read(live); rr.Code != http.StatusOK {
		t.Fatalf("read live selection = %d %s", rr.Code, rr.Body)
	} else if got := decode[purchaseContextResponse](t, rr.Body.Bytes()); got.Characters != 3 || got.Interval != "annual" || got.TargetCharacterID != target {
		t.Fatalf("selection changed: %+v", got)
	}
	if read(foreign).Code != http.StatusNotFound || checkout(foreign).Code != http.StatusNotFound {
		t.Fatal("a context selected another Account's Character")
	}
	if rr := client.postJSONCSRF("/api/billing/checkout", []byte(`{"context":"`+live+`","characters":7,"mutation_key":"override-plan"}`)); rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("overridden plan = %d %s", rr.Code, rr.Body)
	}
	fake.FailNext("GET /v1/prices/{id}", 1)
	if rr := checkout(live); rr.Code != http.StatusServiceUnavailable || len(fake.Snapshot().Sessions) != 0 {
		t.Fatalf("unverified price reached Checkout: %d %s", rr.Code, rr.Body)
	}
	first := checkout(live)
	if first.Code != http.StatusOK {
		t.Fatalf("Checkout with live selection = %d %s", first.Code, first.Body)
	}
	firstResponse := decode[checkoutResponse](t, first.Body.Bytes())
	sessions := fake.Snapshot().Sessions
	if len(sessions) != 1 || sessions[0].PriceID != "price_test_annual" || sessions[0].Quantity != 2 || billingOf(t, client).Plan != "free" {
		t.Fatalf("expected only the selected Checkout with no grant before payment: %+v", sessions)
	}
	at(start + 1801)
	if read(live).Code != http.StatusNotFound {
		t.Fatal("expired context remained readable")
	}
	replay := checkout(live)
	if replay.Code != http.StatusOK || decode[checkoutResponse](t, replay.Body.Bytes()) != firstResponse {
		t.Fatalf("active replay after context expiry = %d %s", replay.Code, replay.Body)
	}
	if rr := checkout(stale); rr.Code != http.StatusConflict || decode[errorBody](t, rr.Body.Bytes()).Code != "mutation_conflict" {
		t.Fatalf("changed context replay = %d %s", rr.Code, rr.Body)
	}
	if err := fake.Pay(sessions[0].ID, stripefake.Paid); err != nil {
		t.Fatal(err)
	}
	s.reconcileAllBilling(t.Context())
	terminal := checkout(live)
	if terminal.Code != http.StatusOK {
		t.Fatalf("terminal replay = %d %s", terminal.Code, terminal.Body)
	}
	outcome := decode[checkoutResponse](t, terminal.Body.Bytes())
	if outcome.Next != "status" || outcome.PurchaseID != firstResponse.PurchaseID {
		t.Fatalf("terminal replay = %+v", outcome)
	}
	if got := billingOf(t, client); got.Plan != "paid" || got.Capacity != 3 {
		t.Fatalf("confirmed payment after context expiry: %+v", got)
	}
}
