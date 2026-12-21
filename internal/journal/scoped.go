package journal

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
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
	return openForUser(journalPath, flagName, raw, func() (*Journal, error) { return Open(journalPath, opts...) })
}

// OpenForUserReadOnly is OpenForUser over OpenExistingReadOnly: the same
// three refusals, for a research command that must not create, upgrade or
// otherwise change the journal it describes.
func OpenForUserReadOnly(journalPath, flagName, raw string) (*Journal, *UserJournal, error) {
	return openForUser(journalPath, flagName, raw, func() (*Journal, error) { return OpenExistingReadOnly(journalPath) })
}

func openForUser(journalPath, flagName, raw string, open func() (*Journal, error)) (*Journal, *UserJournal, error) {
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

	j, err := open()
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

// Portfolio is the repository for one Character's trading record: Offers and
// Offer Observations, Holdings, Recommendations and Suggestions, Decisions,
// overrides, notified fills and history evidence.
//
// It is obtainable only from an owned Account repository, through
// UserJournal.CharacterPortfolio, and only for a Character that Account owns.
// No method takes an owner or Character identifier: every query is bound to
// the Account and Character fixed here, so evidence is scoped before
// anything (Holdings, duplicate pairing, FIFO matching, statistics) is
// derived from it.
type Portfolio struct {
	j           *Journal
	userID      auth.UserID
	characterID string
}

// ErrCharacterNotFound is CharacterPortfolio's refusal for a Character this
// Account does not own. An unknown id and another Account's Character are the
// same error, so a caller cannot tell them apart.
var ErrCharacterNotFound = errors.New("journal: no such character in this account")

// CharacterPortfolio resolves one Character this Account owns and returns its
// Portfolio, or ErrCharacterNotFound.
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

// CharacterID is the Character this Portfolio was resolved for.
func (u *Portfolio) CharacterID() string { return u.characterID }

// Owner names this Portfolio for an analysis that reopens the journal and
// resolves it again through PortfolioFor.
func (u *Portfolio) Owner() PortfolioOwner {
	return PortfolioOwner{UserID: u.userID, CharacterID: u.characterID}
}

// PortfolioOwner is one Character of one Account, as a command edge resolved
// it, for an analysis that opens the journal itself.
type PortfolioOwner struct {
	UserID      auth.UserID
	CharacterID string
}

// PortfolioFor resolves owner's Portfolio through its Account repository, so
// the Character must still belong to that Account.
func (j *Journal) PortfolioFor(ctx context.Context, owner PortfolioOwner) (*Portfolio, error) {
	u, err := j.ForUser(owner.UserID)
	if err != nil {
		return nil, err
	}
	return u.CharacterPortfolio(ctx, owner.CharacterID)
}

// SelectCharacter resolves the Portfolio an operator command works on: the
// Character raw names, or the Account's only Character when raw is empty. It
// never creates a Character and never picks one of several. Each refusal is
// a sentence for the operator; flagName is the caller's own spelling of the
// flag.
func (u *UserJournal) SelectCharacter(ctx context.Context, flagName, raw string) (*Portfolio, error) {
	// Only identities and labels are read, so access as of any time serves.
	list, err := u.Characters().List(ctx, 0)
	if err != nil {
		return nil, err
	}
	if raw != "" {
		pf, err := u.CharacterPortfolio(ctx, raw)
		if errors.Is(err, ErrCharacterNotFound) {
			return nil, fmt.Errorf("%s %q is not a Character of account %s.%s", flagName, raw, u.userID, characterChoices(list.Characters))
		}
		return pf, err
	}
	switch len(list.Characters) {
	case 0:
		return nil, fmt.Errorf("account %s has no Characters yet, so it has no trading records to read or write. "+
			"Connect one through RuneLite: sign in to the QFA Plugin and log into the game, and the first Character it detects is linked.", u.userID)
	case 1:
		return u.CharacterPortfolio(ctx, list.Characters[0].CharacterID)
	default:
		return nil, fmt.Errorf("account %s has several Characters; choose one with %s <id>.%s", u.userID, flagName, characterChoices(list.Characters))
	}
}

// OpenPortfolio is OpenForUser followed by SelectCharacter: the journal and
// the Portfolio an operator's flags name, or an explanation of what to type
// instead. The caller owns the returned Journal and must Close it; on any
// error nothing is left open.
func OpenPortfolio(journalPath, userFlag, rawUser, characterFlag, rawCharacter string, opts ...Option) (*Journal, *Portfolio, error) {
	j, u, err := OpenForUser(journalPath, userFlag, rawUser, opts...)
	if err != nil {
		return nil, nil, err
	}
	pf, err := u.SelectCharacter(context.Background(), characterFlag, rawCharacter)
	if err != nil {
		j.Close()
		return nil, nil, err
	}
	return j, pf, nil
}

// characterChoices lists Characters by app identifier and display label.
func characterChoices(characters []Character) string {
	if len(characters) == 0 {
		return " It has no Characters."
	}
	var b strings.Builder
	b.WriteString(" Its Characters:")
	for _, c := range characters {
		fmt.Fprintf(&b, "\n  %s  %s", c.CharacterID, c.Label())
	}
	return b.String()
}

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
//
// The transaction first joins the journal's write queue, so this process's
// writers take the lock in arrival order and the busy timeout is left to
// cover other processes. A queued writer waits as long as ctx allows.
func withImmediateTx(ctx context.Context, db *journalDB, fn func(context.Context, *sql.Conn) error) error {
	requested := time.Now()
	if err := db.writes.join(ctx); err != nil {
		return fmt.Errorf("journal: begin transaction: %w", err)
	}
	defer db.writes.leave()
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("journal: connection: %w", err)
	}
	defer conn.Close()
	return immediateTxOn(ctx, requested, conn, fn)
}

