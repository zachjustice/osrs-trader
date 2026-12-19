package journal

import (
	"context"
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
	// EmailVerified is users.email_verified_at_ms IS NOT NULL, not the
	// timestamp itself: every current reader (the CLI account list, and
	// the login/`/api/me`) only ever needs the boolean "may this
	// Account reach Verified-Browser routes", never the moment it happened.
	EmailVerified bool
	// LiveMode is false only for an operator's test Account.
	LiveMode bool
}

// Accounts owns every query against the identity tables: users,
// password_credentials, and security_events. The schema still carries
// bootstrap_state, the historical marker of the journal's first
// administrator, but no code path reads or writes it.
//
// It is the one repository in this package that is NOT Account-scoped, and
// that is not an exception to the ownership rule -- it is what the rule is
// built on. These tables are where an Account comes from, so there is no
// owner to bind: `flip accounts list` must see every account before an
// operator can name one, and registration creates the very row
// UserJournal would have to be scoped to. Everything downstream of them is
// reached through ForUser instead.
//
// What it deliberately does not expose is any projection of
// password_credentials or security_events. Reads here return User, whose
// fields are the five an operator picking an owner needs; credential
// material has no accessor to be printed through.
type Accounts struct {
	db *journalDB
}

// Accounts returns a fresh repository over the identity tables.
func (j *Journal) Accounts() *Accounts {
	return &Accounts{db: j.db}
}

