package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

// ErrRecommendationNotFound is InsertDecision's error when this Account has
// no Recommendation with the decision's recommendation_id.
var ErrRecommendationNotFound = errors.New("journal: recommendation_id not found for decision")

// ErrSkipWithOffer is InsertDecision's refusal of a skip naming an Offer: a
// linked Offer is evidence for an accepted Decision only.
var ErrSkipWithOffer = errors.New("journal: only an accepted decision can link an offer")

// -- decisions ---------------------------------------------------------------

// DecisionState is the choice and its evidence. The linked Offer exists only
// in AcceptedWithOffer; the other variants cannot carry an Offer.
type DecisionState interface {
	decisionState()
}

type SkippedDecision struct{}
type AcceptedAwaitingOffer struct{}
type AcceptedWithOffer struct{ OfferUUID string }

func (SkippedDecision) decisionState()       {}
func (AcceptedAwaitingOffer) decisionState() {}
func (AcceptedWithOffer) decisionState()     {}

// linkAcceptedOffer is the only transition from an accepted click to an
// attributed Offer. Repeated uploads cannot replace the first link.
func linkAcceptedOffer(state DecisionState, offerUUID string) (DecisionState, bool) {
	if _, ok := state.(AcceptedAwaitingOffer); !ok || offerUUID == "" {
		return state, false
	}
	return AcceptedWithOffer{OfferUUID: offerUUID}, true
}

func stateFromColumns(action string, offerUUID *string) (DecisionState, error) {
	switch {
	case action == "skip" && offerUUID == nil:
		return SkippedDecision{}, nil
	case action == "accept" && offerUUID == nil:
		return AcceptedAwaitingOffer{}, nil
	case action == "accept" && offerUUID != nil && *offerUUID != "":
		return AcceptedWithOffer{OfferUUID: *offerUUID}, nil
	case action == "skip" && offerUUID != nil:
		return nil, ErrSkipWithOffer
	default:
		return nil, fmt.Errorf("journal: invalid decision action or offer")
	}
}

func decisionColumnsForState(state DecisionState) (string, *string, error) {
	switch s := state.(type) {
	case SkippedDecision:
		return "skip", nil, nil
	case AcceptedAwaitingOffer:
		return "accept", nil, nil
	case AcceptedWithOffer:
		if s.OfferUUID == "" {
			return "", nil, fmt.Errorf("journal: linked offer uuid is empty")
		}
		return "accept", &s.OfferUUID, nil
	default:
		return "", nil, fmt.Errorf("journal: decision state is required")
	}
}

// resolvedState accepts the old row fields at legacy call sites. State is the
// canonical choice for new callers; storage always writes its projection.
func (d Decision) resolvedState() (DecisionState, error) {
	if d.State != nil {
		action, offerUUID, err := decisionColumnsForState(d.State)
		if err != nil {
			return nil, err
		}
		if d.Action != "" && d.Action != action {
			return nil, fmt.Errorf("journal: decision state conflicts with action")
		}
		if d.OfferUUID != nil && (offerUUID == nil || *d.OfferUUID != *offerUUID) {
			return nil, ErrSkipWithOffer
		}
		return d.State, nil
	}
	return stateFromColumns(d.Action, d.OfferUUID)
}

// Decision is one `decisions` row: this Account's accept/skip choice for one
// item shown on one of its recommendations, with the numbers that were actually on
// screen at that moment. OfferUUID is filled in later by
// backfillDecisionOffer, and only ever on an accept (storage enforces it).
//
// DecisionID is nil for a client that has no identity of its own to send
// (the pre-decision-id plugin builds). The column itself is NOT NULL and
// unique per Account, so the repository mints a UUID for those rows --
// which gives every row a stable identity without pretending the client
// supplied one, and without letting one Account's chosen id collide with
// another's.
type Decision struct {
	RowID            int64
	DecidedAtMs      int64
	RecommendationID int64
	ItemID           int64
	State            DecisionState // choice and optional Offer evidence
	Action           string        // legacy row projection
	Buy              int64
	Sell             int64
	Qty              int64
	NetUnit          float64
	OfferUUID        *string
	DecisionID       *string
	DeviceID         *string
}

