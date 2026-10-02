package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// offer_pairing.go is issue #123's pairing of adopted Offers with late posted
// evidence (plans/userlogin/contracts/api.md step 06). The Grand Exchange
// exposes no Offer identifier, so a device that logs in and finds an Offer it
// cannot continue records it as `adopted` under a UUID of its own. When the
// device that watched it being placed later delivers its `posted` evidence,
// both UUIDs describe one physical order and must be counted once.
//
// Pairing is decided exactly once per Offer, when a Parent first establishes
// it and before that request's Observations are stored. The arrival's side
// of each rule is what its whole batch leaves once stored
// (batchEstablishingEvidence), the same evidence a later arrival would read
// back for it, so a rejected or unresolved Observation counts in neither
// order. The candidates are
// this Account's Offers on the other side of the adopted/non-adopted line
// (an adopted Offer for a posted or imported arrival, a posted or imported
// Offer for an adopted arrival) that:
//
//   - have the same slot and fixed identity (item, side, typed price, total
//     quantity) -- a slotless arrival never pairs;
//   - are unpaired: pairing='none' and no Offer is already their duplicate,
//     so pairing is one-to-one;
//   - leave the non-adopted side's progress (its row) at or behind the
//     adopted side's first observed progress (firstObservedProgress; an open
//     fill no greater, or the same terminal outcome at the same fill) -- the
//     posting device can only have seen the order before the adopting login
//     found it;
//   - have no trusted departure of the non-adopted side reported by the
//     Linked device that posted it (one with a `posted` Observation of it):
//     that device saw the Offer leave during its own session, before the
//     adopting login, so it is a different order. A departure reported by
//     any other device, or inferred for a migrated Offer, is no such proof.
//     When the non-adopted side is the arrival, its posting device's
//     departure may be in the very batch that establishes it, and counts
//     (but see the known limits below for a departure in a later batch).
//
// Exactly one candidate marks the new Offer `paired` and duplicate_of it.
// Several mark it `ambiguous`, never guessing: every Observation naming an
// ambiguous Offer is retained unresolved as ambiguous_duplicate and advances
// nothing. None leaves it established normally. The earlier Offer always
// stays counted, so Decisions and overrides attached to it keep their
// meaning, and the schema's triggers keep a pairing from ever moving.
//
// A duplicate keeps its own Parent fields and Observations, and later
// evidence for its UUID still merges into its own row. Because both UUIDs are
// one physical order, the same evidence is also merged into the counted Offer
// -- at pairing time the new Offer's established facts, afterwards each
// Parent, Observation and departure accepted for the duplicate -- so the
// counted Offer's progress, outcome and departure are the merge of all
// evidence for the order whichever UUID happened to arrive first. Evidence
// that the duplicate's own row accepts but the counted Offer contradicts is
// unresolved inconsistent_progress and changes neither.
//
// Known limits: pairing is decided once, from the evidence present when the
// new Offer is established, and never moves. Delivery order is therefore
// irrelevant only while every piece of evidence that bears on that decision
// has arrived by then, and only while each physical order has at most one
// adopted Offer. Three kinds of order break that.
//
// First, late evidence: anything that would have changed the decision but
// arrives after it cannot dissolve or re-mark the pairing. Its known forms
// are the posting device's later evidence -- progress beyond the adoption's
// first progress, or its own departure -- in a later batch than its `posted`
// Observation (that device's session ended before the adopting login, so
// such evidence proves the adoption a second, identical order), and a
// further candidate arriving after the adoption already paired with the
// first, which would otherwise have made it ambiguous. The late-candidate
// form needs the first candidate's poster departure to be late too: a posting
// device can only post that further candidate into the slot after the
// first has left it, which it reports on its return. Delivered first, such
// evidence keeps the Offers apart (or ambiguous); delivered late, the
// adoption stays a duplicate of the Offer it paired with, adds nothing to
// Flip totals, and lends that Offer its progress. A crash-and-return queue
// makes these orders possible. Comparing the posted side's first progress
// instead would pair different orders in every delivery order, which is
// wrong rather than merely order-dependent. Dissolving a pairing would mean
// re-homing Decisions and overrides already attached to either UUID, so the
// pairing stays permanent and these orders are accepted;
// TestPairingKnownLimitPosterEvidenceAfterAdoption and
// TestPairingKnownLimitLateCandidateAfterAdoption pin them, and the
// order-independence property test keeps a posting device's evidence for a
// pairing candidate in one batch and builds no ambiguous candidate set.
//
// Second, an adopted Offer's establishing Parent leaves no first progress of
// its own: firstObservedProgress takes the earliest of its Observations and
// its current row, which its own batch's Observations or a later Parent may
// already have advanced past that Parent. A posted Offer arriving after a
// later Parent's advance is compared with the advanced progress and can pair
// where one arriving before it would not. Recording the establishing progress
// needs a new ge_offers column, a schema change left to issue #133;
// TestPairingKnownLimitAdoptedFirstProgressWithoutObservation pins it, and
// every adoption in the property test carries a progress Observation, at its
// Parent's progress or behind it, in the batch that establishes it.
//
// Third, repeated adoption: when two devices each adopt the same posted
// order (one adopts it, logs out, and a third device that never saw it
// placed logs in and adopts it again), the three UUIDs are one order but
// pairing is one-to-one and two adopted Offers never pair. Which two are
// counted then depends on arrival order: the posted Offer first pairs with
// the first adoption and leaves the second counted, while both adoptions
// first make the posted Offer ambiguous and leave both counted. The order is
// counted twice either way. No one-to-one rule is order-independent here;
// TestPairingKnownLimitRepeatedAdoption pins it, and the property test has
// one adoption per physical order.

