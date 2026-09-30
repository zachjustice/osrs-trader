package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// TestPluginCredentialExchangeRotationAndReplayRevocation is the storage
// contract from schema.md step 05: exchanging an approved grant atomically
// consumes it and opens one credential family; one refresh rotation consumes
// its parent and records its child; replaying that spent parent ends the
// whole family while retaining the spent digest as replay evidence.
func TestPluginCredentialExchangeRotationAndReplayRevocation(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	seedDevice(t, j, "alice", "device-a")

	grants, err := j.DeviceAuthorizations([]byte("test-user-code-hash-key"))
	if err != nil {
		t.Fatalf("DeviceAuthorizations: %v", err)
	}
	issued, err := grants.Create(ctx, NewGrant{
		ClientID:            "flip-runelite",
		DeviceName:          "RuneLite",
		Scope:               "offers:write",
		PollIntervalSeconds: 5,
		NowMs:               1_000,
		ExpiresAtMs:         2_000,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := grants.Approve(ctx, ApproveGrant{
		PresentedUserCode: string(issued.UserCode),
		UserID:            auth.UserID("alice"),
		DeviceID:          "device-a",
		NowMs:             1_100,
	}); err != nil {
		t.Fatalf("Approve: %v", err)
	}

	credentials := j.PluginCredentials()
	exchanged, err := credentials.exchangeDeviceGrant(ctx, legacyExchangeGrant{
		PresentedDeviceCode: string(issued.DeviceCode),
		NowMs:               1_200,
		SessionExpiresAtMs:  10_000,
		RefreshExpiresAtMs:  9_000,
		AccessExpiresAtMs:   2_000,
	})
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if exchanged.Session.UserID != auth.UserID("alice") || exchanged.Session.DeviceID != "device-a" {
		t.Fatalf("Exchange session = %+v, want alice/device-a", exchanged.Session)
	}
	if _, err := grants.Consume(ctx, string(issued.DeviceCode), 1_201); !errors.Is(err, ErrGrantNotConsumable) {
		t.Fatalf("Consume after exchange error = %v, want ErrGrantNotConsumable", err)
	}

	rotated, err := credentials.Rotate(ctx, RotateRefresh{
		PresentedRefreshToken: string(exchanged.RefreshToken),
		NowMs:                 1_300,
		RefreshExpiresAtMs:    9_000,
		AccessExpiresAtMs:     2_100,
	})
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	if rotated.Session.ID != exchanged.Session.ID {
		t.Fatalf("Rotate session = %q, want %q", rotated.Session.ID, exchanged.Session.ID)
	}
	if rotated.RefreshToken == exchanged.RefreshToken || rotated.AccessToken == exchanged.AccessToken {
		t.Fatal("Rotate reused a bearer credential")
	}
	var childCreatedAtMs int64
	if err := j.db.QueryRow(`SELECT created_at_ms FROM plugin_refresh_tokens WHERE token_hash = ?`, string(rotated.RefreshToken.Hash())).Scan(&childCreatedAtMs); err != nil {
		t.Fatalf("read rotated refresh creation time: %v", err)
	}
	if childCreatedAtMs != 1_300 {
		t.Errorf("rotated refresh created_at_ms = %d, want 1300", childCreatedAtMs)
	}

	if _, err := credentials.Rotate(ctx, RotateRefresh{
		PresentedRefreshToken: string(exchanged.RefreshToken),
		NowMs:                 1_400,
		RefreshExpiresAtMs:    9_000,
		AccessExpiresAtMs:     2_200,
	}); !errors.Is(err, ErrInvalidPluginRefreshToken) {
		t.Fatalf("replayed Rotate error = %v, want ErrInvalidPluginRefreshToken", err)
	}

	var revokedAt int64
	if err := j.db.QueryRow(`SELECT revoked_at_ms FROM plugin_sessions WHERE session_id = ?`, exchanged.Session.ID).Scan(&revokedAt); err != nil {
		t.Fatalf("read revoked session: %v", err)
	}
	if revokedAt != 1_400 {
		t.Errorf("session revoked_at_ms = %d, want 1400", revokedAt)
	}
	var retained, revoked int
	if err := j.db.QueryRow(`SELECT count(*), count(revoked_at_ms) FROM plugin_refresh_tokens WHERE session_id = ?`, exchanged.Session.ID).Scan(&retained, &revoked); err != nil {
		t.Fatalf("read refresh lineage: %v", err)
	}
	if retained != 2 || revoked != 2 {
		t.Errorf("refresh lineage retained/revoked = %d/%d, want 2/2", retained, revoked)
	}
}

func TestPluginCredentialsRevokeOneFamily(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	newTestAccount(t, j, "bob")
	seedDevice(t, j, "alice", "device-a")
	issued := issueApprovedGrant(t, j, "alice", "device-a", 100, 2_000)
	exchanged, err := j.PluginCredentials().exchangeDeviceGrant(ctx, legacyExchangeGrant{
		PresentedDeviceCode: string(issued.DeviceCode),
		NowMs:               300,
		SessionExpiresAtMs:  1_000,
		RefreshExpiresAtMs:  900,
		AccessExpiresAtMs:   500,
	})
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if err := j.PluginCredentials().Revoke(ctx, RevokePluginSession{
		UserID: "alice", SessionID: exchanged.Session.ID, NowMs: 400,
	}); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	var revokedAt int64
	var reason sql.NullString
	if err := j.db.QueryRow(`SELECT revoked_at_ms, revoke_reason FROM plugin_sessions WHERE session_id = ?`, exchanged.Session.ID).Scan(&revokedAt, &reason); err != nil {
		t.Fatalf("read revoked session: %v", err)
	}
	if revokedAt != 400 || reason.Valid {
		t.Errorf("session revocation = (%d, %v), want (400, NULL)", revokedAt, reason)
	}
	var refreshes, revokedRefreshes int
	if err := j.db.QueryRow(`SELECT count(*), count(revoked_at_ms) FROM plugin_refresh_tokens WHERE session_id = ?`, exchanged.Session.ID).Scan(&refreshes, &revokedRefreshes); err != nil {
		t.Fatalf("read revoked refreshes: %v", err)
	}
	if refreshes != 1 || revokedRefreshes != 1 {
		t.Errorf("refreshes/revoked = %d/%d, want 1/1", refreshes, revokedRefreshes)
	}
	if err := j.PluginCredentials().Revoke(ctx, RevokePluginSession{UserID: "bob", SessionID: exchanged.Session.ID, NowMs: 500}); !errors.Is(err, ErrNoSuchPluginSession) {
		t.Fatalf("foreign Revoke error = %v, want ErrNoSuchPluginSession", err)
	}
	if err := j.db.QueryRow(`SELECT revoked_at_ms, revoke_reason FROM plugin_sessions WHERE session_id = ?`, exchanged.Session.ID).Scan(&revokedAt, &reason); err != nil {
		t.Fatalf("read session after foreign revoke: %v", err)
	}
	if revokedAt != 400 || reason.Valid {
		t.Errorf("foreign revoke changed session to (%d, %v), want (400, NULL)", revokedAt, reason)
	}
}

// TestPluginCredentialStorageRejectsUnreviewedJSONAndNeverPersistsBearers
// pins the schema contract's narrow library_data_json allowance. Step 05 has
// no reviewed library fields, so a sentinel passed through every available
// input is rejected before a write, while the successful credentials are
// visible only as one-way digests.
func TestPluginCredentialStorageRejectsUnreviewedJSONAndNeverPersistsBearers(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	seedDevice(t, j, "alice", "device-a")
	grants, err := j.DeviceAuthorizations([]byte("test-user-code-hash-key"))
	if err != nil {
		t.Fatalf("DeviceAuthorizations: %v", err)
	}
	secretSentinel := json.RawMessage(`{"credential":"must-never-reach-journal"}`)
	if _, err := grants.Create(ctx, NewGrant{ClientID: "client", DeviceName: "RuneLite", Scope: "offers:write", PollIntervalSeconds: 1, NowMs: 1, ExpiresAtMs: 100, LibraryData: secretSentinel}); !errors.Is(err, ErrGrantLibraryDataInvalid) {
		t.Fatalf("Create with unreviewed library data error = %v, want ErrGrantLibraryDataInvalid", err)
	}
	issued, err := grants.Create(ctx, NewGrant{ClientID: "client", DeviceName: "RuneLite", Scope: "offers:write", PollIntervalSeconds: 1, NowMs: 1, ExpiresAtMs: 100})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := grants.Approve(ctx, ApproveGrant{PresentedUserCode: string(issued.UserCode), UserID: "alice", DeviceID: "device-a", NowMs: 2}); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	credentials := j.PluginCredentials()
	if _, err := credentials.exchangeDeviceGrant(ctx, legacyExchangeGrant{PresentedDeviceCode: string(issued.DeviceCode), NowMs: 3, SessionExpiresAtMs: 90, RefreshExpiresAtMs: 80, AccessExpiresAtMs: 10, RefreshLibraryData: secretSentinel}); !errors.Is(err, ErrPluginCredentialData) {
		t.Fatalf("Exchange with unreviewed library data error = %v, want ErrPluginCredentialData", err)
	}
	exchanged, err := credentials.exchangeDeviceGrant(ctx, legacyExchangeGrant{PresentedDeviceCode: string(issued.DeviceCode), NowMs: 3, SessionExpiresAtMs: 90, RefreshExpiresAtMs: 80, AccessExpiresAtMs: 10})
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if _, err := credentials.Rotate(ctx, RotateRefresh{PresentedRefreshToken: string(exchanged.RefreshToken), NowMs: 4, RefreshExpiresAtMs: 80, AccessExpiresAtMs: 10, AccessLibraryData: secretSentinel}); !errors.Is(err, ErrPluginCredentialData) {
		t.Fatalf("Rotate with unreviewed library data error = %v, want ErrPluginCredentialData", err)
	}

	for _, plaintext := range []string{string(issued.DeviceCode), string(issued.UserCode), string(exchanged.RefreshToken), string(exchanged.AccessToken), "must-never-reach-journal"} {
		var stored string
		if err := j.db.QueryRow(`SELECT group_concat(value, '|') FROM (
			SELECT device_code_hash AS value FROM device_authorizations
			UNION ALL SELECT user_code_hash FROM device_authorizations
			UNION ALL SELECT library_data_json FROM device_authorizations
			UNION ALL SELECT token_hash FROM plugin_refresh_tokens
			UNION ALL SELECT parent_token_hash FROM plugin_refresh_tokens
			UNION ALL SELECT library_data_json FROM plugin_refresh_tokens
			UNION ALL SELECT token_hash FROM plugin_access_tokens
			UNION ALL SELECT library_data_json FROM plugin_access_tokens
		)`).Scan(&stored); err != nil {
			t.Fatalf("read stored credential material: %v", err)
		}
		if strings.Contains(stored, plaintext) {
			t.Errorf("stored credential material contains plaintext %q", plaintext)
		}
	}
}

// TestPluginCredentialTransitionsHaveOneWinnerAcrossConnections exercises
// the real multi-process shape: two independently opened journals race on
// the same grant and then on the same refresh credential. Each operation has
// one durable winner; the refresh loser commits the family tombstone.
func TestPluginCredentialTransitionsHaveOneWinnerAcrossConnections(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	seedDevice(t, j, "alice", "device-a")
	key := []byte("test-user-code-hash-key")
	grants, err := j.DeviceAuthorizations(key)
	if err != nil {
		t.Fatalf("DeviceAuthorizations: %v", err)
	}
	issued, err := grants.Create(ctx, NewGrant{ClientID: "client", DeviceName: "RuneLite", Scope: "offers:write", PollIntervalSeconds: 1, NowMs: 100, ExpiresAtMs: 2_000})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	other, err := Open(j.JournalPath)
	if err != nil {
		t.Fatalf("second Open: %v", err)
	}
	defer other.Close()
	otherGrants, err := other.DeviceAuthorizations(key)
	if err != nil {
		t.Fatalf("second DeviceAuthorizations: %v", err)
	}

	approveResults := make(chan error, 2)
	var start sync.WaitGroup
	start.Add(1)
	for _, repo := range []*DeviceAuthorizations{grants, otherGrants} {
		go func(repo *DeviceAuthorizations) {
			start.Wait()
			_, err := repo.Approve(ctx, ApproveGrant{PresentedUserCode: string(issued.UserCode), UserID: "alice", DeviceID: "device-a", NowMs: 200})
			approveResults <- err
		}(repo)
	}
	start.Done()
	var approved int
	for range 2 {
		if err := <-approveResults; err == nil {
			approved++
		} else if !errors.Is(err, ErrGrantNotDecidable) {
			t.Fatalf("concurrent Approve error = %v", err)
		}
	}
	if approved != 1 {
		t.Fatalf("concurrent approvals = %d successes, want 1", approved)
	}

	credentials := j.PluginCredentials()
	type exchangeResult struct {
		issued IssuedPluginSession
		err    error
	}
	exchangeResults := make(chan exchangeResult, 2)
	start.Add(1)
	for _, repo := range []*PluginCredentials{credentials, other.PluginCredentials()} {
		go func(repo *PluginCredentials) {
			start.Wait()
			exchanged, err := repo.exchangeDeviceGrant(ctx, legacyExchangeGrant{PresentedDeviceCode: string(issued.DeviceCode), NowMs: 300, SessionExpiresAtMs: 5_000, RefreshExpiresAtMs: 4_000, AccessExpiresAtMs: 1_000})
			exchangeResults <- exchangeResult{issued: exchanged, err: err}
		}(repo)
	}
	start.Done()
	var exchanged IssuedPluginSession
	var exchanges int
	for range 2 {
		result := <-exchangeResults
		if result.err == nil {
			exchanges++
			exchanged = result.issued
		} else if !errors.Is(result.err, ErrGrantNotConsumable) {
			t.Fatalf("concurrent Exchange error = %v", result.err)
		}
	}
	if exchanges != 1 {
		t.Fatalf("concurrent exchanges = %d successes, want 1", exchanges)
	}
	rotateResults := make(chan error, 2)
	start.Add(1)
	for _, repo := range []*PluginCredentials{credentials, other.PluginCredentials()} {
		go func(repo *PluginCredentials) {
			start.Wait()
			_, err := repo.Rotate(ctx, RotateRefresh{PresentedRefreshToken: string(exchanged.RefreshToken), NowMs: 400, RefreshExpiresAtMs: 4_000, AccessExpiresAtMs: 1_100})
			rotateResults <- err
		}(repo)
	}
	start.Done()
	var rotated int
	for range 2 {
		if err := <-rotateResults; err == nil {
			rotated++
		} else if !errors.Is(err, ErrInvalidPluginRefreshToken) {
			t.Fatalf("concurrent Rotate error = %v", err)
		}
	}
	if rotated != 1 {
		t.Fatalf("concurrent rotations = %d successes, want 1", rotated)
	}

	if err := other.Close(); err != nil {
		t.Fatalf("close second journal: %v", err)
	}
	reopened, err := Open(j.JournalPath)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	var sessionRevoked, refreshes, used int
	if err := reopened.db.QueryRow(`SELECT count(revoked_at_ms) FROM plugin_sessions WHERE session_id = ?`, exchanged.Session.ID).Scan(&sessionRevoked); err != nil {
		t.Fatalf("read reopened session: %v", err)
	}
	if err := reopened.db.QueryRow(`SELECT count(*), count(used_at_ms) FROM plugin_refresh_tokens WHERE session_id = ?`, exchanged.Session.ID).Scan(&refreshes, &used); err != nil {
		t.Fatalf("read reopened refresh lineage: %v", err)
	}
	if sessionRevoked != 1 || refreshes != 2 || used != 1 {
		t.Errorf("durable race outcome session-revoked/refreshes/used = %d/%d/%d, want 1/2/1", sessionRevoked, refreshes, used)
	}
}

// TestPluginCredentialExchangeRollsGrantBackAfterConsumption proves the
// grant and the family are one durable operation. The injected trigger fires
// while Exchange is inserting its session, after it has consumed the grant;
// the failed transaction must leave both the grant and all family tables
// untouched.
func TestPluginCredentialExchangeRollsGrantBackAfterConsumption(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	seedDevice(t, j, "alice", "device-a")
	grants, err := j.DeviceAuthorizations([]byte("test-user-code-hash-key"))
	if err != nil {
		t.Fatalf("DeviceAuthorizations: %v", err)
	}
	issued, err := grants.Create(ctx, NewGrant{ClientID: "client", DeviceName: "RuneLite", Scope: "offers:write", PollIntervalSeconds: 1, NowMs: 100, ExpiresAtMs: 1_000})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := grants.Approve(ctx, ApproveGrant{PresentedUserCode: string(issued.UserCode), UserID: "alice", DeviceID: "device-a", NowMs: 200}); err != nil {
		t.Fatalf("Approve: %v", err)
	}

	if _, err := j.db.Exec(`CREATE TRIGGER fail_plugin_session_insert BEFORE INSERT ON plugin_sessions
		BEGIN SELECT RAISE(ABORT, 'injected session failure'); END`); err != nil {
		t.Fatalf("install failure trigger: %v", err)
	}
	if _, err := j.PluginCredentials().exchangeDeviceGrant(ctx, legacyExchangeGrant{
		PresentedDeviceCode: string(issued.DeviceCode), NowMs: 300,
		SessionExpiresAtMs: 900, RefreshExpiresAtMs: 800, AccessExpiresAtMs: 400,
	}); err == nil {
		t.Fatal("Exchange with injected post-consumption failure succeeded")
	}
	var status string
	var consumedAtMs sql.NullInt64
	if err := j.db.QueryRow(`SELECT status, consumed_at_ms FROM device_authorizations WHERE authorization_id = ?`, issued.AuthorizationID).Scan(&status, &consumedAtMs); err != nil {
		t.Fatalf("read grant after failed exchange: %v", err)
	}
	if status != string(GrantApproved) || consumedAtMs.Valid {
		t.Errorf("grant after failed exchange = (%q, %v), want (approved, NULL)", status, consumedAtMs)
	}
	for _, table := range []string{"plugin_sessions", "plugin_refresh_tokens", "plugin_access_tokens"} {
		var count int
		if err := j.db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&count); err != nil {
			t.Fatalf("count %s after failed exchange: %v", table, err)
		}
		if count != 0 {
			t.Errorf("%s rows after failed exchange = %d, want 0", table, count)
		}
	}
	if _, err := grants.Consume(ctx, string(issued.DeviceCode), 301); err != nil {
		t.Fatalf("Consume after rejected exchange: %v; grant was not rolled back", err)
	}
}

func issueApprovedGrant(t *testing.T, j *Journal, userID auth.UserID, deviceID string, nowMs, expiresAtMs int64) IssuedGrant {
	t.Helper()
	grants, err := j.DeviceAuthorizations([]byte("test-user-code-hash-key"))
	if err != nil {
		t.Fatalf("DeviceAuthorizations: %v", err)
	}
	issued, err := grants.Create(context.Background(), NewGrant{ClientID: "client", DeviceName: "RuneLite", Scope: "offers:write", PollIntervalSeconds: 1, NowMs: nowMs, ExpiresAtMs: expiresAtMs})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := grants.Approve(context.Background(), ApproveGrant{PresentedUserCode: string(issued.UserCode), UserID: userID, DeviceID: deviceID, NowMs: nowMs + 1}); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	return issued
}

// TestDeviceAuthorizationsCopiesUserCodeHashKey pins that the repository owns
// its HMAC key rather than aliasing the caller's buffer. A caller that zeroes
// or reuses the slice it passed must not change what this instance hashes
// with: Create and Approve would otherwise key user_code_hash differently and
// strand every pending grant as permanently unapprovable.
func TestDeviceAuthorizationsCopiesUserCodeHashKey(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	seedDevice(t, j, "alice", "device-a")

	key := []byte("test-user-code-hash-key")
	grants, err := j.DeviceAuthorizations(key)
	if err != nil {
		t.Fatalf("DeviceAuthorizations: %v", err)
	}
	issued, err := grants.Create(ctx, NewGrant{
		ClientID: "client", DeviceName: "RuneLite", Scope: "offers:write",
		PollIntervalSeconds: 1, NowMs: 1_000, ExpiresAtMs: 2_000,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// The caller reuses its buffer for the next key. An aliasing repository
	// would now hash with these bytes instead.
	for i := range key {
		key[i] = 0
	}

	if _, err := grants.Approve(ctx, ApproveGrant{
		PresentedUserCode: string(issued.UserCode),
		UserID:            auth.UserID("alice"),
		DeviceID:          "device-a",
		NowMs:             1_100,
	}); err != nil {
		t.Fatalf("Approve after caller mutated its key buffer: %v; the key was aliased, not copied", err)
	}
}

// TestConsumeRefusesGrantWhoseAccountOrDeviceDiedAfterApproval pins the
// liveness half of ErrGrantNotConsumable. Approval and exchange are separate
// moments, so a grant approved while both were live can be presented after an
// Account is disabled or a device revoked; consuming it would mint a fresh
// Plugin credential family and re-establish exactly the access that disable
// or revoke ended.
func TestConsumeRefusesGrantWhoseAccountOrDeviceDiedAfterApproval(t *testing.T) {
	ctx := context.Background()

	for _, tc := range []struct {
		name string
		kill func(t *testing.T, j *Journal)
	}{
		{
			name: "account disabled after approval",
			kill: func(t *testing.T, j *Journal) {
				t.Helper()
				if _, err := j.db.Exec(`UPDATE users SET status = 'disabled' WHERE user_id = 'alice'`); err != nil {
					t.Fatalf("disable account: %v", err)
				}
			},
		},
		{
			name: "device revoked after approval",
			kill: func(t *testing.T, j *Journal) {
				t.Helper()
				if _, err := j.db.Exec(`UPDATE plugin_devices SET revoked_at_ms = 1_150 WHERE device_id = 'device-a'`); err != nil {
					t.Fatalf("revoke device: %v", err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := newTestJournal(t)
			newTestAccount(t, j, "alice")
			seedDevice(t, j, "alice", "device-a")

			issued := issueApprovedGrant(t, j, auth.UserID("alice"), "device-a", 1_000, 2_000)
			tc.kill(t, j)

			grants, err := j.DeviceAuthorizations([]byte("test-user-code-hash-key"))
			if err != nil {
				t.Fatalf("DeviceAuthorizations: %v", err)
			}
			if _, err := grants.Consume(ctx, string(issued.DeviceCode), 1_200); !errors.Is(err, ErrGrantNotConsumable) {
				t.Fatalf("Consume error = %v, want ErrGrantNotConsumable", err)
			}

			// The refusal must leave the grant approved rather than burning
			// it: nothing was authorized, so nothing was spent.
			var status string
			if err := j.db.QueryRow(
				`SELECT status FROM device_authorizations WHERE device_code_hash = ?`,
				string(auth.DeviceCode(issued.DeviceCode).Hash()),
			).Scan(&status); err != nil {
				t.Fatalf("read grant status: %v", err)
			}
			if status != string(GrantApproved) {
				t.Errorf("grant status after refused consume = %q, want %q", status, GrantApproved)
			}

			// Exchange shares consumeApprovedGrant, so it must refuse too --
			// otherwise the liveness test would only guard the standalone door.
			if _, err := j.PluginCredentials().exchangeDeviceGrant(ctx, legacyExchangeGrant{
				PresentedDeviceCode: string(issued.DeviceCode),
				NowMs:               1_200,
				SessionExpiresAtMs:  10_000,
				RefreshExpiresAtMs:  9_000,
				AccessExpiresAtMs:   2_000,
			}); !errors.Is(err, ErrGrantNotConsumable) {
				t.Fatalf("Exchange error = %v, want ErrGrantNotConsumable", err)
			}
			var families int
			if err := j.db.QueryRow(`SELECT count(*) FROM plugin_sessions`).Scan(&families); err != nil {
				t.Fatalf("count plugin sessions: %v", err)
			}
			if families != 0 {
				t.Errorf("plugin_sessions rows after refused exchange = %d, want 0", families)
			}
		})
	}
}

// TestEveryRevokingTransitionEndsAnApprovedDeviceGrant pins the credential
// family a lifecycle change would otherwise miss.
//
// Revoking an Account's sessions and refresh lineages ends every Plugin
// family that EXISTS, but an approved-and-unexchanged grant is a bearer
// credential holding the right to mint a brand new one, and nothing about a
// password reset disables the Account or revokes the linked device -- so
// consumeApprovedGrant's liveness test would still pass and the holder of
// that device code could trade it for a fresh session after the reset. All
// three revoking transitions are covered because the registry is what makes
// them agree: a family reachable through one of them but not the others
// would be a hole in exactly one lifecycle path.
func TestEveryRevokingTransitionEndsAnApprovedDeviceGrant(t *testing.T) {
	ctx := context.Background()

	for _, tc := range []struct {
		name   string
		revoke func(t *testing.T, j *Journal, nowMs int64)
	}{
		{
			name: "password reset",
			revoke: func(t *testing.T, j *Journal, nowMs int64) {
				t.Helper()
				actions := j.AccountActions()
				reset := mustIssue(t, actions, NewAction{UserID: "alice", Purpose: auth.ActionResetPassword, NowMs: 1_000})
				if _, err := actions.Redeem(ctx, auth.ActionResetPassword, string(reset.Token), nowMs,
					RevokingEveryCredential{
						Mutation: ReplacePasswordHash{Hash: "new"},
						Event:    EventTypeAccountPasswordReset,
					}); err != nil {
					t.Fatalf("Redeem reset: %v", err)
				}
			},
		},
		{
			name: "password change",
			revoke: func(t *testing.T, j *Journal, nowMs int64) {
				t.Helper()
				if err := j.Accounts().ChangePassword(ctx, PasswordChange{
					UserID: "alice", ExpectedHash: "old", NewHash: "new", NowMs: nowMs,
				}); err != nil {
					t.Fatalf("ChangePassword: %v", err)
				}
			},
		},
		{
			name: "confirmed email change",
			revoke: func(t *testing.T, j *Journal, nowMs int64) {
				t.Helper()
				actions := j.AccountActions()
				change := mustIssue(t, actions, NewAction{UserID: "alice", Purpose: auth.ActionChangeEmail,
					Target: verifyTarget(t, "new@example.com"), NowMs: 1_000})
				if _, err := actions.Redeem(ctx, auth.ActionChangeEmail, string(change.Token), nowMs,
					RevokingEveryCredential{
						Mutation: ReplaceEmailWithTarget{},
						Event:    EventTypeAccountEmailChanged,
					}); err != nil {
					t.Fatalf("Redeem email change: %v", err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const revokedAtMs = int64(5_000)
			j := newTestJournal(t)
			newTestAccount(t, j, "alice")
			seedDevice(t, j, "alice", "device-a")
			if _, err := j.db.Exec(
				`INSERT INTO password_credentials (user_id, password_hash, changed_at_ms) VALUES ('alice', 'old', 1)`,
			); err != nil {
				t.Fatalf("seed password credential: %v", err)
			}

			issued := issueApprovedGrant(t, j, auth.UserID("alice"), "device-a", 1_000, 900_000)
			tc.revoke(t, j, revokedAtMs)

			// The Account is still active and the device still unrevoked, so
			// only the grant's own tombstone can refuse this.
			if _, err := j.PluginCredentials().exchangeDeviceGrant(ctx, legacyExchangeGrant{
				PresentedDeviceCode: string(issued.DeviceCode),
				NowMs:               revokedAtMs + 1,
				SessionExpiresAtMs:  100_000,
				RefreshExpiresAtMs:  90_000,
				AccessExpiresAtMs:   20_000,
			}); !errors.Is(err, ErrGrantNotConsumable) {
				t.Fatalf("Exchange after %s = %v, want ErrGrantNotConsumable", tc.name, err)
			}
			var sessions int
			if err := j.db.QueryRow(`SELECT count(*) FROM plugin_sessions`).Scan(&sessions); err != nil {
				t.Fatalf("count plugin sessions: %v", err)
			}
			if sessions != 0 {
				t.Errorf("plugin_sessions rows after %s = %d, want 0", tc.name, sessions)
			}

			var status string
			if err := j.db.QueryRow(
				`SELECT status FROM device_authorizations WHERE user_id = 'alice'`,
			).Scan(&status); err != nil {
				t.Fatalf("read grant status: %v", err)
			}
			if status != string(GrantDenied) {
				t.Errorf("grant status after %s = %q, want %q", tc.name, status, GrantDenied)
			}
		})
	}
}

// TestEveryRevokingTransitionEndsALivePluginSession is issue #96's positive
// proof: the three lifecycle changes that already redeem through
// RevokingEveryCredential (password reset, password change, confirmed email
// change) close an ALREADY-ESTABLISHED Plugin session and its refresh
// digest, not only a still-pending device grant
// (TestEveryRevokingTransitionEndsAnApprovedDeviceGrant covers that half).
// It runs against the real, default credentialFamilyRevokers registry --
// nothing substituted -- so a regression that dropped pluginRefreshFamily
// from the registry, or broke its SQL, would fail here even though every
// other family-focused test still passed.
func TestEveryRevokingTransitionEndsALivePluginSession(t *testing.T) {
	ctx := context.Background()

	for _, tc := range []struct {
		name   string
		revoke func(t *testing.T, j *Journal, nowMs int64)
	}{
		{
			name: "password reset",
			revoke: func(t *testing.T, j *Journal, nowMs int64) {
				t.Helper()
				actions := j.AccountActions()
				reset := mustIssue(t, actions, NewAction{UserID: "alice", Purpose: auth.ActionResetPassword, NowMs: 1_000})
				if _, err := actions.Redeem(ctx, auth.ActionResetPassword, string(reset.Token), nowMs,
					RevokingEveryCredential{
						Mutation: ReplacePasswordHash{Hash: "new"},
						Event:    EventTypeAccountPasswordReset,
					}); err != nil {
					t.Fatalf("Redeem reset: %v", err)
				}
			},
		},
		{
			name: "password change",
			revoke: func(t *testing.T, j *Journal, nowMs int64) {
				t.Helper()
				if err := j.Accounts().ChangePassword(ctx, PasswordChange{
					UserID: "alice", ExpectedHash: "old", NewHash: "new", NowMs: nowMs,
				}); err != nil {
					t.Fatalf("ChangePassword: %v", err)
				}
			},
		},
		{
			name: "confirmed email change",
			revoke: func(t *testing.T, j *Journal, nowMs int64) {
				t.Helper()
				actions := j.AccountActions()
				change := mustIssue(t, actions, NewAction{UserID: "alice", Purpose: auth.ActionChangeEmail,
					Target: verifyTarget(t, "new@example.com"), NowMs: 1_000})
				if _, err := actions.Redeem(ctx, auth.ActionChangeEmail, string(change.Token), nowMs,
					RevokingEveryCredential{
						Mutation: ReplaceEmailWithTarget{},
						Event:    EventTypeAccountEmailChanged,
					}); err != nil {
					t.Fatalf("Redeem email change: %v", err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const revokedAtMs = int64(5_000)
			j := newTestJournal(t)
			newTestAccount(t, j, "alice")
			seedDevice(t, j, "alice", "device-a")
			if _, err := j.db.Exec(
				`INSERT INTO password_credentials (user_id, password_hash, changed_at_ms) VALUES ('alice', 'old', 1)`,
			); err != nil {
				t.Fatalf("seed password credential: %v", err)
			}
			if _, err := j.db.Exec(`UPDATE users SET email_verified_at_ms = 1 WHERE user_id = 'alice'`); err != nil {
				t.Fatalf("verify email: %v", err)
			}

			issued := issueApprovedGrant(t, j, auth.UserID("alice"), "device-a", 1_000, 900_000)
			exchanged, err := j.PluginCredentials().exchangeDeviceGrant(ctx, legacyExchangeGrant{
				PresentedDeviceCode: string(issued.DeviceCode),
				NowMs:               1_500,
				SessionExpiresAtMs:  800_000,
				RefreshExpiresAtMs:  700_000,
				AccessExpiresAtMs:   600_000,
			})
			if err != nil {
				t.Fatalf("exchange device grant: %v", err)
			}
			if _, err := j.PluginCredentials().Authenticate(ctx, string(exchanged.AccessToken), 2_000); err != nil {
				t.Fatalf("Authenticate before %s = %v, want success", tc.name, err)
			}

			tc.revoke(t, j, revokedAtMs)

			if _, err := j.PluginCredentials().Authenticate(ctx, string(exchanged.AccessToken), revokedAtMs+1); !errors.Is(err, ErrInvalidPluginAccessToken) {
				t.Fatalf("Authenticate after %s = %v, want ErrInvalidPluginAccessToken", tc.name, err)
			}
			var sessionRevokedAtMs sql.NullInt64
			if err := j.db.QueryRow(`SELECT revoked_at_ms FROM plugin_sessions WHERE session_id = ?`, exchanged.Session.ID).Scan(&sessionRevokedAtMs); err != nil {
				t.Fatalf("read plugin session: %v", err)
			}
			if !sessionRevokedAtMs.Valid || sessionRevokedAtMs.Int64 != revokedAtMs {
				t.Errorf("plugin session revoked_at_ms after %s = %v, want %d", tc.name, sessionRevokedAtMs, revokedAtMs)
			}
			var refreshRevokedAtMs sql.NullInt64
			if err := j.db.QueryRow(`SELECT revoked_at_ms FROM plugin_refresh_tokens WHERE session_id = ?`, exchanged.Session.ID).Scan(&refreshRevokedAtMs); err != nil {
				t.Fatalf("read plugin refresh token: %v", err)
			}
			if !refreshRevokedAtMs.Valid || refreshRevokedAtMs.Int64 != revokedAtMs {
				t.Errorf("plugin refresh token revoked_at_ms after %s = %v, want %d", tc.name, refreshRevokedAtMs, revokedAtMs)
			}
		})
	}
}

// TestAForcedPluginRevokerFailureRollsBackTheWholeChange is the real-SQL
// counterpart to revocation_test.go's TestAFailingRevokerRollsBackTheWholeCredentialChange,
// which only ever substitutes a fake in that slot. Here pluginRefreshFamily
// itself is the one that fails -- a trigger makes its UPDATE against
// plugin_sessions abort -- so the whole credential change, including the
// browser session family that already ran earlier in the SAME registry
// pass, must roll back too. Nothing may distinguish "the Plugin family
// failed" from any other family's failure at the transaction boundary.
func TestAForcedPluginRevokerFailureRollsBackTheWholeChange(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	seedDevice(t, j, "alice", "device-a")
	if _, err := j.db.Exec(
		`INSERT INTO password_credentials (user_id, password_hash, changed_at_ms) VALUES ('alice', 'old', 1)`,
	); err != nil {
		t.Fatalf("seed password credential: %v", err)
	}
	if _, err := j.db.Exec(`UPDATE users SET email_verified_at_ms = 1 WHERE user_id = 'alice'`); err != nil {
		t.Fatalf("verify email: %v", err)
	}
	const farFuture = int64(999_999_999_999)
	browserSession := seedSession(t, j, "alice", "alice-browser", 1_000, farFuture)

	issued := issueApprovedGrant(t, j, auth.UserID("alice"), "device-a", 1_000, 900_000)
	exchanged, err := j.PluginCredentials().exchangeDeviceGrant(ctx, legacyExchangeGrant{
		PresentedDeviceCode: string(issued.DeviceCode),
		NowMs:               1_500,
		SessionExpiresAtMs:  800_000,
		RefreshExpiresAtMs:  700_000,
		AccessExpiresAtMs:   600_000,
	})
	if err != nil {
		t.Fatalf("exchange device grant: %v", err)
	}

	if _, err := j.db.Exec(`CREATE TRIGGER fail_plugin_session_revoke BEFORE UPDATE OF revoked_at_ms ON plugin_sessions
		BEGIN SELECT RAISE(ABORT, 'injected plugin revoker failure'); END`); err != nil {
		t.Fatalf("install failure trigger: %v", err)
	}

	actions := j.AccountActions()
	reset := mustIssue(t, actions, NewAction{UserID: "alice", Purpose: auth.ActionResetPassword, NowMs: 1_000})
	if _, err := actions.Redeem(ctx, auth.ActionResetPassword, string(reset.Token), 2_000,
		RevokingEveryCredential{
			Mutation: ReplacePasswordHash{Hash: "new"},
			Event:    EventTypeAccountPasswordReset,
		}); err == nil {
		t.Fatal("Redeem with an injected Plugin revoker failure succeeded")
	}

	if got := passwordHash(t, j, "alice"); got != "old" {
		t.Errorf("password hash = %q, want unchanged: a failed Plugin revocation committed the credential change", got)
	}
	if revokedAtMs := sessionRevokedAtMs(t, j, browserSession); revokedAtMs.Valid {
		t.Errorf("browser session revoked_at_ms = %v, want null: an earlier family's revocation survived the Plugin family's failure", revokedAtMs)
	}
	if _, err := j.PluginCredentials().Authenticate(ctx, string(exchanged.AccessToken), 2_100); err != nil {
		t.Fatalf("Authenticate after the rolled-back reset = %v, want success: the Plugin session must still be live", err)
	}
	if got := countEventsOfType(t, j, string(EventTypeAccountPasswordReset)); got != 0 {
		t.Errorf("%d lifecycle events survived a failed Plugin revocation, want 0", got)
	}
}
