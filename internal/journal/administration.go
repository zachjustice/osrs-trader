package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"modernc.org/sqlite"

	"github.com/zachjustice/quality-flipping-algorithm/internal/accounts"
	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

type AdministrationAction string

const (
	AdminDisable AdministrationAction = "disable"
	AdminEnable  AdministrationAction = "enable"
	AdminRevoke  AdministrationAction = "revoke"
	AdminCleanup AdministrationAction = "cleanup"
)

// AdministrationRequest is one local operator action. Cleanup has no Account.
type AdministrationRequest struct {
	Action AdministrationAction
	UserID auth.UserID
	Reason string
}

type AdministrationResult struct {
	Email         string
	Role          auth.Role
	Before, After auth.Status
	Cleanup       map[string]int64
}

// Preview rejects unsupported schemas without creating or checkpointing a journal.
func (r AdministrationRequest) Preview(ctx context.Context, path string, nowMs int64) (AdministrationResult, error) {
	resolved, err := identityJournalPath(path)
	if err != nil {
		return AdministrationResult{}, err
	}
	return r.previewResolved(ctx, resolved, nowMs)
}

func (r AdministrationRequest) previewResolved(ctx context.Context, resolved string, nowMs int64) (AdministrationResult, error) {
	var empty AdministrationResult
	switch r.Action {
	case AdminDisable, AdminEnable, AdminRevoke:
		if strings.TrimSpace(string(r.UserID)) == "" {
			return empty, ErrNoOwner
		}
	case AdminCleanup:
		if r.UserID != "" {
			return empty, errors.New("cleanup takes no Account")
		}
	default:
		return empty, errors.New("expected disable, enable, revoke or cleanup")
	}
	reason := strings.TrimSpace(r.Reason)
	if !utf8.ValidString(reason) || reason == "" || utf8.RuneCountInString(reason) > 500 {
		return empty, errors.New("reason must contain 1–500 characters")
	}
	if nowMs < 0 {
		return empty, ErrActionTimeOutOfRange
	}
	j, err := OpenExistingReadOnly(resolved)
	if err != nil {
		return empty, err
	}
	defer j.Close()
	conn, err := j.db.Conn(ctx)
	if err != nil {
		return empty, err
	}
	defer conn.Close()
	return r.run(ctx, conn, nowMs, false)
}