// withImmediateTxNoWait is withImmediateTx for best-effort writes that must
// never queue for the write lock: it answers errWriteQueueBusy when another
// writer in this process is queued or holding the lock, and its connection's
// busy timeout is zero for the transaction, so BEGIN IMMEDIATE answers
// SQLITE_BUSY at once when another process holds it (busyError recognizes
// both). The timeout is restored before the connection returns to the pool,
// and a connection whose restore cannot be confirmed is discarded rather than
// left to fail later writers early.
func withImmediateTxNoWait(ctx context.Context, db *journalDB, fn func(context.Context, *sql.Conn) error) error {
	requested := time.Now()
	if !db.writes.tryJoin() {
		return errWriteQueueBusy
	}
	defer db.writes.leave()
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("journal: connection: %w", err)
	}
	defer conn.Close()
	var busyTimeoutMs int
	if err := conn.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busyTimeoutMs); err != nil {
		return fmt.Errorf("journal: read busy timeout: %w", err)
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA busy_timeout = 0"); err != nil {
		return fmt.Errorf("journal: clear busy timeout: %w", err)
	}
	defer func() {
		var restored int
		_, restoreErr := conn.ExecContext(context.Background(), fmt.Sprintf("PRAGMA busy_timeout = %d", busyTimeoutMs))
		if restoreErr != nil || conn.QueryRowContext(context.Background(), "PRAGMA busy_timeout").Scan(&restored) != nil || restored != busyTimeoutMs {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()
	return immediateTxOn(ctx, requested, conn, fn)
}

// immediateTxOn is the transaction both runners above share, on a connection
// the caller owns after it has joined the write queue. requested is when the
// caller asked for the lock.
func immediateTxOn(ctx context.Context, requested time.Time, conn *sql.Conn, fn func(context.Context, *sql.Conn) error) error {
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("journal: begin transaction: %w", err)
	}
	hold := holdWriteLock(requested)
	committed := false
	defer func() { hold.release(committed) }()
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
	hold.commit()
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
