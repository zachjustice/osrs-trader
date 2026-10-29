package journal

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"
)

// TestPluginSessionsListActiveExcludesForeignExpiredAndRevoked pins
// ListActive's ownership and liveness filters: only userID's own unexpired,
// unrevoked Plugin sessions are returned, each carrying its Linked device's
// display label rather than any credential.
func TestPluginSessionsListActiveExcludesForeignExpiredAndRevoked(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	markVerifiedActive(t, j, "alice")
	newTestAccount(t, j, "bob")
	markVerifiedActive(t, j, "bob")

	live := authenticatedSession(t, j, "alice", "device-a")
	seedDevice(t, j, "alice", "device-b")
	expired := issuePluginSessionForDevice(t, j, "alice", "device-b", 1_000, 1_500)

	seedDevice(t, j, "bob", "device-c")
	_ = issuePluginSessionForDevice(t, j, "bob", "device-c", 1_000, 100_000)

	if err := j.PluginCredentials().Revoke(ctx, RevokePluginSession{UserID: "alice", SessionID: expired.Session.ID, NowMs: 1_600}); err != nil {
		t.Fatalf("Revoke expired session (to also check revoked exclusion): %v", err)
	}

	list, err := j.PluginCredentials().ListActive(ctx, "alice", 2_000)
	if err != nil {
		t.Fatalf("ListActive: %v", err)
	}
	if len(list) != 1 || list[0].ID != live.Session.ID {
		t.Fatalf("ListActive = %+v, want exactly the live session", list)
	}
	if list[0].DeviceID != "device-a" || list[0].DeviceLabel != "RuneLite" {
		t.Errorf("ListActive entry = %+v, want device-a/RuneLite", list[0])
	}
}

// TestPluginSessionsRevokeActiveByIDIsOwnerAndLivenessScoped pins
// RevokeActiveByID's contract: only an owned, currently active session is
// revocable; a foreign, missing, expired, or already-revoked id all report
// revoked=false, and revocation never touches the Linked device.
func TestPluginSessionsRevokeActiveByIDIsOwnerAndLivenessScoped(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	markVerifiedActive(t, j, "alice")
	newTestAccount(t, j, "bob")
	markVerifiedActive(t, j, "bob")

	owned := authenticatedSession(t, j, "alice", "device-a")
	seedDevice(t, j, "bob", "device-b")
	foreign := issuePluginSessionForDevice(t, j, "bob", "device-b", 1_000, 100_000)

	if revoked, err := j.PluginCredentials().RevokeActiveByID(ctx, "alice", foreign.Session.ID, 2_000); err != nil || revoked {
		t.Fatalf("RevokeActiveByID(foreign) = (%v, %v), want (false, nil)", revoked, err)
	}
	if revoked, err := j.PluginCredentials().RevokeActiveByID(ctx, "alice", "no-such-session", 2_000); err != nil || revoked {
		t.Fatalf("RevokeActiveByID(missing) = (%v, %v), want (false, nil)", revoked, err)
	}

	if revoked, err := j.PluginCredentials().RevokeActiveByID(ctx, "alice", owned.Session.ID, 2_000); err != nil || !revoked {
		t.Fatalf("RevokeActiveByID(owned) = (%v, %v), want (true, nil)", revoked, err)
	}
	// Idempotent: already revoked now reports false rather than erroring.
	if revoked, err := j.PluginCredentials().RevokeActiveByID(ctx, "alice", owned.Session.ID, 2_100); err != nil || revoked {
		t.Fatalf("RevokeActiveByID(already revoked) = (%v, %v), want (false, nil)", revoked, err)
	}

	if _, err := j.PluginCredentials().Authenticate(ctx, string(owned.AccessToken), 2_200); !errors.Is(err, ErrInvalidPluginAccessToken) {
		t.Errorf("Authenticate after RevokeActiveByID = %v, want ErrInvalidPluginAccessToken", err)
	}

	var deviceRevoked sql.NullInt64
	if err := j.db.QueryRow(`SELECT revoked_at_ms FROM plugin_devices WHERE user_id = 'alice' AND device_id = 'device-a'`).Scan(&deviceRevoked); err != nil {
		t.Fatalf("read device: %v", err)
	}
	if deviceRevoked.Valid {
		t.Errorf("Linked device was revoked by session revocation, want it untouched")
	}
}

