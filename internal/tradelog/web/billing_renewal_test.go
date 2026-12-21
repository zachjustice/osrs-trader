package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/billing"
	"github.com/zachjustice/quality-flipping-algorithm/internal/billing/stripefake"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal/journaltest"
)

func verifiedRenewalClient(t *testing.T, s *Server) *authClient {
	t.Helper()
	s.security = SecurityConfig{Origin: "https://example.com", scheme: "https", host: "example.com"}
	db := openJournalFile(t, s.journalPath)
	hash, err := auth.HashPassword([]byte(authTestPassword))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE users SET email_verified_at_ms=1 WHERE user_id=?`, testOwnerID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO password_credentials(user_id,password_hash,changed_at_ms) VALUES(?,?,1)`, testOwnerID, string(hash)); err != nil {
		t.Fatal(err)
	}
	return loginAs(t, s, string(testOwnerID)+"@example.com")
}

func TestRenewalWithoutPurchaseReturnsNoPaidPeriod(t *testing.T) {
	s := mustNewServer(t, Config{JournalPath: journaltest.Fresh(t, createFreshJournal), Billing: billing.NewClient(billing.Config{SecretKey: "sk_test_flip"}, "http://127.0.0.1")})
	client := verifiedRenewalClient(t, s)
	got := client.do(http.MethodPost, "/api/billing/renewal", []byte(`{"renew":false,"revision":0,"mutation_key":"no-purchase"}`), map[string]string{"Content-Type": "application/json", "X-CSRF-Token": client.csrfToken()})
	if got.Code != http.StatusConflict || !strings.Contains(got.Body.String(), `"no_paid_period"`) {
		t.Fatalf("renewal without purchase: %d %s", got.Code, got.Body.String())
	}
}

func TestRenewalRoutesRejectDisabledBillingForPaidAccount(t *testing.T) {
	s := mustNewServer(t, Config{JournalPath: journaltest.Fresh(t, createFreshJournal)})
	client := verifiedRenewalClient(t, s)
	if _, err := openJournalFile(t, s.journalPath).Exec(`INSERT INTO billing_accounts(user_id,subscription_id,interval,capacity,period_end_ms) VALUES(?,?,?,?,?)`, testOwnerID, "sub_paid", "monthly", 3, nowMS()+86400000); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, body string }{
		{"/api/billing/renewal/preview", `{"renew":false}`},
		{"/api/billing/renewal", `{"renew":false,"revision":0,"mutation_key":"disabled-billing"}`},
	} {
		got := client.do(http.MethodPost, tc.path, []byte(tc.body), map[string]string{"Content-Type": "application/json", "X-CSRF-Token": client.csrfToken()})
		if got.Code != http.StatusServiceUnavailable || !strings.Contains(got.Body.String(), "billing is unavailable") {
			t.Fatalf("%s disabled billing: %d %s", tc.path, got.Code, got.Body.String())
		}
	}
}

