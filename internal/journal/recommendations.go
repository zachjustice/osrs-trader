package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// Recommendation sources. A recommendation row records which workflow produced it, because the
// three have genuinely different timing evidence: a CLI recommendation is stamped from
// the invocation clock, a recommendation carries both a request time and the
// scheduler snapshot time it scored from, and an imported recommendation's times were
// recovered by the owner conversion from a database that predates this
// distinction.
const (
	SourceImport         = "import"
	SourceCLI            = "cli"
	SourceRecommendation = "recommendation"
)

// SemanticsServedRecommendation is the semantics value of every
// Recommendation saved by POST /api/recommendations (issue #165). It is a
// separate stratum from cmd/flip's scoringSemantics (14, stamped on rows
// journaled before local mode was removed) even though both read one scoring
// model,
// because the rows answer a different question: a served Recommendation is
// one Account's request, filtered by its Personal preferences and sized to
// the gold and Slots it sent, and many such requests can share one Market
// Snapshot. Its created_at_ms is the request time and its
// score_generated_at_ms the snapshot it was served from.
//
// Readers decide what a row means through ServedSemantics, never through
// source (rows from the removed local-mode scheduler also carry source =
// recommendation) and never by comparing an id or a timestamp with history.
// Imported, CLI and local-mode scheduler rows keep the semantics they were
// written with. A later scoring
// change gives served rows a new value above every one in use and adds it
// to ServedSemantics.
const SemanticsServedRecommendation int64 = 15

// ServedSemantics reports whether semantics marks a Recommendation served on
// request: one poll by one Account, so several of them can be the same
// market exposure (see internal/grade's exposure deduplication).
func ServedSemantics(semantics int64) bool {
	return semantics == SemanticsServedRecommendation
}

func validSource(s string) bool {
	switch s {
	case SourceImport, SourceCLI, SourceRecommendation:
		return true
	}
	return false
}

// -- recommendations and suggestions ---------------------------------------------------

// Recommendation is one `recommendations` row: one scored invocation belonging to one Account.
//
// RecommendationID is opaque identity with no time meaning (see the package doc
// comment). CreatedAtMs is the recommendation's event time; ScoreGeneratedAtMs is the
// separate moment the scores were computed, nil when that is genuinely
// unknown -- it is never back-derived from RecommendationID.
type Recommendation struct {
	RecommendationID   int64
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
	// behavior, not another schema version; CLI recommendations leave all four nil.
	RequestKey         *string
	RequestHash        *string
	ResponseJSON       *string
	PreferencesVersion *int64
}

