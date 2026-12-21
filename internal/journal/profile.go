package journal

import (
	"database/sql"
	"errors"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// ErrAccountNotFound is UpdateDisplayName's refusal when this repository's
// own Account row no longer exists. ForUser does not verify existence at
// construction (see its doc comment), so the one write this file owns
// checks it here instead, at the moment it actually matters.
var ErrAccountNotFound = errors.New("journal: account not found")

// UpdateDisplayName is what PUT /api/me/profile authorizes: the caller's own
// display name and users.updated_at_ms change, and nothing else -- no
// status, role, email, or verification column, and no session or credential
// table. It is a single UPDATE ... RETURNING rather than a write followed by
// a separate read, so the User it returns is the exact row this statement
// just committed, not a value that could have changed again in between.
func (u *UserJournal) UpdateDisplayName(displayName string, nowMs int64) (User, error) {
	var out User
	var id, status, role string
	var verifiedAtMs sql.NullInt64
	err := u.j.db.QueryRow(`UPDATE users
		SET display_name = ?, updated_at_ms = ?
		WHERE user_id = ?
		RETURNING user_id, email, display_name, status, role, email_verified_at_ms, live_mode`,
		displayName, nowMs, string(u.userID),
	).Scan(&id, &out.Email, &out.DisplayName, &status, &role, &verifiedAtMs, &out.LiveMode)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrAccountNotFound
	}
	if err != nil {
		return User{}, &StorageError{Op: StorageOpUpdateDisplayName}
	}
	out.UserID = auth.UserID(id)
	out.Status = auth.Status(status)
	out.Role = auth.Role(role)
	out.EmailVerified = verifiedAtMs.Valid
	return out, nil
}
