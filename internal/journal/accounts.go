package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/zachjustice/osrs-trader/internal/accounts"
	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/preferences"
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
	// issue #29's login/`/api/me`) only ever needs the boolean "may this
	// Account reach Verified-Browser routes", never the moment it happened.
	EmailVerified bool
}

// Accounts owns every query against the identity tables: users,
// password_credentials, security_events, and bootstrap_state.
//
// It is the one repository in this package that is NOT Account-scoped, and
// that is not an exception to the ownership rule -- it is what the rule is
// built on. These tables are where an Account comes from, so there is no
// owner to bind: `flip accounts list` must see every account before an
// operator can name one, and the bootstrap write creates the very row
// UserJournal would have to be scoped to. Everything downstream of them is
// reached through ForUser instead.
//
// What it deliberately does not expose is any projection of
// password_credentials or security_events. Reads here return User, whose
// fields are the five an operator picking an owner needs; credential
// material has no accessor to be printed through.
type Accounts struct {
	db *sql.DB
	// prefTemplate is the Personal preferences every Account this repository
	// creates starts from; it is the owning Journal's, copied.
	prefTemplate preferences.Preferences
}

// Accounts returns a fresh repository over the identity tables.
func (j *Journal) Accounts() *Accounts {
	return &Accounts{db: j.db, prefTemplate: j.prefTemplate.Clone()}
}

