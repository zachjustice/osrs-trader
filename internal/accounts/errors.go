package accounts

import "fmt"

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
