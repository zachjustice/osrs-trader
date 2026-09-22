package web

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

func TestInsecureLocalHandlerRestoresLegacyRecommendations(t *testing.T) {
	s, cfg := tieredServer(t)
	rr := httptest.NewRecorder()
	path := "/api/recommendations?gold=50000000&horizon=" + strconv.Itoa(cfg.DefaultTradeHorizonMinutes)
	s.InsecureLocalHandler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))

	if rr.Code != http.StatusOK {
		t.Fatalf("GET legacy recommendations = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	response := decode[liveShortlistState](t, rr.Body.Bytes())
	if len(response.Items) != 1 {
		t.Fatalf("legacy recommendations returned %d items, want 1: %+v", len(response.Items), response.Items)
	}
	if got, want := response.Items[0].ItemID, tierItems[cfg.DefaultTradeHorizonMinutes]; got != want {
		t.Errorf("legacy recommendation item = %d, want %d", got, want)
	}
}

func TestInsecureLocalHandlerInjectsConfiguredPrincipal(t *testing.T) {
	s := newTestServer(t, nil, nil)
	rr := httptest.NewRecorder()
	s.InsecureLocalHandler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/last-buy/561", nil))

	if rr.Code != http.StatusOK {
		t.Fatalf("GET last buy through local handler = %d, want 200: %s", rr.Code, rr.Body.String())
	}
}
