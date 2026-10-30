package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// heldHandler blocks every request it receives until release is closed,
// reporting each arrival on entered.
type heldHandler struct {
	entered chan struct{}
	release chan struct{}
	served  atomic.Int32
}

func newHeldHandler() *heldHandler {
	return &heldHandler{entered: make(chan struct{}, 64), release: make(chan struct{})}
}

func (h *heldHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.served.Add(1)
	h.entered <- struct{}{}
	<-h.release
	w.WriteHeader(http.StatusNoContent)
}

// serveAsync runs one request through handler and delivers its recorder
// once the handler returns.
func serveAsync(handler http.Handler, r *http.Request) <-chan *httptest.ResponseRecorder {
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, r)
		done <- rr
	}()
	return done
}

func waitEntered(t *testing.T, h *heldHandler, n int) {
	t.Helper()
	for range n {
		select {
		case <-h.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("request never reached the handler")
		}
	}
}

func requireBusy(t *testing.T, rr *httptest.ResponseRecorder) {
	t.Helper()
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rr.Code)
	}
	if got := rr.Header().Get("Retry-After"); got != "5" {
		t.Fatalf("Retry-After = %q, want 5", got)
	}
	if body := rr.Body.String(); !strings.Contains(body, `"code":"server_busy"`) {
		t.Fatalf("body = %s, want code server_busy", body)
	}
}

// waitQueued waits until b holds n waiting requests.
func waitQueued(t *testing.T, b *inFlightBound, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for b.queued() != n {
		if time.Now().After(deadline) {
			t.Fatalf("queued = %d, want %d", b.queued(), n)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestInFlightBoundQueuesARequestUntilARunningOneFinishes(t *testing.T) {
	h := newHeldHandler()
	bound := newInFlightBound(2, 1, time.Minute)
	handler := bound.middleware(h)

	first := serveAsync(handler, httptest.NewRequest(http.MethodGet, "/api/x", nil))
	second := serveAsync(handler, httptest.NewRequest(http.MethodGet, "/api/x", nil))
	waitEntered(t, h, 2)
	queued := serveAsync(handler, httptest.NewRequest(http.MethodGet, "/api/x", nil))

	select {
	case <-h.entered:
		t.Fatal("a third request ran while two were running")
	case <-time.After(50 * time.Millisecond):
	}
	close(h.release)
	for _, done := range []<-chan *httptest.ResponseRecorder{first, second, queued} {
		if rr := <-done; rr.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204", rr.Code)
		}
	}
	if got := h.served.Load(); got != 3 {
		t.Fatalf("served %d requests, want 3", got)
	}
}

func TestInFlightBoundRefusesAtOnceWhenTheQueueIsFull(t *testing.T) {
	h := newHeldHandler()
	bound := newInFlightBound(1, 1, time.Minute)
	handler := bound.middleware(h)

	running := serveAsync(handler, httptest.NewRequest(http.MethodGet, "/api/x", nil))
	waitEntered(t, h, 1)
	queued := serveAsync(handler, httptest.NewRequest(http.MethodGet, "/api/x", nil))
	// The queued request takes its place before the next one arrives.
	waitQueued(t, bound, 1)

	started := time.Now()
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/x", nil))
	requireBusy(t, rr)
	if waited := time.Since(started); waited > time.Second {
		t.Fatalf("a request beyond the queue waited %s before its refusal", waited)
	}

	close(h.release)
	<-running
	<-queued
	if got := h.served.Load(); got != 2 {
		t.Fatalf("served %d requests, want 2: the refused one must never reach the handler", got)
	}
}

func TestInFlightBoundRefusesAQueuedRequestThatWaitsTooLong(t *testing.T) {
	h := newHeldHandler()
	bound := newInFlightBound(1, 4, 20*time.Millisecond)
	handler := bound.middleware(h)

	running := serveAsync(handler, httptest.NewRequest(http.MethodGet, "/api/x", nil))
	waitEntered(t, h, 1)

	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/x", nil))
	requireBusy(t, rr)
	if got := bound.queued(); got != 0 {
		t.Fatalf("queued = %d after the refusal, want 0", got)
	}

	close(h.release)
	<-running
	if got := h.served.Load(); got != 1 {
		t.Fatalf("served %d requests, want 1", got)
	}
}

func TestInFlightBoundFreesTheQueuePlaceOfACanceledRequest(t *testing.T) {
	h := newHeldHandler()
	bound := newInFlightBound(1, 1, time.Minute)
	handler := bound.middleware(h)

	running := serveAsync(handler, httptest.NewRequest(http.MethodGet, "/api/x", nil))
	waitEntered(t, h, 1)

	ctx, cancel := context.WithCancel(context.Background())
	abandoned := serveAsync(handler, httptest.NewRequest(http.MethodGet, "/api/x", nil).WithContext(ctx))
	waitQueued(t, bound, 1)
	cancel()
	rr := <-abandoned
	if rr.Code == http.StatusNoContent {
		t.Fatal("a canceled request ran")
	}

	// Its place is free again, so the next request queues rather than being
	// refused, and runs once the running one finishes.
	next := serveAsync(handler, httptest.NewRequest(http.MethodGet, "/api/x", nil))
	waitQueued(t, bound, 1)
	close(h.release)
	<-running
	if rr := <-next; rr.Code != http.StatusNoContent {
		t.Fatalf("next status = %d, want 204", rr.Code)
	}
	if got := h.served.Load(); got != 2 {
		t.Fatalf("served %d requests, want 2", got)
	}
}

// The bound sits outside every check that reads the journal, so a refused
// request costs no session read, token lookup or journal connection: a bearer
// that would be refused 401 is refused 503 instead while the bound is full.
func TestSecureHandlerRefusesBeyondTheBoundBeforeAuthenticating(t *testing.T) {
	s := secureTestServer(t)
	s.inFlight = newInFlightBound(1, 0, time.Minute)
	unauthenticated := func() *httptest.ResponseRecorder {
		r := secureRequest(http.MethodGet, "/api/me")
		r.Header.Set("Authorization", "Bearer not-a-token")
		rr := httptest.NewRecorder()
		s.SecureHandler().ServeHTTP(rr, r)
		return rr
	}
	if rr := unauthenticated(); rr.Code != http.StatusUnauthorized {
		t.Fatalf("status with room = %d, want 401", rr.Code)
	}

	s.inFlight.slots <- struct{}{} // one request already running
	rr := unauthenticated()
	requireBusy(t, rr)
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want the security response headers on a refusal", got)
	}
	<-s.inFlight.slots

	if rr := unauthenticated(); rr.Code != http.StatusUnauthorized {
		t.Fatalf("status once the slot is free = %d, want 401", rr.Code)
	}
}