// TestPluginCredentialRevocationFailuresRollBack pins failure injection: an
// injected failure between the session tombstone and
// its revocation event must roll back the whole mutation, for both
// the logout path (Revoke) and the targeted-session-delete path
// (RevokeActiveByID).
func TestPluginCredentialRevocationFailuresRollBack(t *testing.T) {
	ctx := context.Background()
	failure := errors.New("injected write failure")
	previous := pluginCredentialWriteHook
	t.Cleanup(func() { pluginCredentialWriteHook = previous })

	t.Run("Revoke", func(t *testing.T) {
		j := newTestJournal(t)
		newTestAccount(t, j, "alice")
		markVerifiedActive(t, j, "alice")
		issued := authenticatedSession(t, j, "alice", "device-a")

		pluginCredentialWriteHook = func(stage string) error {
			if stage == "session" {
				return failure
			}
			return nil
		}
		if err := j.PluginCredentials().Revoke(ctx, RevokePluginSession{UserID: "alice", SessionID: issued.Session.ID, NowMs: 2_000}); !errors.Is(err, failure) {
			t.Fatalf("Revoke with injected failure = %v, want %v", err, failure)
		}
		pluginCredentialWriteHook = previous

		var revokedAtMs sql.NullInt64
		if err := j.db.QueryRow(`SELECT revoked_at_ms FROM plugin_sessions WHERE session_id = ?`, issued.Session.ID).Scan(&revokedAtMs); err != nil {
			t.Fatalf("read session: %v", err)
		}
		if revokedAtMs.Valid {
			t.Errorf("session revoked despite rolled-back transaction")
		}
		if n := countEventsOfType(t, j, EventTypePluginSessionRevoked); n != 0 {
			t.Errorf("failed logout left %d revocation events", n)
		}
	})

	t.Run("RevokeActiveByID", func(t *testing.T) {
		j := newTestJournal(t)
		newTestAccount(t, j, "alice")
		markVerifiedActive(t, j, "alice")
		issued := authenticatedSession(t, j, "alice", "device-a")

		pluginCredentialWriteHook = func(stage string) error {
			if stage == "session" {
				return failure
			}
			return nil
		}
		if _, err := j.PluginCredentials().RevokeActiveByID(ctx, "alice", issued.Session.ID, 2_000); !errors.Is(err, failure) {
			t.Fatalf("RevokeActiveByID with injected failure = %v, want %v", err, failure)
		}
		pluginCredentialWriteHook = previous

		if _, err := j.PluginCredentials().Authenticate(ctx, string(issued.AccessToken), 2_100); err != nil {
			t.Errorf("Authenticate after rolled-back RevokeActiveByID = %v, want success", err)
		}
		if n := countEventsOfType(t, j, EventTypePluginSessionRevoked); n != 0 {
			t.Errorf("failed session deletion left %d revocation events", n)
		}
	})
}