// Pairing states, ge_offers.pairing's allowlist.
const (
	PairingNone      = "none"
	PairingPaired    = "paired"
	PairingAmbiguous = "ambiguous"
)

// establishingEvidence is what the request establishing an Offer says of it
// once stored, which pairEstablished needs before that request's
// Observations are stored. Nil fields mean its one establishing Parent is the
// whole request's evidence of it.
type establishingEvidence struct {
	// posterDeparted: its posting device reported its departure, as
	// posterReportedDeparture would find once stored.
	posterDeparted bool
	// first is its first progress as firstObservedProgress would find once
	// stored; row is its progress once stored.
	first, row *OfferRecord
}

// batchEstablishingEvidence finds, for each Offer a request (an Observation
// batch, or MergeParents' Parents alone) first establishes, the evidence the
// request leaves once stored. It applies the request inside a savepoint with
// pairing off and the stage hook silent, reads each new Offer back
// through the same queries a later arrival's pairing uses, and rolls the
// savepoint back, so an arrival's pairing sees its own batch exactly as a
// later one would: a rejected or unresolved Observation counts in neither.
func (s *Offers) batchEstablishingEvidence(ctx context.Context, conn *sql.Conn, writer ParentWriter, parents []ParentRecord, observations []ObservationRecord, nowMs int64) (map[string]establishingEvidence, error) {
	var fresh []string
	seen := make(map[string]bool)
	for _, in := range parents {
		if seen[in.UUID] {
			continue
		}
		seen[in.UUID] = true
		if _, found, err := s.loadParentTarget(ctx, conn, in.UUID); err != nil {
			return nil, err
		} else if !found {
			fresh = append(fresh, in.UUID)
		}
	}
	if len(fresh) == 0 || (len(observations) == 0 && len(seen) == len(parents)) {
		// Each new Offer is its one Parent alone: that Parent is its
		// stored progress, and it has no departure.
		return nil, nil
	}

	if _, err := conn.ExecContext(ctx, `SAVEPOINT pairing_evidence`); err != nil {
		return nil, fmt.Errorf("offers: begin pairing evidence: %w", err)
	}
	evidence, err := s.storedEvidence(ctx, conn, writer, parents, observations, fresh, nowMs)
	if _, rbErr := conn.ExecContext(ctx, `ROLLBACK TO pairing_evidence`); rbErr != nil && err == nil {
		err = fmt.Errorf("offers: roll back pairing evidence: %w", rbErr)
	}
	if _, relErr := conn.ExecContext(ctx, `RELEASE pairing_evidence`); relErr != nil && err == nil {
		err = fmt.Errorf("offers: release pairing evidence: %w", relErr)
	}
	return evidence, err
}

