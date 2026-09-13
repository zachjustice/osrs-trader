// Package offers imports the Flip Copilot RuneLite plugin's current GE offer
// snapshot into journal.db's ge_offers table, appends the plugin's raw
// cumulative observations to ge_offer_observations, and owns the small
// flip_overrides sidecar table the web UI writes an operator's manual
// flip/not-flip reclassifications into.
//
// The plugin writes its own per-account dump (default
// ~/.runelite/flipcopilot/trades.json, plus a trades.backup.json sibling
// kept for shape parity only -- nothing currently writes it, no pruning is
// implemented here either) in the exact JSON shape a third-party
// "Flipping Utilities" plugin used to write. Flip Copilot fully replaces
// that plugin as the offer-history source, so the shape -- a list of
// per-item "trades", each carrying a nested h.sO[] list of individual
// offer records in an abbreviated, Gson-produced key alphabet (uuid, b, p,
// t, cQIT, tQIT, s, st, tradeStartedAt) -- was never redesigned; offers are
// still upserted by their uuid, a stable id Flip Copilot assigns per offer
// lifecycle and keeps for the life of that GE slot's offer.
//
// journal.db is the irreplaceable operator record, not a re-derivable
// cache (see internal/journal's doc comment), and this package's import
// path is called on every server startup and on every operator-triggered
// Refresh -- so current-state writes upsert by uuid rather than appending, and
// re-running an import twice must never duplicate a row or clobber an override
// an operator already set. The observation path has the opposite write model:
// event_id makes delivery idempotent, but an accepted historical row is never
// updated. ge_offers/ge_offer_observations/flip_overrides/notified_fills are
// schema owned by internal/journal (Open applies them); stores in this package
// borrow that journal's connection pool and never open or close a connection
// themselves.
//
// Every one of those tables is Account-owned, so a store here is built from
// a journal.UserJournal and carries that Account's id into every statement
// it writes: there is no store, and no query, without an owner. This is the
// one package that borrows the journal's pool to write its own SQL, and it
// takes it through journal.Borrow -- a named seam, not a method on the
// repository handlers and commands hold, so the places with raw access are
// the places that say the word. Two
// Accounts may legitimately hold the same offer uuid -- the same plugin
// build assigns uuids per offer lifecycle, not per operator -- so uuid
// alone identifies nothing and every lookup, conflict target and delete
// predicate includes user_id. Locally imported rows carry NULL device
// provenance: they came off the operator's own filesystem, and a Linked
// device is something later network ingestion supplies, never something
// this path invents.
//
// "sp" (Spent) is an optional/nullable addition to that key alphabet: the
// gold GrandExchangeOffer.getSpent() reports as actually moved, distinct
// from "p" (Price, the operator's typed offer price) -- the GE fills a buy
// at Price or below and refunds the difference, so the real cost can be
// lower. A record with no "sp" key (every record written before the
// plugin started sending it) parses with Spent == nil; FlattenOfferRecord
// never rejects a record for lacking it.
//
// A missing offer-history file is not an error: a fresh RuneLite install,
// or an operator who just added the plugin, has neither trades.json nor
// trades.backup.json yet, and the server must still start and serve an
// empty ledger.
package offers

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/zachjustice/osrs-trader/internal/clock"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

// DefaultLivePath and DefaultBackupPath are the Flip Copilot plugin's own
// default output locations for the offer-history file and its
// shape-parity-only backup sibling.
const (
	DefaultLivePath   = "~/.runelite/flipcopilot/trades.json"
	DefaultBackupPath = "~/.runelite/flipcopilot/trades.backup.json"
)

// DefaultJournalPath is where the operator ledger lives: journal.db
// (irreplaceable), never market.db (re-derivable).
const DefaultJournalPath = "data/journal.db"

// ValidOverrides are the only override values flip_overrides.override may
// hold (also enforced by a CHECK constraint in the schema itself).
var ValidOverrides = []string{"not_flip", "force_flip"}

func isValidOverride(v string) bool {
	for _, o := range ValidOverrides {
		if v == o {
			return true
		}
	}
	return false
}

// BuyLimitWindowHours is OSRS's own GE buy-limit reset window -- a fixed
// game mechanic, NOT the tool's own buy-fill horizon setting (which can be
// a different length). Units bought roll back off the limit 4h after
// purchase.
const BuyLimitWindowHours = evaluate.BuyLimitWindowHours