// InsertDecision writes one `decisions` row as given, without
// RecordDecision's check against the saved Suggestion. It writes the row
// shapes RecordDecision refuses but the journal still holds and grading
// still reads: decisions with no decision id of their own, and values that
// differ from the Suggestion. Fixtures seed decisions with it; the HTTP path
// is RecordDecision.
//
// A skip naming an Offer is ErrSkipWithOffer. The Recommendation must
// already exist within this Account, otherwise ErrRecommendationNotFound. A client-supplied decision id this Account
// already holds writes nothing. A nil DecisionID gets a minted UUID (see
// Decision).
func (u *Portfolio) InsertDecision(d Decision) error {
	ctx := context.Background()
	if d.DecisionID != nil {
		b := []byte(*d.DecisionID)
		if len(b) == 0 || len(b) > 128 || !utf8.Valid(b) || strings.TrimSpace(*d.DecisionID) == "" {
			return fmt.Errorf("journal: decision_id must be 1..128 UTF-8 bytes")
		}
	}
	if _, err := d.resolvedState(); err != nil {
		return err
	}
	var one int
	err := u.j.db.QueryRowContext(ctx,
		"SELECT 1 FROM recommendations WHERE user_id = ? AND character_id = ? AND recommendation_id = ?",
		string(u.userID), u.characterID, d.RecommendationID,
	).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrRecommendationNotFound
	}
	if err != nil {
		return fmt.Errorf("journal: check recommendation_id %d exists before insert_decision: %w", d.RecommendationID, err)
	}

	if d.DecisionID == nil {
		mintedID, err := uuid.NewRandom()
		if err != nil {
			return fmt.Errorf("journal: mint decision id: %w", err)
		}
		return u.execInsertDecision(ctx, u.j.db, d, mintedID.String())
	}
	// The duplicate check and insert must share the same write lock.
	// A process-local mutex would not protect concurrent writers holding
	// separate Journal instances, while BEGIN IMMEDIATE does.
	return u.withImmediateTx(ctx, func(ctx context.Context, conn *sql.Conn) error {
		var one int
		err := conn.QueryRowContext(ctx,
			"SELECT 1 FROM decisions WHERE user_id = ? AND character_id = ? AND decision_id = ? LIMIT 1",
			string(u.userID), u.characterID, *d.DecisionID,
		).Scan(&one)
		if err == nil {
			return nil // already recorded for this Character.
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("journal: check decision_id: %w", err)
		}
		return u.execInsertDecision(ctx, conn, d, *d.DecisionID)
	})
}

