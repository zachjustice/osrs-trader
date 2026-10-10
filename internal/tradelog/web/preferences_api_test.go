package web

// preferences_api_test.go covers issue #139's GET /api/preferences through
// SecureHandler, with real cookie-backed sessions, the same way
// offers_api_test.go covers the owned ledger.

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/journal/journaltest"
)

const (
	prefsOwnerA = auth.UserID("a1a1a1a1-a1a1-4a1a-8a1a-a1a1a1a1a1a1")
	prefsOwnerB = auth.UserID("b2b2b2b2-b2b2-4b2b-8b2b-b2b2b2b2b2b2")
)

// seedPreferences writes one Account's preferences row directly, as the
// journal's own account-creation paths would have. seedCredential writes a
// users row by hand, so the row it implies has to be written by hand too.
func seedPreferences(t *testing.T, journalPath string, userID auth.UserID, minProfit int64, blacklistJSON, displayJSON string) {
	t.Helper()
	db := openJournalFile(t, journalPath)
	if _, err := db.Exec(`INSERT INTO user_preferences
		(user_id, version, default_horizon_minutes, members, blacklist_ids_json,
		 min_profit_per_slot, min_net_margin, display_json, notifications_json, updated_at_ms)
		VALUES (?, 3, 60, 0, ?, ?, 0.25, ?, '{"fills":false,"sound":true}', 1700000000123)`,
		string(userID), blacklistJSON, minProfit, displayJSON); err != nil {
		t.Fatalf("seed user_preferences: %v", err)
	}
}

// preferencesServer serves a configuration whose tier list differs from
// config.Default()'s, so available_horizons provably comes from the server's
// configuration.
func preferencesServer(t *testing.T) (*Server, *bytes.Buffer) {
	t.Helper()
	cfg := config.Default()
	cfg.TradeHorizonMinutes = []int{15, 60, 120}
	cfg.DefaultTradeHorizonMinutes = 15
	var logs bytes.Buffer
	s := mustNewServer(t, Config{
		JournalPath: journaltest.Fresh(t, createFreshJournal),
		Cfg:         &cfg,
		Logger:      log.New(&logs, "", 0),
	})
	s.security = SecurityConfig{Origin: "https://example.com", scheme: "https", host: "example.com"}
	return s, &logs
}

func TestGetPreferencesReturnsTheCompleteShapeForTheCaller(t *testing.T) {
	s, _ := preferencesServer(t)
	seedCredential(t, s.journalPath, prefsOwnerA, "prefs-a@example.com", authTestPassword, "active", true)
	seedCredential(t, s.journalPath, prefsOwnerB, "prefs-b@example.com", authTestPassword, "active", true)
	seedPreferences(t, s.journalPath, prefsOwnerA, 111, `[4151,2,13190]`, `{"theme":"dark","timezone":"Europe/London"}`)
	seedPreferences(t, s.journalPath, prefsOwnerB, 222, `[]`, `{"theme":"light","timezone":"UTC"}`)

	rr := loginAs(t, s, "prefs-a@example.com").do(http.MethodGet, "/api/preferences", nil, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET = %d: %s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	want := `{"default_horizon_minutes":60,"members":false,"blacklist_ids":[4151,2,13190],` +
		`"min_profit_per_slot":111,"min_net_margin":0.25,` +
		`"display":{"theme":"dark","timezone":"Europe/London"},` +
		`"notifications":{"fills":false,"sound":true},` +
		`"version":3,"updated_at_ms":1700000000123,"available_horizons":[15,60,120]}`
	if got := strings.TrimSpace(rr.Body.String()); got != want {
		t.Errorf("body =\n%s\nwant\n%s", got, want)
	}

	rr = loginAs(t, s, "prefs-b@example.com").do(http.MethodGet, "/api/preferences", nil, nil)
	var b map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &b); err != nil || rr.Code != http.StatusOK {
		t.Fatalf("B GET = %d %v", rr.Code, err)
	}
	if b["min_profit_per_slot"] != float64(222) || len(b["blacklist_ids"].([]any)) != 0 {
		t.Errorf("B sees %v, want its own record", b)
	}
}