// AllUsers loads every `users` row's non-sensitive User projection, ordered
// by created_at_ms then user_id for a stable listing. Every status/role is
// included, unfiltered -- a pending or disabled account lists exactly like
// an active one, since this is the account list an operator picks an
// explicit owner from, not a login-eligibility view.
func (a *Accounts) AllUsers() ([]User, error) {
	rows, err := a.db.Query(
		"SELECT user_id, email, display_name, status, role, email_verified_at_ms FROM users ORDER BY created_at_ms ASC, user_id ASC",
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
		if err := rows.Scan(&userID, &u.Email, &u.DisplayName, &status, &role, &verifiedAtMs); err != nil {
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
	if userID == "" {
		return nil, nil
	}
	var u User
	var id, status, role string
	var verifiedAtMs sql.NullInt64
	err := a.db.QueryRow(
		"SELECT user_id, email, display_name, status, role, email_verified_at_ms FROM users WHERE user_id = ?",
		string(userID),
	).Scan(&id, &u.Email, &u.DisplayName, &status, &role, &verifiedAtMs)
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
// deliberately never fails this lookup outright -- password_credentials has
// no row until step 04 backs a self-registered Account with one -- so a
// found User with a nil Hash is a real, distinguishable state; login treats
// it exactly like a wrong password rather than a lookup error, per
// api.md's rule that absent credentials must not be observable.
func (a *Accounts) LookupCredentialByEmail(emailKey string) (*Credential, error) {
	if emailKey == "" {
		return nil, nil
	}
	var u User
	var id, status, role string
	var verifiedAtMs sql.NullInt64
	var hash sql.NullString
	err := a.db.QueryRow(
		`SELECT u.user_id, u.email, u.display_name, u.status, u.role, u.email_verified_at_ms, p.password_hash
		 FROM users u LEFT JOIN password_credentials p ON p.user_id = u.user_id
		 WHERE u.email_key = ?`,
		emailKey,
	).Scan(&id, &u.Email, &u.DisplayName, &status, &role, &verifiedAtMs, &hash)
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
// not which address they typed: the current-password check issue #5
// requires before a password or email change ("Check current password for
// password/email changes").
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
		`SELECT u.user_id, u.email, u.display_name, u.status, u.role, u.email_verified_at_ms, p.password_hash
		 FROM users u LEFT JOIN password_credentials p ON p.user_id = u.user_id
		 WHERE u.user_id = ?`,
		string(userID),
	).Scan(&id, &u.Email, &u.DisplayName, &status, &role, &verifiedAtMs, &hash)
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
// own current one (api.md step 04: "Never expose whether a proposed new
// address is already registered"). A caller that could see WHOSE it is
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

// -- bootstrap --------------------------------------------------------------

// EventTypeBootstrapAdminCreated and OutcomeSuccess are the allowlisted
// security_events classification for a successful bootstrap. Both are fixed
// vocabulary, never caller-supplied text.
const (
	EventTypeBootstrapAdminCreated = "bootstrap.admin_created"
	OutcomeSuccess                 = "success"
)

// bootstrapMetadata IS the allowlist for this event's
// security_events.metadata_json. Expressing it as a closed struct with three
// constant-valued fields, rather than as a map a caller fills in, is what
// makes "never raw request bodies, email, credentials, IPs, or cookies"
// (schema.md step 01) true by construction instead of by review: there is no
// parameter through which anything else could arrive.
type bootstrapMetadata struct {
	Source string `json:"source"`
	Role   string `json:"role"`
	Status string `json:"status"`
}

// bootstrapStage names a boundary inside the bootstrap write, for
// bootstrapStageHook. Every name here is bootstrap-prefixed because these
// are package-level identifiers in a package with eleven other files: an
// unqualified `stage` would read as a journal-wide concept rather than as
// this one transaction's fault-injection points.
type bootstrapStage string

const (
	bootstrapStageBeforeBegin     bootstrapStage = "before-begin"
	bootstrapStageAfterAccount    bootstrapStage = "after-account"
	bootstrapStageAfterCredential bootstrapStage = "after-credential"
	bootstrapStageAfterPrefs      bootstrapStage = "after-preferences"
	bootstrapStageAfterEvent      bootstrapStage = "after-event"
	bootstrapStageAfterSetupMark  bootstrapStage = "after-setup-mark"
)

// allBootstrapStages is every hooked boundary, in execution order. The atomicity test
// iterates it, so adding a step to the transaction and forgetting to list it
// here means the new gap simply goes untested -- keep the two together.
var allBootstrapStages = []bootstrapStage{
	bootstrapStageBeforeBegin, bootstrapStageAfterAccount, bootstrapStageAfterCredential, bootstrapStageAfterPrefs,
	bootstrapStageAfterEvent, bootstrapStageAfterSetupMark,
}

// bootstrapStageHook is a test seam at each boundary of the bootstrap write.
// It is
// nil in production, and tests use it two ways: returning an error from one
// stage proves the transaction rolls every earlier insert back, and BLOCKING
// at bootstrapStageBeforeBegin lets concurrent contenders be released onto the
// transaction boundary together, so the race under test is a real one rather
// than an accident of goroutine scheduling.
//
// It is one mutable package-level variable, so a test that sets it must not
// call t.Parallel and must restore it with t.Cleanup.
var bootstrapStageHook func(bootstrapStage) error

func reachBootstrapStage(s bootstrapStage) error {
	if bootstrapStageHook == nil {
		return nil
	}
	return bootstrapStageHook(s)
}

// StorageOp names one step of a durable write, for a StorageError to report
// without quoting any SQL.
type StorageOp string

const (
	StorageOpBegin             StorageOp = "begin"
	StorageOpReadSetupState    StorageOp = "read setup state"
	StorageOpCreateAccount     StorageOp = "create account"
	StorageOpStoreCredential   StorageOp = "store credential"
	StorageOpCreatePreferences StorageOp = "create preferences"
	StorageOpRecordEvent       StorageOp = "record security event"
	StorageOpMarkSetup         StorageOp = "mark setup complete"
	StorageOpCommit            StorageOp = "commit"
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
// the package a line of code sits in, and `flip accounts bootstrap`'s output
// is a contract e2e asserts on.
type StorageError struct {
	Op StorageOp
}

func (e *StorageError) Error() string {
	return fmt.Sprintf("accounts: could not %s", e.Op)
}

// constraintViolation reports whether err is a SQLite constraint failure,
// read from the driver's numeric result code rather than by matching on its
// message text. The interface is declared here rather than importing
// modernc.org/sqlite so this code stays driver-agnostic; SQLITE_CONSTRAINT
// (19) is the primary code every extended constraint code is built from
// (SQLITE_CONSTRAINT_PRIMARYKEY is 19 | 6<<8, and so on).
func constraintViolation(err error) bool {
	var coded interface{ Code() int }
	return errors.As(err, &coded) && coded.Code()&0xFF == sqliteConstraint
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
	sqliteConstraint           = 19
	sqliteConstraintForeignKey = 19 | 3<<8
	sqliteConstraintUnique     = 19 | 8<<8
)

// Bootstrap creates this journal's one initial administrator: an `admin`
// account in `pending` status with no verified email, its password
// credential, an allowlisted audit event, and the singleton bootstrap_state
// completion marker -- all four in one transaction, or none of them.
//
// Exactly-once is enforced two ways, and both are needed. BEGIN IMMEDIATE
// takes the write lock before the state is read, so no two contenders can
// both observe an un-bootstrapped journal and then both write; and
// bootstrap_state's `singleton INTEGER PRIMARY KEY CHECK (singleton = 1)`
// makes a second completion marker physically unrepresentable, so even a
// future caller that reached this table by another path cannot produce two.
// A repeat or losing contender therefore fails closed with
// accounts.ErrAlreadyBootstrapped, having changed nothing about the winner's
// account, credential, marker, or audit event.
//
// The password is hashed BEFORE the transaction opens, by
// accounts.PrepareBootstrap. Argon2id at internal/auth's profile deliberately
// costs tens of milliseconds and 64 MiB; holding SQLite's write lock across
// that would turn every concurrent contender's wait into a busy timeout
// instead of a clean ErrAlreadyBootstrapped. What reaches writeBootstrap is
// an accounts.BootstrapWrite, which carries no password bytes at all, so the
// transaction has nothing left to hash.
func (a *Accounts) Bootstrap(ctx context.Context, req accounts.BootstrapRequest) (accounts.BootstrapResult, error) {
	write, err := accounts.PrepareBootstrap(req)
	if err != nil {
		return accounts.BootstrapResult{}, err
	}
	if err := a.writeBootstrap(ctx, write); err != nil {
		return accounts.BootstrapResult{}, err
	}
	return write.Result(), nil
}

func (a *Accounts) writeBootstrap(ctx context.Context, w accounts.BootstrapWrite) error {
	metadata, err := json.Marshal(bootstrapMetadata{
		Source: "cli",
		Role:   string(auth.RoleAdmin),
		Status: string(auth.StatusPending),
	})
	if err != nil {
		return &StorageError{Op: StorageOpRecordEvent}
	}

	if err := reachBootstrapStage(bootstrapStageBeforeBegin); err != nil {
		return err
	}
	// One physical connection for the whole transaction: BEGIN IMMEDIATE is
	// a connection-scoped statement, and database/sql's pool would otherwise
	// be free to run the statements that follow on a different one.
	conn, err := a.db.Conn(ctx)
	if err != nil {
		return &StorageError{Op: StorageOpBegin}
	}
	defer conn.Close()

	// IMMEDIATE, not the driver's default deferred transaction: the write
	// lock must be held before bootstrap_state is READ, or two contenders
	// can both read "not bootstrapped" and only discover the conflict when
	// they try to upgrade -- which SQLite answers with SQLITE_BUSY rather
	// than by waiting, since a deferred-to-exclusive upgrade cannot be
	// resolved by the busy handler.
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return &StorageError{Op: StorageOpBegin}
	}
	committed := false
	defer func() {
		if !committed {
			// context.Background(), not ctx: a cancelled ctx must still be
			// able to roll back, or the write lock outlives the failure.
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()

	var completed int
	if err := conn.QueryRowContext(ctx,
		`SELECT count(*) FROM bootstrap_state WHERE singleton = 1`).Scan(&completed); err != nil {
		return &StorageError{Op: StorageOpReadSetupState}
	}
	if completed > 0 {
		return accounts.ErrAlreadyBootstrapped
	}

	if _, err := conn.ExecContext(ctx, `INSERT INTO users
		(user_id, email, email_key, display_name, status, role,
		 email_verified_at_ms, created_at_ms, updated_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, NULL, ?, ?)`,
		string(w.UserID), w.Email.Display, w.Email.Key, w.DisplayName,
		string(auth.StatusPending), string(auth.RoleAdmin), w.NowMS, w.NowMS,
	); err != nil {
		return &StorageError{Op: StorageOpCreateAccount}
	}
	if err := reachBootstrapStage(bootstrapStageAfterAccount); err != nil {
		return err
	}

	if _, err := conn.ExecContext(ctx, `INSERT INTO password_credentials
		(user_id, password_hash, changed_at_ms) VALUES (?, ?, ?)`,
		string(w.UserID), string(w.Hash), w.NowMS,
	); err != nil {
		return &StorageError{Op: StorageOpStoreCredential}
	}
	if err := reachBootstrapStage(bootstrapStageAfterCredential); err != nil {
		return err
	}

	// The Personal preferences row is part of creating the Account: if it
	// cannot be written, nothing is.
	if err := insertPreferences(ctx, conn, w.UserID, a.prefTemplate, w.NowMS); err != nil {
		return &StorageError{Op: StorageOpCreatePreferences}
	}
	if err := reachBootstrapStage(bootstrapStageAfterPrefs); err != nil {
		return err
	}

	// actor_user_id is NULL: a local operator running a CLI is not an
	// authenticated principal, and naming the brand-new account as its own
	// actor would assert an authentication that never happened.
	if _, err := conn.ExecContext(ctx, `INSERT INTO security_events
		(event_id, occurred_at_ms, actor_user_id, subject_user_id,
		 event_type, outcome, request_id, metadata_json)
		VALUES (?, ?, NULL, ?, ?, ?, NULL, ?)`,
		w.EventID, w.NowMS, string(w.UserID),
		EventTypeBootstrapAdminCreated, OutcomeSuccess, string(metadata),
	); err != nil {
		return &StorageError{Op: StorageOpRecordEvent}
	}
	if err := reachBootstrapStage(bootstrapStageAfterEvent); err != nil {
		return err
	}

	if _, err := conn.ExecContext(ctx, `INSERT INTO bootstrap_state
		(singleton, completed_at_ms, initial_owner_id) VALUES (1, ?, ?)`,
		w.NowMS, string(w.UserID),
	); err != nil {
		// The singleton primary key is the backstop behind BEGIN IMMEDIATE:
		// if it ever fires, a marker already exists, which means this journal
		// is already bootstrapped -- report that, not a storage failure.
		if constraintViolation(err) {
			return accounts.ErrAlreadyBootstrapped
		}
		return &StorageError{Op: StorageOpMarkSetup}
	}
	if err := reachBootstrapStage(bootstrapStageAfterSetupMark); err != nil {
		return err
	}

	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return &StorageError{Op: StorageOpCommit}
	}
	committed = true
	return nil
}