func (u *Portfolio) execInsertDecision(ctx context.Context, exec execer, d Decision, decisionID string) error {
	state, err := d.resolvedState()
	if err != nil {
		return err
	}
	action, offerUUID, err := decisionColumnsForState(state)
	if err != nil {
		return err
	}
	_, err = exec.ExecContext(ctx,
		`INSERT INTO decisions (user_id, character_id, device_id, decided_at_ms, recommendation_id, item_id, action,
		                        buy, sell, qty, net_unit, offer_uuid, decision_id)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		string(u.userID), u.characterID, d.DeviceID, d.DecidedAtMs, d.RecommendationID, d.ItemID, action,
		d.Buy, d.Sell, d.Qty, d.NetUnit, offerUUID, decisionID,
	)
	if err != nil {
		return fmt.Errorf("journal: insert decision (recommendation_id=%d item_id=%d): %w", d.RecommendationID, d.ItemID, err)
	}
	return nil
}

// decisionColumns is the column set of `decisions`, in select order for
// AllDecisions.
var decisionColumns = []string{
	"row_id", "decided_at_ms", "recommendation_id", "item_id", "action", "buy", "sell",
	"qty", "net_unit", "offer_uuid", "decision_id", "device_id",
}

// AllDecisions loads this Character's decisions, ordered by decided_at_ms
// ascending then row_id ascending (allocation order within one millisecond).
func (u *Portfolio) AllDecisions() ([]Decision, error) {
	rows, err := u.j.db.Query(
		"SELECT "+joinColumns(decisionColumns)+` FROM decisions WHERE user_id = ? AND character_id = ?
		 ORDER BY decided_at_ms ASC, row_id ASC`,
		string(u.userID), u.characterID,
	)
	if err != nil {
		return nil, fmt.Errorf("journal: all_decisions: %w", err)
	}
	defer rows.Close()

	var out []Decision
	for rows.Next() {
		var d Decision
		if err := rows.Scan(
			&d.RowID, &d.DecidedAtMs, &d.RecommendationID, &d.ItemID, &d.Action, &d.Buy, &d.Sell,
			&d.Qty, &d.NetUnit, &d.OfferUUID, &d.DecisionID, &d.DeviceID,
		); err != nil {
			return nil, fmt.Errorf("journal: scan decision row: %w", err)
		}
		d.State, err = stateFromColumns(d.Action, d.OfferUUID)
		if err != nil {
			return nil, fmt.Errorf("journal: decode decision row: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// backfillDecisionOffer fills offer_uuid on s's newest `accept` decision
// for itemID that doesn't have one yet, inside conn's transaction, so the
// upload that justifies the link commits it atomically (see
// Offers.linkAcceptedDecisions).
//
// This two-step fill exists because the plugin doesn't know an offer's uuid
// at the moment of the operator's click -- OfferTracker only assigns one
// once the offer actually appears in a GE slot. So the plugin's next upload
// after an accept carries the uuid, and this is the server-side match:
// called once per BUY Offer in that upload.
//
// The match is precise on purpose, per all four of its WHERE clauses:
// user_id and character_id must equal, so a decision belonging to another
// Character is unreachable even though the two may hold the same offer uuid; item_id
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
// now (an offer for an item the operator bought without ever seeing a
// recommendation for it, or an accept whose uuid was already filled by an
// earlier upload), or the uuid is a paired or ambiguous duplicate
// Offer: a Decision attaches only to the Offer that is counted
// for a physical order, never to a second UUID for it.
//
// It only ever writes offer_uuid: the Decision's device_id, decided_at_ms and
// every other column are provenance of who decided and stay exactly as
// RecordDecision stored them, whichever Linked device later uploads the
// Offer's evidence or becomes its latest writer.
func (s *Offers) backfillDecisionOffer(ctx context.Context, conn *sql.Conn, itemID int64, offerUUID string) (bool, error) {
	var duplicate int
	err := conn.QueryRowContext(ctx,
		"SELECT 1 FROM ge_offers WHERE user_id = ? AND character_id = ? AND uuid = ? AND pairing <> ?",
		s.owner, s.character, offerUUID, PairingNone,
	).Scan(&duplicate)
	if err == nil {
		return false, nil // a duplicate is never the Offer a Decision describes.
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("journal: check offer pairing: %w", err)
	}
	var exists int
	err = conn.QueryRowContext(ctx,
		"SELECT 1 FROM decisions WHERE user_id = ? AND character_id = ? AND offer_uuid = ? LIMIT 1",
		s.owner, s.character, offerUUID,
	).Scan(&exists)
	if err == nil {
		return false, nil // this Character already linked that offer.
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("journal: check offer uuid: %w", err)
	}
	// Decode the selected row and apply the named transition before its
	// guarded SQL update. The write transaction keeps this choice stable.
	var rowID int64
	var action string
	err = conn.QueryRowContext(ctx, `SELECT row_id, action FROM decisions
		WHERE user_id = ? AND character_id = ? AND item_id = ? AND action = 'accept' AND offer_uuid IS NULL
		ORDER BY decided_at_ms DESC, row_id DESC LIMIT 1`, s.owner, s.character, itemID).Scan(&rowID, &action)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("journal: select decision to link: %w", err)
	}
	state, err := stateFromColumns(action, nil)
	if err != nil {
		return false, err
	}
	linkedState, ok := linkAcceptedOffer(state, offerUUID)
	if !ok {
		return false, nil
	}
	_, linkedUUID, err := decisionColumnsForState(linkedState)
	if err != nil {
		return false, err
	}
	res, err := conn.ExecContext(ctx,
		`UPDATE decisions
		 SET offer_uuid = ?
		 WHERE user_id = ? AND character_id = ? AND row_id = ? AND action = 'accept' AND offer_uuid IS NULL`,
		linkedUUID, s.owner, s.character, rowID,
	)
	if err != nil {
		return false, fmt.Errorf("journal: backfill decision offer_uuid item_id=%d: %w", itemID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("journal: backfill decision offer_uuid rows_affected item_id=%d: %w", itemID, err)
	}
	return n > 0, nil
}

// linkAcceptedDecisions links, inside conn's transaction, an accepted
// Decision to each BUY Offer in offers that this Character's ledger now holds
// as a counted Offer. It is how an authenticated upload (MergeParents,
// MergeObservationBatch) backfills Decision.OfferUUID in the same transaction
// as the evidence that justifies it: the link commits with the Offer or not
// at all, and the BEGIN IMMEDIATE write lock means a concurrent writer that
// takes the Offer over cannot interleave. reasons parallels offers ("" for a
// Parent that merged); a Parent that contradicted its Offer justifies
// nothing.
func (s *Offers) linkAcceptedDecisions(ctx context.Context, conn *sql.Conn, offers []ParentRecord, reasons []string) error {
	for i, p := range offers {
		if reasons[i] != "" || !p.IsBuy {
			continue
		}
		if _, err := s.backfillDecisionOffer(ctx, conn, p.ItemID, p.UUID); err != nil {
			return err
		}
		if err := reachObservationStage(ctx, "decision_link"); err != nil {
			return err
		}
	}
	return nil
}

// -- owned, idempotent Decisions ---------------------------------------------

var (
	// ErrSuggestionNotFound is RecordDecision's refusal when this Account has
	// no Suggestion for (recommendation_id, item_id): the Recommendation is
	// unknown, belongs to another Account, or never returned that item --
	// including an item that was only ever a Quote. The three are one error
	// on purpose, so a caller cannot tell them apart.
	ErrSuggestionNotFound = errors.New("journal: no Suggestion with that recommendation_id and item_id for this Account")

	// ErrDecisionIDConflict is RecordDecision's refusal when this Account
	// already used the decision id for a different payload. Nothing is written.
	ErrDecisionIDConflict = errors.New("journal: decision_id already recorded with a different payload")
)

// DecisionValueError reports a submitted on-screen value the compatibility
// rule refuses (see RecordDecision). Field names the request field.
type DecisionValueError struct {
	Field  string
	Reason string
}

func (e *DecisionValueError) Error() string {
	return fmt.Sprintf("journal: decision %s %s", e.Field, e.Reason)
}

// RecordDecision records one Decision this Account made about a Suggestion it
// was actually returned, exactly once per decision id. It is the one write
// behind POST /api/decisions: one BEGIN IMMEDIATE transaction resolves the
// Suggestion, checks the on-screen values, applies idempotency and inserts, so
// two requests racing on one id (in this process or another) serialize on the
// write lock and the loser reads the winner's commit. A failure at the insert
// or at the commit leaves no row, so the id stays unclaimed.
//
// d.DecisionID is required. d.DecidedAtMs and d.DeviceID are provenance the
// caller supplies from the server's clock and the authenticated Principal;
// d.OfferUUID is ignored (it is only ever filled later by
// backfillDecisionOffer).
//
// Order, so each refusal is independent of the others' state:
//
//  1. ErrSuggestionNotFound unless a Suggestion exists for this Account,
//     recommendation_id and item_id.
//  2. A *DecisionValueError unless the submitted values are compatible with
//     that saved Suggestion -- the compatibility rule, which is exactly:
//     buy and sell equal the Suggestion's buy_price and sell_price; qty is
//     from zero up to the Suggestion's qty (an operator may place a smaller
//     order, never a larger one); net_unit equals the Suggestion's net_unit.
//     Stored values are the submitted ones, never the Suggestion's or current
//     market data.
//  3. A decision id this Account already holds with the same payload
//     (recommendation_id, item_id, action, buy, sell, qty, net_unit) writes
//     nothing and returns recorded=false; with any other payload it is
//     ErrDecisionIDConflict.
//  4. Otherwise the row is inserted and recorded=true.
func (u *Portfolio) RecordDecision(ctx context.Context, d Decision) (bool, error) {
	if d.DecisionID == nil {
		return false, fmt.Errorf("journal: decision_id is required")
	}
	if id := *d.DecisionID; len(id) == 0 || len(id) > 128 || !utf8.ValidString(id) || strings.TrimSpace(id) == "" {
		return false, fmt.Errorf("journal: decision_id must be 1..128 UTF-8 bytes")
	}
	state, err := d.resolvedState()
	if err != nil {
		return false, err
	}
	if _, ok := state.(AcceptedWithOffer); ok {
		return false, fmt.Errorf("journal: record decision cannot supply an offer")
	}
	action, _, err := decisionColumnsForState(state)
	if err != nil {
		return false, err
	}
	if d.Buy < 0 || d.Sell < 0 || d.Qty < 0 || math.IsNaN(d.NetUnit) || math.IsInf(d.NetUnit, 0) {
		return false, fmt.Errorf("journal: decision values must be nonnegative and finite")
	}

	d.State = state
	recorded := false
	err = u.withImmediateTx(ctx, func(ctx context.Context, conn *sql.Conn) error {
		var sug Suggestion
		err := conn.QueryRowContext(ctx,
			`SELECT buy_price, sell_price, qty, net_unit FROM suggestions
			 WHERE user_id = ? AND character_id = ? AND recommendation_id = ? AND item_id = ?`,
			string(u.userID), u.characterID, d.RecommendationID, d.ItemID,
		).Scan(&sug.BuyPrice, &sug.SellPrice, &sug.Qty, &sug.NetUnit)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSuggestionNotFound
		}
		if err != nil {
			return fmt.Errorf("journal: read suggestion: %w", err)
		}
		if err := checkDecisionOnScreen(d, sug); err != nil {
			return err
		}

		var prior Decision
		err = conn.QueryRowContext(ctx,
			`SELECT recommendation_id, item_id, action, buy, sell, qty, net_unit FROM decisions
			 WHERE user_id = ? AND character_id = ? AND decision_id = ?`,
			string(u.userID), u.characterID, *d.DecisionID,
		).Scan(&prior.RecommendationID, &prior.ItemID, &prior.Action, &prior.Buy, &prior.Sell, &prior.Qty, &prior.NetUnit)
		switch {
		case err == nil:
			if prior.RecommendationID != d.RecommendationID || prior.ItemID != d.ItemID || prior.Action != action ||
				prior.Buy != d.Buy || prior.Sell != d.Sell || prior.Qty != d.Qty || prior.NetUnit != d.NetUnit {
				return ErrDecisionIDConflict
			}
			return nil
		case !errors.Is(err, sql.ErrNoRows):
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

// checkDecisionOnScreen is RecordDecision's compatibility rule.
func checkDecisionOnScreen(d Decision, s Suggestion) error {
	switch {
	case d.Buy != s.BuyPrice:
		return &DecisionValueError{"buy", "must equal the Suggestion's buy price"}
	case d.Sell != s.SellPrice:
		return &DecisionValueError{"sell", "must equal the Suggestion's sell price"}
	case d.Qty > s.Qty:
		return &DecisionValueError{"qty", "must not exceed the Suggestion's quantity"}
	case d.NetUnit != s.NetUnit:
		return &DecisionValueError{"net_unit", "must equal the Suggestion's net_unit"}
	}
	return nil
}
