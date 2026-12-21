package journal

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// Recovery imports only the evidence needed for a fresh reset. Passwords,
// sessions and action tokens never cross from either journal.
type recoveryIdentity struct {
	email                      auth.NormalizedEmail
	role                       auth.Role
	created, verified, updated int64
}

// SQLite locates the WAL by name. A hard link could hide newer decisions
// in the WAL beside a different name for the same database.
func identityJournalPath(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || !singleLink(info) {
		return "", errors.New("journal: expected a regular journal with a single link")
	}
	return resolved, nil
}

// The operator establishes provenance and stops writers before restore. A
// receipt source is never an identity source, even for the newest backup.
func readRecoveryIdentities(ctx context.Context, restoredPath, currentPath string) (map[auth.UserID]recoveryIdentity, error) {
	if currentPath == "" {
		return nil, nil
	}
	unavailable := errors.New("journal: cannot read --current-journal as a separate current-schema journal")
	path, err := identityJournalPath(currentPath)
	if err != nil {
		return nil, unavailable
	}
	current, err := os.Stat(path)
	if err != nil {
		return nil, unavailable
	}
	restored, err := os.Stat(restoredPath)
	if err != nil || os.SameFile(current, restored) {
		return nil, unavailable
	}
	source, err := OpenExistingReadOnly(path)
	if err != nil {
		return nil, unavailable
	}
	defer source.Close()
	rows, err := source.db.QueryContext(ctx, `SELECT user_id, email, email_key, role, created_at_ms, email_verified_at_ms, updated_at_ms
		FROM users WHERE status='active' AND live_mode=1 AND email_verified_at_ms IS NOT NULL`)
	if err != nil {
		return nil, unavailable
	}
	defer rows.Close()
	result := make(map[auth.UserID]recoveryIdentity)
	for rows.Next() {
		var id auth.UserID
		var identity recoveryIdentity
		if err := rows.Scan(&id, &identity.email.Display, &identity.email.Key, &identity.role, &identity.created, &identity.verified, &identity.updated); err != nil {
			return nil, unavailable
		}
		normalized, err := auth.NormalizeEmail(identity.email.Display)
		if err != nil || normalized != identity.email || identity.verified < identity.created || identity.updated < identity.verified {
			continue
		}
		result[id] = identity
	}
	if rows.Err() != nil {
		return nil, unavailable
	}
	return result, nil
}

// Match the original Account, never whoever held this mailbox at backup
// time. A conflicting address or an older identity leaves the Account closed.
func (i recoveryIdentity) allowReset(ctx context.Context, conn *sql.Conn, id auth.UserID) (bool, error) {
	result, err := conn.ExecContext(ctx, `UPDATE users SET status='active', role=?, email=?, email_key=?,
		email_verified_at_ms=?, updated_at_ms=?
		WHERE user_id=? AND created_at_ms=? AND updated_at_ms<=? AND live_mode=1 AND status='disabled'
		AND NOT EXISTS (SELECT 1 FROM users WHERE email_key=? AND user_id<>?)`,
		i.role, i.email.Display, i.email.Key, i.verified, i.updated, id, i.created, i.updated, i.email.Key, id)
	if err != nil {
		return false, errors.New("journal: cannot establish restored recovery address")
	}
	n, err := result.RowsAffected()
	return n == 1, err
}
