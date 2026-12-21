package journal

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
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

// Recommendation semantics. A row's semantics names its calibration
// stratum: it is bumped whenever a journaled column's *meaning* changes, so
// rows from before and after grade under different strata rather than being
// silently blended together. Rows on disk hold every value up to the newest,
// and each keeps the semantics it was written with. A scoring change takes a
// value above every one in use, gives served rows a new value as well, and
// adds that value to ServedSemantics.
//
// Readers decide what a row means through ServedSemantics, never through
// source (scheduled rows also carry source = recommendation) and never by
// comparing an id or a timestamp with history.
const (
	// SemanticsScheduledRecommendation is the newest semantics of a
	// Recommendation scored once per scheduler tick for the whole shortlist,
	// before Recommendations were served on request. Nothing writes it now;
	// it is the stratum the newest such rows grade in. Its history:
	//
	// 6 -> 7: the multi-hour prefilter gate now prices each hour at a
	// volume-weighted intra-hour quantile spread (AskQ/BidQ at
	// PrefilterBidQuantile) instead of the hourly VWAP spread. No journaled
	// column changed meaning, but the CANDIDATE POPULATION behind those columns
	// did, and substantially: the gate admits ~55% more items, skewed toward
	// high-volume thin-margin commodities the VWAP spread scored as edgeless.
	// Grading the newly-admitted items against pre-change rows would blend two
	// different populations in exactly the stratum we most need to read
	// cleanly, so they get their own.
	//
	// 7 -> 8: expected slot occupancy is now per item. The buy leg of
	// `slot_hours` was a flat horizon/2 for every item; it is now
	// p_buy_lcb * (median wait until the buy is touched) + (1-p_buy_lcb) *
	// horizon, off estimators.TouchStats. `slot_hours` and `score`
	// (gp/slot-hr, the sort key) therefore MEAN something different than they
	// did in stratum 7, and the shortlist reorders: fast cheap items rise,
	// slow expensive ones fall. Both the columns and the candidate population
	// changed, so these rows grade on their own.
	//
	// 8 -> 9: the stuck branch is priced. `e_profit` was net * qty * p_buy_lcb
	// * p_sell_lcb, which scored a filled buy whose sell never fills at
	// exactly zero; it is now qty * p_buy_lcb * [ p_sell_lcb * net_unit +
	// (1-p_sell_lcb) * evaluate.StuckMarkoutFrac * buy ], charging the median
	// realized mark-out (-2.45% of the buy price) against that branch.
	// `e_profit` and `score` therefore MEAN something different than they did
	// in stratum 8 -- and can now be negative, which they could not be before.
	// The candidate population changed too: the same charge applies to
	// CycleProfit, so the `min_profit` gate is strictly tighter and admits
	// fewer items. Two reasons, either one sufficient: these rows grade on
	// their own.
	// 9 -> 10: the order size is now CHOSEN, and both the money and the time
	// depend on it.
	//
	// Three things moved together, and each one alone changes what a
	// suggestion row means.
	//
	// `e_profit` is paid on the units the order is expected to ACQUIRE, not on
	// the units it asks for, where "acquired" means INSIDE THE BUY WINDOW. The
	// live path used to assume every ordered unit was bought; past some size it
	// is ordering units the market will not supply inside that window. Most
	// orders do eventually fill -- 65% of the operator's own terminal buy
	// orders filled completely -- but only 52% did so inside a 1.5h window.
	//
	// The buy leg of `slot_hours` is now the median time to fill the WHOLE
	// order, not the median time until the first trade at the price. Measured
	// against the operator's own filled orders over 2026-08, the first-touch
	// charge understated the realized buy-leg occupancy by 1.6x overall and
	// 3.0x for orders of ten thousand units or more.
	//
	// `qty` is the best gp/slot-hour over a searched grid of candidate sizes,
	// not min(limit, max(QueueShare*full_flow, min(full_flow, 8))). It moves
	// substantially in BOTH directions: liquid items size up toward their buy
	// limit, thin ones collapse to a unit or two.
	//
	// `e_profit`, `score`, `slot_hours` and `qty` therefore all MEAN something
	// different than they did in stratum 9, and the candidate population
	// changed as well -- a new `expected_fill` check rejects orders the market
	// is not expected to supply one whole unit of. These rows grade on their
	// own. 10 -> 11: the sell side saturates. Stratum 10 fixed the buy leg;
	// this is its money-side twin.
	//
	// `e_profit` split all-or-nothing at p_sell_lcb: the whole position sold,
	// or none of it did and all of it marked out. p_sell is a TOUCH
	// probability, so a large position was paid net_unit in full the moment the
	// ask price traded at all. The split is now per unit, over a sell-side fill
	// ladder that saturates with the position size, and the leftover is charged
	// evaluate.PartialMarkoutFrac (-1.27%) rather than the fully-stuck
	// StuckMarkoutFrac (-2.45%) — two measured rates for two different events.
	//
	// The candidate population changes with it. The same split applies to
	// CycleProfit, so `min_profit` is strictly tighter: an item whose buy side
	// can supply a whole cycle into a market that cannot take it back no longer
	// clears the gate on the strength of the buy side alone. And the sizing
	// search now sees a real maximum where before it saw a plateau, so it sizes
	// DOWN into thin sell sides — Law rune from its full 18,000 buy limit to
	// about 2,700 units, where ordering the limit scored -8,466 gp/slot-hr. The
	// search also now refuses a size that expects less than one whole unit,
	// which stops a thin item being discarded for a size the search itself
	// picked.
	//
	// `slot_hours` is UNCHANGED. The sell leg's time is still charged to the
	// first sell touch, not to the last unit. That half was built, measured and
	// deliberately not shipped — see evaluate.Quote.sellLegHours for the
	// evidence. `expected_hold_h` is unchanged for the same reason.
	// 11 -> 12: the queue share splits. Stratum 11 shared one constant,
	// estimators.QueueShare (0.15), between both fill ladders. Stratum 12
	// replaces it with two per-leg constants: BuyQueueShare (0.15,
	// unchanged) and SellQueueShare (0.22). The sell ladder therefore
	// deepens by about 1.47x; the buy ladder is untouched.
	//
	// Why: a new in-repo instrument, `flip calibrate-fill`, scores
	// predicted against realized fill fraction over the operator's own
	// offer history on a fixed window, and reports the rate at which
	// mean bias crosses zero. It reads ~0.17-0.18 on the buy leg and
	// ~0.22-0.25 on the sell leg, stable across three data windows. One
	// constant was serving two legs that calibrate about 1.3x apart.
	//
	// The buy leg is deliberately LEFT at 0.15 even though the
	// instrument reads ~0.175 there, so that this stratum's change is
	// attributable to the sell leg alone, and because under-capture is
	// the conservative direction. That is recorded as a known follow-up,
	// not an oversight.
	//
	// The sell ladder reports more units clearing inside the sell window
	// at any given position size, so `qty`, `e_profit`, `slot_hours` and
	// `score` all mean something different. The chosen `qty` moves up
	// materially — measured at about +58% on one fixture item.
	//
	// It also moves PRICE selection, not just size: because the size
	// search and the price-quantile search share one objective, a deeper
	// sell ladder can change which `q` scores best. Measured on the
	// backtest fixture, one item's chosen sell price moved about 11%.
	//
	// `qty`, `e_profit`, `slot_hours` and `score` therefore all MEAN
	// something different than they did in stratum 11, and the candidate
	// population changed as well. Rows from stratum 11 and 12 therefore
	// grade on their own and must not be blended.
	//
	// 13: trade-horizon TIERS replace the single global window.
	//
	// The operator surface changed: `horizon_hours` and `sell_window_hours`
	// are gone, replaced by `trade_horizon_minutes` -- a list of round-trip
	// deadlines in minutes, each covering BOTH legs and split 50/50. The
	// windows themselves are unchanged in MEANING; what changed is that a
	// run now names which tier it was priced under, and that several tiers
	// are scored from one market snapshot per scheduler tick.
	//
	// Two things make stratum 12 rows non-comparable with stratum 13 rows.
	//
	// First, the default operating point moved. Stratum 12 priced every run
	// at 1.5h/1.5h (a 180 tier); the shipped tier list is
	// [30, 60, 240, 480] defaulting to 30, i.e. 0.25h/0.25h. That is a 6x
	// shorter round trip, so `p_buy`, `p_sell`, `qty`, `e_profit`,
	// `slot_hours` and `score` all describe a different trade.
	//
	// Second, and less obviously, the window doubles as the recency
	// half-life inside the fill estimators (estimators/fill.go's startGrid
	// and sellConditioning). A 0.25h window is therefore also a 0.25h
	// half-life, which collapses the effective sample to roughly 9 starts
	// and makes the Wilson lower bound shrink every probability hard. The
	// short tiers are expected to admit few items for that reason. No
	// estimator math changed in this stratum -- that coupling is a measured,
	// documented follow-up -- but it means a 30-tier fill rate and a
	// 480-tier fill rate are not the same measurement either, which is why
	// `flip grade` now groups by tier as well as by semantics.
	//
	// 13 -> 14: /latest price divergence no longer rejects an otherwise valid
	// quote. Suggested levels already come from cleaned, recency-weighted
	// historical volume quantiles; a single last trade is too noisy to veto
	// those estimates. /latest timestamps still gate staleness and its prices
	// remain available as informational insta-buy/insta-sell values. The
	// journaled column meanings are unchanged, but the admitted population can
	// grow, so post-change rows need their own calibration stratum.
	SemanticsScheduledRecommendation int64 = 14

	// SemanticsServedRecommendation is the semantics value of every
	// Recommendation saved by POST /api/recommendations. It is
	// a separate stratum from SemanticsScheduledRecommendation even though
	// both read one scoring model, because the rows answer a different
	// question: a served Recommendation is one Account's request, filtered
	// by operator filters and sized to the gold and Slots it sent,
	// and many such requests can share one Market Snapshot -- so its rows
	// grade on their own and are deduplicated into exposures
	// (internal/grade). Its created_at_ms is the request time and its
	// score_generated_at_ms the snapshot it was served from.
	SemanticsServedRecommendation int64 = 15
)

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
	// RequestKey/RequestHash/ResponseJSON are the
	// idempotency fields the shared recommendation contract
	// reserves. They are
	// created with the table so that the workflow which needs them adds
	// behavior, not another schema version; CLI recommendations leave all four nil.
	RequestKey   *string
	RequestHash  *string
	ResponseJSON *string
}