// AllUsers loads every `users` row's non-sensitive User projection, ordered
// by created_at_ms then user_id for a stable listing. Every status/role is
// included, unfiltered -- a pending or disabled account lists exactly like
// an active one, since this is the account list an operator picks an
// explicit owner from, not a login-eligibility view.
func (a *Accounts) AllUsers() ([]User, error) {
	rows, err := a.db.Query(
		"SELECT user_id, email, display_name, status, role, email_verified_at_ms, live_mode FROM users ORDER BY created_at_ms ASC, user_id ASC",
	)
	if err != nil {
		return nil, fmt.Errorf("journal: all_users: %w", err)
	}
	defer rows.Close()

	var out []User
	for rows.Next() {
		var u User
		var userID, status, role string
		var verifiedAtMs sql.NullInt64
		if err := rows.Scan(&userID, &u.Email, &u.DisplayName, &status, &role, &verifiedAtMs, &u.LiveMode); err != nil {
			return nil, fmt.Errorf("journal: scan user row: %w", err)
		}
		u.UserID = auth.UserID(userID)
		u.Status = auth.Status(status)
		u.Role = auth.Role(role)
		u.EmailVerified = verifiedAtMs.Valid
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
func (a *Accounts) LookupUser(userID auth.UserID) (*User, error) {
	return a.LookupUserContext(context.Background(), userID)
}

// LookupUserContext permits a caller with a response deadline to bound this read.
func (a *Accounts) LookupUserContext(ctx context.Context, userID auth.UserID) (*User, error) {
	if userID == "" {
		return nil, nil
	}
	return scanUser(a.db.QueryRowContext(ctx,
		"SELECT user_id, email, display_name, status, role, email_verified_at_ms, live_mode FROM users WHERE user_id = ?",
		string(userID),
	))
}

// LookupBrowserUser reads the live session and its Account in one snapshot.
// SCS may already have loaded a pending session when activation revokes it.
// Reading only the Account here could give that session verified access.
func (s *Sessions) LookupBrowserUser(ctx context.Context, userID auth.UserID, tokenHash string, nowMs int64) (*User, error) {
	if userID == "" || tokenHash == "" {
		return nil, nil
	}
	return scanUser(s.db.QueryRowContext(ctx, `SELECT u.user_id, u.email, u.display_name, u.status, u.role, u.email_verified_at_ms, u.live_mode
		FROM browser_sessions s JOIN users u ON u.user_id = s.user_id
		WHERE s.token_hash = ? AND s.user_id = ? AND s.revoked_at_ms IS NULL AND s.expires_at_ms > ?`,
		tokenHash, string(userID), nowMs,
	))
}

func scanUser(row *sql.Row) (*User, error) {
	var u User
	var id, status, role string
	var verifiedAtMs sql.NullInt64
	err := row.Scan(&id, &u.Email, &u.DisplayName, &status, &role, &verifiedAtMs, &u.LiveMode)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("journal: lookup user: %w", err)
	}
	u.UserID = auth.UserID(id)
	u.Status = auth.Status(status)
	u.Role = auth.Role(role)
	u.EmailVerified = verifiedAtMs.Valid
	return &u, nil
}

// Credential is what a caller needs to verify a presented password against
// and then act as: the User projection plus the stored Argon2id hash. The two
// LookupCredential* methods below are the only readers in this package that
// return password_credentials.password_hash -- every other caller reaches an
// Account through User, which never carries it. Which of the two to use
// follows from what the caller already knows: login has only an address
// (LookupCredentialByEmail), while a route re-proving an authenticated
// caller's current password has an Account id (LookupCredentialByUserID).
type Credential struct {
	User User
	Hash auth.EncodedHash
}

// LookupCredentialByEmail returns the Account and stored password hash for
// emailKey (internal/auth.NormalizeEmail's lookup form), or (nil, nil) if no
// Account has that email_key. A LEFT JOIN against password_credentials
// deliberately never fails this lookup outright when an Account has no
// password_credentials row, so a found User with a nil Hash is a real,
// distinguishable state; login treats it exactly like a wrong password
// rather than a lookup error, because an absent credential must not be
// observable.
func (a *Accounts) LookupCredentialByEmail(emailKey string) (*Credential, error) {
	if emailKey == "" {
		return nil, nil
	}
	var u User
	var id, status, role string
	var verifiedAtMs sql.NullInt64
	var hash sql.NullString
	err := a.db.QueryRow(
		`SELECT u.user_id, u.email, u.display_name, u.status, u.role, u.email_verified_at_ms, u.live_mode, p.password_hash
		 FROM users u LEFT JOIN password_credentials p ON p.user_id = u.user_id
		 WHERE u.email_key = ?`,
		emailKey,
	).Scan(&id, &u.Email, &u.DisplayName, &status, &role, &verifiedAtMs, &u.LiveMode, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("journal: lookup credential: %w", err)
	}
	u.UserID = auth.UserID(id)
	u.Status = auth.Status(status)
	u.Role = auth.Role(role)
	u.EmailVerified = verifiedAtMs.Valid
	cred := &Credential{User: u}
	if hash.Valid {
		cred.Hash = auth.EncodedHash(hash.String)
	}
	return cred, nil
}

// LookupCredentialByUserID is LookupCredentialByEmail for a caller that has
// already been authenticated and therefore knows WHO it is asking about,
// not which address they typed: the current-password check before a
// password or email change.
//
// It exists rather than having such a caller normalize the Principal's own
// email and look that up, because the address is precisely what an email
// change is about -- a lookup keyed by it would tie the credential check to
// the value being replaced, and would answer nothing at all for an Account
// whose address moved a moment earlier. The Account id does not move.
//
// Like LookupCredentialByEmail it returns (nil, nil) for an unknown
// Account and a nil Hash for a real Account with no credential row, which
// callers must treat exactly like a wrong password rather than as a
// distinguishable state.
func (a *Accounts) LookupCredentialByUserID(userID auth.UserID) (*Credential, error) {
	if userID == "" {
		return nil, nil
	}
	var u User
	var id, status, role string
	var verifiedAtMs sql.NullInt64
	var hash sql.NullString
	err := a.db.QueryRow(
		`SELECT u.user_id, u.email, u.display_name, u.status, u.role, u.email_verified_at_ms, u.live_mode, p.password_hash
		 FROM users u LEFT JOIN password_credentials p ON p.user_id = u.user_id
		 WHERE u.user_id = ?`,
		string(userID),
	).Scan(&id, &u.Email, &u.DisplayName, &status, &role, &verifiedAtMs, &u.LiveMode, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("journal: lookup credential: %w", err)
	}
	u.UserID = auth.UserID(id)
	u.Status = auth.Status(status)
	u.Role = auth.Role(role)
	u.EmailVerified = verifiedAtMs.Valid
	cred := &Credential{User: u}
	if hash.Valid {
		cred.Hash = auth.EncodedHash(hash.String)
	}
	return cred, nil
}

// EmailClaimed reports whether any Account already holds emailKey
// (auth.NormalizeEmail's lookup form), including the caller's own.
//
// It answers a BOOLEAN deliberately, and no Account projection: its one
// caller is the email-change request, which must behave identically
// whether a proposed address is free, held by a stranger, or the caller's
// own current one, because whether a proposed address is already
// registered must never be exposed. A caller that could see WHOSE it is
// would eventually be tempted to say so.
//
// This is not the authority on a contested address, and must not be used as
// one: between this read and any later write the address can be claimed by
// somebody else. users.email_key's UNIQUE constraint decides that race, in
// the transaction that writes (see ReplaceEmailWithTarget). This check
// exists to avoid mailing a proof-of-control link for an address that is
// already taken, not to reserve it.
func (a *Accounts) EmailClaimed(emailKey string) (bool, error) {
	if emailKey == "" {
		return false, nil
	}
	var one int
	err := a.db.QueryRow(`SELECT 1 FROM users WHERE email_key = ?`, emailKey).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("journal: lookup account email: %w", err)
	}
	return true, nil
}