// Apply rechecks the schema and Account under the write lock. The operator
// records eventID before starting so an interrupted run can be reconciled.
func (r AdministrationRequest) Apply(ctx context.Context, path, operator string, eventID uuid.UUID, nowMs int64) (AdministrationResult, error) {
	var result AdministrationResult
	if strings.TrimSpace(operator) == "" || eventID == uuid.Nil {
		return result, errors.New("operator and audit event ID are required")
	}
	// Resolve once. Cleaning a path containing a symlink followed by
	// ".." before following the link could select a different journal.
	resolved, err := identityJournalPath(path)
	if err != nil {
		return result, err
	}
	if _, err := r.previewResolved(ctx, resolved, nowMs); err != nil {
		return result, err
	}
	// Open would create or upgrade a journal. mode=rw also refuses a file
	// removed after the read-only preflight.
	abs, err := filepath.Abs(resolved)
	if err != nil {
		return result, err
	}
	dsn := url.URL{Scheme: "file", Path: abs, RawQuery: "mode=rw&_foreign_keys=on&_busy_timeout=5000"}
	connector, err := sqlite.NewConnector(dsn.String())
	if err != nil {
		return result, err
	}
	db := sql.OpenDB(newStmtCacheConnector(connector, stmtCacheCapacity))
	defer db.Close()
	err = withImmediateTx(ctx, newJournalDB(db), func(ctx context.Context, conn *sql.Conn) error {
		var version int
		if err := conn.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
			return err
		}
		if version != SchemaVersion {
			return fmt.Errorf("journal: schema version is %d, want %d", version, SchemaVersion)
		}
		// A cleanup batch could otherwise delete and then reuse an old ID.
		var exists bool
		if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM security_events WHERE event_id=?)`, eventID.String()).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return errors.New("journal: audit event ID already recorded")
		}
		var err error
		result, err = r.run(ctx, conn, nowMs, true)
		if err != nil {
			return err
		}
		if err := r.recordEvent(ctx, conn, operator, eventID, nowMs); err != nil {
			return err
		}
		violations, err := foreignKeyViolations(ctx, conn)
		if err != nil {
			return err
		}
		if len(violations) > 0 {
			return errors.New("journal: foreign key check failed")
		}
		return nil
	})
	if err != nil {
		return AdministrationResult{}, err
	}
	return result, nil
}

func (r AdministrationRequest) recordEvent(ctx context.Context, conn *sql.Conn, operator string, eventID uuid.UUID, nowMs int64) error {
	metadata, err := json.Marshal(struct {
		Operator string `json:"operator"`
		Reason   string `json:"reason"`
	}{operator, strings.TrimSpace(r.Reason)})
	if err != nil {
		return err
	}
	written, err := conn.ExecContext(ctx, `INSERT INTO security_events
		(event_id, occurred_at_ms, actor_user_id, subject_user_id, event_type, outcome, request_id, metadata_json)
		VALUES (?, ?, NULL, NULLIF(?, ''), ?, ?, NULL, ?)`,
		eventID.String(), nowMs, string(r.UserID), "operator."+string(r.Action), OutcomeSuccess, string(metadata))
	if err != nil {
		return fmt.Errorf("journal: record operator event: %w", err)
	}
	if err := requireOneRow(written, "journal: record operator event"); err != nil {
		return fmt.Errorf("journal: operator event was not recorded: %w", err)
	}
	return nil
}

func (r AdministrationRequest) run(ctx context.Context, conn *sql.Conn, nowMs int64, apply bool) (AdministrationResult, error) {
	var result AdministrationResult
	if r.Action == AdminCleanup {
		counts, err := cleanupAuthentication(ctx, conn, nowMs, apply)
		return AdministrationResult{Cleanup: counts}, err
	}
	var verified, hasPassword bool
	err := conn.QueryRowContext(ctx, `SELECT email, role, status, email_verified_at_ms IS NOT NULL,
		EXISTS(SELECT 1 FROM password_credentials p WHERE p.user_id=u.user_id AND trim(p.password_hash)<>'')
		FROM users u WHERE user_id=?`, string(r.UserID)).Scan(&result.Email, &result.Role, &result.Before, &verified, &hasPassword)
	if errors.Is(err, sql.ErrNoRows) {
		return result, fmt.Errorf("journal: no Account %s", r.UserID)
	}
	if err != nil {
		return result, err
	}
	switch r.Action {
	case AdminDisable:
		if result.Before == auth.StatusDeactivated {
			return result, errors.New("cannot disable a self-deactivated Account")
		}
		last, err := lastActiveAdministrator(ctx, conn, r.UserID)
		if err != nil {
			return result, err
		}
		if last {
			return result, errors.New("cannot disable the last active administrator")
		}
		result.After = auth.StatusDisabled
	case AdminEnable:
		if result.Before != auth.StatusDisabled {
			return result, errors.New("only disabled Accounts can be enabled")
		}
		// A restore clears both unless an independent journal establishes
		// a verified address for a fresh reset.
		if !verified && !hasPassword {
			return result, errors.New("cannot enable an Account without a verified email or password")
		}
		result.After = auth.StatusPending
		if verified {
			result.After = auth.StatusActive
		}
	case AdminRevoke:
		result.After = result.Before
	}
	if !apply {
		return result, nil
	}
	updated, err := conn.ExecContext(ctx, `UPDATE users SET status=?, updated_at_ms=? WHERE user_id=?`, string(result.After), nowMs, string(r.UserID))
	if err != nil {
		return result, err
	}
	if err := requireOneRow(updated, "journal: administer Account"); err != nil {
		return result, err
	}
	// Enabling also retires any credentials left by an older manual disable.
	if _, err := revokeAccountAccess(ctx, conn, r.UserID, nowMs); err != nil {
		return result, err
	}
	return result, verifyOperatorRevocation(ctx, conn, r.UserID)
}

// SQLite can skip a write without returning an error. Refuse to commit
// while the Account still holds access that this operation should retire.
func verifyOperatorRevocation(ctx context.Context, conn *sql.Conn, id auth.UserID) error {
	var remaining bool
	err := conn.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM browser_sessions WHERE user_id=?1 AND revoked_at_ms IS NULL) OR
		EXISTS(SELECT 1 FROM plugin_sessions WHERE user_id=?1 AND revoked_at_ms IS NULL) OR
		EXISTS(SELECT 1 FROM plugin_refresh_recoveries WHERE user_id=?1) OR
		EXISTS(SELECT 1 FROM plugin_authorizations WHERE user_id=?1 AND status='approved') OR
		EXISTS(SELECT 1 FROM account_actions WHERE user_id=?1 AND consumed_at_ms IS NULL
			AND expires_at_ms <> created_at_ms)`, string(id)).Scan(&remaining)
	if err != nil {
		return fmt.Errorf("journal: verify revocation: %w", err)
	}
	if remaining {
		return errors.New("journal: credential revocation incomplete")
	}
	return nil
}