// ImportError is returned when the plugin JSON can't be read or parsed.
type ImportError struct {
	msg string
}

func (e *ImportError) Error() string { return e.msg }

// OfferRecord is one flattened ge_offers row, prior to being assigned an
// owner and an imported_at_ms stamp by UpsertOffers.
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

// OfferRow is one ge_offers row as read back from the database: an
// OfferRecord plus the imported_at_ms stamp it was written with.
type OfferRow struct {
	OfferRecord
	ImportedAtMs int64
}

// ObservationRecord is one immutable RuneLite observation before the server
// assigns an owner and imported_at_ms. QtyFilled and Spent are cumulative values, not deltas;
// OfferSeq defines the history order even when retries arrive out of order.
type ObservationRecord struct {
	EventID      string `json:"event_id"`
	OfferUUID    string `json:"offer_uuid"`
	OfferSeq     int64  `json:"offer_seq"`
	ObservedAtMs int64  `json:"observed_at_ms"`
	QtyFilled    int64  `json:"qty_filled"`
	Spent        *int64 `json:"spent"`
	State        string `json:"state"`
	Kind         string `json:"kind"`
}

// ObservationRow is one ge_offer_observations row read back unchanged.
type ObservationRow struct {
	ObservationRecord
	ImportedAtMs int64 `json:"imported_at_ms"`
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

// -- store plumbing ---------------------------------------------------------

// OfferStore owns one Account's ge_offers, its append-only
// ge_offer_observations children, and the notified_fills sidecar used by the
// not-yet-ported desktop-notification dedup in journal.db.
//
// owner is carried on the store rather than passed per call for the same
// reason journal.UserJournal exists: a store built for one Account cannot
// address another's rows, so no query in this file can forget the predicate
// that separates two Portfolios.
type OfferStore struct {
	db    *sql.DB
	owner string
}

// NewOfferStore returns a store over one Account's offer tables. The store
// borrows the journal's pool; the caller must keep the journal open for the
// store's lifetime and must close the journal, not the store.
func NewOfferStore(u *journal.UserJournal) *OfferStore {
	b := journal.Borrow(u)
	return &OfferStore{db: b.Pool(), owner: string(b.Owner())}
}

// openStateSQL is the SQL predicate for "this offer is still open" -- the
// exact set cmd/flip's openOfferStates holds, plus ” for the state
// FlattenOfferRecord defaults to when the plugin record carries no "st"
// key at all. Kept as one string so the upsert's two halves can never
// drift apart.
const openStateSQL = `IN ('BUYING', 'SELLING', '')`

// UpsertOffers upserts records by uuid, stamping every row with importedAt.
// Returns the number of records PROCESSED, not the number written: the
// upsert below deliberately skips rows that would move an offer backwards,
// and a caller reporting "accepted"/"offers_processed" means "I read and
// considered this many", not "I changed this many".
//
// The upsert is MONOTONIC, and that is load-bearing rather than defensive.
// Two writers feed ge_offers with the same uuids at different freshness:
// the RuneLite plugin's OfferPusher POSTs an offer to /api/offers the
// moment it reaches a terminal state, while ImportOffers re-reads the
// plugin's trades.json snapshot -- which the plugin only rewrites every
// OfferTracker.COMPACT_EVERY_N_EVENTS (20) events, and which is therefore
// routinely BEHIND what was already pushed. An unconditional
// "SET col = excluded.col" would let that stale snapshot revert a
// completed offer to its last-compacted state: the flip would vanish from
// /api/flips, its gold would stay counted as committed, and its units
// would stop counting against the 4h buy limit, all silently until the
// next compaction healed it.
//
// So a conflicting row only wins if it is at least as advanced as the row
// already stored, ordered by (still-open? 0 : 1, qty_filled) as a row
// value. qty_filled never decreases within one offer's lifecycle, and an
// offer only ever moves open -> terminal, so that pair is monotonic by
// construction. The comparison is >= rather than > so a same-progress
// re-observation still refreshes the mutable columns (price, item_name,
// imported_at) -- and so BUYING(5) -> CANCELLED_BUY(5), a real transition
// that leaves qty_filled untouched, still applies.
func (s *OfferStore) UpsertOffers(records []OfferRecord, importedAtMs int64) (int, error) {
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

// upsertOffersTx writes this Account's rows. device_id is left NULL: a local
// import came off the operator's own filesystem, not from a Linked device,
// and inventing provenance it does not have would be worse than recording
// that it is unknown.
func (s *OfferStore) upsertOffersTx(tx *sql.Tx, records []OfferRecord, importedAtMs int64) error {
	stmt, err := tx.Prepare(`INSERT INTO ge_offers
		(user_id, uuid, item_id, item_name, is_buy, price, qty_filled, qty_total,
		 slot, state, completed_at_ms, posted_at_ms, imported_at_ms, spent)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id, uuid) DO UPDATE SET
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
		  spent = excluded.spent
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
			s.owner, o.UUID, o.ItemID, o.ItemName, boolToInt(o.IsBuy), o.Price, o.QtyFilled,
			o.QtyTotal, o.Slot, o.State, o.CompletedAtMs, o.PostedAtMs, importedAtMs, o.Spent,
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

type observationPoint struct {
	seq        int64
	observedAt int64
	qtyFilled  int64
	eventID    string
}

type observationDisposition struct {
	acknowledged bool
	reason       string
}

// UpsertObservationBatch writes current parent offers first, validates every
// previously unseen observation against the resulting parent rows and its
// sequence neighbors, and inserts the valid subset in the same transaction.
// The returned acknowledgements are safe for a durable outbox to remove: this
// method does not return a result until Commit succeeds. An existing event_id
// is acknowledged without being rewritten, even if a newer parent snapshot
// now differs from the historical observation.
func (s *OfferStore) UpsertObservationBatch(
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
			`SELECT 1 FROM ge_offer_observations WHERE user_id=? AND event_id=?`,
			s.owner, observation.EventID,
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
			`SELECT qty_total FROM ge_offers WHERE user_id=? AND uuid=?`, s.owner, offerUUID,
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

		history, err := observationHistoryTx(tx, s.owner, offerUUID)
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
			if pos > 0 && observation.QtyFilled < history[pos-1].qtyFilled {
				dispositions[observation.EventID] = observationDisposition{
					reason: fmt.Sprintf("qty_filled decreases below %d at offer_seq %d", history[pos-1].qtyFilled, history[pos-1].seq),
				}
				continue
			}
			if pos < len(history) && observation.QtyFilled > history[pos].qtyFilled {
				dispositions[observation.EventID] = observationDisposition{
					reason: fmt.Sprintf("qty_filled exceeds later value %d at offer_seq %d", history[pos].qtyFilled, history[pos].seq),
				}
				continue
			}
			if pos > 0 && observation.ObservedAtMs < history[pos-1].observedAt {
				dispositions[observation.EventID] = observationDisposition{
					reason: fmt.Sprintf("observed_at_ms moves backward from %d at offer_seq %d", history[pos-1].observedAt, history[pos-1].seq),
				}
				continue
			}
			if pos < len(history) && observation.ObservedAtMs > history[pos].observedAt {
				dispositions[observation.EventID] = observationDisposition{
					reason: fmt.Sprintf("observed_at_ms exceeds later value %d at offer_seq %d", history[pos].observedAt, history[pos].seq),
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
			}
			valid = append(valid, observation)
			dispositions[observation.EventID] = observationDisposition{acknowledged: true}
		}
	}

	stmt, err := tx.Prepare(`INSERT INTO ge_offer_observations
		(user_id, event_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, spent, state, kind, imported_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return result, fmt.Errorf("offers: prepare observation insert: %w", err)
	}
	defer stmt.Close()
	for _, observation := range valid {
		if _, err := stmt.Exec(
			s.owner, observation.EventID, observation.OfferUUID, observation.OfferSeq,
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

func observationHistoryTx(tx *sql.Tx, owner, offerUUID string) ([]observationPoint, error) {
	rows, err := tx.Query(`SELECT offer_seq, observed_at_ms, qty_filled, event_id
		FROM ge_offer_observations WHERE user_id=? AND offer_uuid=? ORDER BY offer_seq`, owner, offerUUID)
	if err != nil {
		return nil, fmt.Errorf("offers: load observation history offer_uuid=%s: %w", offerUUID, err)
	}
	defer rows.Close()
	var history []observationPoint
	for rows.Next() {
		var point observationPoint
		if err := rows.Scan(&point.seq, &point.observedAt, &point.qtyFilled, &point.eventID); err != nil {
			return nil, fmt.Errorf("offers: scan observation history offer_uuid=%s: %w", offerUUID, err)
		}
		history = append(history, point)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("offers: read observation history offer_uuid=%s: %w", offerUUID, err)
	}
	return history, nil
}

// ObservationsForOffer returns one offer's immutable observations ordered by
// client time and then sequence, matching the v6 reconstruction index.
func (s *OfferStore) ObservationsForOffer(offerUUID string) ([]ObservationRow, error) {
	rows, err := s.db.Query(`SELECT event_id, offer_uuid, offer_seq, observed_at_ms,
		qty_filled, spent, state, kind, imported_at_ms
		FROM ge_offer_observations WHERE user_id=? AND offer_uuid=?
		ORDER BY observed_at_ms, offer_seq`, s.owner, offerUUID)
	if err != nil {
		return nil, fmt.Errorf("offers: observations for offer_uuid=%s: %w", offerUUID, err)
	}
	defer rows.Close()
	var observations []ObservationRow
	for rows.Next() {
		var observation ObservationRow
		if err := rows.Scan(
			&observation.EventID, &observation.OfferUUID, &observation.OfferSeq,
			&observation.ObservedAtMs, &observation.QtyFilled, &observation.Spent,
			&observation.State, &observation.Kind, &observation.ImportedAtMs,
		); err != nil {
			return nil, fmt.Errorf("offers: scan observation offer_uuid=%s: %w", offerUUID, err)
		}
		observations = append(observations, observation)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("offers: read observations offer_uuid=%s: %w", offerUUID, err)
	}
	return observations, nil
}

// AllObservationsByOffer returns the append-only ledger grouped by parent
// offer. Each group is ordered by client observation time and then sequence,
// the same order used for one-off reconstruction. Calibration uses this bulk
// read to avoid issuing one query per historical offer.
func (s *OfferStore) AllObservationsByOffer() (map[string][]ObservationRow, error) {
	rows, err := s.db.Query(`SELECT event_id, offer_uuid, offer_seq, observed_at_ms,
		qty_filled, spent, state, kind, imported_at_ms
		FROM ge_offer_observations WHERE user_id=?
		ORDER BY offer_uuid, observed_at_ms, offer_seq`, s.owner)
	if err != nil {
		return nil, fmt.Errorf("offers: all observations: %w", err)
	}
	defer rows.Close()
	out := map[string][]ObservationRow{}
	for rows.Next() {
		var observation ObservationRow
		if err := rows.Scan(
			&observation.EventID, &observation.OfferUUID, &observation.OfferSeq,
			&observation.ObservedAtMs, &observation.QtyFilled, &observation.Spent,
			&observation.State, &observation.Kind, &observation.ImportedAtMs,
		); err != nil {
			return nil, fmt.Errorf("offers: scan all observations: %w", err)
		}
		out[observation.OfferUUID] = append(out[observation.OfferUUID], observation)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("offers: read all observations: %w", err)
	}
	return out, nil
}

const offerColumns = `uuid, item_id, item_name, is_buy, price, qty_filled, qty_total,
                      slot, state, completed_at_ms, posted_at_ms, imported_at_ms, spent`

func scanOfferRow(rows *sql.Rows) (OfferRow, error) {
	var o OfferRow
	var isBuy int64
	if err := rows.Scan(
		&o.UUID, &o.ItemID, &o.ItemName, &isBuy, &o.Price, &o.QtyFilled, &o.QtyTotal,
		&o.Slot, &o.State, &o.CompletedAtMs, &o.PostedAtMs, &o.ImportedAtMs, &o.Spent,
	); err != nil {
		return OfferRow{}, err
	}
	o.IsBuy = isBuy != 0
	return o, nil
}

// AllOffers returns every ge_offers row, ordered by
// COALESCE(completed_at_ms, posted_at_ms, 0) descending (most recently
// observed first).
func (s *OfferStore) AllOffers() ([]OfferRow, error) {
	rows, err := s.db.Query(`SELECT `+offerColumns+`
		FROM ge_offers WHERE user_id=?
		ORDER BY COALESCE(completed_at_ms, posted_at_ms, 0) DESC`, s.owner)
	if err != nil {
		return nil, fmt.Errorf("offers: all_offers: %w", err)
	}
	defer rows.Close()
	var out []OfferRow
	for rows.Next() {
		o, err := scanOfferRow(rows)
		if err != nil {
			return nil, fmt.Errorf("offers: scan offer row: %w", err)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// OpenOffers returns offers whose last-observed state is non-terminal
// (BUYING/SELLING) -- i.e. still open as of the last event the plugin
// actually saw. If the client logged out while the offer was live, this
// row never gets updated to its terminal state, so this is the "still
// open, last we knew" set a probable-fill notifier would poll for a
// realized-price/volume check.
func (s *OfferStore) OpenOffers() ([]OfferRow, error) {
	rows, err := s.db.Query(`SELECT `+offerColumns+`
		FROM ge_offers WHERE user_id=? AND state IN ('BUYING', 'SELLING')`, s.owner)
	if err != nil {
		return nil, fmt.Errorf("offers: open_offers: %w", err)
	}
	defer rows.Close()
	var out []OfferRow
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
func (s *OfferStore) AlreadyNotified(uuids []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(uuids) == 0 {
		return out, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(uuids)), ",")
	args := make([]any, 0, len(uuids)+1)
	args = append(args, s.owner)
	for _, u := range uuids {
		args = append(args, u)
	}
	rows, err := s.db.Query(
		"SELECT uuid FROM notified_fills WHERE user_id=? AND uuid IN ("+placeholders+")", args...,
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
func (s *OfferStore) MarkNotified(uuid string, notifiedAtMs int64) error {
	_, err := s.db.Exec(
		"INSERT OR IGNORE INTO notified_fills (user_id, uuid, notified_at_ms) VALUES (?, ?, ?)",
		s.owner, uuid, notifiedAtMs,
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
func (s *OfferStore) RecentBuyQtyByItem(sinceMs int64) (map[int64]int64, error) {
	rows, err := s.db.Query(
		`SELECT item_id, SUM(qty_filled) FROM ge_offers
		 WHERE user_id = ? AND is_buy = 1 AND qty_filled > 0
		   AND COALESCE(completed_at_ms, posted_at_ms, 0) >= ?
		 GROUP BY item_id`,
		s.owner, sinceMs,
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

// OfferExists reports whether a ge_offers row with this uuid exists.
func (s *OfferStore) OfferExists(uuid string) (bool, error) {
	var one int
	err := s.db.QueryRow("SELECT 1 FROM ge_offers WHERE user_id = ? AND uuid = ? LIMIT 1", s.owner, uuid).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("offers: offer_exists uuid=%s: %w", uuid, err)
	}
	return true, nil
}

// LastBuyPrice returns the price of the most recent buy offer row for
// itemID, or nil if there isn't one. Deliberately the raw last-buy price,
// not fuller FIFO lot-matching -- the RuneLite plugin's sell-screen
// highlight wants "what did I last pay", not an averaged cost basis.
func (s *OfferStore) LastBuyPrice(itemID int64) (*int64, error) {
	return s.lastOfferPrice(itemID, true)
}

// LastSellPrice returns the price of the most recent sell offer row for
// itemID, or nil if there isn't one. Same raw-price semantics as
// LastBuyPrice (pre-tax -- ge_offers.price is the offer's own set price;
// tax only ever applies at sale-completion time downstream).
func (s *OfferStore) LastSellPrice(itemID int64) (*int64, error) {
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
func (s *OfferStore) lastOfferPrice(itemID int64, isBuy bool) (*int64, error) {
	var price int64
	err := s.db.QueryRow(
		`SELECT price FROM ge_offers
		 WHERE user_id = ? AND item_id = ? AND is_buy = ?
		 ORDER BY COALESCE(completed_at_ms, posted_at_ms, 0) DESC
		 LIMIT 1`,
		s.owner, itemID, boolToInt(isBuy),
	).Scan(&price)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("offers: last_offer_price item_id=%d is_buy=%v: %w", itemID, isBuy, err)
	}
	return &price, nil
}

// OverrideStore owns one Account's flip_overrides rows. Kept separate from
// OfferStore so that import code (OfferStore-only) can never touch
// overrides -- they persist across re-imports and server restarts.
type OverrideStore struct {
	db    *sql.DB
	owner string
}

// NewOverrideStore returns a store over one Account's flip_overrides rows.
// Like OfferStore, it borrows the journal's pool and has no independent
// lifetime.
func NewOverrideStore(u *journal.UserJournal) *OverrideStore {
	b := journal.Borrow(u)
	return &OverrideStore{db: b.Pool(), owner: string(b.Owner())}
}

// SetOverride sets or clears an override. override == nil deletes the row
// (restores the default heuristic classification). A non-nil value not in
// ValidOverrides is rejected.
func (s *OverrideStore) SetOverride(uuid string, override *string, updatedAtMs int64) error {
	if override == nil {
		if _, err := s.db.Exec("DELETE FROM flip_overrides WHERE user_id = ? AND uuid = ?", s.owner, uuid); err != nil {
			return fmt.Errorf("offers: clear override uuid=%s: %w", uuid, err)
		}
		return nil
	}
	if !isValidOverride(*override) {
		return fmt.Errorf("offers: invalid override %q; expected one of %v or null", *override, ValidOverrides)
	}
	_, err := s.db.Exec(
		`INSERT INTO flip_overrides (user_id, uuid, override, updated_at_ms)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(user_id, uuid) DO UPDATE SET
		   override = excluded.override,
		   updated_at_ms = excluded.updated_at_ms`,
		s.owner, uuid, *override, updatedAtMs,
	)
	if err != nil {
		return fmt.Errorf("offers: set override uuid=%s: %w", uuid, err)
	}
	return nil
}

// AllOverrides returns {uuid: override} for every stored override.
func (s *OverrideStore) AllOverrides() (map[string]string, error) {
	rows, err := s.db.Query("SELECT uuid, override FROM flip_overrides WHERE user_id = ?", s.owner)
	if err != nil {
		return nil, fmt.Errorf("offers: all_overrides: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var uuid, override string
		if err := rows.Scan(&uuid, &override); err != nil {
			return nil, fmt.Errorf("offers: scan override row: %w", err)
		}
		out[uuid] = override
	}
	return out, rows.Err()
}

// NotFlipUUIDs returns the uuids marked not_flip -- the exclusion set for
// FIFO matching.
func (s *OverrideStore) NotFlipUUIDs() (map[string]bool, error) {
	rows, err := s.db.Query("SELECT uuid FROM flip_overrides WHERE user_id = ? AND override = 'not_flip'", s.owner)
	if err != nil {
		return nil, fmt.Errorf("offers: not_flip_uuids: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var uuid string
		if err := rows.Scan(&uuid); err != nil {
			return nil, fmt.Errorf("offers: scan not_flip uuid: %w", err)
		}
		out[uuid] = true
	}
	return out, rows.Err()
}

func boolToInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// -- plugin JSON parsing -----------------------------------------------------

// FlattenOfferRecord turns one sO[] offer record (see parsePluginJSON) into
// a ge_offers-shaped OfferRecord, or (nil, false) if it can't be used.
//
// offer uses the plugin's compact key names: uuid (stable id), b (bool,
// true=buy), p (price), t (completion/last-update ms), cQIT (qty filled in
// this transaction), tQIT (total qty for the trade), s (slot), st (state),
// tradeStartedAt (posted ms; sometimes absent), sp (spent; optional --
// absent on every record written before this field existed). itemID is the
// trade-level id (any JSON-decoded type, or nil), used only as a fallback
// when the offer itself doesn't carry an "id".
//
// Go's encoding/json is strict about numeric types, but the plugin's own
// JSON is not always strictly typed: the numeric fields (p, cQIT, tQIT, s,
// id) are read here as `any` off a generic map, then coerced leniently -- a
// JSON number, numeric string, or bool all coerce; a missing key falls back
// to a default (0, or nil for slot); an explicit null or an uncoercible
// value drops the whole record rather than erroring the batch. sp (spent)
// follows the same optional/strict rule as s (slot): a missing key or an
// explicit null both yield nil, but a present, uncoercible value drops the
// whole record -- unlike t/tradeStartedAt below, spent feeds directly into
// profit math (matching.OfferRow.FillPrice), so a garbled value must never
// silently become nil and fall back to the offer price without at least
// dropping the record that carried it. t and tradeStartedAt are NOT
// validated this way -- they pass through raw with no coercion attempted --
// so a present-but-uncoercible value there is dropped to nil rather than
// rejecting the record, a deliberate (and, on real plugin data,
// unreachable) choice to keep the ge_offers columns typed in Go's stricter
// database/sql binding.
func FlattenOfferRecord(itemID any, itemName string, offer map[string]any) (*OfferRecord, bool) {
	uuid, ok := offer["uuid"].(string)
	if !ok || uuid == "" {
		// A malformed/incomplete offer with no stable id can't be
		// upserted (uuid is the primary key); skip it rather than crash
		// the batch.
		return nil, false
	}

	var offerItemIDRaw any
	if v, present := offer["id"]; present {
		offerItemIDRaw = v
	} else {
		offerItemIDRaw = itemID
	}
	if offerItemIDRaw == nil {
		// ge_offers.item_id is NOT NULL; a record with neither an
		// offer-level nor trade-level id would fail that constraint.
		// Skip it instead, same as the uuid case above.
		return nil, false
	}
	offerItemID, ok := coerceToInt64(offerItemIDRaw)
	if !ok {
		return nil, false
	}

	price, ok := getIntDefault(offer, "p", 0)
	if !ok {
		return nil, false
	}
	qtyFilled, ok := getIntDefault(offer, "cQIT", 0)
	if !ok {
		return nil, false
	}
	qtyTotal, ok := getIntDefault(offer, "tQIT", 0)
	if !ok {
		return nil, false
	}
	slot, ok := getOptionalInt(offer, "s")
	if !ok {
		return nil, false
	}
	spent, ok := getOptionalInt(offer, "sp")
	if !ok {
		return nil, false
	}

	state, _ := offer["st"].(string) // default "" when missing or non-string

	return &OfferRecord{
		UUID:          uuid,
		ItemID:        offerItemID,
		ItemName:      itemName,
		IsBuy:         truthy(offer["b"]),
		Price:         price,
		QtyFilled:     qtyFilled,
		QtyTotal:      qtyTotal,
		Slot:          slot,
		State:         state,
		CompletedAtMs: getOptionalIntLenient(offer, "t"),
		PostedAtMs:    getOptionalIntLenient(offer, "tradeStartedAt"),
		Spent:         spent,
	}, true
}

// ParsePluginJSON flattens a plugin JSON dump's "trades" into offer
// records. trades is a list of per-item entries; each carries "id" (item
// id), "name", and "h.sO" (a list of individual offer records, see
// FlattenOfferRecord).
func ParsePluginJSON(raw map[string]any) []OfferRecord {
	var out []OfferRecord
	trades, _ := raw["trades"].([]any)
	for _, tv := range trades {
		trade, ok := tv.(map[string]any)
		if !ok {
			continue
		}
		itemID := trade["id"] // any (possibly nil); coerced inside FlattenOfferRecord
		itemName, _ := trade["name"].(string)
		var sO []any
		if h, ok := trade["h"].(map[string]any); ok {
			sO, _ = h["sO"].([]any)
		}
		for _, ov := range sO {
			offer, ok := ov.(map[string]any)
			if !ok {
				continue
			}
			if rec, ok := FlattenOfferRecord(itemID, itemName, offer); ok {
				out = append(out, *rec)
			}
		}
	}
	return out
}

// LoadPluginFile reads and JSON-decodes the plugin file at path, expanding
// a leading "~". Returns an *ImportError if the file is missing, unreadable,
// or not valid JSON.
func LoadPluginFile(path string) (map[string]any, error) {
	expanded := ExpandUser(path)
	data, err := os.ReadFile(expanded)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, &ImportError{msg: fmt.Sprintf("Plugin file not found: %s", expanded)}
		}
		return nil, &ImportError{msg: fmt.Sprintf("Plugin file could not be read: %s (%v)", expanded, err)}
	}
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, &ImportError{msg: fmt.Sprintf("Plugin file is not valid JSON: %s (%v)", expanded, err)}
	}
	m, ok := v.(map[string]any)
	if !ok {
		// The plugin's own writer always emits a JSON object at the top
		// level; treat anything else as an empty trades dump rather than
		// crash, same spirit as the missing-file case below.
		m = map[string]any{}
	}
	return m, nil
}

// ImportResult is the summary import_offers/ImportOffers returns.
type ImportResult struct {
	ImportedAtMs    int64 `json:"imported_at_ms"`
	OffersProcessed int   `json:"offers_processed"`
	LiveOfferCount  int   `json:"live_offer_count"`
}

// ImportOffers imports backup then live plugin JSON (live wins on
// conflicting uuids). Both paths are optional and silently skipped if
// missing -- a fresh install (no trades yet, or a player who just added
// the plugin) has neither file, and that must not be an error. Pass
// importedAtMs to pin the stamp (used by tests); nil uses clock.Now().
//
// The stamp is Unix MILLISECONDS, matching ge_offers.imported_at_ms and
// every other time column in the owned schema; the proof-of-concept
// journal's seconds-based imported_at is a conversion input, not a unit this
// path still writes.
func ImportOffers(store *OfferStore, livePath, backupPath string, importedAtMs *int64) (ImportResult, error) {
	ts := int64(clock.Now() * 1000)
	if importedAtMs != nil {
		ts = *importedAtMs
	}

	total := 0
	if backupPath != "" {
		if _, err := os.Stat(ExpandUser(backupPath)); err == nil {
			backupRaw, err := LoadPluginFile(backupPath)
			if err != nil {
				return ImportResult{}, err
			}
			n, err := store.UpsertOffers(ParsePluginJSON(backupRaw), ts)
			if err != nil {
				return ImportResult{}, err
			}
			total += n
		}
	}

	var liveOffers []OfferRecord
	if _, err := os.Stat(ExpandUser(livePath)); err == nil {
		liveRaw, err := LoadPluginFile(livePath)
		if err != nil {
			return ImportResult{}, err
		}
		liveOffers = ParsePluginJSON(liveRaw)
		n, err := store.UpsertOffers(liveOffers, ts)
		if err != nil {
			return ImportResult{}, err
		}
		total += n
	}

	return ImportResult{ImportedAtMs: ts, OffersProcessed: total, LiveOfferCount: len(liveOffers)}, nil
}

// -- value coercion for lenient key lookups with a default -----------------

// coerceToInt64 coerces the JSON-decoded value shapes this module can see
// into an int64: a float64 (JSON number, truncated toward zero), a numeric
// string (ParseInt, rejecting anything non-integer), or a bool (true/false
// -> 1/0). Any other shape, including nil, returns ok=false.
func coerceToInt64(v any) (int64, bool) {
	switch t := v.(type) {
	case float64:
		return int64(t), true
	case int64:
		return t, true
	case int:
		return int64(t), true
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(t), 10, 64)
		if err != nil {
			return 0, false
		}
		return n, true
	case bool:
		if t {
			return 1, true
		}
		return 0, true
	default:
		return 0, false
	}
}

// getIntDefault reads m[key] and coerces it to int64, or returns def if the
// key is missing: a missing key uses def (already an int, no coercion
// needed); a present key -- including an explicit null -- goes through
// coerceToInt64, so a present null fails coercion rather than silently
// falling back to def.
func getIntDefault(m map[string]any, key string, def int64) (int64, bool) {
	v, present := m[key]
	if !present {
		return def, true
	}
	return coerceToInt64(v)
}

// getOptionalInt reads an optional, nullable int64 field: a missing key or
// an explicit null both yield (nil, true); a present non-null value must
// coerce or the whole record is dropped.
func getOptionalInt(m map[string]any, key string) (*int64, bool) {
	v, present := m[key]
	if !present || v == nil {
		return nil, true
	}
	n, ok := coerceToInt64(v)
	if !ok {
		return nil, false
	}
	return &n, true
}

// getOptionalIntLenient reads a field that is never validated strictly (t,
// tradeStartedAt). A missing key, an explicit null, or an uncoercible value
// all yield nil rather than dropping the record -- see FlattenOfferRecord's
// doc comment for why this one field's coercion deliberately isn't strict.
func getOptionalIntLenient(m map[string]any, key string) *int64 {
	v, present := m[key]
	if !present || v == nil {
		return nil
	}
	n, ok := coerceToInt64(v)
	if !ok {
		return nil
	}
	return &n
}

// truthy converts the JSON-decoded value shapes the "b" (is_buy) field can
// hold to a bool.
func truthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case float64:
		return t != 0
	case string:
		return t != ""
	default:
		return true
	}
}

// ExpandUser expands a leading "~" to the current user's home directory.
// Exported because DefaultLivePath/DefaultBackupPath are tilde-prefixed,
// and a caller that wants to stat those same files -- cmd/flip's
// importGate -- has to resolve them exactly the way LoadPluginFile and
// ImportOffers do. Stat the unexpanded path instead and it reads as
// missing forever, which in a change-detection gate reads as "never
// changes".
func ExpandUser(p string) string {
	if p == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			return home
		}
		return p
	}
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}
