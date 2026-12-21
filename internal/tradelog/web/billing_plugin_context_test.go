package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/access"
	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/billing"
	"github.com/zachjustice/quality-flipping-algorithm/internal/billing/stripefake"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal/journaltest"
)

func newBillingContextServer(t *testing.T) (*Server, *stripefake.Fake) {
	t.Helper()
	fake := stripefake.New(stripefake.Options{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip"})
	provider := httptest.NewServer(fake.Handler())
	t.Cleanup(provider.Close)
	fake.SetPublicURL(provider.URL)
	s := mustNewServer(t, Config{JournalPath: journaltest.Fresh(t, createFreshJournal), Billing: billing.NewClient(billing.Config{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip", ProductID: "prod_test_flip", Prices: billing.Prices{Monthly: "price_test_monthly", Annual: "price_test_annual"}}, provider.URL)})
	s.security = SecurityConfig{Origin: "https://example.com", scheme: "https", host: "example.com"}
	return s, fake
}

func postBillingContext(s *Server, token, path string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, pluginRequest(http.MethodPost, path, nil, token))
	return rr
}

// The context a Plugin opens names the Character it asked for, and only a
// Browser signed in to that Character's Account can read it back.
func TestPluginBillingContextOpensBillingForItsOwnCharacter(t *testing.T) {
	s, _ := newBillingContextServer(t)
	client := verifiedRenewalClient(t, s)
	alt := seedAlternateCharacter(t, s.journalPath, testOwnerID)
	token := issuePluginBearer(t, s, client, "")

	read := func(c *authClient, path string) (*httptest.ResponseRecorder, purchaseContextResponse) {
		t.Helper()
		handle, ok := strings.CutPrefix(path, billingContextWebsitePath)
		if !ok {
			t.Fatalf("website_path = %q, want the billing page's purchase context", path)
		}
		unescaped, err := url.QueryUnescape(handle)
		if err != nil {
			t.Fatal(err)
		}
		rr := c.do(http.MethodGet, "/api/billing/contexts/"+unescaped, nil, nil)
		if rr.Code != http.StatusOK {
			return rr, purchaseContextResponse{}
		}
		return rr, decode[purchaseContextResponse](t, rr.Body.Bytes())
	}
	for _, tc := range []struct {
		character  string
		characters int
	}{{alt, 3}, {characterOf(testOwnerID), 1}} {
		rr := postBillingContext(s, token, "/api/characters/"+tc.character+"/billing-contexts")
		if rr.Code != http.StatusOK || rr.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("billing context for %s = %d: %s", tc.character, rr.Code, rr.Body.String())
		}
		opened := decode[billingContextResponse](t, rr.Body.Bytes())
		if opened.CharacterID != tc.character {
			t.Errorf("billing context names %q, want %q", opened.CharacterID, tc.character)
		}
		path := opened.WebsitePath
		if _, got := read(client, path); got.TargetCharacterID != tc.character || got.Characters != tc.characters || got.Interval != "monthly" {
			t.Errorf("context for %s = %+v, want it as target with %d Characters monthly", tc.character, got, tc.characters)
		}
	}

	other := auth.UserID("88888888-8888-4888-8888-888888888888")
	seedCharacter(t, s.journalPath, other)
	foreign := postBillingContext(s, token, "/api/characters/"+characterOf(other)+"/billing-contexts")
	unknown := postBillingContext(s, token, "/api/characters/00000000-0000-4000-8000-000000000000/billing-contexts")
	if foreign.Code != http.StatusNotFound || unknown.Code != foreign.Code || unknown.Body.String() != foreign.Body.String() {
		t.Errorf("foreign = %d %s; unknown = %d %s", foreign.Code, foreign.Body.String(), unknown.Code, unknown.Body.String())
	}
	if rr := postBillingContext(s, token, "/api/characters/"+alt+"/billing-contexts?characters=7"); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("query = %d, want 422", rr.Code)
	}
	if rr := client.postCSRF("/api/characters/"+alt+"/billing-contexts", nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("Browser session = %d, want 401", rr.Code)
	}

	opened := decode[billingContextResponse](t, postBillingContext(s, token, "/api/characters/"+alt+"/billing-contexts").Body.Bytes()).WebsitePath
	if _, err := openJournalFile(t, s.journalPath).Exec(`UPDATE users SET email_verified_at_ms=1 WHERE user_id=?`, string(other)); err != nil {
		t.Fatal(err)
	}
	if rr, _ := read(loginOwner(t, s, other), opened); rr.Code != http.StatusNotFound {
		t.Errorf("another Account reading the context = %d %s, want 404", rr.Code, rr.Body.String())
	}
}

func loginOwner(t *testing.T, s *Server, owner auth.UserID) *authClient {
	t.Helper()
	hash, err := auth.HashPassword([]byte(authTestPassword))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := openJournalFile(t, s.journalPath).Exec(`INSERT OR IGNORE INTO password_credentials(user_id,password_hash,changed_at_ms) VALUES(?,?,1)`, string(owner), string(hash)); err != nil {
		t.Fatal(err)
	}
	return loginAs(t, s, string(owner)+"@example.com")
}

func TestSuggestedPlanHoldsTheFreeCharacterOrAddsOnePack(t *testing.T) {
	free := journal.CharacterList{Slots: []journal.CharacterSlot{{Kind: journal.SlotFree, CharacterID: "main"}}}
	for _, tc := range []struct {
		name      string
		listed    journal.CharacterList
		account   journal.BillingAccount
		character string
		want      billing.Plan
	}{
		{"the free Character itself", free, journal.BillingAccount{}, "main", billing.Plan{Characters: 1, Interval: billing.Monthly}},
		{"beside the free Character", free, journal.BillingAccount{}, "alt", billing.Plan{Characters: 3, Interval: billing.Monthly}},
		{"no free slot yet", journal.CharacterList{}, journal.BillingAccount{}, "alt", billing.Plan{Characters: 1, Interval: billing.Monthly}},
		{"one more pack", journal.CharacterList{}, journal.BillingAccount{Capacity: 3, Interval: billing.Annual}, "alt", billing.Plan{Characters: 5, Interval: billing.Annual}},
		{"largest plan", journal.CharacterList{}, journal.BillingAccount{Capacity: 7, Interval: billing.Monthly}, "alt", billing.Plan{Characters: 7, Interval: billing.Monthly}},
	} {
		if got := suggestedPlan(tc.listed, tc.account, tc.character); got != tc.want {
			t.Errorf("%s: suggestedPlan = %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// Every Character carries the Account's latest payment outcome, so an
// otherwise active one shows the notice too, and a newer outcome replaces it.
func TestCharacterAccessCarriesTheLatestPaymentOutcome(t *testing.T) {
	s, _ := newBillingContextServer(t)
	alt := seedAlternateCharacter(t, s.journalPath, testOwnerID)
	db := openJournalFile(t, s.journalPath)
	notices := func() map[string]string {
		t.Helper()
		listed, err := ownerOf(t, s.journalPath).Characters().List(t.Context(), nowMS())
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, c := range listed.Characters {
			kind := ""
			if n := mustSucceed[access.Contract](t)(decisionForCharacter(c)).BillingNotice; n != nil {
				kind = n.Kind
			}
			out[c.CharacterID] = kind
			if c.SlotCapacity != 1 {
				t.Errorf("%s SlotCapacity = %d, want the free slot", c.CharacterID, c.SlotCapacity)
			}
		}
		return out
	}
	want := func(step, kind string) {
		t.Helper()
		got := notices()
		if got[characterOf(testOwnerID)] != kind || got[alt] != kind {
			t.Errorf("%s: notices = %v, want %q on both Characters", step, got, kind)
		}
	}
	purchase := func(id, status string, at int64) {
		t.Helper()
		if _, err := db.Exec(`INSERT INTO billing_purchases(purchase_id,user_id,mutation_key,characters,interval,status,created_at_ms) VALUES(?,?,?,3,'monthly',?,?)`, id, string(testOwnerID), id, status, at); err != nil {
			t.Fatal(err)
		}
	}
	want("no billing", "")
	purchase("p1", "pending", 10)
	want("pending purchase", "payment_pending")
	if _, err := db.Exec(`UPDATE billing_purchases SET status='failed' WHERE purchase_id='p1'`); err != nil {
		t.Fatal(err)
	}
	want("failed purchase", "payment_failed")
	purchase("p2", "abandoned", 20)
	want("abandoned retry", "payment_failed")
	purchase("p3", "completed", 30)
	want("completed purchase", "")
	if _, err := db.Exec(`INSERT INTO billing_increases(increase_id,user_id,mutation_key,characters,subscription_id,status,created_at_ms) VALUES('i1',?,'i1',5,'sub','pending',40)`, string(testOwnerID)); err != nil {
		t.Fatal(err)
	}
	want("pending increase", "payment_pending")
	if _, err := db.Exec(`INSERT INTO billing_accounts(user_id,grace_deadline_ms) VALUES(?,?)`, string(testOwnerID), nowMS()+access.RenewalGraceMs); err != nil {
		t.Fatal(err)
	}
	want("unpaid renewal", "renewal_grace")
}
