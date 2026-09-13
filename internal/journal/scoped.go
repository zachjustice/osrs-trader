package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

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

// ErrRunNotFound is InsertDecision's error when the decision's run never
// appeared in `runs` within the bounded wait -- see InsertDecision's doc
// comment for why that wait exists and why giving up after it is the right
// call. Callers (internal/tradelog/web's POST /api/decisions handler) log
// this distinctly from a genuine write failure.
var ErrRunNotFound = errors.New("journal: run_id not found for decision")

// Run sources. A run row records which workflow produced it, because the
// three have genuinely different timing evidence: a CLI run is stamped from
// the invocation clock, a recommendation carries both a request time and the
// scheduler snapshot time it scored from, and an imported run's times were
// recovered by the owner conversion from a database that predates this
// distinction.
const (
	SourceImport         = "import"
	SourceCLI            = "cli"
	SourceRecommendation = "recommendation"
)

func validSource(s string) bool {
	switch s {
	case SourceImport, SourceCLI, SourceRecommendation:
		return true
	}
	return false
}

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
// id (see Journal.LookupUser), and of the composite foreign keys, which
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
func OpenForUser(journalPath, flagName, raw string) (*Journal, *UserJournal, error) {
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

	j, err := Open(journalPath)
	if err != nil {
		return nil, nil, err
	}
	account, err := j.LookupUser(userID)
	if err != nil {
		j.Close()
		return nil, nil, err
	}
	if account == nil {
		j.Close()
		return nil, nil, fmt.Errorf(
			"no account %s exists in %s. List the accounts with `flip accounts list`, or create the first one with `flip accounts bootstrap`.",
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

// Borrowed is the handle the table-specific stores that compose their own
// SQL over this journal (internal/tradelog/offers) are built from: the
// connection pool, and the Account every statement they write must name.
//
// It exists so that UserJournal -- the repository every application-facing
// caller holds -- exposes no raw pool at all. A handler or command that
// wants a personal row has typed methods and nothing else; reaching the
// pool is a deliberate act with a name of its own, and `grep -r
// journal.Borrow` is the complete list of the places that take it.
//
// That last claim is checked rather than asserted: TestBorrowHasExactlyOneCaller
// runs exactly that grep over the repository on every test run, so a second
// caller has to be added to a list on purpose instead of appearing by
// accident.
//
// The owner travels WITH the pool rather than beside it, because the whole
// risk of lending a pool out is a statement that forgets whose rows it is
// addressing. A store built from one of these cannot be built without an
// Account to name. The pool is borrowed, never owned: the holder must keep
// the Journal open for the store's lifetime and must close the Journal, not
// the pool.
type Borrowed struct {
	pool  *sql.DB
	owner auth.UserID
}

// Pool is the borrowed connection pool. Do not close it.
func (b Borrowed) Pool() *sql.DB { return b.pool }

// Owner is the Account every statement run on Pool must be scoped to.
func (b Borrowed) Owner() auth.UserID { return b.owner }

// Borrow lends this Account's journal pool to a store in another package.
// See Borrowed for why this is a named function rather than a method on the
// repository.
func Borrow(u *UserJournal) Borrowed {
	return Borrowed{pool: u.j.db, owner: u.userID}
}

// -- runs and suggestions ---------------------------------------------------

// Run is one `runs` row: one scored invocation belonging to one Account.
//
// RunID is opaque identity with no time meaning (see the package doc
// comment). CreatedAtMs is the run's event time; ScoreGeneratedAtMs is the
// separate moment the scores were computed, nil when that is genuinely
// unknown -- it is never back-derived from RunID.
type Run struct {
	RunID              int64
	UserID             auth.UserID
	CreatedAtMs        int64
	ScoreGeneratedAtMs *int64
	Source             string
	GitSHA             string
	Semantics          int64
	Config             map[string]any
	// RequestKey/RequestHash/ResponseJSON/PreferencesVersion are the
	// idempotency and preferences fields the shared recommendation contract
	// reserves (plans/userlogin/contracts/schema.md step 08). They are
	// created with the table so that the workflow which needs them adds
	// behavior, not another schema version; CLI runs leave all four nil.
	RequestKey         *string
	RequestHash        *string
	ResponseJSON       *string
	PreferencesVersion *int64
}

// RunRecord is the run-level half of one RecordRun call: everything about a
// run EXCEPT its identity, which the database allocates, and its owner,
// which the repository already carries.
type RunRecord struct {
	CreatedAtMs        int64
	ScoreGeneratedAtMs *int64
	Source             string
	GitSHA             string
	Semantics          int64
	Config             map[string]any
	RequestKey         *string
	RequestHash        *string
	ResponseJSON       *string
	PreferencesVersion *int64
}

// Suggestion is one `suggestions` row. Pointer fields are the nullable
// columns. RunID identifies the owning run within this Account.
type Suggestion struct {
	RunID           int64
	ItemID          int64
	Name            string
	BuyPrice        int64
	SellPrice       int64
	Qty             int64
	NetUnit         float64
	EProfit         float64
	PBuy            float64
	PSell           float64
	PBuyLCB         *float64
	PSellLCB        *float64
	EssBuy          *float64
	EssSell         *float64
	Q               float64
	HorizonHours    float64
	SellWindowHours *float64
	ExpectedHoldH   *float64
	// ExpectedBuyWaitH is the predicted BUY-leg time in hours (evaluate's
	// Quote.BuyWaitH): the recency-median wait until the buy offer is
	// touched. nil when the item's history shows no touch at all, in which
	// case the quote charged the full horizon instead.
	ExpectedBuyWaitH *float64
}

// suggestionColumns is the column set of `suggestions` after user_id and
// run_id, in insert order.
var suggestionColumns = []string{
	"item_id", "name", "buy_price", "sell_price", "qty",
	"net_unit", "e_profit", "p_buy", "p_sell", "p_buy_lcb", "p_sell_lcb",
	"ess_buy", "ess_sell", "q", "horizon_hours", "sell_window_hours",
	"expected_hold_h", "expected_buy_wait_h",
}

var runColumns = []string{
	"run_id", "user_id", "created_at_ms", "score_generated_at_ms", "source",
	"git_sha", "semantics", "config_json", "request_key", "request_hash",
	"response_json", "preferences_version",
}

// RecordRun writes one run and exactly its suggestions as one atomic
// record, and returns the run id the database allocated.
//
// Allocation happens INSIDE the write, which is the whole point: the
// proof-of-concept schema derived a run id from the wall clock, so two
// invocations in the same second silently landed on one row and the
// scheduler had to offset ids per tier to avoid it. An AUTOINCREMENT
// identity cannot collide with a concurrent writer's, cannot be reused
// after a delete, and carries no time meaning to misread -- the run's own
// created_at_ms is its time.
//
// The transaction is BEGIN IMMEDIATE on a dedicated connection rather than
// a deferred database/sql transaction, so two processes recording at the
// same instant queue on the write lock (the DSN's busy timeout waits it
// out) instead of one failing on an upgrade deadlock. A failure while
// writing the suggestions rolls the run back too: an invocation never
// leaves a run row with a partial shortlist under it.
func (u *UserJournal) RecordRun(rec RunRecord, rows []Suggestion) (int64, error) {
	if !validSource(rec.Source) {
		return 0, fmt.Errorf("journal: run source %q must be one of %s, %s, %s",
			rec.Source, SourceImport, SourceCLI, SourceRecommendation)
	}
	if rec.CreatedAtMs < 0 {
		return 0, fmt.Errorf("journal: run created_at_ms must be non-negative, got %d", rec.CreatedAtMs)
	}
	cfgJSON, err := marshalSorted(rec.Config)
	if err != nil {
		return 0, fmt.Errorf("journal: marshal run config: %w", err)
	}

	var runID int64
	err = u.withImmediateTx(context.Background(), func(ctx context.Context, conn *sql.Conn) error {
		res, err := conn.ExecContext(ctx,
			`INSERT INTO runs (user_id, created_at_ms, score_generated_at_ms, source,
			                   git_sha, semantics, config_json, request_key, request_hash,
			                   response_json, preferences_version)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			string(u.userID), rec.CreatedAtMs, rec.ScoreGeneratedAtMs, rec.Source,
			rec.GitSHA, rec.Semantics, cfgJSON, rec.RequestKey, rec.RequestHash,
			rec.ResponseJSON, rec.PreferencesVersion,
		)
		if err != nil {
			return fmt.Errorf("journal: insert run: %w", err)
		}
		runID, err = res.LastInsertId()
		if err != nil {
			return fmt.Errorf("journal: read allocated run id: %w", err)
		}
		// The schema's CHECK already refuses an out-of-range id, so this is
		// unreachable short of a SQLite change; keeping it here turns that
		// constraint failure into a sentence naming the actual limit.
		if runID <= 0 || runID > MaxSafeInteger {
			return fmt.Errorf("journal: allocated run id %d is outside the JSON safe-integer range (1..%d)", runID, MaxSafeInteger)
		}
		return u.insertSuggestions(ctx, conn, runID, rows)
	})
	if err != nil {
		return 0, err
	}
	return runID, nil
}

func (u *UserJournal) insertSuggestions(ctx context.Context, conn *sql.Conn, runID int64, rows []Suggestion) error {
	if len(rows) == 0 {
		return nil
	}
	stmt, err := conn.PrepareContext(ctx, fmt.Sprintf(
		`INSERT OR REPLACE INTO suggestions (user_id, run_id, %s) VALUES (?, ?, %s)`,
		joinColumns(suggestionColumns), placeholdersN(len(suggestionColumns)),
	))
	if err != nil {
		return fmt.Errorf("journal: prepare insert_suggestions: %w", err)
	}
	defer stmt.Close()

	for _, s := range rows {
		if _, err := stmt.ExecContext(ctx,
			string(u.userID), runID,
			s.ItemID, s.Name, s.BuyPrice, s.SellPrice, s.Qty,
			s.NetUnit, s.EProfit, s.PBuy, s.PSell, s.PBuyLCB, s.PSellLCB,
			s.EssBuy, s.EssSell, s.Q, s.HorizonHours, s.SellWindowHours, s.ExpectedHoldH,
			s.ExpectedBuyWaitH,
		); err != nil {
			return fmt.Errorf("journal: insert suggestion (run_id=%d item_id=%d): %w", runID, s.ItemID, err)
		}
	}
	return nil
}

// GetRun loads one of this Account's runs by id, or (nil, nil) when this
// Account has no such run. Another Account's run with that id reads exactly
// like a missing one -- the predicate carries the owner, so there is no
// query here that could see it.
func (u *UserJournal) GetRun(runID int64) (*Run, error) {
	row := u.j.db.QueryRow(
		"SELECT "+joinColumns(runColumns)+" FROM runs WHERE user_id = ? AND run_id = ?",
		string(u.userID), runID,
	)
	r, err := scanRun(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("journal: get run %d: %w", runID, err)
	}
	return &r, nil
}

// AllRuns loads this Account's runs in chronological order: created_at_ms
// ascending, run_id ascending as the tie break. The tie break is what makes
// the order total -- two runs CAN share a millisecond, which is exactly the
// case the old timestamp-as-identity schema could not represent at all.
func (u *UserJournal) AllRuns() ([]Run, error) {
	rows, err := u.j.db.Query(
		"SELECT "+joinColumns(runColumns)+` FROM runs WHERE user_id = ?
		 ORDER BY created_at_ms ASC, run_id ASC`,
		string(u.userID),
	)
	if err != nil {
		return nil, fmt.Errorf("journal: all_runs: %w", err)
	}
	defer rows.Close()

	var out []Run
	for rows.Next() {
		r, err := scanRun(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("journal: scan run row: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func scanRun(scan func(...any) error) (Run, error) {
	var r Run
	var userID, cfgJSON string
	if err := scan(
		&r.RunID, &userID, &r.CreatedAtMs, &r.ScoreGeneratedAtMs, &r.Source,
		&r.GitSHA, &r.Semantics, &cfgJSON, &r.RequestKey, &r.RequestHash,
		&r.ResponseJSON, &r.PreferencesVersion,
	); err != nil {
		return Run{}, err
	}
	r.UserID = auth.UserID(userID)
	if err := json.Unmarshal([]byte(cfgJSON), &r.Config); err != nil {
		return Run{}, fmt.Errorf("unmarshal run %d config_json: %w", r.RunID, err)
	}
	return r, nil
}

// LoadSuggestions loads this Account's suggestion rows, optionally bounded
// by their RUN's created_at_ms (either bound nil to omit it), ordered by
// created_at_ms ascending, then run_id, then e_profit descending.
//
// The bounds are event time, not identity: filtering by run id would be
// filtering by allocation order, which under a shared journal is neither
// this Account's ordering nor any clock's.
func (u *UserJournal) LoadSuggestions(sinceMs, untilMs *int64) ([]Suggestion, error) {
	query := `SELECT s.run_id, ` + prefixColumns("s.", suggestionColumns) + `
		FROM suggestions s
		JOIN runs r ON r.user_id = s.user_id AND r.run_id = s.run_id
		WHERE s.user_id = ?`
	args := []any{string(u.userID)}
	if sinceMs != nil {
		query += " AND r.created_at_ms >= ?"
		args = append(args, *sinceMs)
	}
	if untilMs != nil {
		query += " AND r.created_at_ms <= ?"
		args = append(args, *untilMs)
	}
	query += " ORDER BY r.created_at_ms ASC, r.run_id ASC, s.e_profit DESC"

	rows, err := u.j.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("journal: load_suggestions: %w", err)
	}
	defer rows.Close()

	var out []Suggestion
	for rows.Next() {
		var s Suggestion
		if err := rows.Scan(
			&s.RunID, &s.ItemID, &s.Name, &s.BuyPrice, &s.SellPrice, &s.Qty,
			&s.NetUnit, &s.EProfit, &s.PBuy, &s.PSell, &s.PBuyLCB, &s.PSellLCB,
			&s.EssBuy, &s.EssSell, &s.Q, &s.HorizonHours, &s.SellWindowHours, &s.ExpectedHoldH,
			&s.ExpectedBuyWaitH,
		); err != nil {
			return nil, fmt.Errorf("journal: scan suggestion row: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// -- decisions ---------------------------------------------------------------

// Decision is one `decisions` row: this Account's accept/skip choice for one
// item shown on one of its runs, with the numbers that were actually on
// screen at that moment. OfferUUID is filled in later by
// BackfillDecisionOfferUUID.
//
// DecisionID is nil for a client that has no identity of its own to send
// (the pre-decision-id plugin builds). The column itself is NOT NULL and
// unique per Account, so the repository mints a UUID for those rows --
// which gives every row a stable identity without pretending the client
// supplied one, and without letting one Account's chosen id collide with
// another's.
type Decision struct {
	RowID       int64
	DecidedAtMs int64
	RunID       int64
	ItemID      int64
	Action      string // "accept" or "skip"
	Buy         int64
	Sell        int64
	Qty         int64
	NetUnit     float64
	OfferUUID   *string
	DecisionID  *string
	DeviceID    *string
}

// decisionRunWaitAttempts/decisionRunWaitInterval bound how long
// InsertDecision waits for the decision's `runs` row to exist before giving
// up. Total worst case: (decisionRunWaitAttempts-1) * decisionRunWaitInterval
// = 80ms -- see InsertDecision's doc comment for why this wait exists and
// why giving up after it is the right call, not a compromise.
const (
	decisionRunWaitAttempts = 5
	decisionRunWaitInterval = 20 * time.Millisecond
)

// InsertDecision inserts one `decisions` row, first waiting briefly for its
// run to exist within this Account.
//
// That wait is not defensive padding; it closes a real ordering race.
// internal/tradelog/web's RunPipelineTick publishes the live shortlist --
// and with it, the run id the plugin will send back on this very call --
// around the same moment it journals that tick's `runs` row. The gap is
// normally a fraction of a millisecond, but it is real, and an operator
// decision -- or a test -- fast enough can land inside it. A hard INSERT
// with no wait would reject that decision purely on timing, even though the
// run it names is about to exist.
//
// If the row never appears at all, decisionRunWaitAttempts is not "try a
// little harder" -- it is the signal that the tick's own journal write
// failed outright, a case that path already treats as logged and swallowed
// rather than fatal (the operator's shortlist must never be held up by a
// journal problem). In that case there is nothing for a decision to
// correlate with anyway -- that run's suggestions never landed either, so a
// decisions row naming it would be exactly the orphan the foreign key
// exists to prevent. Returning ErrRunNotFound and dropping the decision
// matches a loss already accepted for the run it belongs to.
func (u *UserJournal) InsertDecision(d Decision) error {
	_, err := u.insertDecision(d, false)
	return err
}

// InsertDecisionRecorded inserts a decision and reports whether a row was
// written, applying the legacy accept-deduplication rule for clients that
// send no decision id of their own.
func (u *UserJournal) InsertDecisionRecorded(d Decision) (bool, error) {
	return u.insertDecision(d, true)
}

func (u *UserJournal) insertDecision(d Decision, dedupeLegacy bool) (bool, error) {
	ctx := context.Background()
	clientSuppliedID := d.DecisionID != nil
	if clientSuppliedID {
		b := []byte(*d.DecisionID)
		if len(b) == 0 || len(b) > 128 || !utf8.Valid(b) || strings.TrimSpace(*d.DecisionID) == "" {
			return false, fmt.Errorf("journal: decision_id must be 1..128 UTF-8 bytes")
		}
	}
	for attempt := 0; ; attempt++ {
		var one int
		err := u.j.db.QueryRowContext(ctx,
			"SELECT 1 FROM runs WHERE user_id = ? AND run_id = ?", string(u.userID), d.RunID,
		).Scan(&one)
		if err == nil {
			break // the run exists for this Account; proceed to the insert below.
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return false, fmt.Errorf("journal: check run_id %d exists before insert_decision: %w", d.RunID, err)
		}
		if attempt >= decisionRunWaitAttempts-1 {
			return false, ErrRunNotFound
		}
		time.Sleep(decisionRunWaitInterval)
	}

	if clientSuppliedID {
		// The duplicate check and insert must share the same write lock.
		// A process-local mutex would not protect concurrent web requests in
		// separate Journal instances, while BEGIN IMMEDIATE does.
		recorded := false
		err := u.withImmediateTx(ctx, func(ctx context.Context, conn *sql.Conn) error {
			var one int
			err := conn.QueryRowContext(ctx,
				"SELECT 1 FROM decisions WHERE user_id = ? AND decision_id = ? LIMIT 1",
				string(u.userID), *d.DecisionID,
			).Scan(&one)
			if err == nil {
				return nil // already recorded for this Account.
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("journal: check decision_id: %w", err)
			}
			if err := u.execInsertDecision(ctx, conn, d, *d.DecisionID); err != nil {
				return err
			}
			recorded = true
			return nil
		})
		if err != nil {
			return false, err
		}
		return recorded, nil
	}

	if dedupeLegacy && d.Action == "accept" {
		var one int
		err := u.j.db.QueryRowContext(ctx,
			`SELECT 1 FROM decisions
			 WHERE user_id=? AND run_id=? AND item_id=? AND action='accept'
			   AND buy=? AND sell=? AND qty=? AND net_unit=?
			   AND decided_at_ms BETWEEN ? AND ? LIMIT 1`,
			string(u.userID), d.RunID, d.ItemID, d.Buy, d.Sell, d.Qty, d.NetUnit,
			d.DecidedAtMs-2000, d.DecidedAtMs+2000,
		).Scan(&one)
		if err == nil {
			return false, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return false, fmt.Errorf("journal: check legacy accept duplicate: %w", err)
		}
	}

	mintedID, err := uuid.NewRandom()
	if err != nil {
		return false, fmt.Errorf("journal: mint decision id: %w", err)
	}
	if err := u.execInsertDecision(ctx, u.j.db, d, mintedID.String()); err != nil {
		return false, err
	}
	return true, nil
}

func (u *UserJournal) execInsertDecision(ctx context.Context, exec execer, d Decision, decisionID string) error {
	_, err := exec.ExecContext(ctx,
		`INSERT INTO decisions (user_id, device_id, decided_at_ms, run_id, item_id, action,
		                        buy, sell, qty, net_unit, offer_uuid, decision_id)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		string(u.userID), d.DeviceID, d.DecidedAtMs, d.RunID, d.ItemID, d.Action,
		d.Buy, d.Sell, d.Qty, d.NetUnit, d.OfferUUID, decisionID,
	)
	if err != nil {
		return fmt.Errorf("journal: insert decision (run_id=%d item_id=%d): %w", d.RunID, d.ItemID, err)
	}
	return nil
}

// decisionColumns is the column set of `decisions`, in select order for
// AllDecisions.
var decisionColumns = []string{
	"row_id", "decided_at_ms", "run_id", "item_id", "action", "buy", "sell",
	"qty", "net_unit", "offer_uuid", "decision_id", "device_id",
}

// AllDecisions loads this Account's decisions, ordered by decided_at_ms
// ascending then row_id ascending (allocation order within one millisecond).
func (u *UserJournal) AllDecisions() ([]Decision, error) {
	rows, err := u.j.db.Query(
		"SELECT "+joinColumns(decisionColumns)+` FROM decisions WHERE user_id = ?
		 ORDER BY decided_at_ms ASC, row_id ASC`,
		string(u.userID),
	)
	if err != nil {
		return nil, fmt.Errorf("journal: all_decisions: %w", err)
	}
	defer rows.Close()

	var out []Decision
	for rows.Next() {
		var d Decision
		if err := rows.Scan(
			&d.RowID, &d.DecidedAtMs, &d.RunID, &d.ItemID, &d.Action, &d.Buy, &d.Sell,
			&d.Qty, &d.NetUnit, &d.OfferUUID, &d.DecisionID, &d.DeviceID,
		); err != nil {
			return nil, fmt.Errorf("journal: scan decision row: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// BackfillDecisionOfferUUID fills offer_uuid on this Account's newest
// `accept` decision for itemID that doesn't have one yet.
//
// This two-step fill exists because the plugin doesn't know an offer's uuid
// at the moment of the operator's click -- OfferTracker only assigns one
// once the offer actually appears in a GE slot. So the plugin's next offer
// push (POST /api/offers) after an accept carries the uuid, and this method
// is the server-side match: called once per BUY offer record in that push
// (see internal/tradelog/web's handlePushOffers).
//
// The match is precise on purpose, per all four of its WHERE clauses:
// user_id must equal, so a decision belonging to another Account is
// unreachable even though the two may hold the same offer uuid; item_id
// must equal, so this can never steal a row belonging to a different item;
// action must be 'accept', so a skip row is never touched; offer_uuid must
// still be NULL, so an already-filled row is never overwritten. Among rows
// that still satisfy all four, the subquery picks exactly one -- the newest
// by decided_at_ms, row_id as a tiebreak for two decisions landing in the
// same millisecond -- and the outer UPDATE matches that one row by row_id.
// Matching by a subquery-selected key, rather than an UPDATE ... ORDER BY
// ... LIMIT 1, is what makes this portable: SQLite only supports the latter
// when compiled with an extension modernc.org/sqlite does not enable, while
// every SQLite build supports a scalar subquery in a WHERE clause.
//
// Returns whether a row was actually updated. False is not an error -- it
// just means there was no unmatched accept decision for this item right
// now (a sell offer, an offer for an item the operator bought without ever
// seeing a recommendation for it, or an accept whose uuid was already
// filled by an earlier push).
func (u *UserJournal) BackfillDecisionOfferUUID(itemID int64, offerUUID string) (bool, error) {
	updated := false
	err := u.withImmediateTx(context.Background(), func(ctx context.Context, conn *sql.Conn) error {
		var exists int
		err := conn.QueryRowContext(ctx,
			"SELECT 1 FROM decisions WHERE user_id = ? AND offer_uuid = ? LIMIT 1",
			string(u.userID), offerUUID,
		).Scan(&exists)
		if err == nil {
			return nil // this Account already linked that offer.
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("journal: check offer uuid: %w", err)
		}
		res, err := conn.ExecContext(ctx,
			`UPDATE decisions
			 SET offer_uuid = ?
			 WHERE user_id = ? AND row_id = (
			     SELECT row_id FROM decisions
			     WHERE user_id = ? AND item_id = ? AND action = 'accept' AND offer_uuid IS NULL
			     ORDER BY decided_at_ms DESC, row_id DESC
			     LIMIT 1
			 )`,
			offerUUID, string(u.userID), string(u.userID), itemID,
		)
		if err != nil {
			return fmt.Errorf("journal: backfill decision offer_uuid item_id=%d: %w", itemID, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("journal: backfill decision offer_uuid rows_affected item_id=%d: %w", itemID, err)
		}
		updated = n > 0
		return nil
	})
	if err != nil {
		return false, err
	}
	return updated, nil
}

// -- shared plumbing --------------------------------------------------------

// withImmediateTx runs fn inside BEGIN IMMEDIATE on one dedicated physical
// connection, committing when fn returns nil and rolling back otherwise.
//
// IMMEDIATE rather than database/sql's deferred Begin: these transactions
// read a uniqueness or ordering fact and then write based on it, so two of
// them racing must serialize on the write lock from the start (the DSN's
// busy timeout waits that out) instead of discovering the conflict during
// an upgrade, which SQLite answers with an immediate SQLITE_BUSY that no
// busy handler retries.
func (u *UserJournal) withImmediateTx(ctx context.Context, fn func(context.Context, *sql.Conn) error) error {
	conn, err := u.j.db.Conn(ctx)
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

func prefixColumns(prefix string, cols []string) string {
	parts := make([]string, len(cols))
	for i, c := range cols {
		parts[i] = prefix + c
	}
	return strings.Join(parts, ", ")
}

// marshalSorted marshals v with map keys in sorted order — Go's
// encoding/json already sorts map[string]any keys when marshaling, so this
// is a thin, explicitly-named wrapper to keep that behavioral requirement
// visible at the call site rather than implicit. A nil config marshals to
// an empty object rather than JSON null, so config_json is always a
// readable object.
func marshalSorted(v map[string]any) (string, error) {
	if v == nil {
		v = map[string]any{}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}