// OutcomeSuccess is the security_events outcome the registration, lifecycle
// and access-revocation events record. It is fixed vocabulary, never
// caller-supplied text.
const OutcomeSuccess = "success"

// StorageOp names one step of a durable write, for a StorageError to report
// without quoting any SQL.
type StorageOp string

const (
	StorageOpCreateAccount     StorageOp = "create account"
	StorageOpStoreCredential   StorageOp = "store credential"
	StorageOpUpdateDisplayName StorageOp = "update display name"
)

// StorageError reports that a durable identity write step failed, naming the
// step and deliberately RETAINING NOTHING ELSE -- not the driver error, not
// the statement, not the values bound to it. A wrapped sqlite error would put
// column names, constraint names, and sometimes the offending value itself
// into an operator's terminal and shell history; see internal/accounts' doc
// comment for why that trade is refused.
//
// Its text keeps the `accounts:` prefix every other error in this aggregate
// carries. The prefix names the aggregate an operator is working with, not
// the package a line of code sits in.
type StorageError struct {
	Op StorageOp
}

func (e *StorageError) Error() string {
	return fmt.Sprintf("accounts: could not %s", e.Op)
}

// constraintViolationIs reports whether err is the ONE constraint failure
// named by extended, rather than any constraint failure.
//
// It exists because "a constraint refused this" and "THIS constraint refused
// this" are different facts, and a caller that maps the first to a
// user-facing meaning is asserting something it did not check. A redemption
// that treats a contested unique email as a stale link, for instance, must
// not give that same answer to a CHECK failure, which is a bug in this
// process rather than a race with another Account.
func constraintViolationIs(err error, extended int) bool {
	var coded interface{ Code() int }
	return errors.As(err, &coded) && coded.Code() == extended
}

// The SQLite result codes this package distinguishes. Extended codes are the
// primary code in the low byte plus a discriminator above it, so
// SQLITE_CONSTRAINT_FOREIGNKEY is 19 | 3<<8 and SQLITE_CONSTRAINT_UNIQUE is
// 19 | 8<<8.
const (
	sqliteConstraintForeignKey = 19 | 3<<8
	sqliteConstraintUnique     = 19 | 8<<8
)