// Each limit counts parent rows. Expired Plugin sessions cascade to their
// tokens. Live families keep refresh reuse evidence. Owned Browser tombstones
// prevent a late session save from restoring access.
func cleanupAuthentication(ctx context.Context, conn *sql.Conn, nowMs int64, apply bool) (map[string]int64, error) {
	counts := make(map[string]int64)
	for _, batch := range []struct {
		table, predicate string
		cutoff           int64
	}{
		{"security_events", "occurred_at_ms < ?1", nowMs - 90*86_400_000},
		// A refused replacement can still connect an earlier delivered link
		// to one awaiting delivery. Collect expired chains oldest first. A
		// signup's resend key outlives its link.
		{"account_actions", `expires_at_ms <= ?1 AND (resend_key IS NULL OR created_at_ms <= ?1 - ` +
			strconv.FormatInt(accounts.SignupResendWindow.Milliseconds(), 10) + `) AND NOT EXISTS (
			SELECT 1 FROM account_actions earlier
			WHERE earlier.user_id = account_actions.user_id AND earlier.purpose = account_actions.purpose
				AND earlier.superseded_by_action_id = account_actions.action_id)`, nowMs},
		{"browser_sessions", "user_id IS NULL AND expires_at_ms <= ?1", nowMs},
		{"plugin_authorizations", "request_expires_at_ms <= ?1 AND (code_expires_at_ms IS NULL OR code_expires_at_ms <= ?1)", nowMs},
		{"plugin_refresh_recoveries", "expires_at_ms <= ?1", nowMs},
		{"plugin_access_tokens", "expires_at_ms <= ?1", nowMs},
		{"plugin_sessions", "expires_at_ms <= ?1", nowMs},
	} {
		selection := "SELECT rowid FROM " + batch.table + " WHERE " + batch.predicate + " LIMIT 256"
		var n int64
		if apply {
			res, err := conn.ExecContext(ctx, "DELETE FROM "+batch.table+" WHERE rowid IN ("+selection+")", batch.cutoff)
			if err != nil {
				return nil, err
			}
			n, err = res.RowsAffected()
			if err != nil {
				return nil, err
			}
		} else if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM ("+selection+")", batch.cutoff).Scan(&n); err != nil {
			return nil, err
		}
		counts[batch.table] = n
	}
	return counts, nil
}
