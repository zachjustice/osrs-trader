package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// ErrNoOwner is ForUser's error for a missing Account identity.
//
// It exists as a typed error, rather than an empty-string check inside every
// query, because "no owner" must fail at CONSTRUCTION -- before a caller can
// hold something that reads or writes personal rows. A repository that
// accepted the zero UserID would have to decide what an unscoped query
// means, and every answer to that question (all rows, the first account, an
// empty result) is a silent data-leak or data-loss bug. There is no such
// repository here to misuse.
var ErrNoOwner = errors.New("journal: a personal repository requires an explicit account id")

// UserJournal is the Account-scoped view of journal.db: the only way to
// reach a personal row.
//
// Every method on it is implicitly "... for this Account", and no method
// takes an owner argument -- the identity is fixed once, by ForUser, at the
// edge that actually knows whose request this is (a validated `--user`
// today; an authenticated principal once browser login exists). A call site
// therefore cannot forget to scope a query, because there is no unscoped
// query to write.
type UserJournal struct {
	j      *Journal
	userID auth.UserID
}

// ForUser returns the repository for one Account's personal records. An
// empty identity is rejected (ErrNoOwner) rather than defaulted: there is
// no "the operator" in a shared journal.
//
// It deliberately does not check that the account exists. Existence is the
// job of the command edge, which can say something useful about a mistyped
// id (see Accounts.LookupUser), and of the composite foreign keys, which
// refuse an unknown owner at write time no matter which code path got
// there. Making construction itself a database round trip would only add a
// check that both of those already make redundant.
func (j *Journal) ForUser(userID auth.UserID) (*UserJournal, error) {
	if strings.TrimSpace(string(userID)) == "" {
		return nil, ErrNoOwner
	}
	return &UserJournal{j: j, userID: userID}, nil
}

// OpenForUser opens journal.db and returns the repository for the account
// somebody TYPED, or an operator-facing explanation of which of the three
// ways they got it wrong.
//
// Omitted, malformed and nonexistent are three different mistakes with
// three different fixes, so they are three different messages -- collapsing
// them into one "bad account id" would leave an operator guessing which.
// What none of them do is PICK an owner: there is no default, no
// first-account fallback and no config key, because journal.db is shared
// and a wrong guess reads or writes one person's trading record as another's.
//
// It lives here, rather than at one command's edge, because every binary in
// this repository that touches a personal row needs the same three checks,
// and a second copy of them is a second chance for one of the three to go
// missing. flagName is the caller's own spelling of the flag (`--user`
// under cobra, `-user` under the standard flag package) so the advice names
// what the operator actually typed.
//
// The caller owns the returned Journal and must Close it; on any error
// nothing is left open.
func OpenForUser(journalPath, flagName, raw string, opts ...Option) (*Journal, *UserJournal, error) {
	userID, err := auth.ParseUserID(raw)
	if err != nil {
		var invalid *auth.InvalidUserIDError
		if errors.As(err, &invalid) && invalid.Reason == auth.InvalidUserIDReasonEmpty {
			return nil, nil, fmt.Errorf(
				"%s is required: this command reads or writes journal records that belong to one account.\n"+
					"List the accounts with `flip accounts list` and pass one, e.g. %s <id>.", flagName, flagName)
		}
		return nil, nil, fmt.Errorf(
			"%s %q is not an account id. Account ids are UUIDs; list them with `flip accounts list`.", flagName, raw)
	}

	j, err := Open(journalPath, opts...)
	if err != nil {
		return nil, nil, err
	}
	account, err := j.Accounts().LookupUser(userID)
	if err != nil {
		j.Close()
		return nil, nil, err
	}
	if account == nil {
		j.Close()
		return nil, nil, fmt.Errorf(
			"no account %s exists in %s. List the accounts with `flip accounts list`.",
			userID, journalPath)
	}
	u, err := j.ForUser(account.UserID)
	if err != nil {
		j.Close()
		return nil, nil, err
	}
	return j, u, nil
}

// UserID is the Account every operation on this repository is scoped to.
func (u *UserJournal) UserID() auth.UserID { return u.userID }