// RecommendationRecord is the recommendation-level half of one RecordRecommendation call: everything about a
// recommendation EXCEPT its identity, which the database allocates, and its owner,
// which the repository already carries.
type RecommendationRecord struct {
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
// columns. RecommendationID identifies the owning recommendation within this Account.
type Suggestion struct {
	RecommendationID int64
	ItemID           int64
	Name             string
	BuyPrice         int64
	SellPrice        int64
	Qty              int64
	NetUnit          float64
	EProfit          float64
	PBuy             float64
	PSell            float64
	PBuyLCB          *float64
	PSellLCB         *float64
	EssBuy           *float64
	EssSell          *float64
	Q                float64
	HorizonHours     float64
	SellWindowHours  *float64
	ExpectedHoldH    *float64
	// ExpectedBuyWaitH is the predicted BUY-leg time in hours (evaluate's
	// Quote.BuyWaitH): the recency-median wait until the buy offer is
	// touched. nil when the item's history shows no touch at all, in which
	// case the quote charged the full horizon instead.
	ExpectedBuyWaitH *float64
}

// suggestionColumns is the column set of `suggestions` after user_id and
// recommendation_id, in insert order.
var suggestionColumns = []string{
	"item_id", "name", "buy_price", "sell_price", "qty",
	"net_unit", "e_profit", "p_buy", "p_sell", "p_buy_lcb", "p_sell_lcb",
	"ess_buy", "ess_sell", "q", "horizon_hours", "sell_window_hours",
	"expected_hold_h", "expected_buy_wait_h",
}

var recommendationColumns = []string{
	"recommendation_id", "user_id", "created_at_ms", "score_generated_at_ms", "source",
	"git_sha", "semantics", "config_json", "request_key", "request_hash",
	"response_json", "preferences_version",
}

// RecordRecommendation writes one recommendation and exactly its suggestions as one atomic
// record, and returns the recommendation id the database allocated.
//
// Allocation happens INSIDE the write, which is the whole point: the
// proof-of-concept schema derived a recommendation id from the wall clock, so two
// invocations in the same second silently landed on one row and the
// scheduler had to offset ids per tier to avoid it. An AUTOINCREMENT
// identity cannot collide with a concurrent writer's, cannot be reused
// after a delete, and carries no time meaning to misread -- the recommendation's own
// created_at_ms is its time.
//
// The transaction is BEGIN IMMEDIATE on a dedicated connection rather than
// a deferred database/sql transaction, so two processes recording at the
// same instant queue on the write lock (the DSN's busy timeout waits it
// out) instead of one failing on an upgrade deadlock. A failure while
// writing the suggestions rolls the recommendation back too: an invocation never
// leaves a recommendation row with a partial shortlist under it.
func (u *UserJournal) RecordRecommendation(rec RecommendationRecord, rows []Suggestion) (int64, error) {
	cfgJSON, err := validRecommendationRecord(rec)
	if err != nil {
		return 0, err
	}
	var recommendationID int64
	err = u.withImmediateTx(context.Background(), func(ctx context.Context, conn *sql.Conn) error {
		recommendationID, err = u.insertRecommendation(ctx, conn, rec, cfgJSON)
		if err != nil {
			return err
		}
		return u.insertSuggestions(ctx, conn, recommendationID, rows)
	})
	if err != nil {
		return 0, err
	}
	return recommendationID, nil
}

// ErrResponseJSONReserved is RecordServedRecommendation's refusal of a
// record that already carries a response: the response is rendered from
// the identity the database allocates, so a caller cannot supply one.
var ErrResponseJSONReserved = errors.New("journal: a served recommendation's response_json is rendered inside the write, not supplied")

// ErrRequestKeyRequired is RecordServedRecommendation's refusal of a record
// without both a request key and a request hash: every served
// Recommendation answers exactly one idempotent request (issue #159).
var ErrRequestKeyRequired = errors.New("journal: a served recommendation needs a request key and a request hash")

// ErrRequestKeyConflict reports that this Account already used a request key
// for a request with a different hash. Nothing is written.
var ErrRequestKeyConflict = errors.New("journal: request key already answers a different request")

// ServedRecommendation is the committed answer to one idempotent request:
// the Recommendation it created, the request hash it was keyed with, and
// the exact response bytes stored with it.
type ServedRecommendation struct {
	RecommendationID int64
	RequestHash      string
	Response         []byte
	// Replayed is true when RecordServedRecommendation found the key
	// already committed with the same hash and wrote nothing: Response is
	// the earlier commit's, not the caller's render.
	Replayed bool
}

// ServedRecommendationDraft is built only after an absent request key has
// been confirmed under the journal's write lock. Build must not access the
// journal: it may inspect a market snapshot and take an allowance token.
type ServedRecommendationDraft struct {
	Record      RecommendationRecord
	Suggestions []Suggestion
	Render      func(recommendationID int64) ([]byte, error)
}

// ServeRecommendation serializes the key check, creation work and commit
// across every process sharing this journal. Build is never called for a
// committed key; if it fails, the transaction rolls back without a row.
func (u *UserJournal) ServeRecommendation(ctx context.Context, requestKey, requestHash string,
	build func() (ServedRecommendationDraft, error)) (ServedRecommendation, error) {
	if requestKey == "" || requestHash == "" {
		return ServedRecommendation{}, ErrRequestKeyRequired
	}
	var served ServedRecommendation
	err := u.withImmediateTx(ctx, func(ctx context.Context, conn *sql.Conn) error {
		prior, err := u.servedForKey(ctx, conn, requestKey)
		if err != nil {
			return err
		}
		if prior != nil {
			if prior.RequestHash != requestHash {
				return ErrRequestKeyConflict
			}
			prior.Replayed = true
			served = *prior
			return nil
		}
		draft, err := build()
		if err != nil {
			return err
		}
		draft.Record.RequestKey = &requestKey
		draft.Record.RequestHash = &requestHash
		if draft.Record.ResponseJSON != nil {
			return ErrResponseJSONReserved
		}
		cfgJSON, err := validRecommendationRecord(draft.Record)
		if err != nil {
			return err
		}
		recommendationID, err := u.insertRecommendation(ctx, conn, draft.Record, cfgJSON)
		if err != nil {
			return err
		}
		if err := u.insertSuggestions(ctx, conn, recommendationID, draft.Suggestions); err != nil {
			return err
		}
		response, err := draft.Render(recommendationID)
		if err != nil {
			return fmt.Errorf("journal: render recommendation %d response: %w", recommendationID, err)
		}
		res, err := conn.ExecContext(ctx,
			`UPDATE recommendations SET response_json = ?
			 WHERE user_id = ? AND recommendation_id = ? AND response_json IS NULL`,
			string(response), string(u.userID), recommendationID,
		)
		if err != nil {
			return fmt.Errorf("journal: store recommendation %d response: %w", recommendationID, err)
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return fmt.Errorf("journal: store recommendation %d response: %d rows, %v", recommendationID, n, err)
		}
		served = ServedRecommendation{RecommendationID: recommendationID, RequestHash: requestHash, Response: response}
		return nil
	})
	if err != nil {
		return ServedRecommendation{}, err
	}
	return served, nil
}

// RecordServedRecommendation is RecordRecommendation for a Recommendation
// that is about to be sent to its Account: the recommendation row, exactly
// rows as its Suggestions, and the serialized response, committed as one
// transaction before the caller may send anything.
//
// The response names the recommendation id the database allocates inside
// that same transaction, so the caller supplies render rather than bytes:
// it is called once, after the id exists and the Suggestions are written,
// and whatever it returns is stored as response_json (which must be valid
// JSON) and returned unchanged as the bytes to send. render receives only
// the id -- never the transaction -- and must not reach the journal. Any
// failure, render's included, rolls everything back: no recommendation,
// no Suggestion and no response survive, so a caller that sends only what
// this returns never sends advice that is not committed.
//
// rec.RequestKey and rec.RequestHash are required and resolved inside the
// same BEGIN IMMEDIATE transaction, before anything is written (issue
// #159). A key this Account already committed with the same hash returns
// that commit's stored response with Replayed set and writes nothing;
// render is not called. The same key with a different hash is
// ErrRequestKeyConflict. Because the write lock is taken before the key is
// read, concurrent first attempts with one key serialize: exactly one
// inserts, and every later one -- in this process or another on the same
// journal -- reads its commit instead of reaching the unique index. The key,
// its hash, the response and the Suggestions are therefore only ever
// stored together.
//
// rec.ResponseJSON must be nil.
func (u *UserJournal) RecordServedRecommendation(ctx context.Context, rec RecommendationRecord, rows []Suggestion,
	render func(recommendationID int64) ([]byte, error)) (ServedRecommendation, error) {
	if rec.ResponseJSON != nil {
		return ServedRecommendation{}, ErrResponseJSONReserved
	}
	if rec.RequestKey == nil || *rec.RequestKey == "" || rec.RequestHash == nil || *rec.RequestHash == "" {
		return ServedRecommendation{}, ErrRequestKeyRequired
	}
	if _, err := validRecommendationRecord(rec); err != nil {
		return ServedRecommendation{}, err
	}
	return u.ServeRecommendation(ctx, *rec.RequestKey, *rec.RequestHash, func() (ServedRecommendationDraft, error) {
		return ServedRecommendationDraft{Record: rec, Suggestions: rows, Render: render}, nil
	})
}

// ServedRecommendationForKey returns the committed answer this Account
// stored under requestKey, or (nil, nil) when it has none. Another
// Account's use of the same key reads exactly like an unused one. It is the
// cheap read a retry is answered from; RecordServedRecommendation repeats it
// inside its own transaction, so a caller never has to trust it for
// correctness.
func (u *UserJournal) ServedRecommendationForKey(ctx context.Context, requestKey string) (*ServedRecommendation, error) {
	conn, err := u.j.db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("journal: connection: %w", err)
	}
	defer conn.Close()
	return u.servedForKey(ctx, conn, requestKey)
}

