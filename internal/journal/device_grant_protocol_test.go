package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// This file is the durable evidence issue #88 asked an OAuth-library adapter
// to produce, redirected at the storage layer that will carry the
// hand-rolled RFC 8628 implementation instead. The library gate failed (see
// docs/device-grant-library-review.md), so there is no adapter to test; what
// transfers unchanged is everything the adapter's integration test was
// supposed to PROVE about persistence:
//
//   - the whole grant-to-rotation sequence driven once, end to end, over
//     multiple physical connections and a controllable clock, with the
//     deterministic token source internal/auth's
//     TestDeviceCredentialsAndDigestsAreReproducibleFromAFixedEntropySource
//     pins;
//   - that no stored column ANYWHERE in journal.db holds a raw device code,
//     user code, access token or refresh token;
//   - that the four step-05 tables persist an explicitly enumerated set of
//     non-secret protocol fields and nothing else, so widening that set --
//     with a client secret, a request body, an email address, a cookie, an
//     Authorization header, or any other convenient extra -- fails a test
//     rather than passing review unnoticed.
//
// The tests below are also where this ticket records the storage-shape
// finding the token endpoint has to act on: `Consume` deliberately collapses
// every unconsumable reason into one error, so the endpoint cannot report RFC
// 8628's distinct answers from it. That one is pinned as a test rather than
// left as prose. The other finding cannot be -- nothing here looks a Plugin
// access token up, and the absence of a method is not testable -- so bearer
// validation is recorded in the review document instead.

// protocolClock is the controllable clock these tests drive the protocol
// with. Every journal entry point takes its instant as an explicit argument,
// so a fake clock is a counter rather than an injected interface -- and a
// test can put a grant a fortnight past its expiry without sleeping.
type protocolClock struct{ nowMs int64 }

func (c *protocolClock) advance(ms int64) int64 { c.nowMs += ms; return c.nowMs }

const (
	// protocolEpochMs is an arbitrary fixed Unix-millisecond instant; the
	// tests assert on offsets from it, never on wall-clock time.
	protocolEpochMs = int64(1_700_000_000_000)
	// grantLifetimeMs, accessLifetimeMs and familyLifetimeMs are the
	// contract's lifetimes (api.md: ten-minute grant, ten-minute access
	// token, thirty-day refresh family). They live in the test because
	// choosing them is the ENDPOINT's job -- this storage layer stores the
	// instants it is given and invents no policy (see NewGrant's doc
	// comment).
	grantLifetimeMs  = int64(10 * 60 * 1000)
	accessLifetimeMs = int64(10 * 60 * 1000)
	familyLifetimeMs = int64(30 * 24 * 60 * 60 * 1000)

	protocolUserCodeKey = "device-grant-user-code-hmac-key"
	protocolClientID    = "flip-runelite"
	protocolDeviceName  = "RuneLite"
	protocolScope       = "recommendations:read trades:read offers:write decisions:write"
)