func TestGetPreferencesRejectsCallersAndInputItDoesNotServe(t *testing.T) {
	s, _ := preferencesServer(t)
	seedCredential(t, s.journalPath, prefsOwnerA, "prefs-a@example.com", authTestPassword, "active", true)
	seedPreferences(t, s.journalPath, prefsOwnerA, 1, `[]`, `{"theme":"system","timezone":"UTC"}`)
	pendingID := auth.UserID("c3c3c3c3-c3c3-4c3c-8c3c-c3c3c3c3c3c3")
	seedCredential(t, s.journalPath, pendingID, "prefs-pending@example.com", authTestPassword, "pending", false)
	seedPreferences(t, s.journalPath, pendingID, 1, `[]`, `{"theme":"system","timezone":"UTC"}`)
	verified := loginAs(t, s, "prefs-a@example.com")

	for _, tc := range []struct {
		name   string
		client *authClient
		path   string
		body   []byte
		status int
	}{
		{"anonymous", newAuthClient(t, s), "/api/preferences", nil, http.StatusUnauthorized},
		{"unverified", loginAs(t, s, "prefs-pending@example.com"), "/api/preferences", nil, http.StatusForbidden},
		{"query", verified, "/api/preferences?user_id=" + string(prefsOwnerA), nil, http.StatusUnprocessableEntity},
		{"body", verified, "/api/preferences", []byte(`{}`), http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := tc.client.do(http.MethodGet, tc.path, tc.body, nil)
			if rr.Code != tc.status {
				t.Fatalf("GET = %d, want %d: %s", rr.Code, tc.status, rr.Body.String())
			}
			if got := rr.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", got)
			}
			if strings.Contains(rr.Body.String(), "min_profit_per_slot") {
				t.Errorf("rejected request carried preferences: %s", rr.Body.String())
			}
		})
	}
}

func TestGetPreferencesFailsLoudlyWithoutCreatingOrLoggingTheRow(t *testing.T) {
	t.Run("missing row", func(t *testing.T) {
		s, _ := preferencesServer(t)
		seedCredential(t, s.journalPath, prefsOwnerA, "prefs-a@example.com", authTestPassword, "active", true)
		rr := loginAs(t, s, "prefs-a@example.com").do(http.MethodGet, "/api/preferences", nil, nil)
		if rr.Code != http.StatusInternalServerError || rr.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("GET = %d (Cache-Control %q), want a no-store 500", rr.Code, rr.Header().Get("Cache-Control"))
		}
		var n int
		if err := openJournalFile(t, s.journalPath).QueryRow(`SELECT count(*) FROM user_preferences`).Scan(&n); err != nil || n != 0 {
			t.Fatalf("rows after a failed read = %d, %v; a read must never create one", n, err)
		}
	})
	t.Run("corrupt row", func(t *testing.T) {
		s, logs := preferencesServer(t)
		seedCredential(t, s.journalPath, prefsOwnerA, "prefs-a@example.com", authTestPassword, "active", true)
		seedPreferences(t, s.journalPath, prefsOwnerA, 1, `[]`, `{"theme":"Secret/Zone-Marker","timezone":"UTC"}`)
		rr := loginAs(t, s, "prefs-a@example.com").do(http.MethodGet, "/api/preferences", nil, nil)
		if rr.Code != http.StatusInternalServerError {
			t.Fatalf("GET = %d, want 500", rr.Code)
		}
		for _, out := range []string{rr.Body.String(), logs.String()} {
			if strings.Contains(out, "Secret/Zone-Marker") {
				t.Errorf("a stored preference value escaped: %s", out)
			}
		}
		if !strings.Contains(logs.String(), "corrupt") {
			t.Errorf("log = %q, want the integrity error named", logs.String())
		}
	})
}