// recommendationRequestInvariant keeps a request key and its hash together:
// a served Recommendation writes both in one insert, and an unkeyed one (CLI,
// import) writes neither. response_json is not constrained, because it is
// filled by a later update in the same transaction.
const recommendationRequestInvariant = `
CREATE TRIGGER IF NOT EXISTS recommendations_insert_request_key_hash
    BEFORE INSERT ON recommendations
    WHEN (NEW.request_key IS NULL) <> (NEW.request_hash IS NULL)
BEGIN
    SELECT RAISE(ABORT, 'recommendations: a request key needs its hash');
END;

CREATE TRIGGER IF NOT EXISTS recommendations_update_request_key_hash
    BEFORE UPDATE OF request_key, request_hash ON recommendations
    WHEN (NEW.request_key IS NULL) <> (NEW.request_hash IS NULL)
BEGIN
    SELECT RAISE(ABORT, 'recommendations: a request key needs its hash');
END;
`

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
	"response_json",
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
//
// It records offline Recommendations only: CLI runs, imports and research
// fixtures. A record carrying any replay field is ErrReplayFieldsOffline,
// because a key without a committed response, or a response under a source
// that never answers a request, is not something a replay can serve.
func (u *Portfolio) RecordRecommendation(rec RecommendationRecord, rows []Suggestion) (int64, error) {
	if rec.RequestKey != nil || rec.RequestHash != nil || rec.ResponseJSON != nil {
		return 0, ErrReplayFieldsOffline
	}
	cfgJSON, err := validRecommendationRecord(rec)
	if err != nil {
		return 0, err
	}
	var recommendationID int64
	err = u.withImmediateTx(context.Background(), func(ctx context.Context, conn *sql.Conn) error {
		recommendationID, err = u.insertRecommendation(ctx, conn, rec, cfgJSON, nil)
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

// ErrReplayFieldsOffline is RecordRecommendation's refusal of a record that
// carries a request key, request hash or response: only a served
// Recommendation stores them, and only through ServeRecommendation.
var ErrReplayFieldsOffline = errors.New("journal: an offline recommendation cannot carry a request key, request hash or response")

// ErrNotServedRecord is the served path's refusal of a record that is not a
// served Recommendation: its source must be SourceRecommendation and its
// semantics served (ServedSemantics), or a replay would answer a request
// with a row that grades and reads as something else.
var ErrNotServedRecord = errors.New("journal: a served recommendation needs source recommendation and served semantics")

// ErrRequestKeyRequired is RecordServedRecommendation's refusal of a record
// without both a request key and a request hash: every served
// Recommendation answers exactly one idempotent request.
var ErrRequestKeyRequired = errors.New("journal: a served recommendation needs a request key and a request hash")

// ErrRequestKeyConflict reports that this Account already used a request key
// for a request with a different hash. Nothing is written.
var ErrRequestKeyConflict = errors.New("journal: request key already answers a different request")

// ServedRecommendation is the committed answer to one idempotent request:
// the Recommendation it created, the request hash and assignment it was
// committed under, and the exact response bytes
// stored with it.
type ServedRecommendation struct {
	RecommendationID int64
	RequestHash      string
	// AssignmentID is nil for records written before assignment binding.
	AssignmentID *string
	Response     []byte
	// Replayed is true when RecordServedRecommendation found the key
	// already committed with the same hash and wrote nothing: Response is
	// the earlier commit's, not the caller's render.
	Replayed bool
}

// ServedRecommendationDraft is built only after an absent request key has
// been read, outside the journal's write lock. Build must not write the
// journal: it may read it, inspect a market snapshot and take an allowance
// token.
//
// Meter, when set, records the response's ideas for the Free tier in the
// same transaction that commits it, so a replay never meters again; its
// ServedAtMs is replaced by the commit's own gate reading, so no evidence
// committed before the write lock was taken is attributed to it. Render then
// receives the Account's usage afterwards (nil when the Character is not on
// the free slot, or when Meter is nil).
type ServedRecommendationDraft struct {
	Record      RecommendationRecord
	Suggestions []Suggestion
	Meter       *AdviceMeter
	Render      func(recommendationID int64, usage *FreeUsage) ([]byte, error)
}

// ServeRecommendation answers one idempotent request: a key already
// committed with requestHash is replayed while its assignment holds,
// and build is never called; a key committed with another hash is
// ErrRequestKeyConflict. A different or unknown committed assignment
// settles with ErrAdviceAssignmentChanged.
//
// For an absent key, build runs OUTSIDE the journal's write lock, against
// the AdviceGate read just before it, so scoring never holds back the
// journal's other writers. The write lock then covers only the commit: it
// reads the key again, so concurrent first attempts with one key -- in this
// process or another -- commit one row and every later one replays it, and
// it reads the gate again at nowMs. When the Character's assignment differs
// from the one build saw, nothing is written or metered and the request
// settles with ErrAdviceAssignmentChanged. When only usage differs, nothing
// is written and build runs again under the new gate, so a Recommendation
// always commits under the access it was built under. This retry continues
// outside the lock until usage holds or ctx ends.
// build may be called more than once; a caller that charges something in it
// charges once. If build fails, nothing is written.
func (u *Portfolio) ServeRecommendation(ctx context.Context, requestKey, requestHash string, nowMs func() int64,
	build func(AdviceGate) (ServedRecommendationDraft, error)) (ServedRecommendation, error) {
	if requestKey == "" || requestHash == "" {
		return ServedRecommendation{}, ErrRequestKeyRequired
	}
	for {
		prior, gate, err := u.readServeState(ctx, requestKey, nowMs)
		if err != nil {
			return ServedRecommendation{}, err
		}
		if prior != nil {
			return replayed(prior, requestHash, gate.Assignment)
		}
		draft, err := build(gate)
		if err != nil {
			return ServedRecommendation{}, err
		}
		served, err := u.commitServed(ctx, requestKey, requestHash, nowMs, gate, &draft)
		if errors.Is(err, errAdviceGateMoved) {
			continue
		}
		return served, err
	}
}

// errAdviceGateMoved is commitServed's report that the access a draft was
// built under is no longer current; nothing was written.
var errAdviceGateMoved = errors.New("journal: advice gate changed while the recommendation was built")

// readServeState reads requestKey's committed answer with its current
// assignment, or the full AdviceGate at nowMs for an absent key, without
// the write lock.
func (u *Portfolio) readServeState(ctx context.Context, requestKey string, nowMs func() int64) (*ServedRecommendation, AdviceGate, error) {
	conn, err := u.j.db.Conn(ctx)
	if err != nil {
		return nil, AdviceGate{}, fmt.Errorf("journal: connection: %w", err)
	}
	defer conn.Close()
	prior, err := u.servedForKey(ctx, conn, requestKey)
	if err != nil {
		return nil, AdviceGate{}, err
	}
	if prior != nil {
		assignment, err := readAdviceAssignment(ctx, conn, u.userID, u.characterID, nowMs())
		return prior, AdviceGate{Assignment: assignment}, err
	}
	gate, err := readAdviceGate(ctx, conn, u.userID, u.characterID, nowMs())
	return nil, gate, err
}

func replayed(prior *ServedRecommendation, requestHash string, assignment AdviceAssignment) (ServedRecommendation, error) {
	if prior.RequestHash != requestHash {
		return ServedRecommendation{}, ErrRequestKeyConflict
	}
	if prior.AssignmentID == nil || *prior.AssignmentID != assignment.ID {
		return ServedRecommendation{}, ErrAdviceAssignmentChanged
	}
	prior.Replayed = true
	return *prior, nil
}

// sameUsage reports whether two readings under one assignment hold the same
// usage.
func sameUsage(a, b AdviceGate) bool {
	if a.FreeUsage == nil || b.FreeUsage == nil {
		return a.FreeUsage == nil && b.FreeUsage == nil
	}
	ae, be := a.FreeUsage.WindowEndMs, b.FreeUsage.WindowEndMs
	return a.FreeUsage.Uses == b.FreeUsage.Uses &&
		(ae == nil) == (be == nil) && (ae == nil || *ae == *be)
}

// commitServed is ServeRecommendation's write: under BEGIN IMMEDIATE it
// replays a key committed since readServeState, refuses a draft whose
// assignment or usage has moved, and otherwise writes the draft.
func (u *Portfolio) commitServed(ctx context.Context, requestKey, requestHash string, nowMs func() int64,
	builtUnder AdviceGate, draft *ServedRecommendationDraft) (ServedRecommendation, error) {
	var served ServedRecommendation
	err := u.withImmediateTx(ctx, func(ctx context.Context, conn *sql.Conn) error {
		prior, err := u.servedForKey(ctx, conn, requestKey)
		if err != nil {
			return err
		}
		if prior != nil {
			assignment, err := readAdviceAssignment(ctx, conn, u.userID, u.characterID, nowMs())
			if err != nil {
				return err
			}
			served, err = replayed(prior, requestHash, assignment)
			if err == nil && assignment != builtUnder.Assignment {
				return ErrAdviceAssignmentChanged
			}
			return err
		}
		gate, err := readAdviceGate(ctx, conn, u.userID, u.characterID, nowMs())
		if err != nil {
			return err
		}
		if gate.Assignment != builtUnder.Assignment {
			return ErrAdviceAssignmentChanged
		}
		if !sameUsage(builtUnder, gate) {
			return errAdviceGateMoved
		}
		draft.Record.RequestKey = &requestKey
		draft.Record.RequestHash = &requestHash
		cfgJSON, err := validServedRecord(draft.Record)
		if err != nil {
			return err
		}
		if draft.Render == nil {
			return errors.New("journal: a served recommendation draft needs a renderer")
		}
		recommendationID, err := u.insertRecommendation(ctx, conn, draft.Record, cfgJSON,
			&servedKey{key: requestKey, hash: requestHash, assignmentID: gate.Assignment.ID})
		if err != nil {
			return err
		}
		if err := u.insertSuggestions(ctx, conn, recommendationID, draft.Suggestions); err != nil {
			return err
		}
		var usage *FreeUsage
		if draft.Meter != nil {
			m := AdviceMeter{ServedAtMs: gate.ServedAtMs, Ideas: draft.Meter.Ideas}
			if usage, err = meterFreeAdvice(ctx, conn, u.userID, u.characterID, m); err != nil {
				return err
			}
		}
		response, err := draft.Render(recommendationID, usage)
		if err != nil {
			return fmt.Errorf("journal: render recommendation %d response: %w", recommendationID, err)
		}
		res, err := conn.ExecContext(ctx,
			`UPDATE recommendations SET response_json = ?
			 WHERE user_id = ? AND character_id = ? AND recommendation_id = ? AND response_json IS NULL`,
			string(response), string(u.userID), u.characterID, recommendationID,
		)
		if err != nil {
			return fmt.Errorf("journal: store recommendation %d response: %w", recommendationID, err)
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return fmt.Errorf("journal: store recommendation %d response: %d rows, %v", recommendationID, n, err)
		}
		served = ServedRecommendation{RecommendationID: recommendationID, RequestHash: requestHash, AssignmentID: &gate.Assignment.ID, Response: response}
		// The row is read back the way a replay will read it, on this
		// transaction's own view of the draft: a commit that a later retry
		// could not replay byte for byte rolls back instead.
		stored, err := u.servedForKey(ctx, conn, requestKey)
		if err != nil {
			return err
		}
		if stored == nil || stored.RecommendationID != recommendationID || stored.RequestHash != requestHash ||
			stored.AssignmentID == nil || *stored.AssignmentID != gate.Assignment.ID || !bytes.Equal(stored.Response, response) {
			return fmt.Errorf("journal: recommendation %d does not replay as committed", recommendationID)
		}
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
// rec.RequestKey and rec.RequestHash are required and resolved again inside
// the BEGIN IMMEDIATE transaction that writes, before anything is written. A key this
// Account already committed with the same hash under its current assignment
// returns that commit's stored response with Replayed set and writes nothing;
// render is not called. The same key with a different hash is
// ErrRequestKeyConflict. Because the write
// lock is taken before the key is read, concurrent first attempts with one
// key serialize: exactly one inserts, and every later one -- in this process
// or another on the same journal -- reads its commit instead of reaching the
// unique index. The key, its hash, the response and the Suggestions are
// therefore only ever stored together.
//
// rec.ResponseJSON must be nil.
func (u *Portfolio) RecordServedRecommendation(ctx context.Context, rec RecommendationRecord, rows []Suggestion,
	render func(recommendationID int64) ([]byte, error)) (ServedRecommendation, error) {
	if rec.RequestKey == nil || *rec.RequestKey == "" || rec.RequestHash == nil || *rec.RequestHash == "" {
		return ServedRecommendation{}, ErrRequestKeyRequired
	}
	if _, err := validServedRecord(rec); err != nil {
		return ServedRecommendation{}, err
	}
	now := func() int64 { return rec.CreatedAtMs }
	return u.ServeRecommendation(ctx, *rec.RequestKey, *rec.RequestHash, now, func(AdviceGate) (ServedRecommendationDraft, error) {
		return ServedRecommendationDraft{Record: rec, Suggestions: rows, Render: func(id int64, _ *FreeUsage) ([]byte, error) {
			return render(id)
		}}, nil
	})
}

// ServedRecommendationForKey returns the committed answer this Account
// stored under requestKey, or (nil, nil) when it has none. Another
// Account's use of the same key reads exactly like an unused one. It is the
// cheap read a retry is answered from; RecordServedRecommendation repeats it
// inside its own transaction, so a caller never has to trust it for
// correctness.
func (u *Portfolio) ServedRecommendationForKey(ctx context.Context, requestKey string) (*ServedRecommendation, error) {
	conn, err := u.j.db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("journal: connection: %w", err)
	}
	defer conn.Close()
	return u.servedForKey(ctx, conn, requestKey)
}

// servedForKey reads this Account's Recommendation for requestKey on conn.
// A keyed row is only ever committed as a served Recommendation with its
// hash and response, so any other shape is an integrity error rather than a
// miss or a replay.
func (u *Portfolio) servedForKey(ctx context.Context, conn *sql.Conn, requestKey string) (*ServedRecommendation, error) {
	var id, semantics int64
	var source string
	var hash, response sql.NullString
	var assignmentID *string
	err := conn.QueryRowContext(ctx,
		`SELECT recommendation_id, source, semantics, request_hash, response_json, served_assignment_id FROM recommendations
		 WHERE user_id = ? AND character_id = ? AND request_key = ?`,
		string(u.userID), u.characterID, requestKey,
	).Scan(&id, &source, &semantics, &hash, &response, &assignmentID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("journal: read recommendation request key: %w", err)
	}
	if !hash.Valid || !response.Valid {
		return nil, fmt.Errorf("journal: integrity error: recommendation %d holds a request key without its hash or response", id)
	}
	if source != SourceRecommendation || !ServedSemantics(semantics) {
		return nil, fmt.Errorf("journal: integrity error: recommendation %d holds a request key on source %q semantics %d",
			id, source, semantics)
	}
	return &ServedRecommendation{RecommendationID: id, RequestHash: hash.String, AssignmentID: assignmentID, Response: []byte(response.String)}, nil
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

// validServedRecord checks a served record's facts and returns its
// config_json. Its response is rendered inside the write, never supplied.
func validServedRecord(rec RecommendationRecord) (string, error) {
	if rec.ResponseJSON != nil {
		return "", ErrResponseJSONReserved
	}
	if rec.Source != SourceRecommendation || !ServedSemantics(rec.Semantics) {
		return "", ErrNotServedRecord
	}
	return validRecommendationRecord(rec)
}

// servedKey is the request identity a served draft is inserted under.
type servedKey struct{ key, hash, assignmentID string }

// insertRecommendation writes rec's row on conn's open transaction and
// returns the identity the database allocated for it. Only served, a
// draft's request identity, reaches the replay columns: an offline row
// (served nil) stores none, and a served draft stores its key, hash and
// assignment with no response until commitServed renders one.
func (u *Portfolio) insertRecommendation(ctx context.Context, conn *sql.Conn, rec RecommendationRecord, cfgJSON string,
	served *servedKey) (int64, error) {
	var key, hash, assignmentID *string
	if served != nil {
		key, hash, assignmentID = &served.key, &served.hash, &served.assignmentID
	}
	res, err := conn.ExecContext(ctx,
		`INSERT INTO recommendations (user_id, character_id, created_at_ms, score_generated_at_ms, source,
		                   git_sha, semantics, config_json, request_key, request_hash,
		                   response_json, served_assignment_id)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		string(u.userID), u.characterID, rec.CreatedAtMs, rec.ScoreGeneratedAtMs, rec.Source,
		rec.GitSHA, rec.Semantics, cfgJSON, key, hash, nil, assignmentID,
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

func (u *Portfolio) insertSuggestions(ctx context.Context, conn *sql.Conn, recommendationID int64, rows []Suggestion) error {
	if len(rows) == 0 {
		return nil
	}
	stmt, err := conn.PrepareContext(ctx, fmt.Sprintf(
		`INSERT OR REPLACE INTO suggestions (user_id, character_id, recommendation_id, %s) VALUES (?, ?, ?, %s)`,
		joinColumns(suggestionColumns), placeholdersN(len(suggestionColumns)),
	))
	if err != nil {
		return fmt.Errorf("journal: prepare insert_suggestions: %w", err)
	}
	defer stmt.Close()

	for _, s := range rows {
		if _, err := stmt.ExecContext(ctx,
			string(u.userID), u.characterID, recommendationID,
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
func (u *Portfolio) GetRecommendation(recommendationID int64) (*Recommendation, error) {
	row := u.j.db.QueryRow(
		"SELECT "+joinColumns(recommendationColumns)+
			" FROM recommendations WHERE user_id = ? AND character_id = ? AND recommendation_id = ?",
		string(u.userID), u.characterID, recommendationID,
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
func (u *Portfolio) AllRecommendations() ([]Recommendation, error) {
	rows, err := u.j.db.Query(
		"SELECT "+joinColumns(recommendationColumns)+` FROM recommendations WHERE user_id = ? AND character_id = ?
		 ORDER BY created_at_ms ASC, recommendation_id ASC`,
		string(u.userID), u.characterID,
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
		&r.ResponseJSON,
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
func (u *Portfolio) LoadSuggestions(sinceMs, untilMs *int64) ([]Suggestion, error) {
	query := `SELECT s.recommendation_id, ` + prefixColumns("s.", suggestionColumns) + `
		FROM suggestions s
		JOIN recommendations r ON r.user_id = s.user_id AND r.character_id = s.character_id
			AND r.recommendation_id = s.recommendation_id
		WHERE s.user_id = ? AND s.character_id = ?`
	args := []any{string(u.userID), u.characterID}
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
