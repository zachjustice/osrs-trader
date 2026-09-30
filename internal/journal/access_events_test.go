package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
)

func assertAccessRevocationEvent(t *testing.T, j *Journal, eventType, userID, key, safeID string, nowMs int64) {
	t.Helper()
	var actor, subject, outcome, metadata string
	var occurred int64
	if err := j.db.QueryRow(`SELECT actor_user_id, subject_user_id, outcome, occurred_at_ms, metadata_json
		FROM security_events WHERE event_type = ?`, eventType).Scan(&actor, &subject, &outcome, &occurred, &metadata); err != nil {
		t.Fatalf("read %s event: %v", eventType, err)
	}
	if actor != userID || subject != userID || outcome != OutcomeSuccess || occurred != nowMs {
		t.Errorf("%s event owner/outcome/time = %q/%q/%q/%d", eventType, actor, subject, outcome, occurred)
	}
	var got map[string]string
	if err := json.Unmarshal([]byte(metadata), &got); err != nil {
		t.Fatalf("decode event metadata: %v", err)
	}
	if want := map[string]string{key: safeID}; !reflect.DeepEqual(got, want) {
		t.Errorf("%s metadata = %v, want %v", eventType, got, want)
	}
	if n := countEventsOfType(t, j, eventType); n != 1 {
		t.Errorf("%s events = %d, want 1", eventType, n)
	}
}

func rejectAccessRevocationEvent(t *testing.T, j *Journal, eventType string) {
	t.Helper()
	_, err := j.db.Exec(fmt.Sprintf(`CREATE TRIGGER fail_access_event BEFORE INSERT ON security_events
		WHEN NEW.event_type = '%s' BEGIN SELECT RAISE(ABORT, 'injected event failure'); END`, eventType))
	if err != nil {
		t.Fatalf("install event failure trigger: %v", err)
	}
}

func TestBrowserSessionRevocationEventCommitsAndRollsBack(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("event_failure=%v", fail), func(t *testing.T) {
			ctx := context.Background()
			j := newTestJournal(t)
			seedUser(t, j, "alice", "alice@example.com", "Alice", "active", "user", 1)
			seedSession(t, j, "alice", "browser-hash", 100, 10_000)
			list, err := j.Sessions().ListActive(ctx, "alice", "browser-hash", 200)
			if err != nil || len(list) != 1 {
				t.Fatalf("ListActive = %v, %v", list, err)
			}
			if fail {
				rejectAccessRevocationEvent(t, j, EventTypeBrowserSessionRevoked)
			}
			revoked, current, err := j.Sessions().RevokeActiveByID(ctx, "alice", list[0].ID, "browser-hash", 300)
			if fail {
				if err == nil || revoked || current {
					t.Fatalf("failed revoke = %v/%v/%v", revoked, current, err)
				}
				if tombstone := sessionRevokedAtMs(t, j, "browser-hash"); tombstone.Valid {
					t.Errorf("browser session tombstone committed after event failure")
				}
				if n := countEventsOfType(t, j, EventTypeBrowserSessionRevoked); n != 0 {
					t.Errorf("failed revoke left %d events", n)
				}
				return
			}
			if err != nil || !revoked || !current {
				t.Fatalf("revoke = %v/%v/%v", revoked, current, err)
			}
			if tombstone := sessionRevokedAtMs(t, j, "browser-hash"); !tombstone.Valid || tombstone.Int64 != 300 {
				t.Errorf("browser session tombstone = %v", tombstone)
			}
			assertAccessRevocationEvent(t, j, EventTypeBrowserSessionRevoked, "alice", "session_id", list[0].ID, 300)
			if revoked, _, err := j.Sessions().RevokeActiveByID(ctx, "alice", list[0].ID, "browser-hash", 400); err != nil || revoked {
				t.Fatalf("repeat revoke = %v/%v", revoked, err)
			}
			if n := countEventsOfType(t, j, EventTypeBrowserSessionRevoked); n != 1 {
				t.Errorf("repeat revoke wrote %d events", n)
			}
		})
	}
}