// TestDeviceGrantProtocolDriveAcrossConnections drives one grant through
// every transition the RFC 8628 shape needs -- creation, a poll before any
// decision, Browser approval, exchange, refresh rotation, replay of the spent
// parent -- with each step issued through a DIFFERENT open journal. Two
// independently opened Journals are two independent connection pools, which
// is the shape that actually ships: `flip web` and a CLI invocation reach one
// journal.db at once, so a transition that were only visible to the pool that
// wrote it would be a live defect rather than a test artifact.
func TestDeviceGrantProtocolDriveAcrossConnections(t *testing.T) {
	ctx := context.Background()
	plugin := newTestJournal(t)
	newTestAccount(t, plugin, "alice")
	seedDevice(t, plugin, "alice", "device-a")

	// browser is a second pool over the same file: the approval half of the
	// flow never shares a connection with the polling half.
	browser, err := Open(plugin.JournalPath)
	if err != nil {
		t.Fatalf("Open second journal: %v", err)
	}
	t.Cleanup(func() { browser.Close() })

	clock := &protocolClock{nowMs: protocolEpochMs}
	pluginGrants, err := plugin.DeviceAuthorizations([]byte(protocolUserCodeKey))
	if err != nil {
		t.Fatalf("DeviceAuthorizations: %v", err)
	}
	browserGrants, err := browser.DeviceAuthorizations([]byte(protocolUserCodeKey))
	if err != nil {
		t.Fatalf("DeviceAuthorizations (browser): %v", err)
	}

	issued, err := pluginGrants.Create(ctx, NewGrant{
		ClientID:            protocolClientID,
		DeviceName:          protocolDeviceName,
		Scope:               protocolScope,
		PollIntervalSeconds: 5,
		NowMs:               clock.nowMs,
		ExpiresAtMs:         clock.nowMs + grantLifetimeMs,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if issued.Status != GrantPending || issued.UserID != "" || issued.DeviceID != "" {
		t.Fatalf("created grant = %+v, want pending with no resolved owner", issued.Grant)
	}

	// A poll before any decision: the grant is not consumable yet, and the
	// Plugin holding the device code learns nothing else.
	if _, err := pluginGrants.Consume(ctx, string(issued.DeviceCode), clock.advance(5_000)); !errors.Is(err, ErrGrantNotConsumable) {
		t.Fatalf("Consume while pending = %v, want ErrGrantNotConsumable", err)
	}

	approved, err := browserGrants.Approve(ctx, ApproveGrant{
		PresentedUserCode: string(issued.UserCode),
		UserID:            auth.UserID("alice"),
		DeviceID:          "device-a",
		NowMs:             clock.advance(25_000),
	})
	if err != nil {
		t.Fatalf("Approve through the browser pool: %v", err)
	}
	if approved.AuthorizationID != issued.AuthorizationID {
		t.Fatalf("Approve resolved %q, want the created grant %q", approved.AuthorizationID, issued.AuthorizationID)
	}

	exchangeAtMs := clock.advance(30_000)
	exchanged, err := plugin.PluginCredentials().Exchange(ctx, ExchangeGrant{
		PresentedDeviceCode: string(issued.DeviceCode),
		NowMs:               exchangeAtMs,
		SessionExpiresAtMs:  exchangeAtMs + familyLifetimeMs,
		RefreshExpiresAtMs:  exchangeAtMs + familyLifetimeMs,
		AccessExpiresAtMs:   exchangeAtMs + accessLifetimeMs,
	})
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}

	rotateAtMs := clock.advance(60_000)
	rotated, err := browser.PluginCredentials().Rotate(ctx, RotateRefresh{
		PresentedRefreshToken: string(exchanged.RefreshToken),
		NowMs:                 rotateAtMs,
		RefreshExpiresAtMs:    exchangeAtMs + familyLifetimeMs,
		AccessExpiresAtMs:     rotateAtMs + accessLifetimeMs,
	})
	if err != nil {
		t.Fatalf("Rotate through the browser pool: %v", err)
	}
	if rotated.Session.ID != exchanged.Session.ID {
		t.Fatalf("Rotate opened session %q, want the exchanged family %q", rotated.Session.ID, exchanged.Session.ID)
	}

	// Replaying the spent parent ends the family, and the ending is durable
	// through a THIRD pool that never saw any of the writes above.
	if _, err := plugin.PluginCredentials().Rotate(ctx, RotateRefresh{
		PresentedRefreshToken: string(exchanged.RefreshToken),
		NowMs:                 clock.advance(1_000),
		RefreshExpiresAtMs:    exchangeAtMs + familyLifetimeMs,
		AccessExpiresAtMs:     clock.nowMs + accessLifetimeMs,
	}); !errors.Is(err, ErrInvalidPluginRefreshToken) {
		t.Fatalf("replaying the spent refresh token = %v, want ErrInvalidPluginRefreshToken", err)
	}
	reopened, err := Open(plugin.JournalPath)
	if err != nil {
		t.Fatalf("reopen journal: %v", err)
	}
	t.Cleanup(func() { reopened.Close() })
	if _, err := reopened.PluginCredentials().Rotate(ctx, RotateRefresh{
		PresentedRefreshToken: string(rotated.RefreshToken),
		NowMs:                 clock.advance(1_000),
		RefreshExpiresAtMs:    exchangeAtMs + familyLifetimeMs,
		AccessExpiresAtMs:     clock.nowMs + accessLifetimeMs,
	}); !errors.Is(err, ErrInvalidPluginRefreshToken) {
		t.Fatalf("rotating the revoked family's child after reopen = %v, want ErrInvalidPluginRefreshToken", err)
	}
}

// TestUnconsumableGrantReasonsAreIndistinguishableAtTheStorageLayer pins the
// finding the token endpoint (#92) has to act on. RFC 8628 requires the token
// endpoint to answer a poll with DIFFERENT errors -- authorization_pending
// while nobody has decided, access_denied after a refusal, expired_token
// after the grant's lifetime, invalid_grant for everything else -- but
// Consume is a single atomic UPDATE whose predicate collapses all of them
// into ErrGrantNotConsumable by design (see its doc comment: the collapse is
// what stops a caller probing another operator's grants).
//
// Both halves of that are true at once, so the endpoint cannot derive the
// protocol's three distinct answers from the consume result. It needs a
// separate read that distinguishes them for the DEVICE-CODE holder only --
// the grant's own bearer, who is entitled to its status -- rather than
// inferring a reason this layer deliberately refuses to report. This test is
// what makes that requirement executable: it fails the moment Consume starts
// reporting reasons without the accompanying decision about who may see them.
func TestUnconsumableGrantReasonsAreIndistinguishableAtTheStorageLayer(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	seedDevice(t, j, "alice", "device-a")
	grants, err := j.DeviceAuthorizations([]byte(protocolUserCodeKey))
	if err != nil {
		t.Fatalf("DeviceAuthorizations: %v", err)
	}

	newGrant := func(t *testing.T, createdAtMs int64) IssuedGrant {
		t.Helper()
		issued, err := grants.Create(ctx, NewGrant{
			ClientID:            protocolClientID,
			DeviceName:          protocolDeviceName,
			Scope:               protocolScope,
			PollIntervalSeconds: 5,
			NowMs:               createdAtMs,
			ExpiresAtMs:         createdAtMs + grantLifetimeMs,
		})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		return issued
	}

	// Each case is one protocol situation, the code the token endpoint must
	// answer it with, and the device code to present. The wantOAuthCode
	// column is documentation of the mapping #92 owes the contract, not
	// something this layer returns -- which is the whole point.
	for _, c := range []struct {
		name          string
		wantOAuthCode string
		present       func(t *testing.T, clock *protocolClock) (string, int64)
	}{
		{"no decision yet", "authorization_pending", func(t *testing.T, clock *protocolClock) (string, int64) {
			issued := newGrant(t, clock.nowMs)
			return string(issued.DeviceCode), clock.advance(5_000)
		}},
		{"explicitly denied", "access_denied", func(t *testing.T, clock *protocolClock) (string, int64) {
			issued := newGrant(t, clock.nowMs)
			if _, err := grants.Deny(ctx, DenyGrant{PresentedUserCode: string(issued.UserCode), NowMs: clock.advance(1_000)}); err != nil {
				t.Fatalf("Deny: %v", err)
			}
			return string(issued.DeviceCode), clock.advance(1_000)
		}},
		{"approved but expired", "expired_token", func(t *testing.T, clock *protocolClock) (string, int64) {
			issued := newGrant(t, clock.nowMs)
			if _, err := grants.Approve(ctx, ApproveGrant{
				PresentedUserCode: string(issued.UserCode), UserID: "alice", DeviceID: "device-a", NowMs: clock.advance(1_000),
			}); err != nil {
				t.Fatalf("Approve: %v", err)
			}
			return string(issued.DeviceCode), clock.advance(grantLifetimeMs)
		}},
		{"already consumed", "invalid_grant", func(t *testing.T, clock *protocolClock) (string, int64) {
			issued := newGrant(t, clock.nowMs)
			if _, err := grants.Approve(ctx, ApproveGrant{
				PresentedUserCode: string(issued.UserCode), UserID: "alice", DeviceID: "device-a", NowMs: clock.advance(1_000),
			}); err != nil {
				t.Fatalf("Approve: %v", err)
			}
			if _, err := grants.Consume(ctx, string(issued.DeviceCode), clock.advance(1_000)); err != nil {
				t.Fatalf("Consume: %v", err)
			}
			return string(issued.DeviceCode), clock.advance(1_000)
		}},
		{"malformed device code", "invalid_grant", func(t *testing.T, clock *protocolClock) (string, int64) {
			return "not-a-device-code", clock.advance(1_000)
		}},
		{"unknown device code", "invalid_grant", func(t *testing.T, clock *protocolClock) (string, int64) {
			unknown, err := auth.NewDeviceCode()
			if err != nil {
				t.Fatalf("NewDeviceCode: %v", err)
			}
			return string(unknown), clock.advance(1_000)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			clock := &protocolClock{nowMs: protocolEpochMs}
			code, atMs := c.present(t, clock)
			_, err := grants.Consume(ctx, code, atMs)
			if !errors.Is(err, ErrGrantNotConsumable) {
				t.Fatalf("Consume = %v, want the single collapsed ErrGrantNotConsumable (%s is the endpoint's job)", err, c.wantOAuthCode)
			}
			if got := err.Error(); got != ErrGrantNotConsumable.Error() {
				t.Errorf("Consume error text = %q, want exactly %q with no distinguishing detail", got, ErrGrantNotConsumable.Error())
			}
		})
	}
}

// TestStorageErrorsCarryNoCredentialOrAddress is the sanitization half of
// issue #88's fourth criterion, restated for the errors that actually exist:
// whatever a caller presents, the error it gets back must be safe to
// translate into an OAuth envelope without re-reading it for secrets. Every
// failing path below is handed a real credential and a real address, and no
// error text may echo either.
func TestStorageErrorsCarryNoCredentialOrAddress(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	seedDevice(t, j, "alice", "device-a")
	grants, err := j.DeviceAuthorizations([]byte(protocolUserCodeKey))
	if err != nil {
		t.Fatalf("DeviceAuthorizations: %v", err)
	}
	credentials := j.PluginCredentials()

	issued, err := grants.Create(ctx, NewGrant{
		ClientID: protocolClientID, DeviceName: protocolDeviceName, Scope: protocolScope,
		PollIntervalSeconds: 5, NowMs: protocolEpochMs, ExpiresAtMs: protocolEpochMs + grantLifetimeMs,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	refresh, err := auth.NewPluginRefreshToken()
	if err != nil {
		t.Fatalf("NewPluginRefreshToken: %v", err)
	}

	failures := map[string]error{}
	_, failures["consume a pending grant"] = grants.Consume(ctx, string(issued.DeviceCode), protocolEpochMs+1)
	_, failures["approve an unknown user code"] = grants.Approve(ctx, ApproveGrant{
		PresentedUserCode: "BCDF-GHJK", UserID: "alice", DeviceID: "device-a", NowMs: protocolEpochMs + 1,
	})
	_, failures["approve onto a foreign device"] = grants.Approve(ctx, ApproveGrant{
		PresentedUserCode: string(issued.UserCode), UserID: "alice", DeviceID: "device-nobody-owns", NowMs: protocolEpochMs + 1,
	})
	_, failures["rotate an unknown refresh token"] = credentials.Rotate(ctx, RotateRefresh{
		PresentedRefreshToken: string(refresh), NowMs: protocolEpochMs,
		RefreshExpiresAtMs: protocolEpochMs + familyLifetimeMs, AccessExpiresAtMs: protocolEpochMs + accessLifetimeMs,
	})
	_, failures["exchange an unapproved grant"] = credentials.Exchange(ctx, ExchangeGrant{
		PresentedDeviceCode: string(issued.DeviceCode), NowMs: protocolEpochMs,
		SessionExpiresAtMs: protocolEpochMs + familyLifetimeMs,
		RefreshExpiresAtMs: protocolEpochMs + familyLifetimeMs,
		AccessExpiresAtMs:  protocolEpochMs + accessLifetimeMs,
	})

	// The user code appears twice: as the spelling a person types and as the
	// compact spelling ParseUserCode canonicalizes it from.
	secrets := map[string]string{
		"device code":             string(issued.DeviceCode),
		"user code":               string(issued.UserCode),
		"compact user code":       strings.ReplaceAll(string(issued.UserCode), "-", ""),
		"unknown refresh token":   string(refresh),
		"account email address":   "alice@example.com",
		"user-code hash key":      protocolUserCodeKey,
		"stored device digest":    string(issued.DeviceCode.Hash()),
		"stored user-code digest": string(issued.UserCode.Hash([]byte(protocolUserCodeKey))),
	}
	for path, failure := range failures {
		if failure == nil {
			t.Fatalf("%s unexpectedly succeeded", path)
		}
		for label, secret := range secrets {
			if strings.Contains(failure.Error(), secret) {
				t.Errorf("%s error %q contains the %s", path, failure.Error(), label)
			}
		}
	}
}

// TestNoStoredColumnAnywhereHoldsARawCredential is issue #88's fourth
// criterion with the "any stored column" taken literally: rather than a
// hand-kept list of the columns credentials are expected in, it walks
// sqlite_master and PRAGMA table_info and reads EVERY cell of every table,
// so a leak into a column nobody thought to check -- a security event, a
// future protocol column, a table a later step adds -- fails here too.
func TestNoStoredColumnAnywhereHoldsARawCredential(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	seedDevice(t, j, "alice", "device-a")
	issued, exchanged, rotated := driveOneFamily(t, ctx, j)

	secrets := map[string]string{
		"device code":           string(issued.DeviceCode),
		"user code":             string(issued.UserCode),
		"compact user code":     strings.ReplaceAll(string(issued.UserCode), "-", ""),
		"first refresh token":   string(exchanged.RefreshToken),
		"first access token":    string(exchanged.AccessToken),
		"rotated refresh token": string(rotated.RefreshToken),
		"rotated access token":  string(rotated.AccessToken),
		"user-code hash key":    protocolUserCodeKey,
	}
	for _, cell := range everyStoredCell(t, j.db) {
		for label, secret := range secrets {
			if strings.Contains(cell.value, secret) {
				t.Errorf("%s.%s holds the %s", cell.table, cell.column, label)
			}
		}
	}
}

// TestStepFiveTablesPersistOnlyEnumeratedNonSecretFields is issue #88's fifth
// criterion. The four step-05 tables are asserted cell by cell against an
// explicit expectation: every column name, and every value in it, is written
// out here. That is deliberately the most tedious shape available, because it
// is the only one that fails when a field is ADDED. A later protocol adapter
// that wanted to keep one more piece of state -- an audience, a request id, a
// client secret, a form body, an address, a cookie, an Authorization header --
// cannot do it without editing this expectation, which is what "widening it
// would require a deliberate constrained migration" has to mean in practice.
//
// library_data_json is the column that most invites the opposite: a generic
// JSON bag a library could serialize anything into. Its expected value is
// "{}" in every row, and normalizeEmptyLibraryData is what keeps it there.
func TestStepFiveTablesPersistOnlyEnumeratedNonSecretFields(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	seedDevice(t, j, "alice", "device-a")
	issued, exchanged, rotated := driveOneFamily(t, ctx, j)

	key := []byte(protocolUserCodeKey)
	exchangeAtMs := protocolEpochMs + 60_000
	rotateAtMs := exchangeAtMs + 60_000
	sessionExpiresAtMs := exchangeAtMs + familyLifetimeMs

	for _, table := range []struct {
		name    string
		columns []string
		rows    []map[string]any
	}{
		{
			name: "device_authorizations",
			columns: []string{
				"authorization_id", "device_code_hash", "user_code_hash", "client_id", "device_name",
				"scope", "requested_device_id", "user_id", "device_id", "status", "created_at_ms",
				"expires_at_ms", "poll_interval_seconds", "last_polled_at_ms", "consumed_at_ms",
				"library_data_json",
			},
			rows: []map[string]any{{
				"authorization_id":      anUUID(issued.AuthorizationID),
				"device_code_hash":      string(issued.DeviceCode.Hash()),
				"user_code_hash":        string(issued.UserCode.Hash(key)),
				"client_id":             protocolClientID,
				"device_name":           protocolDeviceName,
				"scope":                 protocolScope,
				"requested_device_id":   nil,
				"user_id":               "alice",
				"device_id":             "device-a",
				"status":                "consumed",
				"created_at_ms":         protocolEpochMs,
				"expires_at_ms":         protocolEpochMs + grantLifetimeMs,
				"poll_interval_seconds": int64(5),
				"last_polled_at_ms":     nil,
				"consumed_at_ms":        exchangeAtMs,
				"library_data_json":     "{}",
			}},
		},
		{
			name: "plugin_sessions",
			columns: []string{
				"session_id", "user_id", "device_id", "scope", "created_at_ms",
				"last_seen_at_ms", "expires_at_ms", "revoked_at_ms", "revoke_reason",
			},
			rows: []map[string]any{{
				"session_id":      anUUID(exchanged.Session.ID),
				"user_id":         "alice",
				"device_id":       "device-a",
				"scope":           protocolScope,
				"created_at_ms":   exchangeAtMs,
				"last_seen_at_ms": nil,
				"expires_at_ms":   sessionExpiresAtMs,
				"revoked_at_ms":   nil,
				"revoke_reason":   nil,
			}},
		},
		{
			name: "plugin_refresh_tokens",
			columns: []string{
				"token_hash", "user_id", "session_id", "parent_token_hash",
				"created_at_ms", "expires_at_ms", "used_at_ms", "revoked_at_ms", "library_data_json",
			},
			rows: []map[string]any{
				{
					"token_hash":        string(exchanged.RefreshToken.Hash()),
					"user_id":           "alice",
					"session_id":        exchanged.Session.ID,
					"parent_token_hash": nil,
					"created_at_ms":     exchangeAtMs,
					"expires_at_ms":     sessionExpiresAtMs,
					"used_at_ms":        rotateAtMs,
					"revoked_at_ms":     nil,
					"library_data_json": "{}",
				},
				{
					"token_hash":        string(rotated.RefreshToken.Hash()),
					"user_id":           "alice",
					"session_id":        exchanged.Session.ID,
					"parent_token_hash": string(exchanged.RefreshToken.Hash()),
					"created_at_ms":     rotateAtMs,
					"expires_at_ms":     sessionExpiresAtMs,
					"used_at_ms":        nil,
					"revoked_at_ms":     nil,
					"library_data_json": "{}",
				},
			},
		},
		{
			name:    "plugin_access_tokens",
			columns: []string{"token_hash", "user_id", "session_id", "created_at_ms", "expires_at_ms", "library_data_json"},
			rows: []map[string]any{
				{
					"token_hash":        string(exchanged.AccessToken.Hash()),
					"user_id":           "alice",
					"session_id":        exchanged.Session.ID,
					"created_at_ms":     exchangeAtMs,
					"expires_at_ms":     exchangeAtMs + accessLifetimeMs,
					"library_data_json": "{}",
				},
				{
					"token_hash":        string(rotated.AccessToken.Hash()),
					"user_id":           "alice",
					"session_id":        exchanged.Session.ID,
					"created_at_ms":     rotateAtMs,
					"expires_at_ms":     rotateAtMs + accessLifetimeMs,
					"library_data_json": "{}",
				},
			},
		},
	} {
		t.Run(table.name, func(t *testing.T) {
			columns, rows := readEveryRow(t, j.db, table.name)
			if strings.Join(columns, ",") != strings.Join(table.columns, ",") {
				t.Fatalf("columns = %v, want exactly %v -- a new column is a deliberate migration, not a test update",
					columns, table.columns)
			}
			if len(rows) != len(table.rows) {
				t.Fatalf("stored %d rows, want %d", len(rows), len(table.rows))
			}
			for i, want := range table.rows {
				for _, column := range table.columns {
					assertCell(t, table.name, column, i, rows[i][column], want[column])
				}
			}
		})
	}
}

// driveOneFamily runs the happy path once on a fixed clock: a grant is
// created, approved, exchanged for a credential family, and the family is
// rotated once. It is shared by the two persistence tests above so both
// assert against the same sequence of instants.
func driveOneFamily(t *testing.T, ctx context.Context, j *Journal) (IssuedGrant, IssuedPluginSession, IssuedPluginSession) {
	t.Helper()
	grants, err := j.DeviceAuthorizations([]byte(protocolUserCodeKey))
	if err != nil {
		t.Fatalf("DeviceAuthorizations: %v", err)
	}
	issued, err := grants.Create(ctx, NewGrant{
		ClientID: protocolClientID, DeviceName: protocolDeviceName, Scope: protocolScope,
		PollIntervalSeconds: 5, NowMs: protocolEpochMs, ExpiresAtMs: protocolEpochMs + grantLifetimeMs,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := grants.Approve(ctx, ApproveGrant{
		PresentedUserCode: string(issued.UserCode), UserID: "alice", DeviceID: "device-a", NowMs: protocolEpochMs + 30_000,
	}); err != nil {
		t.Fatalf("Approve: %v", err)
	}

	exchangeAtMs := protocolEpochMs + 60_000
	credentials := j.PluginCredentials()
	exchanged, err := credentials.Exchange(ctx, ExchangeGrant{
		PresentedDeviceCode: string(issued.DeviceCode), NowMs: exchangeAtMs,
		SessionExpiresAtMs: exchangeAtMs + familyLifetimeMs,
		RefreshExpiresAtMs: exchangeAtMs + familyLifetimeMs,
		AccessExpiresAtMs:  exchangeAtMs + accessLifetimeMs,
	})
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}

	rotateAtMs := exchangeAtMs + 60_000
	rotated, err := credentials.Rotate(ctx, RotateRefresh{
		PresentedRefreshToken: string(exchanged.RefreshToken), NowMs: rotateAtMs,
		RefreshExpiresAtMs: exchangeAtMs + familyLifetimeMs,
		AccessExpiresAtMs:  rotateAtMs + accessLifetimeMs,
	})
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	return issued, exchanged, rotated
}

// storedCell is one value in one column of one table, as text.
type storedCell struct{ table, column, value string }

// everyStoredCell reads every non-NULL cell of every table in the database,
// discovering the tables and their columns from the schema rather than from a
// list this test would have to remember to update.
func everyStoredCell(t *testing.T, db *sql.DB) []storedCell {
	t.Helper()
	var cells []storedCell
	for _, table := range everyTable(t, db) {
		columns := everyColumn(t, db, table)
		for _, column := range columns {
			rows, err := db.Query(fmt.Sprintf(`SELECT CAST("%s" AS TEXT) FROM "%s" WHERE "%s" IS NOT NULL`, column, table, column))
			if err != nil {
				t.Fatalf("read %s.%s: %v", table, column, err)
			}
			for rows.Next() {
				var value string
				if err := rows.Scan(&value); err != nil {
					rows.Close()
					t.Fatalf("scan %s.%s: %v", table, column, err)
				}
				cells = append(cells, storedCell{table: table, column: column, value: value})
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				t.Fatalf("iterate %s.%s: %v", table, column, err)
			}
			rows.Close()
		}
	}
	if len(cells) == 0 {
		t.Fatal("read no stored cells at all; the scan is not proving anything")
	}
	return cells
}

func everyTable(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	defer rows.Close()
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan table name: %v", err)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate tables: %v", err)
	}
	return tables
}

func everyColumn(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	rows, err := db.Query(fmt.Sprintf(`SELECT name FROM pragma_table_info("%s") ORDER BY cid`, table))
	if err != nil {
		t.Fatalf("describe %s: %v", table, err)
	}
	defer rows.Close()
	var columns []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan column of %s: %v", table, err)
		}
		columns = append(columns, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate columns of %s: %v", table, err)
	}
	return columns
}

// readEveryRow returns one table's columns in schema order and every row as a
// column-keyed map, ordered by created_at_ms then by the primary text column
// so a family's rows compare in the order they were written.
func readEveryRow(t *testing.T, db *sql.DB, table string) ([]string, []map[string]any) {
	t.Helper()
	columns := everyColumn(t, db, table)
	quoted := make([]string, len(columns))
	for i, c := range columns {
		quoted[i] = fmt.Sprintf(`"%s"`, c)
	}
	rows, err := db.Query(fmt.Sprintf(`SELECT %s FROM "%s" ORDER BY created_at_ms, %s`, strings.Join(quoted, ", "), table, quoted[0]))
	if err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	defer rows.Close()

	var all []map[string]any
	for rows.Next() {
		cells := make([]any, len(columns))
		for i := range cells {
			cells[i] = new(any)
		}
		if err := rows.Scan(cells...); err != nil {
			t.Fatalf("scan %s: %v", table, err)
		}
		row := make(map[string]any, len(columns))
		for i, column := range columns {
			row[column] = *(cells[i].(*any))
		}
		all = append(all, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate %s: %v", table, err)
	}
	return columns, all
}

// anUUID marks an expected value that is a freshly minted identifier: the
// test cannot know it in advance, but it can insist it is the identifier the
// repository returned AND that the repository returned a real UUID rather
// than something guessable.
type expectedUUID string

func anUUID(value string) expectedUUID { return expectedUUID(value) }

func assertCell(t *testing.T, table, column string, row int, got, want any) {
	t.Helper()
	if expected, ok := want.(expectedUUID); ok {
		if _, err := uuid.Parse(string(expected)); err != nil {
			t.Errorf("%s.%s row %d: repository returned %q, which is not a UUID: %v", table, column, row, expected, err)
			return
		}
		want = string(expected)
	}
	if want == nil {
		if got != nil {
			t.Errorf("%s.%s row %d = %v, want NULL", table, column, row, got)
		}
		return
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("%s.%s row %d = %v, want %v", table, column, row, got, want)
	}
}