// servedForKey reads this Account's Recommendation for requestKey on conn.
// A keyed row is only ever committed with its hash and response, so one
// without them is an integrity error rather than a miss.
func (u *UserJournal) servedForKey(ctx context.Context, conn *sql.Conn, requestKey string) (*ServedRecommendation, error) {
	var id int64
	var hash, response sql.NullString
	err := conn.QueryRowContext(ctx,
		`SELECT recommendation_id, request_hash, response_json FROM recommendations
		 WHERE user_id = ? AND request_key = ?`,
		string(u.userID), requestKey,
	).Scan(&id, &hash, &response)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("journal: read recommendation request key: %w", err)
	}
	if !hash.Valid || !response.Valid {
		return nil, fmt.Errorf("journal: integrity error: recommendation %d holds a request key without its hash or response", id)
	}
	return &ServedRecommendation{RecommendationID: id, RequestHash: hash.String, Response: []byte(response.String)}, nil
}

// validRecommendationRecord checks rec's facts and returns its config_json.
func validRecommendationRecord(rec RecommendationRecord) (string, error) {
	if !validSource(rec.Source) {
		return "", fmt.Errorf("journal: recommendation source %q must be one of %s, %s, %s",
			rec.Source, SourceImport, SourceCLI, SourceRecommendation)
	}
	if rec.CreatedAtMs < 0 {
		return "", fmt.Errorf("journal: recommendation created_at_ms must be non-negative, got %d", rec.CreatedAtMs)
	}
	cfgJSON, err := marshalSorted(rec.Config)
	if err != nil {
		return "", fmt.Errorf("journal: marshal recommendation config: %w", err)
	}
	return cfgJSON, nil
}

