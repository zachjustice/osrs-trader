package accounts

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// MaxDisplayNameBytes bounds the operator's chosen label. Display names are
// not usernames and are not unique (schema.md step 01); the bound exists so
// one unbounded argument cannot write an arbitrarily large row, not to
// enforce any naming policy.
const MaxDisplayNameBytes = 128

// SetupStatusCompleted is the only setup status Bootstrap ever reports. It
// exists as a named constant because it is part of the command's success
// output shape, which e2e asserts on.
const SetupStatusCompleted = "completed"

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

// BootstrapRequest is the operator-supplied input to Bootstrap. Password is
// raw bytes read from stdin, never a string parsed out of a command line --
// see cmd/flip's accounts command for why the CLI has no password argument.
type BootstrapRequest struct {
	Email       string
	DisplayName string
	Password    []byte
	// NowMS is the wall clock in Unix milliseconds, supplied by the caller
	// rather than read here, so this package stays testable without the
	// environment (see internal/clock's package doc).
	NowMS int64
}

// BootstrapResult is everything a successful Bootstrap discloses: the new
// administrator's id and the setup status. Nothing about the credential --
// not the hash, not its parameters, not its salt -- is reachable from here,
// so a caller cannot print what it cannot hold.
type BootstrapResult struct {
	UserID      auth.UserID
	SetupStatus string
}

// stage names a boundary inside the bootstrap write, for stageHook.
type stage string

const (
	stageBeforeBegin     stage = "before-begin"
	stageAfterAccount    stage = "after-account"
	stageAfterCredential stage = "after-credential"
	stageAfterEvent      stage = "after-event"
	stageAfterSetupMark  stage = "after-setup-mark"
)

// allStages is every hooked boundary, in execution order. The atomicity test
// iterates it, so adding a step to the transaction and forgetting to list it
// here means the new gap simply goes untested -- keep the two together.
var allStages = []stage{
	stageBeforeBegin, stageAfterAccount, stageAfterCredential,
	stageAfterEvent, stageAfterSetupMark,
}

// stageHook is a test seam at each boundary of the bootstrap write. It is
// nil in production, and tests use it two ways: returning an error from one
// stage proves the transaction rolls every earlier insert back, and BLOCKING
// at stageBeforeBegin lets concurrent contenders be released onto the
// transaction boundary together, so the race under test is a real one rather
// than an accident of goroutine scheduling.
//
// It is one mutable package-level variable, so a test that sets it must not
// call t.Parallel and must restore it with t.Cleanup.
var stageHook func(stage) error

func reach(s stage) error {
	if stageHook == nil {
		return nil
	}
	return stageHook(s)
}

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
// ErrAlreadyBootstrapped, having changed nothing about the winner's account,
// credential, marker, or audit event.
//
// The password is hashed BEFORE the transaction opens. Argon2id at
// internal/auth's profile deliberately costs tens of milliseconds and 64 MiB;
// holding SQLite's write lock across that would turn every concurrent
// contender's wait into a busy timeout instead of a clean
// ErrAlreadyBootstrapped.
func Bootstrap(ctx context.Context, db *sql.DB, req BootstrapRequest) (BootstrapResult, error) {
	email, err := auth.NormalizeEmail(req.Email)
	if err != nil {
		return BootstrapResult{}, err
	}
	displayName, err := normalizeDisplayName(req.DisplayName)
	if err != nil {
		return BootstrapResult{}, err
	}
	if len(req.Password) == 0 {
		return BootstrapResult{}, &InvalidPasswordError{}
	}
	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		return BootstrapResult{}, err
	}

	userID, err := auth.NewUserID()
	if err != nil {
		return BootstrapResult{}, err
	}
	eventID, err := newIdentifier()
	if err != nil {
		return BootstrapResult{}, err
	}
	metadata, err := json.Marshal(bootstrapMetadata{
		Source: "cli",
		Role:   string(auth.RoleAdmin),
		Status: string(auth.StatusPending),
	})
	if err != nil {
		return BootstrapResult{}, &StorageError{Op: StorageOpRecordEvent}
	}

	if err := writeBootstrap(ctx, db, bootstrapWrite{
		userID:      userID,
		email:       email,
		displayName: displayName,
		hash:        hash,
		eventID:     eventID,
		metadata:    string(metadata),
		nowMS:       req.NowMS,
	}); err != nil {
		return BootstrapResult{}, err
	}
	return BootstrapResult{UserID: userID, SetupStatus: SetupStatusCompleted}, nil
}