// Portfolio is the repository for the trading record one Account owns:
// Offers and Offer Observations, Holdings, Recommendations and Suggestions,
// Decisions, overrides, notified fills and history evidence.
//
// It is obtainable only from an owned Account repository (UserJournal.Portfolio
// and UserJournal.CharacterPortfolio) and no method takes an owner or
// Portfolio identifier, so the way a Portfolio is derived from its Account is
// decided in those constructors rather than at every consumer.
type Portfolio struct {
	j      *Journal
	userID auth.UserID
	// characterID is the owned Character this Portfolio was resolved for, ""
	// when it was obtained for the Account as a whole.
	characterID string
}

// ErrCharacterNotFound is CharacterPortfolio's refusal for a Character this
// Account does not own. An unknown id and another Account's Character are the
// same error, so a caller cannot tell them apart.
var ErrCharacterNotFound = errors.New("journal: no such character in this account")

// Portfolio returns the Portfolio repository this Account owns.
func (u *UserJournal) Portfolio() *Portfolio {
	return &Portfolio{j: u.j, userID: u.userID}
}

// CharacterPortfolio resolves one Character this Account owns and returns its
// Portfolio, or ErrCharacterNotFound. The records are still stored for the
// Account: an Account has at most one Character while only its first
// detection links one, so that Character's Portfolio is the Account's.
func (u *UserJournal) CharacterPortfolio(ctx context.Context, characterID string) (*Portfolio, error) {
	var found string
	err := u.j.db.QueryRowContext(ctx,
		`SELECT character_id FROM characters WHERE user_id = ? AND character_id = ?`,
		string(u.userID), characterID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrCharacterNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("journal: resolve character: %w", err)
	}
	return &Portfolio{j: u.j, userID: u.userID, characterID: found}, nil
}

// CharacterID is the Character this Portfolio was resolved for, "" when it
// was obtained for the Account as a whole.
func (u *Portfolio) CharacterID() string { return u.characterID }

// -- shared plumbing --------------------------------------------------------

// execer is the subset of *sql.DB / *sql.Tx / *sql.Conn the scoped write
// paths need, so a statement can run standalone (autocommit) or inside a
// shared transaction.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// withImmediateTx runs fn inside BEGIN IMMEDIATE over this Portfolio's
// journal. It is the scoped spelling of withImmediateTx below, which every
// repository in this package that needs the same transaction shares.
func (u *Portfolio) withImmediateTx(ctx context.Context, fn func(context.Context, *sql.Conn) error) error {
	return withImmediateTx(ctx, u.j.db, fn)
}

// withImmediateTx runs fn inside BEGIN IMMEDIATE on one dedicated physical
// connection, committing when fn returns nil and rolling back otherwise.
//
// One physical connection for the whole transaction, because BEGIN
// IMMEDIATE is a connection-scoped statement and database/sql's pool would
// otherwise be free to run the statements that follow on a different one.
//
// IMMEDIATE rather than database/sql's deferred Begin: these transactions
// read a uniqueness or ordering fact and then write based on it, so two of
// them racing must serialize on the write lock from the start (the DSN's
// busy timeout waits that out) instead of discovering the conflict during
// an upgrade, which SQLite answers with an immediate SQLITE_BUSY that no
// busy handler retries.
func withImmediateTx(ctx context.Context, db *sql.DB, fn func(context.Context, *sql.Conn) error) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("journal: connection: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("journal: begin transaction: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			// context.Background(), not ctx: a cancelled ctx must still be
			// able to roll back, or the write lock outlives the failure.
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	if err := fn(ctx, conn); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("journal: commit transaction: %w", err)
	}
	committed = true
	return nil
}

func joinColumns(cols []string) string {
	out := ""
	for i, c := range cols {
		if i > 0 {
			out += ", "
		}
		out += c
	}
	return out
}

func placeholdersN(n int) string {
	out := ""
	for i := 0; i < n; i++ {
		if i > 0 {
			out += ", "
		}
		out += "?"
	}
	return out
}

func prefixColumns(prefix string, cols []string) string {
	parts := make([]string, len(cols))
	for i, c := range cols {
		parts[i] = prefix + c
	}
	return strings.Join(parts, ", ")
}
