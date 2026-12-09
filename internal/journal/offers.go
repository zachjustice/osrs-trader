package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// OfferRecord is one flattened ge_offers row, prior to being assigned an
// owner and an imported_at_ms stamp by the repository write that stores it.
//
// Spent mirrors ge_offers.spent: the gold GrandExchangeOffer.getSpent()
// reports as actually moved, nil for a record with no "sp" key (every
// record written before the plugin started sending it, or an offer with no
// fill yet). See matching.OfferRow.FillPrice for how it's used downstream.
type OfferRecord struct {
	UUID          string `json:"uuid"`
	ItemID        int64  `json:"item_id"`
	ItemName      string `json:"item_name"`
	IsBuy         bool   `json:"is_buy"`
	Price         int64  `json:"price"`
	QtyFilled     int64  `json:"qty_filled"`
	QtyTotal      int64  `json:"qty_total"`
	Slot          *int64 `json:"slot"`
	State         string `json:"state"`
	CompletedAtMs *int64 `json:"completed_at_ms"`
	PostedAtMs    *int64 `json:"posted_at_ms"`
	Spent         *int64 `json:"spent"`
}

// Offer is one ge_offers row as read back from the database: an
// OfferRecord plus the imported_at_ms stamp it was written with and the
// merge-evidence facts.
//
// Origin is immutable once established, Departed moves false->true only, and
// Pairing moves away from 'none' at most once -- DuplicateOf is non-nil
// exactly when Pairing is "paired" (the schema's own CHECK restates this).
// Every reader in this package that returns "the current, counted state of a
// Portfolio" (AllOffers, OpenOffers, RecentBuyQtyByItem, LastBuyPrice,
// LastSellPrice) filters to Pairing == "none": a duplicate Offer is kept for
// audit but must never appear twice, under two UUIDs, in a derived result.
type Offer struct {
	OfferRecord
	ImportedAtMs int64
	Origin       string
	Departed     bool
	Pairing      string
	DuplicateOf  *string
}

// ObservationRecord is one immutable RuneLite observation before the server
// assigns an owner and imported_at_ms. QtyFilled and Spent are cumulative values, not deltas;
// OfferSeq defines the history order even when retries arrive out of order.
//
// A `departed` Observation may omit its cumulative fields: QtyFilledAbsent
// (never serialized) marks that qty_filled was not sent, so it is stored null
// rather than as a zero that looks like evidence. Every other kind carries
// QtyFilled.
type ObservationRecord struct {
	EventID      string `json:"event_id"`
	OfferUUID    string `json:"offer_uuid"`
	OfferSeq     int64  `json:"offer_seq"`
	ObservedAtMs int64  `json:"observed_at_ms"`
	QtyFilled    int64  `json:"qty_filled"`
	Spent        *int64 `json:"spent"`
	State        string `json:"state"`
	Kind         string `json:"kind"`

	QtyFilledAbsent bool `json:"-"`
}

// Observation is one ge_offer_observations row read back unchanged.
// ReceivedAtMs is the server's own receipt time (ge_offer_observations.
// received_at_ms), never a substitute for the client's own ObservedAtMs.
// Derived reads see only countedObservationsSQL's rows; UpsertObservationBatch's
// history read alone also sees unresolved and departed rows, so their
// offer_seq stays reserved against reuse.
type Observation struct {
	ObservationRecord
	ReceivedAtMs int64 `json:"received_at_ms"`
	// DeviceID is the Linked device that observed it; nil for imported
	// evidence. Only TimingObservations fills it.
	DeviceID *string `json:"-"`
}

// RejectedEvent is a permanently invalid observation omitted from a partially
// valid batch. Callers dead-letter it instead of retrying it forever.
type RejectedEvent struct {
	EventID string `json:"event_id"`
	Reason  string `json:"reason"`
}

// ObservationBatchResult is returned only after the batch transaction commits.
// AcknowledgedEventIDs includes both newly inserted and already-present events.
type ObservationBatchResult struct {
	AcknowledgedEventIDs []string        `json:"acknowledged_event_ids"`
	RejectedEvents       []RejectedEvent `json:"rejected_events"`
}

// -- repository plumbing ----------------------------------------------------