// insertRecommendation writes rec's row on conn's open transaction and
// returns the identity the database allocated for it.
func (u *UserJournal) insertRecommendation(ctx context.Context, conn *sql.Conn, rec RecommendationRecord, cfgJSON string) (int64, error) {
	res, err := conn.ExecContext(ctx,
		`INSERT INTO recommendations (user_id, created_at_ms, score_generated_at_ms, source,
		                   git_sha, semantics, config_json, request_key, request_hash,
		                   response_json, preferences_version)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		string(u.userID), rec.CreatedAtMs, rec.ScoreGeneratedAtMs, rec.Source,
		rec.GitSHA, rec.Semantics, cfgJSON, rec.RequestKey, rec.RequestHash,
		rec.ResponseJSON, rec.PreferencesVersion,
	)
	if err != nil {
		return 0, fmt.Errorf("journal: insert recommendation: %w", err)
	}
	recommendationID, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("journal: read allocated recommendation id: %w", err)
	}
	// The schema's CHECK already refuses an out-of-range id, so this is
	// unreachable short of a SQLite change; keeping it here turns that
	// constraint failure into a sentence naming the actual limit.
	if recommendationID <= 0 || recommendationID > MaxSafeInteger {
		return 0, fmt.Errorf("journal: allocated recommendation id %d is outside the JSON safe-integer range (1..%d)", recommendationID, MaxSafeInteger)
	}
	return recommendationID, nil
}

func (u *UserJournal) insertSuggestions(ctx context.Context, conn *sql.Conn, recommendationID int64, rows []Suggestion) error {
	if len(rows) == 0 {
		return nil
	}
	stmt, err := conn.PrepareContext(ctx, fmt.Sprintf(
		`INSERT OR REPLACE INTO suggestions (user_id, recommendation_id, %s) VALUES (?, ?, %s)`,
		joinColumns(suggestionColumns), placeholdersN(len(suggestionColumns)),
	))
	if err != nil {
		return fmt.Errorf("journal: prepare insert_suggestions: %w", err)
	}
	defer stmt.Close()

	for _, s := range rows {
		if _, err := stmt.ExecContext(ctx,
			string(u.userID), recommendationID,
			s.ItemID, s.Name, s.BuyPrice, s.SellPrice, s.Qty,
			s.NetUnit, s.EProfit, s.PBuy, s.PSell, s.PBuyLCB, s.PSellLCB,
			s.EssBuy, s.EssSell, s.Q, s.HorizonHours, s.SellWindowHours, s.ExpectedHoldH,
			s.ExpectedBuyWaitH,
		); err != nil {
			return fmt.Errorf("journal: insert suggestion (recommendation_id=%d item_id=%d): %w", recommendationID, s.ItemID, err)
		}
	}
	return nil
}

// GetRecommendation loads one of this Account's recommendations by id, or (nil, nil) when this
// Account has no such recommendation. Another Account's recommendation with that id reads exactly
// like a missing one -- the predicate carries the owner, so there is no
// query here that could see it.
func (u *UserJournal) GetRecommendation(recommendationID int64) (*Recommendation, error) {
	row := u.j.db.QueryRow(
		"SELECT "+joinColumns(recommendationColumns)+" FROM recommendations WHERE user_id = ? AND recommendation_id = ?",
		string(u.userID), recommendationID,
	)
	r, err := scanRecommendation(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("journal: get recommendation %d: %w", recommendationID, err)
	}
	return &r, nil
}

// AllRecommendations loads this Account's recommendations in chronological order: created_at_ms
// ascending, recommendation_id ascending as the tie break. The tie break is what makes
// the order total -- two recommendations CAN share a millisecond, which is exactly the
// case the old timestamp-as-identity schema could not represent at all.
func (u *UserJournal) AllRecommendations() ([]Recommendation, error) {
	rows, err := u.j.db.Query(
		"SELECT "+joinColumns(recommendationColumns)+` FROM recommendations WHERE user_id = ?
		 ORDER BY created_at_ms ASC, recommendation_id ASC`,
		string(u.userID),
	)
	if err != nil {
		return nil, fmt.Errorf("journal: all_recommendations: %w", err)
	}
	defer rows.Close()

	var out []Recommendation
	for rows.Next() {
		r, err := scanRecommendation(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("journal: scan recommendation row: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func scanRecommendation(scan func(...any) error) (Recommendation, error) {
	var r Recommendation
	var userID, cfgJSON string
	if err := scan(
		&r.RecommendationID, &userID, &r.CreatedAtMs, &r.ScoreGeneratedAtMs, &r.Source,
		&r.GitSHA, &r.Semantics, &cfgJSON, &r.RequestKey, &r.RequestHash,
		&r.ResponseJSON, &r.PreferencesVersion,
	); err != nil {
		return Recommendation{}, err
	}
	r.UserID = auth.UserID(userID)
	if err := json.Unmarshal([]byte(cfgJSON), &r.Config); err != nil {
		return Recommendation{}, fmt.Errorf("unmarshal recommendation %d config_json: %w", r.RecommendationID, err)
	}
	return r, nil
}

// LoadSuggestions loads this Account's suggestion rows, optionally bounded
// by their RECOMMENDATION's created_at_ms (either bound nil to omit it), ordered by
// created_at_ms ascending, then recommendation_id, then e_profit descending.
//
// The bounds are event time, not identity: filtering by recommendation id would be
// filtering by allocation order, which under a shared journal is neither
// this Account's ordering nor any clock's.
func (u *UserJournal) LoadSuggestions(sinceMs, untilMs *int64) ([]Suggestion, error) {
	query := `SELECT s.recommendation_id, ` + prefixColumns("s.", suggestionColumns) + `
		FROM suggestions s
		JOIN recommendations r ON r.user_id = s.user_id AND r.recommendation_id = s.recommendation_id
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
	query += " ORDER BY r.created_at_ms ASC, r.recommendation_id ASC, s.e_profit DESC"

	rows, err := u.j.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("journal: load_suggestions: %w", err)
	}
	defer rows.Close()

	var out []Suggestion
	for rows.Next() {
		var s Suggestion
		if err := rows.Scan(
			&s.RecommendationID, &s.ItemID, &s.Name, &s.BuyPrice, &s.SellPrice, &s.Qty,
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
