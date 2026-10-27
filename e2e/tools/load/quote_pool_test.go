package main

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeAdviceHost answers Recommendations with the Snapshot's generation and
// Quotes with that generation for held items, a later scoring time for the
// rest, and 404 for an item the market does not list. A new Snapshot is
// published once bumpAfter requests have been answered. quoted counts the
// Quotes each item received.
func fakeAdviceHost(t *testing.T, held map[int]bool, bumpAfter int64) (srv *httptest.Server, quoted func() map[int]int) {
	t.Helper()
	var requests atomic.Int64
	var mu sync.Mutex
	quotes := map[int]int{}
	generation := func() int64 {
		if bumpAfter > 0 && requests.Load() > bumpAfter {
			return 2_000
		}
		return 1_000
	}
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch {
		case strings.HasSuffix(r.URL.Path, "/recommendations"):
			fmt.Fprintf(w, `{"score_generated_at_ms":%d}`, generation())
		case strings.Contains(r.URL.Path, "/quote/"):
			item, _ := strconv.Atoi(r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
			mu.Lock()
			quotes[item]++
			mu.Unlock()
			switch {
			case item == 404:
				w.WriteHeader(http.StatusNotFound)
			case held[item]:
				fmt.Fprintf(w, `{"score_generated_at_ms":%d}`, generation())
			default:
				fmt.Fprintf(w, `{"score_generated_at_ms":%d}`, generation()+int64(item))
			}
		default:
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() map[int]int {
		mu.Lock()
		defer mu.Unlock()
		return maps.Clone(quotes)
	}
}

func signedInAccounts(t *testing.T, base string, n int) []*account {
	t.Helper()
	out := make([]*account, n)
	for i := range out {
		a, err := newAccount(i, nil, base, nil, "test")
		if err != nil {
			t.Fatal(err)
		}
		a.character = "c"
		a.devices[0] = &device{access: "token", expiresAt: time.Now().Add(time.Hour)}
		out[i] = a
	}
	return out
}

func TestClassifyQuoteItemsKeepsWhatTheSnapshotDoesNotHold(t *testing.T) {
	srv, _ := fakeAdviceHost(t, map[int]bool{1: true, 3: true}, 0)
	pool, onDemand, err := classifyQuoteItems(signedInAccounts(t, srv.URL, 2), []int{1, 2, 3, 404, 5}, 40)
	if err != nil {
		t.Fatal(err)
	}
	if !onDemand || !slices.Equal(pool, []int{2, 5}) {
		t.Errorf("pool = %v on demand %v, want [2 5] on demand", pool, onDemand)
	}
}

func TestClassifyQuoteItemsFallsBackToTheSnapshot(t *testing.T) {
	srv, _ := fakeAdviceHost(t, map[int]bool{1: true, 3: true}, 0)
	pool, onDemand, err := classifyQuoteItems(signedInAccounts(t, srv.URL, 1), []int{1, 3}, 40)
	if err != nil {
		t.Fatal(err)
	}
	if onDemand || !slices.Equal(pool, []int{1, 3}) {
		t.Errorf("pool = %v on demand %v, want the Snapshot's [1 3]", pool, onDemand)
	}
}

// TestClassifyQuoteItemsStopsAtTheLimit: every on-demand Quote past the
// limit would be a real Wiki fetch the run never uses.
func TestClassifyQuoteItemsStopsAtTheLimit(t *testing.T) {
	srv, _ := fakeAdviceHost(t, map[int]bool{1: true}, 0)
	pool, _, err := classifyQuoteItems(signedInAccounts(t, srv.URL, 1), []int{1, 2, 3, 4}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(pool, []int{2, 3}) {
		t.Errorf("pool = %v, want the first two on-demand items", pool)
	}
}

// TestClassifyQuoteItemsHoldsAnItemQuotedAfterATick: a held item quoted
// after a new Snapshot carries the newer generation, read after the pass, and
// no item is quoted twice, since each on-demand Quote is a real Wiki fetch.
func TestClassifyQuoteItemsHoldsAnItemQuotedAfterATick(t *testing.T) {
	// The tick lands after the first Recommendation and the Quote of item 1.
	srv, quoted := fakeAdviceHost(t, map[int]bool{1: true, 3: true}, 2)
	pool, onDemand, err := classifyQuoteItems(signedInAccounts(t, srv.URL, 1), []int{1, 2, 3}, 40)
	if err != nil {
		t.Fatal(err)
	}
	if !onDemand || !slices.Equal(pool, []int{2}) {
		t.Errorf("pool = %v on demand %v, want [2]", pool, onDemand)
	}
	if got, want := quoted(), map[int]int{1: 1, 2: 1, 3: 1}; !maps.Equal(got, want) {
		t.Errorf("Quotes per item = %v, want each candidate once", got)
	}
}