// bootstrapWrite is everything the transaction needs, already validated,
// normalized, hashed and minted. Separating it from Bootstrap keeps the one
// function that holds a write lock free of any work that could have been
// done before taking it.
type bootstrapWrite struct {
	userID      auth.UserID
	email       auth.NormalizedEmail
	displayName string
	hash        auth.EncodedHash
	eventID     string
	metadata    string
	nowMS       int64
}

func writeBootstrap(ctx context.Context, db *sql.DB, w bootstrapWrite) error {
	if err := reach(stageBeforeBegin); err != nil {
		return err
	}
	// One physical connection for the whole transaction: BEGIN IMMEDIATE is
	// a connection-scoped statement, and database/sql's pool would otherwise
	// be free to run the statements that follow on a different one.
	conn, err := db.Conn(ctx)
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
		return ErrAlreadyBootstrapped
	}

	if _, err := conn.ExecContext(ctx, `INSERT INTO users
		(user_id, email, email_key, display_name, status, role,
		 email_verified_at_ms, created_at_ms, updated_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, NULL, ?, ?)`,
		string(w.userID), w.email.Display, w.email.Key, w.displayName,
		string(auth.StatusPending), string(auth.RoleAdmin), w.nowMS, w.nowMS,
	); err != nil {
		return &StorageError{Op: StorageOpCreateAccount}
	}
	if err := reach(stageAfterAccount); err != nil {
		return err
	}

	if _, err := conn.ExecContext(ctx, `INSERT INTO password_credentials
		(user_id, password_hash, changed_at_ms) VALUES (?, ?, ?)`,
		string(w.userID), string(w.hash), w.nowMS,
	); err != nil {
		return &StorageError{Op: StorageOpStoreCredential}
	}
	if err := reach(stageAfterCredential); err != nil {
		return err
	}

	// actor_user_id is NULL: a local operator running a CLI is not an
	// authenticated principal, and naming the brand-new account as its own
	// actor would assert an authentication that never happened.
	if _, err := conn.ExecContext(ctx, `INSERT INTO security_events
		(event_id, occurred_at_ms, actor_user_id, subject_user_id,
		 event_type, outcome, request_id, metadata_json)
		VALUES (?, ?, NULL, ?, ?, ?, NULL, ?)`,
		w.eventID, w.nowMS, string(w.userID),
		EventTypeBootstrapAdminCreated, OutcomeSuccess, w.metadata,
	); err != nil {
		return &StorageError{Op: StorageOpRecordEvent}
	}
	if err := reach(stageAfterEvent); err != nil {
		return err
	}

	if _, err := conn.ExecContext(ctx, `INSERT INTO bootstrap_state
		(singleton, completed_at_ms, initial_owner_id) VALUES (1, ?, ?)`,
		w.nowMS, string(w.userID),
	); err != nil {
		// The singleton primary key is the backstop behind BEGIN IMMEDIATE:
		// if it ever fires, a marker already exists, which means this journal
		// is already bootstrapped -- report that, not a storage failure.
		if constraintViolation(err) {
			return ErrAlreadyBootstrapped
		}
		return &StorageError{Op: StorageOpMarkSetup}
	}
	if err := reach(stageAfterSetupMark); err != nil {
		return err
	}

	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return &StorageError{Op: StorageOpCommit}
	}
	committed = true
	return nil
}

// normalizeDisplayName applies the display-name label policy: trim
// surrounding whitespace, require something left, and bound the result.
// Unlike an email it is neither lowercased nor unique -- it is a label the
// operator chose for themselves, not an identifier anything looks up by.
func normalizeDisplayName(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", &InvalidDisplayNameError{Reason: InvalidDisplayNameReasonEmpty}
	}
	if len(trimmed) > MaxDisplayNameBytes {
		return "", &InvalidDisplayNameError{Reason: InvalidDisplayNameReasonTooLong}
	}
	return trimmed, nil
}
