package web

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A response that started promptly can still be sending its body after the
// former 25-second drain. Shutdown must keep the connection until that body
// finishes, within the full-response write deadline.
func TestShutdownDrainsBodyStillSendingAfter25Seconds(t *testing.T) {
	started := make(chan struct{})
	handler := responseDeadline(defaultResponseDeadline, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("first"))
		_ = http.NewResponseController(w).Flush()
		close(started)
		time.Sleep(26 * time.Second)
		_, _ = w.Write([]byte("-last"))
	}), log.Default())
	server := httptest.NewUnstartedServer(handler)
	server.Config.WriteTimeout = ResponseWriteTimeout
	server.Start()
	defer server.Close()

	type result struct {
		body string
		err  error
	}
	answer := make(chan result, 1)
	go func() {
		resp, err := http.Get(server.URL)
		if err != nil {
			answer <- result{err: err}
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		answer <- result{body: string(body), err: err}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("response did not start")
	}
	ctx, cancel := context.WithTimeout(context.Background(), ShutdownDrain)
	defer cancel()
	begin := time.Now()
	if err := server.Config.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown interrupted the body: %v", err)
	}
	if elapsed := time.Since(begin); elapsed < 25*time.Second {
		t.Errorf("shutdown returned while the body was still sending after %s", elapsed)
	}
	select {
	case got := <-answer:
		if got.err != nil || got.body != "first-last" {
			t.Errorf("body = %q, error = %v", got.body, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("client did not receive the completed body")
	}
}

func TestResponseDeadlineAnswersBusyWhenTheHandlerHasNotAnswered(t *testing.T) {
	canceled := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan struct{})
	handler := responseDeadline(20*time.Millisecond, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(finished)
		w.Header().Set("X-Late", "1")
		<-r.Context().Done()
		close(canceled)
		<-release
		// Too late: the client already has its answer.
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write([]byte("late")); err == nil {
			t.Error("a write after the deadline succeeded")
		}
	}), log.Default())

	rr := httptest.NewRecorder()
	started := time.Now()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/x", nil))
	if waited := time.Since(started); waited > 5*time.Second {
		t.Fatalf("answered after %s", waited)
	}
	requireBusy(t, rr)
	if got := rr.Header().Get("X-Late"); got != "" {
		t.Fatalf("X-Late = %q: the late handler's headers reached the refusal", got)
	}
	select {
	case <-canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("the late handler's context was never canceled")
	}
	close(release)
	<-finished
	if rr.Code != http.StatusServiceUnavailable || rr.Body.String() == "late" {
		t.Fatalf("late handler changed the response: %d %q", rr.Code, rr.Body.String())
	}
}

func TestResponseDeadlineKeepsAResponseAlreadyStarted(t *testing.T) {
	handler := responseDeadline(20*time.Millisecond, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("first "))
		time.Sleep(60 * time.Millisecond)
		_, _ = w.Write([]byte("second"))
	}), log.Default())
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/x", nil))
	if rr.Code != http.StatusOK || rr.Body.String() != "first second" {
		t.Fatalf("response = %d %q, want the handler's whole 200", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Content-Type"); got != "text/plain" {
		t.Fatalf("Content-Type = %q, want text/plain", got)
	}
}

func TestResponseDeadlinePassesHeadersSetBeforeItAndRemovedInside(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Outer", "kept")
		w.Header().Set("X-Dropped", "outer")
		responseDeadline(time.Minute, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Del("X-Dropped")
			w.Header().Set("X-Inner", "set")
			w.WriteHeader(http.StatusNoContent)
		}), log.Default()).ServeHTTP(w, r)
	})
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/x", nil))
	if rr.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rr.Code)
	}
	h := rr.Header()
	if h.Get("X-Outer") != "kept" || h.Get("X-Inner") != "set" || h.Get("X-Dropped") != "" {
		t.Fatalf("headers = %v", h)
	}
}

