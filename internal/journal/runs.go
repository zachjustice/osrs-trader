package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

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
