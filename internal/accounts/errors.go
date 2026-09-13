package accounts

import (
	"errors"
	"fmt"
)

// ErrAlreadyBootstrapped reports that this journal already has its one
// initial administrator: bootstrap_state's singleton row is present, so the
// caller's attempt changed nothing. It is the result both of a plain repeat
// invocation and of losing a race to a concurrent contender -- the two are
// deliberately indistinguishable, because the durable end state they leave
// behind is identical and no caller should branch on which one happened.
var ErrAlreadyBootstrapped = errors.New("accounts: this journal already has its initial administrator")

// InvalidDisplayNameReason is the closed set of reasons a display name is
// rejected. Callers branch on these values rather than on error text.
type InvalidDisplayNameReason string

const (
	InvalidDisplayNameReasonEmpty   InvalidDisplayNameReason = "empty"
	InvalidDisplayNameReasonTooLong InvalidDisplayNameReason = "too-long"
)

// InvalidDisplayNameError reports why a candidate display name failed the
// label policy. It carries the reason, never the candidate value.
type InvalidDisplayNameError struct {
	Reason InvalidDisplayNameReason
}

func (e *InvalidDisplayNameError) Error() string {
	return fmt.Sprintf("accounts: invalid display name: %s", e.Reason)
}

// InvalidPasswordError reports that no password was supplied at all. Every
// other password policy -- the size bound, the prohibition on rewriting
// password bytes -- belongs to internal/auth and surfaces as its errors.
// This package refuses only the empty credential, which would otherwise
// create an administrator nobody can prove they are.
type InvalidPasswordError struct{}

func (e *InvalidPasswordError) Error() string {
	return "accounts: password is empty"
}

// IdentifierGenerationError reports that the system could not obtain random
// bytes for a new row identifier. It intentionally does not expose the
// entropy source's error text.
type IdentifierGenerationError struct{}

func (e *IdentifierGenerationError) Error() string {
	return "accounts: cannot generate identifier"
}

// StorageOp names one step of a durable write, for a StorageError to report
// without quoting any SQL.
type StorageOp string

const (
	StorageOpBegin           StorageOp = "begin"
	StorageOpReadSetupState  StorageOp = "read setup state"
	StorageOpCreateAccount   StorageOp = "create account"
	StorageOpStoreCredential StorageOp = "store credential"
	StorageOpRecordEvent     StorageOp = "record security event"
	StorageOpMarkSetup       StorageOp = "mark setup complete"
	StorageOpCommit          StorageOp = "commit"
)

// StorageError reports that a durable write step failed, naming the step and
// deliberately RETAINING NOTHING ELSE -- not the driver error, not the
// statement, not the values bound to it. A wrapped sqlite error would put
// column names, constraint names, and sometimes the offending value itself
// into an operator's terminal and shell history; see this package's doc
// comment for why that trade is refused.
type StorageError struct {
	Op StorageOp
}

func (e *StorageError) Error() string {
	return fmt.Sprintf("accounts: could not %s", e.Op)
}

// constraintViolation reports whether err is a SQLite constraint failure,
// read from the driver's numeric result code rather than by matching on its
// message text. The interface is declared here rather than importing
// modernc.org/sqlite so this package stays driver-agnostic; SQLITE_CONSTRAINT
// (19) is the primary code every extended constraint code is built from
// (SQLITE_CONSTRAINT_PRIMARYKEY is 19 | 6<<8, and so on).
func constraintViolation(err error) bool {
	var coded interface{ Code() int }
	return errors.As(err, &coded) && coded.Code()&0xFF == sqliteConstraint
}

const sqliteConstraint = 19
