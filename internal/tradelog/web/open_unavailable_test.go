package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/internal/journal"
)

// A request that failed because the journal is not available answers 503 with a
// Retry-After; any other 500 stays a 500.
func TestUnavailableJournalIsA503(t *testing.T) {
	handler := journalUnavailableMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("unavailable") != "" {
			markJournalUnavailable(r.Context(), 7*time.Second)
		}
		writeError(w, http.StatusInternalServerError, "boom")
	}))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x?unavailable=1", nil))
	if !strings.Contains(rec.Body.String(), `"code":"unavailable"`) {
		t.Fatalf("body %q must carry the unavailable code, not the 500's", rec.Body.String())
	}
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "7" {
		t.Fatalf("marked 500 = %d, Retry-After %q; want 503 with 7", rec.Code, rec.Header().Get("Retry-After"))
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if rec.Code != http.StatusInternalServerError || rec.Header().Get("Retry-After") != "" {
		t.Fatalf("unmarked 500 = %d, Retry-After %q; want a plain 500", rec.Code, rec.Header().Get("Retry-After"))
	}
}

// A closed server and a failed open's cooldown are failures, not waits, and stay
// a 500; refusal by another process's upgrade is a wait and becomes a 503.
func TestOpenedJournalMarksOnlyTransientStates(t *testing.T) {
	for name, tc := range map[string]struct {
		prepare func(*Server)
		want    int
	}{
		"closed for good": {func(s *Server) { s.Close() }, http.StatusInternalServerError},
		"open refused by another process's upgrade": {func(s *Server) {
			s.openJournal, _ = countingOpen(fmt.Errorf("another process is upgrading: %w", journal.ErrUpgradeLocked))
		}, http.StatusServiceUnavailable},
		"failed open": {func(s *Server) {
			s.openJournal, _ = countingOpen(errors.New("input/output error"))
		}, http.StatusInternalServerError},
	} {
		t.Run(name, func(t *testing.T) {
			s := newOpenTestServer(t)
			tc.prepare(s)
			handler := journalUnavailableMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = s.rawJournal(r.Context())
				if _, err := s.rawJournal(r.Context()); err == nil {
					t.Error("the journal opened")
				}
				writeError(w, http.StatusInternalServerError, "x")
			}))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
			if rec.Code != tc.want {
				t.Fatalf("status %d, want %d", rec.Code, tc.want)
			}
		})
	}
}

// A 500 written outside the shared error writers is left whole: a rewritten
// status would disagree with whatever body the handler wrote.
func TestBareInternalErrorOnAMarkedRequestStaysA500(t *testing.T) {
	handler := journalUnavailableMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		markJournalUnavailable(r.Context(), 7*time.Second)
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if rec.Code != http.StatusInternalServerError || rec.Header().Get("Retry-After") != "" {
		t.Fatalf("bare 500 = %d, Retry-After %q; want an untouched 500", rec.Code, rec.Header().Get("Retry-After"))
	}
}