// A request still running past the deadline keeps its in-flight slot: the
// answer goes out, but the bound counts the work until it really stops.
func TestResponseDeadlineKeepsTheSlotUntilTheLateHandlerReturns(t *testing.T) {
	h := newHeldHandler()
	bound := newInFlightBound(1, 0, time.Minute)
	handler := responseDeadline(20*time.Millisecond, bound.middleware(h), log.Default())

	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/x", nil))
	requireBusy(t, rr)
	waitEntered(t, h, 1)

	refused := httptest.NewRecorder()
	handler.ServeHTTP(refused, httptest.NewRequest(http.MethodGet, "/api/x", nil))
	requireBusy(t, refused)
	if got := h.served.Load(); got != 1 {
		t.Fatalf("served %d requests while the late one held the slot, want 1", got)
	}
	close(h.release)
	deadline := time.Now().Add(5 * time.Second)
	for len(bound.slots) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the late handler never released its slot")
		}
		time.Sleep(time.Millisecond)
	}
}

// Through SecureHandler a request waiting in the in-flight queue is answered
// at the response deadline, well before Caddy's response_header_timeout,
// even when the queue would let it wait longer.
func TestSecureHandlerAnswersBusyAtTheResponseDeadline(t *testing.T) {
	s := secureTestServer(t)
	s.inFlight = newInFlightBound(1, 1, time.Minute)
	s.responseDeadline = 20 * time.Millisecond
	s.inFlight.slots <- struct{}{} // one request already running
	defer func() { <-s.inFlight.slots }()

	rr := httptest.NewRecorder()
	started := time.Now()
	s.SecureHandler().ServeHTTP(rr, secureRequest(http.MethodGet, "/api/me"))
	if waited := time.Since(started); waited > 5*time.Second {
		t.Fatalf("answered after %s", waited)
	}
	requireBusy(t, rr)
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want the security response headers on a refusal", got)
	}
}

func TestResponseDeadlinePassesTheHeadersOfAHandlerThatNeverWrites(t *testing.T) {
	handler := responseDeadline(time.Minute, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "same-origin")
	}), log.Default())
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodHead, "/authorize", nil))
	if got := rr.Header().Get("Referrer-Policy"); got != "same-origin" {
		t.Fatalf("Referrer-Policy = %q, want same-origin", got)
	}
}

func TestResponseDeadlineFlushesStartedHeaders(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write func(http.ResponseWriter)
	}{
		{"status", func(w http.ResponseWriter) { w.WriteHeader(http.StatusAccepted) }},
		{"body", func(w http.ResponseWriter) { _, _ = w.Write([]byte("first")) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			release := make(chan struct{})
			server := httptest.NewServer(responseDeadline(20*time.Millisecond, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				tc.write(w)
				<-release
			}), log.Default()))
			defer server.Close()
			defer close(release)

			client := &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: 500 * time.Millisecond}}
			resp, err := client.Get(server.URL)
			if err != nil {
				t.Fatalf("response headers did not arrive before the client timeout: %v", err)
			}
			defer resp.Body.Close()
			want := http.StatusOK
			if tc.name == "status" {
				want = http.StatusAccepted
			}
			if resp.StatusCode != want {
				t.Fatalf("status = %d, want %d", resp.StatusCode, want)
			}
		})
	}
}

type deadlineLogWriter chan string

func (w deadlineLogWriter) Write(p []byte) (int, error) {
	w <- string(p)
	return len(p), nil
}

func TestResponseDeadlineLogsPanicAfterTimeout(t *testing.T) {
	release := make(chan struct{})
	logs := make(deadlineLogWriter, 1)
	handler := responseDeadline(20*time.Millisecond, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		<-release
		panic("late panic")
	}), log.New(logs, "", 0))
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/x", nil))
	requireBusy(t, rr)
	close(release)
	select {
	case got := <-logs:
		if !strings.Contains(got, "late panic") || !strings.Contains(got, "TestResponseDeadlineLogsPanicAfterTimeout") {
			t.Fatalf("panic log missing value or stack: %s", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed-out handler panic was not logged")
	}
}

func TestResponseDeadlineRepanicsBeforeTimeout(t *testing.T) {
	handler := responseDeadline(time.Second, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("early panic")
	}), log.Default())
	defer func() {
		if got := recover(); got != "early panic" {
			t.Fatalf("recovered panic = %v, want early panic", got)
		}
	}()
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/x", nil))
}