func TestPluginSessionRevocationEventsCommitAndRollBack(t *testing.T) {
	for _, targeted := range []bool{false, true} {
		for _, fail := range []bool{false, true} {
			t.Run(fmt.Sprintf("targeted=%v/event_failure=%v", targeted, fail), func(t *testing.T) {
				ctx := context.Background()
				j := newTestJournal(t)
				newTestAccount(t, j, "alice")
				markVerifiedActive(t, j, "alice")
				issued := authenticatedSession(t, j, "alice", "device-a")
				if fail {
					rejectAccessRevocationEvent(t, j, EventTypePluginSessionRevoked)
				}
				var err error
				if targeted {
					_, err = j.PluginCredentials().RevokeActiveByID(ctx, "alice", issued.Session.ID, 2_000)
				} else {
					err = j.PluginCredentials().Revoke(ctx, RevokePluginSession{UserID: "alice", SessionID: issued.Session.ID, NowMs: 2_000})
				}
				if fail {
					if err == nil {
						t.Fatal("event failure did not abort Plugin revocation")
					}
					var tombstone sql.NullInt64
					if err := j.db.QueryRow(`SELECT revoked_at_ms FROM plugin_sessions WHERE session_id = ?`, issued.Session.ID).Scan(&tombstone); err != nil || tombstone.Valid {
						t.Errorf("Plugin session tombstone after rollback = %v/%v", tombstone, err)
					}
					if err := j.db.QueryRow(`SELECT revoked_at_ms FROM plugin_refresh_tokens WHERE session_id = ?`, issued.Session.ID).Scan(&tombstone); err != nil || tombstone.Valid {
						t.Errorf("Plugin refresh tombstone after rollback = %v/%v", tombstone, err)
					}
					if _, err := j.PluginCredentials().Authenticate(ctx, string(issued.AccessToken), 2_100); err != nil {
						t.Errorf("Plugin access after rollback: %v", err)
					}
					if n := countEventsOfType(t, j, EventTypePluginSessionRevoked); n != 0 {
						t.Errorf("failed revoke left %d events", n)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				var sessionRevoked, refreshRevoked sql.NullInt64
				if err := j.db.QueryRow(`SELECT revoked_at_ms FROM plugin_sessions WHERE session_id = ?`, issued.Session.ID).Scan(&sessionRevoked); err != nil || !sessionRevoked.Valid || sessionRevoked.Int64 != 2_000 {
					t.Errorf("Plugin session tombstone = %v/%v", sessionRevoked, err)
				}
				if err := j.db.QueryRow(`SELECT revoked_at_ms FROM plugin_refresh_tokens WHERE session_id = ?`, issued.Session.ID).Scan(&refreshRevoked); err != nil || !refreshRevoked.Valid || refreshRevoked.Int64 != 2_000 {
					t.Errorf("Plugin refresh tombstone = %v/%v", refreshRevoked, err)
				}
				assertAccessRevocationEvent(t, j, EventTypePluginSessionRevoked, "alice", "session_id", issued.Session.ID, 2_000)
				if targeted {
					_, err = j.PluginCredentials().RevokeActiveByID(ctx, "alice", issued.Session.ID, 2_100)
				} else {
					err = j.PluginCredentials().Revoke(ctx, RevokePluginSession{UserID: "alice", SessionID: issued.Session.ID, NowMs: 2_100})
				}
				if err != nil || countEventsOfType(t, j, EventTypePluginSessionRevoked) != 1 {
					t.Errorf("repeat revoke = %v; event count changed", err)
				}
			})
		}
	}
}

func TestDeviceRevocationEventCommitsAndRollsBack(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("event_failure=%v", fail), func(t *testing.T) {
			ctx := context.Background()
			j := newTestJournal(t)
			alice := newTestAccount(t, j, "alice")
			markVerifiedActive(t, j, "alice")
			issued := authenticatedSession(t, j, "alice", "device-a")
			if fail {
				rejectAccessRevocationEvent(t, j, EventTypePluginDeviceRevoked)
			}
			err := alice.PluginDevices().Revoke(ctx, "device-a", 5_000)
			if fail {
				if err == nil {
					t.Fatal("event failure did not abort device revocation")
				}
				var deviceRevoked, sessionRevoked, refreshRevoked sql.NullInt64
				if err := j.db.QueryRow(`SELECT revoked_at_ms FROM plugin_devices WHERE device_id = ?`, "device-a").Scan(&deviceRevoked); err != nil || deviceRevoked.Valid {
					t.Errorf("device tombstone after rollback = %v/%v", deviceRevoked, err)
				}
				if err := j.db.QueryRow(`SELECT revoked_at_ms FROM plugin_sessions WHERE session_id = ?`, issued.Session.ID).Scan(&sessionRevoked); err != nil || sessionRevoked.Valid {
					t.Errorf("session tombstone after rollback = %v/%v", sessionRevoked, err)
				}
				if err := j.db.QueryRow(`SELECT revoked_at_ms FROM plugin_refresh_tokens WHERE session_id = ?`, issued.Session.ID).Scan(&refreshRevoked); err != nil || refreshRevoked.Valid {
					t.Errorf("refresh tombstone after rollback = %v/%v", refreshRevoked, err)
				}
				if _, err := j.PluginCredentials().Authenticate(ctx, string(issued.AccessToken), 5_100); err != nil {
					t.Errorf("Plugin access after rollback: %v", err)
				}
				if n := countEventsOfType(t, j, EventTypePluginDeviceRevoked); n != 0 {
					t.Errorf("failed revoke left %d events", n)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			list, err := alice.PluginDevices().List(ctx)
			if err != nil || len(list) != 1 || list[0].RevokedAtMs == nil || *list[0].RevokedAtMs != 5_000 {
				t.Fatalf("device tombstone = %v/%v", list, err)
			}
			var sessionRevoked, refreshRevoked sql.NullInt64
			if err := j.db.QueryRow(`SELECT revoked_at_ms FROM plugin_sessions WHERE session_id = ?`, issued.Session.ID).Scan(&sessionRevoked); err != nil || !sessionRevoked.Valid || sessionRevoked.Int64 != 5_000 {
				t.Errorf("session tombstone = %v/%v", sessionRevoked, err)
			}
			if err := j.db.QueryRow(`SELECT revoked_at_ms FROM plugin_refresh_tokens WHERE session_id = ?`, issued.Session.ID).Scan(&refreshRevoked); err != nil || !refreshRevoked.Valid || refreshRevoked.Int64 != 5_000 {
				t.Errorf("refresh tombstone = %v/%v", refreshRevoked, err)
			}
			assertAccessRevocationEvent(t, j, EventTypePluginDeviceRevoked, "alice", "device_id", "device-a", 5_000)
			if err := alice.PluginDevices().Revoke(ctx, "device-a", 6_000); err != nil || countEventsOfType(t, j, EventTypePluginDeviceRevoked) != 1 {
				t.Errorf("repeat device revoke = %v; event count changed", err)
			}
		})
	}
}