// TestPluginCredentialsTouchLastSeenIsBoundedAndScoped pins last-seen
// updates: a touch updates both the session's and its Linked
// device's last_seen_at_ms, a second touch within the throttle window is a
// no-op, and a touch never revives a revoked row or moves its expiry.
func TestPluginCredentialsTouchLastSeenIsBoundedAndScoped(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	markVerifiedActive(t, j, "alice")
	issued := authenticatedSession(t, j, "alice", "device-a")

	if err := j.PluginCredentials().TouchLastSeen(ctx, "alice", issued.Session.ID, "device-a", 5_000); err != nil {
		t.Fatalf("TouchLastSeen: %v", err)
	}
	assertLastSeen := func(table, column, id string, want int64) {
		t.Helper()
		var got sql.NullInt64
		if err := j.db.QueryRow(`SELECT last_seen_at_ms FROM `+table+` WHERE `+column+` = ?`, id).Scan(&got); err != nil {
			t.Fatalf("read %s.last_seen_at_ms: %v", table, err)
		}
		if !got.Valid || got.Int64 != want {
			t.Errorf("%s.last_seen_at_ms = %v, want %d", table, got, want)
		}
	}
	assertLastSeen("plugin_sessions", "session_id", issued.Session.ID, 5_000)
	assertLastSeen("plugin_devices", "device_id", "device-a", 5_000)

	// Within the throttle window: no-op.
	if err := j.PluginCredentials().TouchLastSeen(ctx, "alice", issued.Session.ID, "device-a", 5_500); err != nil {
		t.Fatalf("TouchLastSeen (throttled): %v", err)
	}
	assertLastSeen("plugin_sessions", "session_id", issued.Session.ID, 5_000)
	assertLastSeen("plugin_devices", "device_id", "device-a", 5_000)

	// Past the throttle window: updates again.
	if err := j.PluginCredentials().TouchLastSeen(ctx, "alice", issued.Session.ID, "device-a", 5_000+pluginLastSeenThrottleMs+1); err != nil {
		t.Fatalf("TouchLastSeen (after throttle): %v", err)
	}
	assertLastSeen("plugin_sessions", "session_id", issued.Session.ID, 5_000+pluginLastSeenThrottleMs+1)

	// A revoked session's last_seen_at_ms is never touched again.
	if err := j.PluginCredentials().Revoke(ctx, RevokePluginSession{UserID: "alice", SessionID: issued.Session.ID, NowMs: 9_000}); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	afterRevokeTouch := 9_000 + pluginLastSeenThrottleMs + 1
	if err := j.PluginCredentials().TouchLastSeen(ctx, "alice", issued.Session.ID, "device-a", afterRevokeTouch); err != nil {
		t.Fatalf("TouchLastSeen (revoked): %v", err)
	}
	assertLastSeen("plugin_sessions", "session_id", issued.Session.ID, 5_000+pluginLastSeenThrottleMs+1)

	// Nor is a revoked Linked device's.
	alice, err := j.ForUser("alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := alice.PluginDevices().Revoke(ctx, "device-a", afterRevokeTouch+1); err != nil {
		t.Fatalf("Revoke device: %v", err)
	}
	if err := j.PluginCredentials().TouchLastSeen(ctx, "alice", issued.Session.ID, "device-a", afterRevokeTouch+2*pluginLastSeenThrottleMs); err != nil {
		t.Fatalf("TouchLastSeen (revoked device): %v", err)
	}
	assertLastSeen("plugin_devices", "device_id", "device-a", 5_000+pluginLastSeenThrottleMs+1)

	var expiresAtMs int64
	if err := j.db.QueryRow(`SELECT expires_at_ms FROM plugin_sessions WHERE session_id = ?`, issued.Session.ID).Scan(&expiresAtMs); err != nil {
		t.Fatalf("read expires_at_ms: %v", err)
	}
	if expiresAtMs != issued.Session.ExpiresAtMs {
		t.Errorf("expires_at_ms = %d, want unchanged %d", expiresAtMs, issued.Session.ExpiresAtMs)
	}
}

