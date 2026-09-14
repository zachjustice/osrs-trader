package journal

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// User is the non-sensitive projection of one `users` row that
// `flip accounts list --json` exposes: never password_credentials or
// security_events, and never any other users column (email_verified_at_ms,
// created_at_ms, updated_at_ms) that operator tooling has no business
// seeing. UserID/Status/Role are internal/auth's typed identity concepts,
// not raw strings, even though this package doesn't otherwise depend on
// auth for anything beyond these three types -- see identitySchema's doc
// comment for the full `users` column set this narrows.
type User struct {
	UserID      auth.UserID
	Email       string
	DisplayName string
	Status      auth.Status
	Role        auth.Role
}

// AllUsers loads every `users` row's non-sensitive User projection, ordered
// by created_at_ms then user_id for a stable listing. Every status/role is
// included, unfiltered -- a pending or disabled account lists exactly like
// an active one, since this is the account list an operator picks an
// explicit owner from, not a login-eligibility view.
func (j *Journal) AllUsers() ([]User, error) {
	rows, err := j.db.Query(
		"SELECT user_id, email, display_name, status, role FROM users ORDER BY created_at_ms ASC, user_id ASC",
	)
	if err != nil {
		return nil, fmt.Errorf("journal: all_users: %w", err)
	}
	defer rows.Close()

	var out []User
	for rows.Next() {
		var u User
		var userID, status, role string
		if err := rows.Scan(&userID, &u.Email, &u.DisplayName, &status, &role); err != nil {
			return nil, fmt.Errorf("journal: scan user row: %w", err)
		}
		u.UserID = auth.UserID(userID)
		u.Status = auth.Status(status)
		u.Role = auth.Role(role)
		out = append(out, u)
	}
	return out, rows.Err()
}

// LookupUser returns the non-sensitive projection of one account, or
// (nil, nil) when no account has that id. It is how a command edge turns an
// operator-supplied `--user` value into a proven-existing owner before any
// personal work begins: the composite foreign keys would refuse an unknown
// owner at write time anyway, but a CLI that reported "FOREIGN KEY
// constraint failed" for a mistyped id would be telling the operator
// nothing.
func (j *Journal) LookupUser(userID auth.UserID) (*User, error) {
	if userID == "" {
		return nil, nil
	}
	var u User
	var id, status, role string
	err := j.db.QueryRow(
		"SELECT user_id, email, display_name, status, role FROM users WHERE user_id = ?",
		string(userID),
	).Scan(&id, &u.Email, &u.DisplayName, &status, &role)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("journal: lookup user: %w", err)
	}
	u.UserID = auth.UserID(id)
	u.Status = auth.Status(status)
	u.Role = auth.Role(role)
	return &u, nil
}
