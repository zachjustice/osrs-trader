package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// PluginDevices owns plugin_devices for issue #95: the durable Linked-device
// identity a Plugin session's revocable access period is layered on top of.
// Revoking a device tombstones every Plugin session and refresh credential
// minted for it, in one transaction, while retaining the device row and its
// provenance -- the central distinction this slice draws between a
// revocable access period and a durable installation identity.
type PluginDevices struct {
	db     *sql.DB
	userID auth.UserID
}

// PluginDevices returns a repository bound to this Account's Linked devices.
func (u *UserJournal) PluginDevices() *PluginDevices {
	return &PluginDevices{db: u.j.db, userID: u.userID}
}

// LinkedDevice is the safe projection GET /api/devices serves: no grant,
// code, or token data, ever.
type LinkedDevice struct {
	ID           string
	Name         string
	CreatedAtMs  int64
	LastSeenAtMs *int64
	RevokedAtMs  *int64
}

// ErrNoSuchLinkedDevice is Revoke's refusal for a missing or foreign device
// id, so a caller cannot use it to probe another Account's device ids.
var ErrNoSuchLinkedDevice = errors.New("journal: no such linked device")

// pluginDeviceWriteHook is a package-local failure seam mirroring
// pluginAuthorizationWriteHook (plugin_authorizations.go): it runs after
// each intended write inside Revoke and never receives a plaintext
// credential.
var pluginDeviceWriteHook = func(string) error { return nil }

func pluginDeviceWritten(stage string) error { return pluginDeviceWriteHook(stage) }

// List returns every one of this Account's Linked devices, revoked ones included,
// in a deterministic order with only safe timestamps -- no grant, code, or
// token data.
func (d *PluginDevices) List(ctx context.Context) ([]LinkedDevice, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT device_id, name, created_at_ms, last_seen_at_ms, revoked_at_ms
		FROM plugin_devices WHERE user_id = ? ORDER BY created_at_ms, device_id`, string(d.userID))
	if err != nil {
		return nil, fmt.Errorf("journal: list linked devices: %w", err)
	}
	defer rows.Close()
	result := make([]LinkedDevice, 0)
	for rows.Next() {
		var dev LinkedDevice
		var lastSeen, revoked sql.NullInt64
		if err := rows.Scan(&dev.ID, &dev.Name, &dev.CreatedAtMs, &lastSeen, &revoked); err != nil {
			return nil, fmt.Errorf("journal: list linked devices: %w", err)
		}
		if lastSeen.Valid {
			dev.LastSeenAtMs = &lastSeen.Int64
		}
		if revoked.Valid {
			dev.RevokedAtMs = &revoked.Int64
		}
		result = append(result, dev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("journal: list linked devices: %w", err)
	}
	return result, nil
}

// Revoke soft-revokes one owned device and every Plugin session and refresh
// credential minted for it, atomically. The device row and its provenance
// are retained -- revoked_at_ms is a tombstone, not a delete -- so a later
// re-approval (PluginAuthorizations.Approve's RequestedDeviceID path) can
// still restore it. A missing or foreign device id returns
// ErrNoSuchLinkedDevice, keeping the ownership boundary from turning a
// device id into a cross-Account existence oracle; revoking an
// already-revoked device is an idempotent success, matching every other
// tombstone in this package.
func (d *PluginDevices) Revoke(ctx context.Context, deviceID string, nowMs int64) error {
	if deviceID == "" {
		return ErrNoSuchLinkedDevice
	}
	return withImmediateTx(ctx, d.db, func(ctx context.Context, conn *sql.Conn) error {
		var alreadyRevoked sql.NullInt64
		if err := conn.QueryRowContext(ctx, `SELECT revoked_at_ms FROM plugin_devices
			WHERE user_id = ? AND device_id = ?`, string(d.userID), deviceID).Scan(&alreadyRevoked); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNoSuchLinkedDevice
			}
			return fmt.Errorf("journal: read linked device for revocation: %w", err)
		}
		result, err := conn.ExecContext(ctx, `UPDATE plugin_devices
			SET revoked_at_ms = COALESCE(revoked_at_ms, ?)
			WHERE user_id = ? AND device_id = ?`, nowMs, string(d.userID), deviceID)
		if err != nil {
			return fmt.Errorf("journal: revoke linked device: %w", err)
		}
		n, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("journal: count revoked linked device: %w", err)
		}
		if n == 0 {
			return ErrNoSuchLinkedDevice
		}
		if err := pluginDeviceWritten("device"); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `UPDATE plugin_sessions
			SET revoked_at_ms = COALESCE(revoked_at_ms, ?), revoke_reason = COALESCE(revoke_reason, 'device_revoked')
			WHERE user_id = ? AND device_id = ?`, nowMs, string(d.userID), deviceID); err != nil {
			return fmt.Errorf("journal: revoke device plugin sessions: %w", err)
		}
		if err := pluginDeviceWritten("sessions"); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `UPDATE plugin_refresh_tokens
			SET revoked_at_ms = COALESCE(revoked_at_ms, ?)
			WHERE user_id = ? AND session_id IN
				(SELECT session_id FROM plugin_sessions WHERE user_id = ? AND device_id = ?)`,
			nowMs, string(d.userID), string(d.userID), deviceID); err != nil {
			return fmt.Errorf("journal: revoke device plugin refresh tokens: %w", err)
		}
		if err := pluginDeviceWritten("refresh"); err != nil {
			return err
		}
		if alreadyRevoked.Valid {
			return nil
		}
		return recordAccessRevocationEvent(ctx, conn, EventTypePluginDeviceRevoked, d.userID, deviceID, nowMs)
	})
}