func TestIntervalChoiceKeepsCapacityUntilPaidBoundary(t *testing.T) {
	for _, pair := range []struct {
		from, to string
		amount   int64
		target   int
	}{{"monthly", "annual", 2000, 3}, {"annual", "monthly", 100, 1}} {
		t.Run(pair.from+"_to_"+pair.to, func(t *testing.T) {
			fake := stripefake.New(stripefake.Options{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip"})
			provider := httptest.NewServer(fake.Handler())
			defer provider.Close()
			fake.SetPublicURL(provider.URL)
			s := mustNewServer(t, Config{JournalPath: journaltest.Fresh(t, createFreshJournal), Billing: billing.NewClient(billing.Config{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip", ProductID: "prod_test_flip", Prices: billing.Prices{Monthly: "price_test_monthly", Annual: "price_test_annual"}}, provider.URL)})
			client := verifiedRenewalClient(t, s)
			alt := seedAlternateCharacter(t, s.journalPath, testOwnerID)
			post := func(path, body string) *httptest.ResponseRecorder {
				return client.do(http.MethodPost, path, []byte(body), map[string]string{"Content-Type": "application/json", "X-CSRF-Token": client.csrfToken()})
			}
			checkout := post("/api/billing/checkout", fmt.Sprintf(`{"characters":3,"interval":%q,"mutation_key":"purchase-interval","target_character_id":%q}`, pair.from, alt))
			if checkout.Code != http.StatusOK {
				t.Fatalf("checkout: %d %s", checkout.Code, checkout.Body.String())
			}
			if err := fake.Pay(fake.Snapshot().Sessions[0].ID, stripefake.Paid); err != nil {
				t.Fatal(err)
			}
			s.reconcileAllBilling(t.Context())
			if pair.target == 1 {
				db := openJournalFile(t, s.journalPath)
				if _, err := db.Exec(`INSERT INTO billing_futures(user_id,subscription_id,quantity,interval,renew,effective_at_ms) SELECT user_id,subscription_id,1,interval,1,period_end_ms FROM billing_accounts WHERE user_id=?`, testOwnerID); err != nil {
					t.Fatal(err)
				}
			}
			preview := post("/api/billing/renewal/preview", fmt.Sprintf(`{"interval":%q}`, pair.to))
			var quote renewalPreview
			if preview.Code != http.StatusOK || json.Unmarshal(preview.Body.Bytes(), &quote) != nil || quote.FutureAmountCents != pair.amount || quote.FutureCapacity != pair.target || quote.EffectiveAtMs <= nowMS() {
				t.Fatalf("preview: %d %s", preview.Code, preview.Body.String())
			}
			set := post("/api/billing/renewal", fmt.Sprintf(`{"interval":%q,"revision":%d,"mutation_key":"change-interval"}`, pair.to, quote.Revision))
			if set.Code != http.StatusOK {
				t.Fatalf("schedule: %d %s", set.Code, set.Body.String())
			}
			if got := billingOfRaw(t, s); got.Capacity != 3 || string(got.Interval) != pair.from || got.Future == nil || string(got.Future.Interval) != pair.to {
				t.Fatalf("before boundary: %+v", got)
			}
			if retry := post("/api/billing/renewal", fmt.Sprintf(`{"interval":%q,"revision":%d,"mutation_key":"change-interval"}`, pair.to, quote.Revision)); retry.Code != http.StatusOK {
				t.Fatalf("retry: %d %s", retry.Code, retry.Body.String())
			}
			if stale := post("/api/billing/renewal", fmt.Sprintf(`{"interval":%q,"revision":%d,"mutation_key":"stale-interval"}`, pair.from, quote.Revision)); stale.Code != http.StatusConflict {
				t.Fatalf("stale edit: %d %s", stale.Code, stale.Body.String())
			}
			if revised := post("/api/billing/renewal", fmt.Sprintf(`{"interval":%q,"revision":%d,"mutation_key":"revise-interval"}`, pair.from, quote.Revision+1)); revised.Code != http.StatusOK {
				t.Fatalf("revise: %d %s", revised.Code, revised.Body.String())
			}
			if restored := post("/api/billing/renewal", fmt.Sprintf(`{"interval":%q,"revision":%d,"mutation_key":"restore-interval"}`, pair.to, quote.Revision+2)); restored.Code != http.StatusOK {
				t.Fatalf("restore: %d %s", restored.Code, restored.Body.String())
			}
			sub := fake.Snapshot().Subscriptions[0].ID
			future, err := s.billing.FutureState(t.Context(), sub)
			if err != nil || string(future.Interval) != pair.to || future.Quantity != int64((pair.target+1)/2) {
				t.Fatalf("provider schedule: %+v %v", future, err)
			}
			for i, renew := range []bool{false, true} {
				if r := post("/api/billing/renewal", fmt.Sprintf(`{"renew":%t,"revision":%d,"mutation_key":"renew-%t-key"}`, renew, quote.Revision+3+int64(i), renew)); r.Code != http.StatusOK {
					t.Fatalf("renew=%t: %d %s", renew, r.Code, r.Body.String())
				}
				future, err := s.billing.FutureState(t.Context(), sub)
				if got := billingOfRaw(t, s); err != nil || future.Renew != renew || got.Future == nil || string(got.Future.Interval) != pair.to || got.Future.Capacity != pair.target {
					t.Fatalf("renew=%t: provider %+v %v; account %+v", renew, future, err, got.Future)
				}
			}
			if renewed, err := s.billing.FutureState(t.Context(), sub); err != nil || string(renewed.Interval) != pair.to {
				t.Fatalf("resumed schedule: %+v %v", renewed, err)
			}
			if pair.from == "monthly" {
				increasePreview := post("/api/billing/increases/preview", `{"characters":5}`)
				var increaseQuote struct {
					ProrationDate int64 `json:"proration_date"`
				}
				if increasePreview.Code != http.StatusOK || json.Unmarshal(increasePreview.Body.Bytes(), &increaseQuote) != nil {
					t.Fatalf("increase preview: %d %s", increasePreview.Code, increasePreview.Body.String())
				}
				increase := post("/api/billing/increases", fmt.Sprintf(`{"characters":5,"proration_date":%d,"mutation_key":"pending-at-transition"}`, increaseQuote.ProrationDate))
				if increase.Code != http.StatusOK {
					t.Fatalf("pending increase: %d %s", increase.Code, increase.Body.String())
				}
				if got := billingOfRaw(t, s); got.Capacity != 3 || got.Future == nil || got.Future.Interval != billing.Annual {
					t.Fatalf("pending increase changed future: %+v", got)
				}
			}
			t.Setenv("FLIP_NOW", fmt.Sprintf("%.3f", float64(quote.EffectiveAtMs)/1000))
			fake.SetNow(time.UnixMilli(quote.EffectiveAtMs))
			s.reconcileAllBilling(t.Context())
			if got := billingOfRaw(t, s); got.Capacity != pair.target || got.RenewalGrace != nil {
				t.Fatalf("open renewal invoice changed capacity or started grace: %+v", got)
			}
			if pair.from == "monthly" {
				increases, err := ownerOf(t, s.journalPath).Billing().Increases(t.Context())
				if err != nil || len(increases) != 1 || increases[0].Status != "failed" {
					t.Fatalf("expired pending update: %+v %v", increases, err)
				}
			}
			if err := fake.PayInvoice(sub); err != nil {
				t.Fatal(err)
			}
			s.reconcileAllBilling(t.Context())
			s.reconcileAllBilling(t.Context())
			if got := billingOfRaw(t, s); got.Capacity != pair.target || string(got.Interval) != pair.to || got.Future != nil {
				t.Fatalf("paid renewal: %+v; requests: %+v; provider: %+v", got, fake.Requests(), fake.Snapshot())
			}
		})
	}
}

func TestPaidIncreaseLeavesScheduledIntervalFutureUnchanged(t *testing.T) {
	fake := stripefake.New(stripefake.Options{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip"})
	provider := httptest.NewServer(fake.Handler())
	defer provider.Close()
	fake.SetPublicURL(provider.URL)
	s := mustNewServer(t, Config{JournalPath: journaltest.Fresh(t, createFreshJournal), Billing: billing.NewClient(billing.Config{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip", ProductID: "prod_test_flip", Prices: billing.Prices{Monthly: "price_test_monthly", Annual: "price_test_annual"}}, provider.URL)})
	client := verifiedRenewalClient(t, s)
	post := func(path, body string) *httptest.ResponseRecorder {
		return client.do(http.MethodPost, path, []byte(body), map[string]string{"Content-Type": "application/json", "X-CSRF-Token": client.csrfToken()})
	}
	if checkout := post("/api/billing/checkout", `{"characters":3,"interval":"monthly","mutation_key":"purchase-carry"}`); checkout.Code != http.StatusOK {
		t.Fatalf("checkout: %d %s", checkout.Code, checkout.Body.String())
	}
	if err := fake.Pay(fake.Snapshot().Sessions[0].ID, stripefake.Paid); err != nil {
		t.Fatal(err)
	}
	s.reconcileAllBilling(t.Context())
	var quote renewalPreview
	if preview := post("/api/billing/renewal/preview", `{"interval":"annual"}`); preview.Code != http.StatusOK || json.Unmarshal(preview.Body.Bytes(), &quote) != nil {
		t.Fatalf("preview: %d %s", preview.Code, preview.Body.String())
	}
	if set := post("/api/billing/renewal", fmt.Sprintf(`{"interval":"annual","revision":%d,"mutation_key":"carry-interval"}`, quote.Revision)); set.Code != http.StatusOK {
		t.Fatalf("schedule: %d %s", set.Code, set.Body.String())
	}
	var increaseQuote struct {
		ProrationDate int64 `json:"proration_date"`
	}
	if p := post("/api/billing/increases/preview", `{"characters":5}`); p.Code != http.StatusOK || json.Unmarshal(p.Body.Bytes(), &increaseQuote) != nil {
		t.Fatalf("increase preview: %d %s", p.Code, p.Body.String())
	}
	if inc := post("/api/billing/increases", fmt.Sprintf(`{"characters":5,"proration_date":%d,"mutation_key":"carry-increase"}`, increaseQuote.ProrationDate)); inc.Code != http.StatusOK {
		t.Fatalf("increase: %d %s", inc.Code, inc.Body.String())
	}
	sub := fake.Snapshot().Subscriptions[0].ID
	if err := fake.SettleUpgrade(sub, true); err != nil {
		t.Fatal(err)
	}
	s.reconcileAllBilling(t.Context())
	s.reconcileAllBilling(t.Context())
	if got := billingOfRaw(t, s); got.Capacity != 5 || got.Interval != "monthly" || got.Future == nil || got.Future.Interval != billing.Annual || got.Future.Capacity != 3 {
		t.Fatalf("after increase: %+v", got)
	}
	if future, err := s.billing.FutureState(t.Context(), sub); err != nil || future.Interval != billing.Annual || future.Quantity != 2 {
		t.Fatalf("provider schedule: %+v %v", future, err)
	}
	t.Setenv("FLIP_NOW", fmt.Sprintf("%.3f", float64(quote.EffectiveAtMs)/1000))
	fake.SetNow(time.UnixMilli(quote.EffectiveAtMs))
	s.reconcileAllBilling(t.Context())
	if err := fake.PayInvoice(sub); err != nil {
		t.Fatal(err)
	}
	s.reconcileAllBilling(t.Context())
	if got := billingOfRaw(t, s); got.Capacity != 3 || got.Interval != "annual" || got.AmountCents != 2000 || got.Future != nil {
		t.Fatalf("renewed: %+v", got)
	}
}

func TestDelayedCancellationResponseCannotUndoResume(t *testing.T) {
	fake := stripefake.New(stripefake.Options{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip"})
	cancelStarted := make(chan struct{})
	releaseCancel := make(chan struct{})
	var once sync.Once
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/subscriptions/sub_") {
			_ = r.ParseForm()
			if r.Form.Get("cancel_at_period_end") == "true" {
				response := httptest.NewRecorder()
				fake.Handler().ServeHTTP(response, r)
				once.Do(func() { close(cancelStarted) })
				<-releaseCancel
				for key, values := range response.Header() {
					w.Header()[key] = values
				}
				w.WriteHeader(response.Code)
				_, _ = w.Write(response.Body.Bytes())
				return
			}
		}
		fake.Handler().ServeHTTP(w, r)
	}))
	defer provider.Close()
	fake.SetPublicURL(provider.URL)
	s := mustNewServer(t, Config{JournalPath: journaltest.Fresh(t, createFreshJournal), Billing: billing.NewClient(billing.Config{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip", ProductID: "prod_test_flip", Prices: billing.Prices{Monthly: "price_test_monthly", Annual: "price_test_annual"}}, provider.URL)})
	alt := seedAlternateCharacter(t, s.journalPath, testOwnerID)
	client := verifiedRenewalClient(t, s)
	checkout := client.do(http.MethodPost, "/api/billing/checkout", []byte(fmt.Sprintf(`{"characters":3,"interval":"monthly","mutation_key":"first-purchase","target_character_id":%q}`, alt)), map[string]string{"Content-Type": "application/json", "X-CSRF-Token": client.csrfToken()})
	if checkout.Code != http.StatusOK {
		t.Fatalf("checkout: %d %s", checkout.Code, checkout.Body.String())
	}
	if err := fake.Pay(fake.Snapshot().Sessions[0].ID, stripefake.Paid); err != nil {
		t.Fatal(err)
	}
	s.reconcileAllBilling(t.Context())
	owner := ownerOf(t, s.journalPath)
	if _, err := owner.Billing().SetRenewal(t.Context(), "cancel-first", 0, false, nowMS()); err != nil {
		t.Fatal(err)
	}
	first := make(chan error, 1)
	go func() { first <- s.syncBillingFuture(context.Background(), owner) }()
	select {
	case <-cancelStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("cancellation never reached Stripe")
	}
	if _, err := owner.Billing().SetRenewal(t.Context(), "resume-second", 1, true, nowMS()); err != nil {
		close(releaseCancel)
		t.Fatal(err)
	}
	second := make(chan error, 1)
	go func() { second <- s.syncBillingFuture(context.Background(), owner) }()
	close(releaseCancel)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	s.reconcileAllBilling(t.Context())
	sub := fake.Snapshot().Subscriptions[0].ID
	renew, err := s.billing.RenewalState(t.Context(), sub)
	if err != nil || !renew {
		t.Fatalf("delayed cancellation won after resume: renew=%v err=%v", renew, err)
	}
	var keys []string
	for _, request := range fake.Requests() {
		if request.Method == http.MethodPost && request.Path == "/v1/subscriptions/"+sub && len(request.Form["cancel_at_period_end"]) != 0 {
			keys = append(keys, request.IdempotencyKey)
		}
	}
	if len(keys) != 2 || keys[0] == keys[1] {
		t.Fatalf("provider writes reused a response: %v", keys)
	}
}

func TestRenewalCanBeCanceledAndResumedWithoutLosingPaidPeriod(t *testing.T) {
	fake := stripefake.New(stripefake.Options{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip"})
	provider := httptest.NewServer(fake.Handler())
	defer provider.Close()
	fake.SetPublicURL(provider.URL)
	s := mustNewServer(t, Config{JournalPath: journaltest.Fresh(t, createFreshJournal), Billing: billing.NewClient(billing.Config{SecretKey: "sk_test_flip", WebhookSecret: "whsec_test_flip", ProductID: "prod_test_flip", Prices: billing.Prices{Monthly: "price_test_monthly", Annual: "price_test_annual"}}, provider.URL)})
	s.security = SecurityConfig{Origin: "https://example.com", scheme: "https", host: "example.com"}
	alt := seedAlternateCharacter(t, s.journalPath, testOwnerID)
	db := openJournalFile(t, s.journalPath)
	hash, err := auth.HashPassword([]byte(authTestPassword))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE users SET email_verified_at_ms=1 WHERE user_id=?`, testOwnerID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO password_credentials(user_id,password_hash,changed_at_ms) VALUES(?,?,1)`, testOwnerID, string(hash)); err != nil {
		t.Fatal(err)
	}
	client := loginAs(t, s, string(testOwnerID)+"@example.com")
	post := func(path, body string) *httptest.ResponseRecorder {
		return client.do(http.MethodPost, path, []byte(body), map[string]string{"Content-Type": "application/json", "X-CSRF-Token": client.csrfToken()})
	}
	checkout := post("/api/billing/checkout", fmt.Sprintf(`{"characters":3,"interval":"monthly","mutation_key":"first-purchase","target_character_id":%q}`, alt))
	if checkout.Code != http.StatusOK {
		t.Fatalf("checkout: %d %s", checkout.Code, checkout.Body.String())
	}
	if err := fake.Pay(fake.Snapshot().Sessions[0].ID, stripefake.Paid); err != nil {
		t.Fatal(err)
	}
	s.reconcileAllBilling(t.Context())
	preview := post("/api/billing/renewal/preview", `{"renew":false}`)
	if preview.Code != http.StatusOK {
		t.Fatalf("preview: %d %s", preview.Code, preview.Body.String())
	}
	var quote struct {
		Revision      int64 `json:"revision"`
		EffectiveAtMs int64 `json:"effective_at_ms"`
	}
	if err := json.Unmarshal(preview.Body.Bytes(), &quote); err != nil || quote.EffectiveAtMs <= 0 {
		t.Fatalf("preview: %+v %v", quote, err)
	}
	if noCSRF := client.do(http.MethodPost, "/api/billing/renewal", []byte(`{"renew":false,"revision":0,"mutation_key":"cancel-renewal"}`), map[string]string{"Content-Type": "application/json"}); noCSRF.Code != http.StatusForbidden {
		t.Fatalf("renewal without CSRF: %d %s", noCSRF.Code, noCSRF.Body.String())
	}
	set := post("/api/billing/renewal", `{"renew":false,"revision":0,"mutation_key":"cancel-renewal"}`)
	if set.Code != http.StatusOK {
		t.Fatalf("cancel: %d %s", set.Code, set.Body.String())
	}
	if got := billingOfRaw(t, s); got.Plan != "paid" || got.Capacity != 3 {
		t.Fatalf("paid period lost: %+v", got)
	}
	if retry := post("/api/billing/renewal", `{"renew":false,"revision":0,"mutation_key":"cancel-renewal"}`); retry.Code != http.StatusOK {
		t.Fatalf("retry: %d %s", retry.Code, retry.Body.String())
	}
	if changed := post("/api/billing/renewal", `{"renew":true,"revision":0,"mutation_key":"cancel-renewal"}`); changed.Code != http.StatusConflict {
		t.Fatalf("changed key: %d %s", changed.Code, changed.Body.String())
	}
	if stale := post("/api/billing/renewal", `{"renew":true,"revision":0,"mutation_key":"stale-preview"}`); stale.Code != http.StatusConflict {
		t.Fatalf("stale preview: %d %s", stale.Code, stale.Body.String())
	}
	resume := post("/api/billing/renewal", `{"renew":true,"revision":1,"mutation_key":"resume-renewal"}`)
	if resume.Code != http.StatusOK {
		t.Fatalf("resume: %d %s", resume.Code, resume.Body.String())
	}
	if retry := post("/api/billing/renewal", `{"renew":true,"revision":1,"mutation_key":"resume-renewal"}`); retry.Code != http.StatusOK {
		t.Fatalf("clear retry: %d %s", retry.Code, retry.Body.String())
	}
	if cancelAgain := post("/api/billing/renewal", `{"renew":false,"revision":2,"mutation_key":"cancel-again"}`); cancelAgain.Code != http.StatusOK {
		t.Fatalf("cancel again: %d %s", cancelAgain.Code, cancelAgain.Body.String())
	}
	increasePreview := post("/api/billing/increases/preview", `{"characters":5}`)
	var increaseQuote struct {
		ProrationDate int64 `json:"proration_date"`
	}
	if increasePreview.Code != http.StatusOK || json.Unmarshal(increasePreview.Body.Bytes(), &increaseQuote) != nil {
		t.Fatalf("increase preview: %d %s", increasePreview.Code, increasePreview.Body.String())
	}
	increase := post("/api/billing/increases", fmt.Sprintf(`{"characters":5,"proration_date":%d,"mutation_key":"capacity-with-cancel"}`, increaseQuote.ProrationDate))
	if increase.Code != http.StatusOK {
		t.Fatalf("increase: %d %s", increase.Code, increase.Body.String())
	}
	if err := fake.SettleUpgrade(fake.Snapshot().Subscriptions[0].ID, true); err != nil {
		t.Fatal(err)
	}
	s.reconcileAllBilling(t.Context())
	if got := billingOfRaw(t, s); got.Capacity != 5 || got.Future == nil || got.Future.Renew || got.Future.Capacity != 3 {
		t.Fatalf("increase lost cancel intent: %+v", got)
	}
	if stale := post("/api/billing/renewal", `{"renew":true,"revision":3,"mutation_key":"stale-after-increase"}`); stale.Code != http.StatusConflict {
		t.Fatalf("changed current capacity accepted stale preview: %d %s", stale.Code, stale.Body.String())
	}
	var assigned int
	if err := db.QueryRow(`SELECT count(*) FROM character_assignments WHERE user_id=? AND ended_at_ms IS NULL`, testOwnerID).Scan(&assigned); err != nil || assigned != 2 {
		t.Fatalf("paid assignments: %d %v", assigned, err)
	}
	before := quote.EffectiveAtMs - 1
	t.Setenv("FLIP_NOW", fmt.Sprintf("%.3f", float64(before)/1000))
	fake.SetNow(time.UnixMilli(before))
	s.reconcileAllBilling(t.Context())
	if got := billingOfRaw(t, s); got.Plan != "paid" || got.Capacity != 5 {
		t.Fatalf("paid before boundary: %+v", got)
	}
	t.Setenv("FLIP_NOW", fmt.Sprintf("%.3f", float64(quote.EffectiveAtMs)/1000))
	fake.SetNow(time.UnixMilli(quote.EffectiveAtMs))
	s.reconcileAllBilling(t.Context())
	s.reconcileAllBilling(t.Context())
	if got := billingOfRaw(t, s); got.Plan != "free" || got.Capacity != 0 {
		t.Fatalf("boundary fallback: %+v", got)
	}
	if err := db.QueryRow(`SELECT count(*) FROM character_assignments WHERE user_id=? AND ended_at_ms IS NULL`, testOwnerID).Scan(&assigned); err != nil || assigned != 1 {
		t.Fatalf("free assignments: %d %v", assigned, err)
	}
	var kind string
	if err := db.QueryRow(`SELECT s.kind FROM character_assignments a JOIN character_slots s ON s.slot_id=a.slot_id WHERE a.user_id=? AND a.ended_at_ms IS NULL`, testOwnerID).Scan(&kind); err != nil || kind != "free" {
		t.Fatalf("fallback slot: %s %v", kind, err)
	}
	var retired int
	if err := db.QueryRow(`SELECT count(*) FROM character_slots WHERE user_id=? AND kind='purchased' AND retired_at_ms IS NOT NULL`, testOwnerID).Scan(&retired); err != nil || retired != 5 {
		t.Fatalf("retired slots: %d %v", retired, err)
	}
}

// A Subscription cancelled from the Stripe Dashboard mid-period takes its
// schedule with it; reconciliation must fall back to the Free tier instead
// of trying to correct the cancelled schedule.
func TestSubscriptionCancelledOutsideFlipFallsBackToFree(t *testing.T) {
	for _, via := range []string{"sweep", "webhook"} {
		t.Run(via, func(t *testing.T) {
			f := newGraceFixture(t)
			var logs bytes.Buffer
			f.s.logger = log.New(&logs, "", 0)
			preview := f.post("/api/billing/renewal/preview", `{"interval":"annual"}`)
			var quote renewalPreview
			if preview.Code != http.StatusOK || json.Unmarshal(preview.Body.Bytes(), &quote) != nil {
				t.Fatalf("preview: %d %s", preview.Code, preview.Body.String())
			}
			if set := f.post("/api/billing/renewal", fmt.Sprintf(`{"interval":"annual","revision":%d,"mutation_key":"annual-before-cancel"}`, quote.Revision)); set.Code != http.StatusOK {
				t.Fatalf("schedule: %d %s", set.Code, set.Body.String())
			}
			if got := billingOfRaw(t, f.s); got.Future == nil || got.Future.Interval != billing.Annual {
				t.Fatalf("scheduled future: %+v", got)
			}
			if err := f.fake.Cancel(f.subscription); err != nil {
				t.Fatal(err)
			}
			if via == "sweep" {
				f.s.reconcileAllBilling(t.Context())
			} else {
				events := f.fake.Events()
				deliverEvent(t, f.s, events[len(events)-1])
			}
			if logs.Len() != 0 {
				t.Fatalf("reconciliation logged: %s", logs.String())
			}
			if got := billingOfRaw(t, f.s); got.Plan != "free" || got.Capacity != 0 {
				t.Fatalf("plan after cancellation: %+v", got)
			}
			if c := f.characters(t)[f.main]; slotKindOf(c) != "free" {
				t.Fatalf("Primary after cancellation: %+v", c)
			}
		})
	}
}