// TestPluginCredentialsTouchLastSeenNeverWaitsForTheWriteLock pins that a
// Plugin request's last-seen touch never queues behind another writer: a
// fresh touch takes no write lock at all, and a due touch made while another
// connection holds it is skipped at once rather than waiting out the busy
// timeout, landing on a later touch once the lock is free.
func TestPluginCredentialsTouchLastSeenNeverWaitsForTheWriteLock(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	markVerifiedActive(t, j, "alice")
	issued := authenticatedSession(t, j, "alice", "device-a")
	lastSeen := func(table, column, id string) int64 {
		t.Helper()
		var got sql.NullInt64
		if err := j.db.QueryRow(`SELECT last_seen_at_ms FROM `+table+` WHERE `+column+` = ?`, id).Scan(&got); err != nil {
			t.Fatalf("read %s.last_seen_at_ms: %v", table, err)
		}
		return got.Int64
	}
	if err := j.PluginCredentials().TouchLastSeen(ctx, "alice", issued.Session.ID, "device-a", 5_000); err != nil {
		t.Fatalf("TouchLastSeen: %v", err)
	}

	holder, err := j.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if _, err := holder.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	locked := true
	defer func() {
		if locked {
			_, _ = holder.ExecContext(context.Background(), "ROLLBACK")
		}
	}()

	touchPromptly := func(nowMs int64) {
		t.Helper()
		start := time.Now()
		if err := j.PluginCredentials().TouchLastSeen(ctx, "alice", issued.Session.ID, "device-a", nowMs); err != nil {
			t.Fatalf("TouchLastSeen(%d) with the write lock held: %v", nowMs, err)
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("TouchLastSeen(%d) took %v with the write lock held, want no wait", nowMs, elapsed)
		}
	}

	// Fresh: both rows were touched within the throttle window.
	touchPromptly(5_500)
	// Due: the lock is held, so the touch is deferred, not waited for.
	due := 5_000 + pluginLastSeenThrottleMs + 1
	touchPromptly(due)
	if got := lastSeen("plugin_sessions", "session_id", issued.Session.ID); got != 5_000 {
		t.Errorf("session last_seen_at_ms after a touch under a held lock = %d, want 5000", got)
	}
	if got := lastSeen("plugin_devices", "device_id", "device-a"); got != 5_000 {
		t.Errorf("device last_seen_at_ms after a touch under a held lock = %d, want 5000", got)
	}

	if _, err := holder.ExecContext(ctx, "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	locked = false
	if err := j.PluginCredentials().TouchLastSeen(ctx, "alice", issued.Session.ID, "device-a", due+1); err != nil {
		t.Fatalf("TouchLastSeen after the lock is free: %v", err)
	}
	if got := lastSeen("plugin_sessions", "session_id", issued.Session.ID); got != due+1 {
		t.Errorf("session last_seen_at_ms once the lock is free = %d, want %d", got, due+1)
	}
	if got := lastSeen("plugin_devices", "device_id", "device-a"); got != due+1 {
		t.Errorf("device last_seen_at_ms once the lock is free = %d, want %d", got, due+1)
	}

	// The skipped attempt left the pooled connection's busy timeout intact:
	// an ordinary writer still waits for a briefly held lock.
	if _, err := holder.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(100 * time.Millisecond)
		_, _ = holder.ExecContext(context.Background(), "ROLLBACK")
	}()
	if _, err := j.db.ExecContext(ctx, `UPDATE plugin_devices SET name = name WHERE device_id = 'device-a'`); err != nil {
		t.Errorf("ordinary write after a skipped touch = %v, want it to wait out a brief lock", err)
	}
}

// TestPluginDevicesListIncludesRevokedInDeterministicOrder pins GET
// /api/devices' storage contract: every Linked device, revoked included, in
// a stable order, with only safe timestamps.
func TestPluginDevicesListIncludesRevokedInDeterministicOrder(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	newTestAccount(t, j, "bob")
	seedDevice(t, j, "alice", "device-a")
	seedDevice(t, j, "alice", "device-b")
	seedDevice(t, j, "bob", "device-c")

	if err := alice.PluginDevices().Revoke(ctx, "device-a", 5_000); err != nil {
		t.Fatalf("Revoke: %v", err)
	}

	list, err := alice.PluginDevices().List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 2 || list[0].ID != "device-a" || list[1].ID != "device-b" {
		t.Fatalf("List = %+v, want [device-a(revoked), device-b]", list)
	}
	if list[0].RevokedAtMs == nil || *list[0].RevokedAtMs != 5_000 {
		t.Errorf("device-a RevokedAtMs = %v, want 5000", list[0].RevokedAtMs)
	}
	if list[1].RevokedAtMs != nil {
		t.Errorf("device-b RevokedAtMs = %v, want nil", list[1].RevokedAtMs)
	}

	// bob's device must never appear in alice's list.
	for _, d := range list {
		if d.ID == "device-c" {
			t.Fatalf("List leaked a foreign Account's device: %+v", list)
		}
	}
}

