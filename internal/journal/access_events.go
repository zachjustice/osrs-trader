package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// Access revocation events record only an Account and a public session or
// device identifier. Credential hashes, token data, and device labels are
// never part of their metadata.
const (
	EventTypeBrowserSessionRevoked = "browser.session_revoked"
	EventTypePluginSessionRevoked  = "plugin.session_revoked"
	EventTypePluginDeviceRevoked   = "plugin.device_revoked"
)

func recordAccessRevocationEvent(ctx context.Context, conn *sql.Conn, eventType string, userID auth.UserID, safeID string, nowMs int64) error {
	var metadata any
	switch eventType {
	case EventTypeBrowserSessionRevoked, EventTypePluginSessionRevoked:
		metadata = struct {
			SessionID string `json:"session_id"`
		}{safeID}
	case EventTypePluginDeviceRevoked:
		metadata = struct {
			DeviceID string `json:"device_id"`
		}{safeID}
	default:
		return fmt.Errorf("journal: unsupported access revocation event")
	}
	id, err := uuid.NewRandom()
	if err != nil {
		return fmt.Errorf("journal: create access revocation event: %w", err)
	}
	encoded, err := json.Marshal(metadata)
	if err != nil {
		return fmt.Errorf("journal: encode access revocation event: %w", err)
	}
	_, err = conn.ExecContext(ctx, `INSERT INTO security_events
		(event_id, occurred_at_ms, actor_user_id, subject_user_id, event_type, outcome, metadata_json)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, id.String(), nowMs, string(userID), string(userID), eventType, OutcomeSuccess, string(encoded))
	if err != nil {
		return fmt.Errorf("journal: record access revocation event: %w", err)
	}
	return nil
}