// storedEvidence applies the batch without pairing and reads back each
// fresh Offer's establishingEvidence; its caller discards the writes.
func (s *Offers) storedEvidence(ctx context.Context, conn *sql.Conn, writer ParentWriter, parents []ParentRecord, observations []ObservationRecord, fresh []string, nowMs int64) (map[string]establishingEvidence, error) {
	if _, err := s.applyBatch(context.WithValue(ctx, dryRunKey{}, true), conn, writer, parents, observations, nil, nowMs); err != nil {
		return nil, err
	}
	out := make(map[string]establishingEvidence, len(fresh))
	for _, uuid := range fresh {
		cur, found, err := s.loadParentTarget(ctx, conn, uuid)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, fmt.Errorf("offers: established offer %s is missing", uuid)
		}
		departed, err := s.posterReportedDeparture(ctx, conn, uuid)
		if err != nil {
			return nil, err
		}
		first, err := s.firstObservedProgress(ctx, conn, cur)
		if err != nil {
			return nil, err
		}
		row := cur.OfferRecord
		out[uuid] = establishingEvidence{posterDeparted: departed, first: &first, row: &row}
	}
	return out, nil
}

// pairEstablished decides the pairing of the Offer in has just established,
// inside conn's transaction. batch is what the establishing request leaves
// of in once stored. It reports the "pairing" stage to the batch failure-injection
// seam (reachObservationStage).
func (s *Offers) pairEstablished(ctx context.Context, conn *sql.Conn, deviceID string, in ParentRecord, batch establishingEvidence) error {
	adoptedArrival := in.Origin == "adopted"
	if in.Slot == nil || (batch.posterDeparted && !adoptedArrival) {
		return nil
	}
	otherSide := `c.origin = 'adopted'`
	if adoptedArrival {
		otherSide = `c.origin IN ('posted', 'imported')`
	}
	rows, err := conn.QueryContext(ctx, `SELECT c.uuid FROM ge_offers c
		WHERE c.user_id = ? AND c.uuid <> ? AND c.slot = ?
		  AND c.item_id = ? AND c.is_buy = ? AND c.price = ? AND c.qty_total = ?
		  AND c.pairing = 'none' AND `+otherSide+`
		  AND NOT EXISTS (SELECT 1 FROM ge_offers t WHERE t.user_id = c.user_id AND t.duplicate_of = c.uuid)
		ORDER BY c.uuid`,
		s.owner, in.UUID, *in.Slot, in.ItemID, boolToInt(in.IsBuy), in.Price, in.QtyTotal)
	if err != nil {
		return fmt.Errorf("offers: pairing candidates uuid=%s: %w", in.UUID, err)
	}
	var uuids []string
	for rows.Next() {
		var uuid string
		if err := rows.Scan(&uuid); err != nil {
			rows.Close()
			return fmt.Errorf("offers: scan pairing candidate uuid=%s: %w", in.UUID, err)
		}
		uuids = append(uuids, uuid)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("offers: read pairing candidates uuid=%s: %w", in.UUID, err)
	}

	var matches []parentTarget
	for _, uuid := range uuids {
		cand, found, err := s.loadParentTarget(ctx, conn, uuid)
		if err != nil {
			return err
		}
		if !found {
			continue
		}
		ok, err := s.pairable(ctx, conn, in, cand, adoptedArrival, batch)
		if err != nil {
			return err
		}
		if ok {
			matches = append(matches, cand)
		}
	}

	switch len(matches) {
	case 0:
		return nil
	case 1:
		counted := matches[0]
		if _, err := conn.ExecContext(ctx, `UPDATE ge_offers SET pairing = 'paired', duplicate_of = ?
			WHERE user_id = ? AND uuid = ?`, counted.UUID, s.owner, in.UUID); err != nil {
			return fmt.Errorf("offers: pair uuid=%s with %s: %w", in.UUID, counted.UUID, err)
		}
		// pairable already proved this merge consistent.
		if merged, changed, _ := mergeParent(counted, in); changed {
			if err := s.writeMerged(ctx, conn, deviceID, merged); err != nil {
				return err
			}
		}
	default:
		if _, err := conn.ExecContext(ctx, `UPDATE ge_offers SET pairing = 'ambiguous'
			WHERE user_id = ? AND uuid = ?`, s.owner, in.UUID); err != nil {
			return fmt.Errorf("offers: mark uuid=%s ambiguous: %w", in.UUID, err)
		}
	}
	return reachObservationStage(ctx, "pairing")
}

