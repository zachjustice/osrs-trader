package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/ratelimit"
	"golang.org/x/time/rate"
)

// BenchmarkPluginRequests times each Plugin request through the whole
// handler, for a Character whose Account links benchCharacters Characters and
// whose Portfolio carries the Offer history of benchHistoryRuns production
// load runs. Production reuses its Test
// Accounts, so their history grows with every run, and so does any cost
// that reads it. Compare a branch with main through benchstat; e2e/README.md
// covers the production-shaped soak that judges a budget.
//
//	go test -run '^$' -bench PluginRequests -count 6 ./internal/tradelog/web
func BenchmarkPluginRequests(b *testing.B) {
	f := newRecFixture(b)
	f.tick(b)
	f.unlimit()
	f.linkCharacters(b, recOwnerA, benchCharacters)
	token := issuePluginBearer(b, f.s, f.a, "")
	f.ageHistory(b, token, benchHistoryRuns)

	body := `{"active_offers":[],"gold":100000000,"slots":8}`
	get := func(path string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			rr := httptest.NewRecorder()
			f.s.SecureHandler().ServeHTTP(rr, pluginRequest(http.MethodGet, bearerChar(token, path), nil, token))
			return rr
		}
	}
	for _, c := range []struct {
		name string
		send func() *httptest.ResponseRecorder
	}{
		{"recommendations", func() *httptest.ResponseRecorder { return postRecsAsPlugin(f.s, token, body) }},
		{"quote", func() *httptest.ResponseRecorder { return getQuoteAsPlugin(f.s, token, recFree, adviceQuery) }},
		{"last-buy", get(fmt.Sprintf("/last-buy/%d", recFree))},
		{"slots", get("/slots")},
	} {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if rr := c.send(); rr.Code != http.StatusOK {
					b.Fatalf("%s = %d: %s", c.name, rr.Code, rr.Body)
				}
			}
		})
	}
}

// TestBenchHistoryHoldsOneOfferPerSlot: the benchmark's history places its
// buys as a player does, so /slots finds at most one Offer in each slot, and
// every buy stays in history.
func TestBenchHistoryHoldsOneOfferPerSlot(t *testing.T) {
	f := newRecFixture(t)
	f.unlimit()
	token := issuePluginBearer(t, f.s, f.a, "")
	f.ageHistory(t, token, 3)

	rr := httptest.NewRecorder()
	f.s.SecureHandler().ServeHTTP(rr, pluginRequest(http.MethodGet, bearerChar(token, "/slots"), nil, token))
	if rr.Code != http.StatusOK {
		t.Fatalf("slots = %d: %s", rr.Code, rr.Body)
	}
	var got slotsResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	for _, s := range got.Slots {
		if len(s.Offers) > 1 {
			t.Errorf("slot %d holds %d Offers", s.Slot, len(s.Offers))
		}
	}
	owner, err := openJournal(t, f.s.journalPath).ForUser(recOwnerA)
	if err != nil {
		t.Fatal(err)
	}
	offers, err := mustTestPortfolio(t, owner).Offers().AllOffers()
	if err != nil {
		t.Fatal(err)
	}
	if len(offers) != 3*22 {
		t.Errorf("history holds %d Offers, want %d", len(offers), 3*22)
	}
}

// benchHistoryRuns is how many earlier load runs' history the benchmark's
// Character carries, the same as the perf host's -age (e2e/README.md).
const benchHistoryRuns = 10

// benchCharacters is how many Characters the benchmark's Account links, so
// any cost that reads every Character of the Account shows.
const benchCharacters = 4

// benchHistoryItem is outside the fixture's Market Snapshot, so the history
// costs its reads without changing the advice.
const benchHistoryItem = 555

// unlimit lifts the per-Account and per-device limits a benchmark's request
// loop would otherwise run into.
func (f *recFixture) unlimit() {
	lift := func(c ratelimit.Config) *ratelimit.Registry {
		c.Rate, c.Burst = rate.Inf, 1<<30
		return ratelimit.NewRegistry(c)
	}
	l := f.s.limits
	l.recommend, l.quotes, l.decisions = lift(recommendationLimiterConfig), lift(quoteLimiterConfig), lift(decisionLimiterConfig)
	l.uploadDevice, l.uploadAccount = lift(uploadDeviceLimiterConfig), lift(uploadAccountLimiterConfig)
}

// linkCharacters links inactive Characters to owner's Account until it has n.
func (f *recFixture) linkCharacters(tb testing.TB, owner auth.UserID, n int) {
	tb.Helper()
	db := openJournalFile(tb, f.s.journalPath)
	for i := 1; i < n; i++ {
		if _, err := db.Exec(`INSERT INTO characters
			(character_id, user_id, account_hash, display_name, membership, linked_at_ms)
			VALUES (?, ?, ?, 'Alt', 'unknown', ?)`, uuid.NewString(), string(owner), 100+i, 1+i); err != nil {
			tb.Fatal(err)
		}
	}
}

// ageHistory uploads, through the Plugin's evidence route, the history runs
// earlier load runs leave on a reused Test Account (e2e/tools/load's -age):
// per run, a day apart, 22 buys placed by slot changes, a posted Observation
// each and a fill on every other one. Each buy departs its slot's previous
// Offer, as a player collects or cancels it first.
func (f *recFixture) ageHistory(tb testing.TB, token string, runs int) {
	tb.Helper()
	var slots [8]string
	for r := range runs {
		start := time.Now().Add(-time.Duration(runs-r) * 24 * time.Hour).UnixMilli()
		var offers, observations []map[string]any
		for n := range 22 {
			id := uuid.NewString()
			at := start + int64(n)*150_000
			offers = append(offers, map[string]any{
				"uuid": id, "origin": "posted", "item_id": benchHistoryItem, "item_name": "Water rune", "is_buy": true, "price": 10,
				"qty_filled": 0, "qty_total": 100, "slot": n % 8, "state": "BUYING", "posted_at_ms": at, "completed_at_ms": nil,
			})
			if prev := slots[n%8]; prev != "" {
				observations = append(observations, map[string]any{"event_id": uuid.NewString(), "offer_uuid": prev, "offer_seq": 2,
					"observed_at_ms": at, "state": "BUYING", "kind": "departed"})
			}
			slots[n%8] = id
			observations = append(observations, map[string]any{"event_id": uuid.NewString(), "offer_uuid": id, "offer_seq": 0,
				"observed_at_ms": at, "qty_filled": 0, "state": "BUYING", "kind": "posted"})
			if n%2 == 0 {
				observations = append(observations, map[string]any{"event_id": uuid.NewString(), "offer_uuid": id, "offer_seq": 1,
					"observed_at_ms": at + 300_000, "qty_filled": n, "state": "BUYING", "kind": "fill_change"})
			}
		}
		batch, err := json.Marshal(map[string]any{"batch_id": uuid.NewString(), "sent_at_ms": time.Now().UnixMilli(),
			"offers": offers, "observations": observations})
		if err != nil {
			tb.Fatal(err)
		}
		rr := httptest.NewRecorder()
		f.s.SecureHandler().ServeHTTP(rr, pluginRequest(http.MethodPost, bearerChar(token, "/offer-observations"), batch, token))
		if rr.Code != http.StatusOK {
			tb.Fatalf("history run %d = %d: %s", r, rr.Code, rr.Body)
		}
	}
}
