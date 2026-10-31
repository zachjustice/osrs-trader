package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakePreferencesHost serves one Account's preferences as an earlier run
// left them, at version 7. Another writer bumps the version after the first
// read when conflictOnce is set, so the first PUT is stale. putStatus, when
// nonzero, answers every PUT instead.
type fakePreferencesHost struct {
	mu           sync.Mutex
	version      int64
	conflictOnce bool
	putStatus    int
	puts         []map[string]any
}

func (h *fakePreferencesHost) serve(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		switch {
		case r.URL.Path == "/api/auth/csrf":
			fmt.Fprint(w, `{"csrf_token":"csrf"}`)
		case r.URL.Path == "/api/preferences" && r.Method == http.MethodGet:
			fmt.Fprintf(w, `{"default_horizon_minutes":30,"blacklist_ids":[2,3],"min_profit_per_slot":50000,"min_net_margin":0.01,`+
				`"display":{"theme":"dark","timezone":"Europe/London"},"notifications":{"fills":true,"sound":false},`+
				`"version":%d,"updated_at_ms":1,"available_horizons":[30,480]}`, h.version)
			if h.conflictOnce {
				h.conflictOnce = false
				h.version++
			}
		case r.URL.Path == "/api/preferences" && r.Method == http.MethodPut:
			if r.Header.Get("X-CSRF-Token") != "csrf" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			h.puts = append(h.puts, body)
			switch {
			case h.putStatus != 0:
				w.WriteHeader(h.putStatus)
				fmt.Fprint(w, `{"error":"refused"}`)
			case int64(body["version"].(float64)) != h.version:
				w.WriteHeader(http.StatusConflict)
			default:
				h.version++
				fmt.Fprint(w, `{}`)
			}
		default:
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestSetPreferencesWritesTheLoadOperatingPointAndRetriesAStaleVersion(t *testing.T) {
	host := &fakePreferencesHost{version: 7, conflictOnce: true}
	srv := host.serve(t)
	a, err := newAccount(3, nil, srv.URL, nil, "run")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.setPreferences(); err != nil {
		t.Fatalf("setPreferences = %v", err)
	}
	if len(host.puts) != 2 {
		t.Fatalf("sent %d PUTs, want the stale one and its retry", len(host.puts))
	}
	if got := host.puts[0]["version"]; got != 7.0 {
		t.Errorf("first PUT version = %v, want 7 as first read", got)
	}
	got, _ := json.Marshal(host.puts[1])
	want := `{"blacklist_ids":[],"default_horizon_minutes":480,"display":{"theme":"dark","timezone":"Europe/London"},` +
		`"min_net_margin":0,"min_profit_per_slot":0,"notifications":{"fills":true,"sound":false},"version":8}`
	if string(got) != want {
		t.Errorf("retried PUT body = %s, want %s", got, want)
	}
}

func TestSetPreferencesNamesTheAccountAndStatusOnAnyOtherFailure(t *testing.T) {
	host := &fakePreferencesHost{version: 1, putStatus: http.StatusUnprocessableEntity}
	srv := host.serve(t)
	a, err := newAccount(3, nil, srv.URL, nil, "run")
	if err != nil {
		t.Fatal(err)
	}
	a.email = "load-03@example.test"
	err = a.setPreferences()
	if err == nil || !strings.Contains(err.Error(), "load-03@example.test") || !strings.Contains(err.Error(), "422") {
		t.Fatalf("setPreferences = %v, want an error naming the Account and 422", err)
	}
	if len(host.puts) != 1 {
		t.Errorf("sent %d PUTs, want 1: only a 409 is retried", len(host.puts))
	}
}