// pairable applies the progress and departure rules to one candidate that
// already matched on slot, identity, side of the line and being unpaired.
// batch is what the establishing request leaves of in once stored.
func (s *Offers) pairable(ctx context.Context, conn *sql.Conn, in ParentRecord, cand parentTarget, adoptedArrival bool, batch establishingEvidence) (bool, error) {
	if _, _, reason := mergeParent(cand, in); reason != "" {
		return false, nil
	}
	if adoptedArrival {
		// The arrival is the adoption: its first progress is what
		// firstObservedProgress finds once its batch is stored.
		first := in.OfferRecord
		if batch.first != nil {
			first = *batch.first
		}
		if !progressAtOrBehind(cand.OfferRecord, first) {
			return false, nil
		}
		departed, err := s.posterReportedDeparture(ctx, conn, cand.UUID)
		return !departed, err
	}
	// The arrival is newly established, so any departure by its poster is
	// in its own batch, which pairEstablished has already checked; its
	// progress is its row once that batch is stored.
	progress := in.OfferRecord
	if batch.row != nil {
		progress = *batch.row
	}
	first, err := s.firstObservedProgress(ctx, conn, cand)
	if err != nil {
		return false, err
	}
	return progressAtOrBehind(progress, first), nil
}

// progressAtOrBehind reports whether p is progress a device could have seen
// no later than q on the same order: an open fill no greater than q's, or the
// same terminal outcome at the same fill.
func progressAtOrBehind(p, q OfferRecord) bool {
	if p.QtyFilled > q.QtyFilled {
		return false
	}
	if isOpenState(p.State) {
		return true
	}
	return p.State == q.State && p.QtyFilled == q.QtyFilled
}

// progressBefore orders progress open-before-terminal, then by fill.
func progressBefore(p, q OfferRecord) bool {
	pt, qt := !isOpenState(p.State), !isOpenState(q.State)
	if pt != qt {
		return qt
	}
	return p.QtyFilled < q.QtyFilled
}