// TestPluginDevicesRevokeCascadesSessionsAndTokensButKeepsProvenance pins the
// central distinction: revoking a device tombstones every
// Plugin session minted for it, atomically, while
// keeping the device row (and its history) intact for a later re-approval.
func TestPluginDevicesRevokeCascadesSessionsAndTokensButKeepsProvenance(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	markVerifiedActive(t, j, "alice")
	issued := authenticatedSession(t, j, "alice", "device-a")

	if err := alice.PluginDevices().Revoke(ctx, "device-a", 5_000); err != nil {
		t.Fatalf("Revoke: %v", err)
	}

	if _, err := j.PluginCredentials().Authenticate(ctx, string(issued.AccessToken), 5_100); !errors.Is(err, ErrInvalidPluginAccessToken) {
		t.Errorf("Authenticate after device revoke = %v, want ErrInvalidPluginAccessToken", err)
	}

	var sessionRevoked sql.NullInt64
	if err := j.db.QueryRow(`SELECT revoked_at_ms FROM plugin_sessions WHERE session_id = ?`, issued.Session.ID).Scan(&sessionRevoked); err != nil {
		t.Fatalf("read session: %v", err)
	}
	if !sessionRevoked.Valid {
		t.Errorf("plugin session not revoked by device revocation")
	}

	list, err := alice.PluginDevices().List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].ID != "device-a" || list[0].RevokedAtMs == nil {
		t.Fatalf("device row not retained as a tombstone: %+v", list)
	}
}

// TestPluginDevicesRevokeIsOwnerScoped pins the ownership boundary and
// the contract that an already-revoked device is refused like a
// missing one, leaving its original tombstone in place.
func TestPluginDevicesRevokeIsOwnerScoped(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	newTestAccount(t, j, "bob")
	seedDevice(t, j, "alice", "device-a")
	seedDevice(t, j, "bob", "device-b")

	if err := alice.PluginDevices().Revoke(ctx, "device-b", 5_000); !errors.Is(err, ErrNoSuchLinkedDevice) {
		t.Fatalf("Revoke(foreign) = %v, want ErrNoSuchLinkedDevice", err)
	}
	if err := alice.PluginDevices().Revoke(ctx, "no-such-device", 5_000); !errors.Is(err, ErrNoSuchLinkedDevice) {
		t.Fatalf("Revoke(missing) = %v, want ErrNoSuchLinkedDevice", err)
	}

	if err := alice.PluginDevices().Revoke(ctx, "device-a", 5_000); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if err := alice.PluginDevices().Revoke(ctx, "device-a", 6_000); !errors.Is(err, ErrNoSuchLinkedDevice) {
		t.Fatalf("Revoke(already revoked) = %v, want ErrNoSuchLinkedDevice", err)
	}
	list, err := alice.PluginDevices().List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].RevokedAtMs == nil || *list[0].RevokedAtMs != 5_000 {
		t.Fatalf("double revoke moved the tombstone: %+v", list)
	}
}

// TestPluginDeviceRevocationFailuresRollBack pins failure injection for
// device revocation: an injected failure between
// the device tombstone and the session cascade rolls back the whole
// mutation.
func TestPluginDeviceRevocationFailuresRollBack(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	alice := newTestAccount(t, j, "alice")
	markVerifiedActive(t, j, "alice")
	issued := authenticatedSession(t, j, "alice", "device-a")

	failure := errors.New("injected write failure")
	previous := pluginDeviceWriteHook
	t.Cleanup(func() { pluginDeviceWriteHook = previous })
	pluginDeviceWriteHook = func(stage string) error {
		if stage == "sessions" {
			return failure
		}
		return nil
	}
	if err := alice.PluginDevices().Revoke(ctx, "device-a", 5_000); !errors.Is(err, failure) {
		t.Fatalf("Revoke with injected failure = %v, want %v", err, failure)
	}
	pluginDeviceWriteHook = previous

	var deviceRevoked sql.NullInt64
	if err := j.db.QueryRow(`SELECT revoked_at_ms FROM plugin_devices WHERE user_id = 'alice' AND device_id = 'device-a'`).Scan(&deviceRevoked); err != nil {
		t.Fatalf("read device: %v", err)
	}
	if deviceRevoked.Valid {
		t.Errorf("device revoked despite rolled-back transaction")
	}
	if n := countEventsOfType(t, j, EventTypePluginDeviceRevoked); n != 0 {
		t.Errorf("failed device deletion left %d revocation events", n)
	}
	if _, err := j.PluginCredentials().Authenticate(ctx, string(issued.AccessToken), 5_100); err != nil {
		t.Errorf("Authenticate after rolled-back device revoke = %v, want success", err)
	}
}