// Offers owns one Character's ge_offers, its append-only
// ge_offer_observations children, and the notified_fills sidecar used by the
// not-yet-ported desktop-notification dedup in journal.db.
//
// owner and character are carried on the repository rather than passed per
// call for the same reason Portfolio exists: a repository built for one
// Character cannot address another's rows, so no query in this file can
// forget the predicate that separates two Portfolios.
type Offers struct {
	db        *sql.DB
	owner     string
	character string
	history   *historyCache
}

// Offers returns a fresh repository over this Character's offer tables.
func (u *Portfolio) Offers() *Offers {
	return &Offers{db: u.j.db, owner: string(u.userID), character: u.characterID, history: u.j.history}
}

// openStateSQL is the SQL predicate for "this offer is still open" -- the
// exact set cmd/flip's openOfferStates holds, plus ” for the state
// FlattenOfferRecord defaults to when the plugin record carries no "st"
// key at all. Kept as one string so the upsert's two halves can never
// drift apart.
const openStateSQL = `IN ('BUYING', 'SELLING', '')`

// UpsertOffers upserts records by uuid in one transaction, stamping every
// row with importedAt, under upsertOffersTx's rules. Returns the number of
// records PROCESSED, not the number written: the upsert deliberately skips
// rows that would move an offer backwards.
//
// It writes the null-device, imported row shape. Fixtures seed Offers with
// it; the Plugin's POST /api/offers merges normalized Parents through
// MergeParents, and the one-time Offer History File import goes through
// MergeImported.
func (s *Offers) UpsertOffers(records []OfferRecord, importedAtMs int64) (int, error) {
	if len(records) == 0 {
		return 0, nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("offers: begin upsert tx: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed
	if err := s.upsertOffersTx(tx, records, importedAtMs); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("offers: commit upsert tx: %w", err)
	}
	return len(records), nil
}

// upsertOffersTx writes this Character's rows. device_id is left NULL: these
// rows name no Linked device, and inventing provenance they do not have
// would be worse than recording that it is unknown.
//
// The upsert is MONOTONIC, and that is load-bearing rather than defensive.
// Records for one uuid can be replayed, or arrive staler than the row
// already stored. An unconditional "SET col = excluded.col" would let a
// stale record revert a completed offer: the flip would vanish from
// /api/flips, its gold would stay counted as committed, and its units would
// stop counting against the 4h buy limit.
//
// So a conflicting row only wins if it is at least as advanced as the row
// already stored, ordered by (still-open? 0 : 1, qty_filled) as a row
// value. qty_filled never decreases within one offer's lifecycle, and an
// offer only ever moves open -> terminal, so that pair is monotonic by
// construction. The comparison is >= rather than > so a same-progress
// re-observation still refreshes the mutable columns (price, item_name,
// imported_at) -- and so BUYING(5) -> CANCELLED_BUY(5), a real transition
// that leaves qty_filled untouched, still applies.
//
// Every row it writes is origin='imported' and pairing='none' -- both left
// alone by the ON CONFLICT update, since origin is immutable and pairing is
// set once by the pairing step, never reconsidered here (the schema's
// triggers refuse either change regardless). departed is OR-ed with the
// stored value rather than recomputed: an incoming terminal state sets it,
// but an incoming open record never clears it, because departure is a
// permanent fact that can be recorded independently of state (an Offer
// stored departed with an open state stays departed).
func (s *Offers) upsertOffersTx(tx *sql.Tx, records []OfferRecord, importedAtMs int64) error {
	stmt, err := tx.Prepare(`INSERT INTO ge_offers
		(user_id, character_id, uuid, item_id, item_name, is_buy, price, qty_filled, qty_total,
		 slot, state, completed_at_ms, posted_at_ms, imported_at_ms, spent,
		 origin, departed, pairing)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?,
		        'imported', CASE WHEN ? ` + openStateSQL + ` THEN 0 ELSE 1 END, 'none')
		ON CONFLICT(user_id, character_id, uuid) DO UPDATE SET
		  item_id = excluded.item_id,
		  item_name = excluded.item_name,
		  is_buy = excluded.is_buy,
		  price = excluded.price,
		  qty_filled = excluded.qty_filled,
		  qty_total = excluded.qty_total,
		  slot = excluded.slot,
		  state = excluded.state,
		  completed_at_ms = excluded.completed_at_ms,
		  posted_at_ms = excluded.posted_at_ms,
		  imported_at_ms = excluded.imported_at_ms,
		  spent = excluded.spent,
		  departed = MAX(ge_offers.departed, excluded.departed)
		WHERE (CASE WHEN excluded.state ` + openStateSQL + ` THEN 0 ELSE 1 END,
		       excluded.qty_filled)
		   >= (CASE WHEN ge_offers.state ` + openStateSQL + ` THEN 0 ELSE 1 END,
		       ge_offers.qty_filled)`)
	if err != nil {
		return fmt.Errorf("offers: prepare upsert: %w", err)
	}
	defer stmt.Close()

	for _, o := range records {
		if _, err := stmt.Exec(
			s.owner, s.character, o.UUID, o.ItemID, o.ItemName, boolToInt(o.IsBuy), o.Price, o.QtyFilled,
			o.QtyTotal, o.Slot, o.State, o.CompletedAtMs, o.PostedAtMs, importedAtMs, o.Spent, o.State,
		); err != nil {
			return fmt.Errorf("offers: upsert uuid=%s: %w", o.UUID, err)
		}
	}
	return nil
}

var validObservationKinds = map[string]bool{
	"posted":      true,
	"fill_change": true,
	"snapshot":    true,
	"terminal":    true,
}

// observationPoint is one stored observation as UpsertObservationBatch
// validates against it. Every point reserves its offer_seq; only a progress
// point -- trusted (no unresolved_reason) and not a departure -- is a
// neighbour that a new observation's cumulative fill and time are judged
// against. qtyFilled and observedAt are meaningful only on a progress point.
type observationPoint struct {
	seq        int64
	observedAt int64
	qtyFilled  int64
	eventID    string
	progress   bool
}

// nearestProgress returns the index of the first progress point reached
// from start by repeatedly adding step (-1 or +1), or -1 if there is none.
func nearestProgress(history []observationPoint, start, step int) int {
	for i := start; i >= 0 && i < len(history); i += step {
		if history[i].progress {
			return i
		}
	}
	return -1
}

type observationDisposition struct {
	acknowledged bool
	reason       string
}

// UpsertObservationBatch writes current parent offers first, validates every
// previously unseen observation against the resulting parent rows and its
// sequence neighbors, and inserts the valid subset in the same transaction.
// It returns only after Commit succeeds. An existing event_id is
// acknowledged without being rewritten, even if a newer parent snapshot now
// differs from the historical observation.
//
// It writes null-device (imported) evidence, which fixtures seed with; the
// Plugin's POST /api/offer-observations goes through MergeObservationBatch,
// which always records the Linked device.
func (s *Offers) UpsertObservationBatch(
	parents []OfferRecord,
	observations []ObservationRecord,
	importedAtMs int64,
) (ObservationBatchResult, error) {
	result := ObservationBatchResult{
		AcknowledgedEventIDs: []string{},
		RejectedEvents:       []RejectedEvent{},
	}
	tx, err := s.db.Begin()
	if err != nil {
		return result, fmt.Errorf("offers: begin observation batch tx: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed

	if err := s.upsertOffersTx(tx, parents, importedAtMs); err != nil {
		return result, err
	}

	dispositions := make(map[string]observationDisposition, len(observations))
	seenEventIDs := make(map[string]struct{}, len(observations))
	groups := make(map[string][]ObservationRecord)
	for _, observation := range observations {
		if strings.TrimSpace(observation.EventID) == "" {
			result.RejectedEvents = append(result.RejectedEvents, RejectedEvent{
				EventID: observation.EventID,
				Reason:  "event_id is required",
			})
			continue
		}
		if _, duplicate := seenEventIDs[observation.EventID]; duplicate {
			continue
		}
		seenEventIDs[observation.EventID] = struct{}{}

		var existing int
		err := tx.QueryRow(
			`SELECT 1 FROM ge_offer_observations WHERE user_id=? AND character_id=? AND event_id=?`,
			s.owner, s.character, observation.EventID,
		).Scan(&existing)
		if err == nil {
			dispositions[observation.EventID] = observationDisposition{acknowledged: true}
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return result, fmt.Errorf("offers: inspect observation event_id=%s: %w", observation.EventID, err)
		}

		if reason := validateObservationShape(observation); reason != "" {
			dispositions[observation.EventID] = observationDisposition{reason: reason}
			continue
		}
		groups[observation.OfferUUID] = append(groups[observation.OfferUUID], observation)
	}

	valid := make([]ObservationRecord, 0, len(observations))
	for offerUUID, pending := range groups {
		var qtyTotal int64
		if err := tx.QueryRow(
			`SELECT qty_total FROM ge_offers WHERE user_id=? AND character_id=? AND uuid=?`, s.owner, s.character, offerUUID,
		).Scan(&qtyTotal); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				for _, observation := range pending {
					dispositions[observation.EventID] = observationDisposition{
						reason: fmt.Sprintf("parent offer %q does not exist", offerUUID),
					}
				}
				continue
			}
			return result, fmt.Errorf("offers: load parent offer_uuid=%s: %w", offerUUID, err)
		}

		history, err := s.observationHistoryTx(tx, offerUUID)
		if err != nil {
			return result, err
		}
		sort.SliceStable(pending, func(i, j int) bool {
			if pending[i].OfferSeq != pending[j].OfferSeq {
				return pending[i].OfferSeq < pending[j].OfferSeq
			}
			return pending[i].EventID < pending[j].EventID
		})

		for _, observation := range pending {
			if observation.QtyFilled > qtyTotal {
				dispositions[observation.EventID] = observationDisposition{
					reason: fmt.Sprintf("qty_filled %d exceeds parent qty_total %d", observation.QtyFilled, qtyTotal),
				}
				continue
			}

			pos := sort.Search(len(history), func(i int) bool { return history[i].seq >= observation.OfferSeq })
			if pos < len(history) && history[pos].seq == observation.OfferSeq {
				dispositions[observation.EventID] = observationDisposition{
					reason: fmt.Sprintf("offer_seq %d already belongs to event_id %q", observation.OfferSeq, history[pos].eventID),
				}
				continue
			}
			// Unresolved and departed rows keep their seq reserved above but
			// are not progress evidence: judge against the nearest progress
			// points.
			prev, next := nearestProgress(history, pos-1, -1), nearestProgress(history, pos, 1)
			if prev >= 0 && observation.QtyFilled < history[prev].qtyFilled {
				dispositions[observation.EventID] = observationDisposition{
					reason: fmt.Sprintf("qty_filled decreases below %d at offer_seq %d", history[prev].qtyFilled, history[prev].seq),
				}
				continue
			}
			if next >= 0 && observation.QtyFilled > history[next].qtyFilled {
				dispositions[observation.EventID] = observationDisposition{
					reason: fmt.Sprintf("qty_filled exceeds later value %d at offer_seq %d", history[next].qtyFilled, history[next].seq),
				}
				continue
			}
			if prev >= 0 && observation.ObservedAtMs < history[prev].observedAt {
				dispositions[observation.EventID] = observationDisposition{
					reason: fmt.Sprintf("observed_at_ms moves backward from %d at offer_seq %d", history[prev].observedAt, history[prev].seq),
				}
				continue
			}
			if next >= 0 && observation.ObservedAtMs > history[next].observedAt {
				dispositions[observation.EventID] = observationDisposition{
					reason: fmt.Sprintf("observed_at_ms exceeds later value %d at offer_seq %d", history[next].observedAt, history[next].seq),
				}
				continue
			}

			history = append(history, observationPoint{})
			copy(history[pos+1:], history[pos:])
			history[pos] = observationPoint{
				seq:        observation.OfferSeq,
				observedAt: observation.ObservedAtMs,
				qtyFilled:  observation.QtyFilled,
				eventID:    observation.EventID,
				progress:   true, // validObservationKinds admits no departed kind
			}
			valid = append(valid, observation)
			dispositions[observation.EventID] = observationDisposition{acknowledged: true}
		}
	}

	stmt, err := tx.Prepare(`INSERT INTO ge_offer_observations
		(user_id, character_id, event_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, spent, state, kind, received_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return result, fmt.Errorf("offers: prepare observation insert: %w", err)
	}
	defer stmt.Close()
	for _, observation := range valid {
		if _, err := stmt.Exec(
			s.owner, s.character, observation.EventID, observation.OfferUUID, observation.OfferSeq,
			observation.ObservedAtMs, observation.QtyFilled, observation.Spent,
			observation.State, observation.Kind, importedAtMs,
		); err != nil {
			return result, fmt.Errorf("offers: insert observation event_id=%s: %w", observation.EventID, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return result, fmt.Errorf("offers: commit observation batch tx: %w", err)
	}

	emitted := make(map[string]bool, len(dispositions))
	for _, observation := range observations {
		if strings.TrimSpace(observation.EventID) == "" || emitted[observation.EventID] {
			continue
		}
		emitted[observation.EventID] = true
		disposition := dispositions[observation.EventID]
		if disposition.acknowledged {
			result.AcknowledgedEventIDs = append(result.AcknowledgedEventIDs, observation.EventID)
		} else {
			result.RejectedEvents = append(result.RejectedEvents, RejectedEvent{
				EventID: observation.EventID,
				Reason:  disposition.reason,
			})
		}
	}
	return result, nil
}

func validateObservationShape(observation ObservationRecord) string {
	if strings.TrimSpace(observation.OfferUUID) == "" {
		return "offer_uuid is required"
	}
	if observation.OfferSeq < 0 {
		return "offer_seq must be non-negative"
	}
	if observation.ObservedAtMs < 0 {
		return "observed_at_ms must be non-negative"
	}
	if observation.QtyFilled < 0 {
		return "qty_filled must be non-negative"
	}
	if observation.Spent != nil && *observation.Spent < 0 {
		return "spent must be non-negative when present"
	}
	if strings.TrimSpace(observation.State) == "" {
		return "state is required"
	}
	if !validObservationKinds[observation.Kind] {
		return "kind must be posted, fill_change, snapshot, or terminal"
	}
	return ""
}

func (s *Offers) observationHistoryTx(tx *sql.Tx, offerUUID string) ([]observationPoint, error) {
	// A departed row may carry no cumulative fields; COALESCE only keeps the
	// scan total, since a non-progress point's qtyFilled is never read.
	rows, err := tx.Query(`SELECT offer_seq, observed_at_ms, COALESCE(qty_filled, 0), event_id,
		unresolved_reason IS NULL AND kind <> 'departed'
		FROM ge_offer_observations WHERE user_id=? AND character_id=? AND offer_uuid=?
		ORDER BY offer_seq`, s.owner, s.character, offerUUID)
	if err != nil {
		return nil, fmt.Errorf("offers: load observation history offer_uuid=%s: %w", offerUUID, err)
	}
	defer rows.Close()
	var history []observationPoint
	for rows.Next() {
		var point observationPoint
		if err := rows.Scan(&point.seq, &point.observedAt, &point.qtyFilled, &point.eventID, &point.progress); err != nil {
			return nil, fmt.Errorf("offers: scan observation history offer_uuid=%s: %w", offerUUID, err)
		}
		history = append(history, point)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("offers: read observation history offer_uuid=%s: %w", offerUUID, err)
	}
	return history, nil
}

// countedObservationsSQL is the counted audit read: trusted, non-duplicate
// fill progress of a counted Offer, ordered by client time. It applies no
// device or clock-regression filtering, so a timing or calibration consumer
// must read TimingObservations (timing_evidence.go) instead. It
// drops a row whose unresolved_reason is set (retained evidence,
// not a trusted fact), a departed row (a slot fact that may carry no
// cumulative fields at all), and every observation of a paired or ambiguous
// duplicate Offer (see Offer). Callers append their own filter and ORDER BY.
const countedObservationsSQL = `SELECT o.event_id, o.offer_uuid, o.offer_seq, o.observed_at_ms,
		o.qty_filled, o.spent, o.state, o.kind, o.received_at_ms
	FROM ge_offer_observations o
	JOIN ge_offers p ON p.user_id = o.user_id AND p.character_id = o.character_id AND p.uuid = o.offer_uuid
	WHERE o.user_id = ? AND o.character_id = ? AND o.unresolved_reason IS NULL AND o.kind <> 'departed' AND p.pairing = 'none'`

func (s *Offers) queryCountedObservations(where string, args ...any) ([]Observation, error) {
	rows, err := s.db.Query(countedObservationsSQL+where, append([]any{s.owner, s.character}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var observations []Observation
	for rows.Next() {
		var observation Observation
		if err := rows.Scan(
			&observation.EventID, &observation.OfferUUID, &observation.OfferSeq,
			&observation.ObservedAtMs, &observation.QtyFilled, &observation.Spent,
			&observation.State, &observation.Kind, &observation.ReceivedAtMs,
		); err != nil {
			return nil, err
		}
		observations = append(observations, observation)
	}
	return observations, rows.Err()
}

// ObservationsForOffer returns one offer's counted observations (see
// countedObservationsSQL) ordered by client time and then sequence, matching
// the v6 reconstruction index. It is the counted audit read, not timing
// evidence: timing and calibration consumers must read TimingObservations.
func (s *Offers) ObservationsForOffer(offerUUID string) ([]Observation, error) {
	observations, err := s.queryCountedObservations(
		` AND o.offer_uuid = ? ORDER BY o.observed_at_ms, o.offer_seq`, offerUUID)
	if err != nil {
		return nil, fmt.Errorf("offers: observations for offer_uuid=%s: %w", offerUUID, err)
	}
	return observations, nil
}

// AllObservationsByOffer returns every counted observation (see
// countedObservationsSQL) grouped by parent offer. Each group is ordered by
// client observation time and then sequence, the same order used for one-off
// reconstruction. It is the counted audit read, not timing evidence: timing
// and calibration consumers must read TimingObservations instead.
func (s *Offers) AllObservationsByOffer() (map[string][]Observation, error) {
	observations, err := s.queryCountedObservations(
		` ORDER BY o.offer_uuid, o.observed_at_ms, o.offer_seq`)
	if err != nil {
		return nil, fmt.Errorf("offers: all observations: %w", err)
	}
	out := map[string][]Observation{}
	for _, observation := range observations {
		out[observation.OfferUUID] = append(out[observation.OfferUUID], observation)
	}
	return out, nil
}

const offerColumns = `uuid, item_id, item_name, is_buy, price, qty_filled, qty_total,
                      slot, state, completed_at_ms, posted_at_ms, imported_at_ms, spent,
                      origin, departed, pairing, duplicate_of`

func scanOfferRow(rows *sql.Rows) (Offer, error) {
	var o Offer
	var isBuy, departed int64
	if err := rows.Scan(
		&o.UUID, &o.ItemID, &o.ItemName, &isBuy, &o.Price, &o.QtyFilled, &o.QtyTotal,
		&o.Slot, &o.State, &o.CompletedAtMs, &o.PostedAtMs, &o.ImportedAtMs, &o.Spent,
		&o.Origin, &departed, &o.Pairing, &o.DuplicateOf,
	); err != nil {
		return Offer{}, err
	}
	o.IsBuy = isBuy != 0
	o.Departed = departed != 0
	return o, nil
}

// pairingNoneSQL is the predicate every reader of "the current, counted
// state of a Portfolio" adds: a duplicate Offer (pairing 'paired' or
// 'ambiguous') is retained for audit but must never appear in a derived
// result -- see Offer's doc comment.
const pairingNoneSQL = `AND pairing = 'none'`

// AllOffers returns every counted ge_offers row (pairing = 'none'), ordered
// by COALESCE(completed_at_ms, posted_at_ms, 0) descending (most recently
// observed first).
func (s *Offers) AllOffers() ([]Offer, error) {
	return s.allOffersOn(context.Background(), s.db)
}

func (s *Offers) allOffersOn(ctx context.Context, q rowQuerier) ([]Offer, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+offerColumns+`
		FROM ge_offers WHERE user_id=? AND character_id=? `+pairingNoneSQL+`
		ORDER BY COALESCE(completed_at_ms, posted_at_ms, 0) DESC`, s.owner, s.character)
	if err != nil {
		return nil, fmt.Errorf("offers: all_offers: %w", err)
	}
	defer rows.Close()
	var out []Offer
	for rows.Next() {
		o, err := scanOfferRow(rows)
		if err != nil {
			return nil, fmt.Errorf("offers: scan offer row: %w", err)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// SlotCount is the number of physical Grand Exchange slots, numbered 0
// through SlotCount-1.
const SlotCount = 8

// SlotOccupants returns, for each of the SlotCount slots in order, the Offers
// believed to occupy it: those that have that slot, have not departed, and
// are not a duplicate (pairing = 'none'). A terminal Offer that has not
// departed still occupies -- an uncollected result holds its slot -- and more
// than one occupant of a slot means a departure is missing. Within a slot the
// Offer established first comes first. An empty slot is an empty, non-nil
// list.
func (s *Offers) SlotOccupants() ([][]Offer, error) {
	rows, err := s.db.Query(`SELECT `+offerColumns+`
		FROM ge_offers
		WHERE user_id=? AND character_id=? AND slot BETWEEN 0 AND ? AND departed = 0 `+pairingNoneSQL+`
		ORDER BY slot, imported_at_ms, uuid`, s.owner, s.character, SlotCount-1)
	if err != nil {
		return nil, fmt.Errorf("offers: slot_occupants: %w", err)
	}
	defer rows.Close()
	out := make([][]Offer, SlotCount)
	for i := range out {
		out[i] = []Offer{}
	}
	for rows.Next() {
		o, err := scanOfferRow(rows)
		if err != nil {
			return nil, fmt.Errorf("offers: scan slot occupant: %w", err)
		}
		out[*o.Slot] = append(out[*o.Slot], o)
	}
	return out, rows.Err()
}

// OpenOffers returns offers whose last-observed state is non-terminal
// (BUYING/SELLING) -- i.e. still open as of the last event the plugin
// actually saw. If the client logged out while the offer was live, this
// row never gets updated to its terminal state, so this is the "still
// open, last we knew" set a probable-fill notifier would poll for a
// realized-price/volume check.
func (s *Offers) OpenOffers() ([]Offer, error) {
	rows, err := s.db.Query(`SELECT `+offerColumns+`
		FROM ge_offers WHERE user_id=? AND character_id=? AND state IN ('BUYING', 'SELLING') `+pairingNoneSQL, s.owner, s.character)
	if err != nil {
		return nil, fmt.Errorf("offers: open_offers: %w", err)
	}
	defer rows.Close()
	var out []Offer
	for rows.Next() {
		o, err := scanOfferRow(rows)
		if err != nil {
			return nil, fmt.Errorf("offers: scan offer row: %w", err)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// AlreadyNotified returns the subset of uuids a probable-fill notification
// has already fired for -- a guard against re-notifying the same offer
// every scheduler tick until its terminal state actually lands.
func (s *Offers) AlreadyNotified(uuids []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(uuids) == 0 {
		return out, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(uuids)), ",")
	args := make([]any, 0, len(uuids)+2)
	args = append(args, s.owner, s.character)
	for _, u := range uuids {
		args = append(args, u)
	}
	rows, err := s.db.Query(
		"SELECT uuid FROM notified_fills WHERE user_id=? AND character_id=? AND uuid IN ("+placeholders+")", args...,
	)
	if err != nil {
		return nil, fmt.Errorf("offers: already_notified: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var uuid string
		if err := rows.Scan(&uuid); err != nil {
			return nil, fmt.Errorf("offers: scan notified uuid: %w", err)
		}
		out[uuid] = true
	}
	return out, rows.Err()
}

// MarkNotified records that a probable-fill notification has fired for
// uuid. A second call for the same uuid is a no-op.
func (s *Offers) MarkNotified(uuid string, notifiedAtMs int64) error {
	_, err := s.db.Exec(
		"INSERT OR IGNORE INTO notified_fills (user_id, character_id, uuid, notified_at_ms) VALUES (?, ?, ?, ?)",
		s.owner, s.character, uuid, notifiedAtMs,
	)
	if err != nil {
		return fmt.Errorf("offers: mark_notified uuid=%s: %w", uuid, err)
	}
	return nil
}

// RecentBuyQtyByItem returns units actually bought (qty_filled) per item
// since sinceMs (epoch ms) -- the real consumption against OSRS's rolling
// GE buy limit (BuyLimitWindowHours).
//
// Includes every buy offer with a nonzero fill, regardless of state: an
// in-flight BUYING offer's already-filled portion has genuinely been
// bought and already counts against the limit right now, same as a
// terminal BOUGHT/CANCELLED_BUY row's filled portion. Uses the same
// COALESCE(completed_at_ms, posted_at_ms) recency convention as
// AllOffers.
func (s *Offers) RecentBuyQtyByItem(sinceMs int64) (map[int64]int64, error) {
	rows, err := s.db.Query(
		`SELECT item_id, SUM(qty_filled) FROM ge_offers
		 WHERE user_id = ? AND character_id = ? AND is_buy = 1 AND qty_filled > 0
		   AND COALESCE(completed_at_ms, posted_at_ms, 0) >= ? `+pairingNoneSQL+`
		 GROUP BY item_id`,
		s.owner, s.character, sinceMs,
	)
	if err != nil {
		return nil, fmt.Errorf("offers: recent_buy_qty_by_item: %w", err)
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var itemID, qty int64
		if err := rows.Scan(&itemID, &qty); err != nil {
			return nil, fmt.Errorf("offers: scan recent buy qty row: %w", err)
		}
		out[itemID] = qty
	}
	return out, rows.Err()
}

// OfferExists reports whether a ge_offers row with this uuid exists,
// whatever its pairing. Unlike the derived reads it does not filter to
// pairing='none': it answers "may an override name this UUID", and a paired
// or ambiguous duplicate is still a real, retained row of this Character's.
func (s *Offers) OfferExists(uuid string) (bool, error) {
	var one int
	err := s.db.QueryRow("SELECT 1 FROM ge_offers WHERE user_id = ? AND character_id = ? AND uuid = ? LIMIT 1", s.owner, s.character, uuid).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("offers: offer_exists uuid=%s: %w", uuid, err)
	}
	return true, nil
}

// LastBuyPrice returns the price of the most recent buy offer row for
// itemID, or nil if there isn't one. Most recent is the latest completion,
// else posting, time; the greater UUID breaks a tie. Deliberately the raw
// last-buy price, not fuller FIFO lot-matching -- the RuneLite plugin's
// sell-screen highlight wants "what did I last pay", not an averaged cost
// basis.
func (s *Offers) LastBuyPrice(itemID int64) (*int64, error) {
	return s.lastOfferPrice(itemID, true)
}

// LastSellPrice returns the price of the most recent sell offer row for
// itemID, or nil if there isn't one. Same raw-price semantics as
// LastBuyPrice (pre-tax -- ge_offers.price is the offer's own set price;
// tax only ever applies at sale-completion time downstream).
func (s *Offers) LastSellPrice(itemID int64) (*int64, error) {
	return s.lastOfferPrice(itemID, false)
}

// lastOfferPrice orders by the same COALESCE(completed_at_ms,
// posted_at_ms, 0) recency convention AllOffers uses, and that agreement
// is deliberate: ordering by a bare completed_at_ms would rank every
// still-open offer below every finished one (its completed_at_ms is NULL,
// which SQLite sorts last under DESC), so a buy the operator placed
// minutes ago and is halfway through filling could never be their "last
// buy price". That row is exactly what the plugin's break-even highlight
// means by "what did I last pay" -- the gold has already left the
// inventory whether or not the offer has closed.
func (s *Offers) lastOfferPrice(itemID int64, isBuy bool) (*int64, error) {
	var price int64
	err := s.db.QueryRow(
		`SELECT price FROM ge_offers
		 WHERE user_id = ? AND character_id = ? AND item_id = ? AND is_buy = ? `+pairingNoneSQL+`
		 ORDER BY COALESCE(completed_at_ms, posted_at_ms, 0) DESC, uuid DESC
		 LIMIT 1`,
		s.owner, s.character, itemID, boolToInt(isBuy),
	).Scan(&price)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("offers: last_offer_price item_id=%d is_buy=%v: %w", itemID, isBuy, err)
	}
	return &price, nil
}

func boolToInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}