// firstObservedProgress is an adopted Offer's earliest progress: the earliest
// of its trusted progress Observations and its stored row (see the known
// limits above for why the row only approximates its establishing progress).
func (s *Offers) firstObservedProgress(ctx context.Context, conn *sql.Conn, adopted parentTarget) (OfferRecord, error) {
	first := adopted.OfferRecord
	rows, err := conn.QueryContext(ctx, `SELECT qty_filled, state FROM ge_offer_observations
		WHERE user_id = ? AND offer_uuid = ? AND unresolved_reason IS NULL AND kind <> 'departed'`,
		s.owner, adopted.UUID)
	if err != nil {
		return OfferRecord{}, fmt.Errorf("offers: first progress uuid=%s: %w", adopted.UUID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var p OfferRecord
		if err := rows.Scan(&p.QtyFilled, &p.State); err != nil {
			return OfferRecord{}, fmt.Errorf("offers: scan first progress uuid=%s: %w", adopted.UUID, err)
		}
		if progressBefore(p, first) {
			first = p
		}
	}
	if err := rows.Err(); err != nil {
		return OfferRecord{}, fmt.Errorf("offers: read first progress uuid=%s: %w", adopted.UUID, err)
	}
	return first, nil
}

// posterReportedDeparture reports whether a Linked device that posted uuid
// (sent a `posted` Observation of it) also reported, as trusted evidence,
// that it departed.
func (s *Offers) posterReportedDeparture(ctx context.Context, conn *sql.Conn, uuid string) (bool, error) {
	var one int
	err := conn.QueryRowContext(ctx, `SELECT 1 FROM ge_offer_observations d
		WHERE d.user_id = ? AND d.offer_uuid = ? AND d.kind = 'departed' AND d.unresolved_reason IS NULL
		  AND d.device_id IN (SELECT p.device_id FROM ge_offer_observations p
		      WHERE p.user_id = d.user_id AND p.offer_uuid = d.offer_uuid
		        AND p.kind = 'posted' AND p.unresolved_reason IS NULL AND p.device_id IS NOT NULL)
		LIMIT 1`, s.owner, uuid).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("offers: poster departure uuid=%s: %w", uuid, err)
	}
	return true, nil
}

// evidencePlan is how one piece of accepted progress evidence advances an
// Offer and, when that Offer is a paired duplicate, its counted Offer.
type evidencePlan struct {
	own, counted               OfferRecord
	ownChanged, countedChanged bool
}

// planEvidence merges evidence into cur and, when cur is a paired duplicate,
// into its counted Offer too, without writing. A non-empty reason means
// either row contradicts the evidence and nothing may be applied.
func (s *Offers) planEvidence(ctx context.Context, conn *sql.Conn, cur parentTarget, evidence ParentRecord) (evidencePlan, string, error) {
	var plan evidencePlan
	var reason string
	if plan.own, plan.ownChanged, reason = mergeParent(cur, evidence); reason != "" {
		return evidencePlan{}, reason, nil
	}
	if cur.DuplicateOf != nil {
		target, found, err := s.loadParentTarget(ctx, conn, *cur.DuplicateOf)
		if err != nil {
			return evidencePlan{}, "", err
		}
		if !found {
			return evidencePlan{}, "", fmt.Errorf("offers: counted offer %s of duplicate %s is missing", *cur.DuplicateOf, cur.UUID)
		}
		if plan.counted, plan.countedChanged, reason = mergeParent(target, evidence); reason != "" {
			return evidencePlan{}, reason, nil
		}
	}
	return plan, "", nil
}

// writeEvidence stores a plan's advanced rows with deviceID as their latest
// writer (unless it is empty; see writeMerged), reporting whether it wrote
// anything.
func (s *Offers) writeEvidence(ctx context.Context, conn *sql.Conn, deviceID string, plan evidencePlan) (bool, error) {
	if plan.ownChanged {
		if err := s.writeMerged(ctx, conn, deviceID, plan.own); err != nil {
			return false, err
		}
	}
	if plan.countedChanged {
		if err := s.writeMerged(ctx, conn, deviceID, plan.counted); err != nil {
			return false, err
		}
	}
	return plan.ownChanged || plan.countedChanged, nil
}

// recordDeparture sets the departed fact on cur and, for a paired duplicate,
// on its counted Offer: both UUIDs are the one order that left the slot.
func (s *Offers) recordDeparture(ctx context.Context, conn *sql.Conn, cur parentTarget) error {
	uuids := []string{cur.UUID}
	if cur.DuplicateOf != nil {
		uuids = append(uuids, *cur.DuplicateOf)
	}
	for _, uuid := range uuids {
		if _, err := conn.ExecContext(ctx, `UPDATE ge_offers SET departed = 1
			WHERE user_id = ? AND uuid = ? AND departed = 0`, s.owner, uuid); err != nil {
			return fmt.Errorf("offers: record departure offer_uuid=%s: %w", uuid, err)
		}
	}
	return nil
}
