package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// offer_observations.go is issue #121's durable acknowledgement of Offer
// Observation batches (plans/userlogin/contracts/api.md step 06). One batch
// carries normalized Parents and cumulative Observations from one Linked
// device; MergeObservationBatch merges the Parents exactly as MergeParents
// does, then stores every new Observation immutably and merges each trusted
// one into its Offer through the same monotonic rule -- all in one immediate
// transaction that rechecks the writer first, and returns nothing until it
// commits. A caller may therefore remove every acknowledged event from its
// durable outbox: acknowledged means retained, and retained means committed.
//
// Identity of evidence:
//
//   - event_id is unique across the Account. A later submission of the same
//     event_id with the same content and device is a lost-response retry and
//     is acknowledged from the stored row (unresolved again if the row is);
//     any other content or device under it is rejected, never overwritten.
//   - offer_seq is device-local: unique per (Account, Linked device, Offer).
//     A device continuing another device's Offer starts its own sequence at
//     0. Reusing a sequence under a different event_id is rejected.
//
// Observations are cumulative, never deltas: an observation of 50 filled
// merges as "at least 50 filled", so any number of repeats -- retries, two
// devices, a snapshot after a fill_change -- still leaves 50.
//
// An Observation whose Parent in the same envelope contradicted the stored
// Offer's fixed identity is retained unresolved as identity_mismatch, with
// that Parent kept in submitted_parent for audit. Otherwise each Observation
// is judged on its own progress: one that contradicts a terminal outcome is
// retained unresolved as inconsistent_progress; one behind current state is
// trusted and changes nothing. Unresolved rows never advance an Offer.
//
// A `departed` Observation (issue #122) records that an Offer left its slot.
// Departure is a permanent fact separate from the outcome: it may omit its
// cumulative fields, it is retained exactly as sent but never merged as
// progress, and it sets only ge_offers.departed (which the schema never lets
// return to 0) -- not state, fill, spend, slot, timestamps, or the Offer's
// latest-writer device. Terminal evidence arriving after a departure still
// merges, so a device that crashed can return and finalize an Offer another
// device saw leave. A departure whose envelope Parent contradicts identity is
// unresolved like any other Observation and departs nothing.
//
// Pairing (issue #123, offer_pairing.go) is decided as each Parent first
// establishes its Offer, before any Observation is stored. An Observation of
// an ambiguous Offer is retained unresolved as ambiguous_duplicate; one of a
// paired duplicate merges into its own row and its counted Offer alike, and a
// departure of a duplicate departs both.

// ObservationDisposition is what MergeObservationBatch did with one submitted
// Observation.
type ObservationDisposition int

const (
	// ObservationTrusted: stored (now or by an earlier identical submission)
	// as trusted evidence. Acknowledged.
	ObservationTrusted ObservationDisposition = iota + 1
	// ObservationUnresolved: stored (now or earlier) as retained but
	// untrusted evidence, with Reason one of the schema's unresolved
	// reasons. Acknowledged and reported unresolved.
	ObservationUnresolved
	// ObservationRejected: permanently refused and not stored, with Reason a
	// human-readable explanation. Never acknowledged.
	ObservationRejected
)

// ObservationOutcome is one Observation's result, parallel to the input.
type ObservationOutcome struct {
	Disposition ObservationDisposition
	Reason      string
}

// ObservationMergeResult is MergeObservationBatch's committed result.
// ParentReasons parallels the input Parents exactly as
// ParentMergeResult.Reasons does ("" when the Parent merged or was a no-op);
// Outcomes parallels the input Observations.
type ObservationMergeResult struct {
	ParentReasons []string
	Outcomes      []ObservationOutcome
}

// observationStageHook, when non-nil, runs after each write stage of
// MergeObservationBatch ("parent", "pairing", "observation", "progress") and aborts
// the transaction with its error. It is the failure-injection seam for
// proving a failed batch leaves no partial state; production never sets it.
var observationStageHook func(stage string) error

func reachObservationStage(stage string) error {
	if observationStageHook == nil {
		return nil
	}
	return observationStageHook(stage)
}

// MergeObservationBatch merges parents and stores observations for this
// Account in one immediate transaction, after rechecking writer inside it.
// The result is returned only after commit; on any error nothing was written
// and nothing may be acknowledged.
func (s *Offers) MergeObservationBatch(ctx context.Context, writer ParentWriter, parents []ParentRecord, observations []ObservationRecord, nowMs int64) (ObservationMergeResult, error) {
	result := ObservationMergeResult{
		ParentReasons: make([]string, len(parents)),
		Outcomes:      make([]ObservationOutcome, len(observations)),
	}
	err := withImmediateTx(ctx, s.db, func(ctx context.Context, conn *sql.Conn) error {
		if err := s.recheckWriter(ctx, conn, writer, nowMs); err != nil {
			return err
		}

		// The envelope's own Parent for each UUID: the last one listed, as
		// the device's most recent view, bounds its Observations; an
		// identity contradiction by ANY of them taints them.
		envelope := make(map[string]ParentRecord, len(parents))
		for _, in := range parents {
			envelope[in.UUID] = in
		}
		mismatched := make(map[string]ParentRecord)
		establishing := batchEvidence(envelope, observations)
		for idx, in := range parents {
			reason, err := s.mergeParentConn(ctx, conn, writer, in, establishing[in.UUID], nowMs)
			if err != nil {
				return err
			}
			result.ParentReasons[idx] = reason
			if err := reachObservationStage("parent"); err != nil {
				return err
			}
			if reason == UnresolvedIdentityMismatch {
				mismatched[in.UUID] = in
			}
		}

		for i, obs := range observations {
			outcome, err := s.storeObservation(ctx, conn, writer, obs, envelope, mismatched, nowMs)
			if err != nil {
				return err
			}
			result.Outcomes[i] = outcome
		}
		return nil
	})
	if err != nil {
		return ObservationMergeResult{}, err
	}
	return result, nil
}

// establishingEvidence is what a request's own Observations say about an
// Offer that request may first establish, which pairEstablished must see even
// though the Observations are stored only after the Parents.
type establishingEvidence struct {
	// posterDeparted: the request's device reports both posting the Offer
	// and its departure, so its posting device saw it leave.
	posterDeparted bool
	// firstProgress is the earliest progress among the request's own
	// progress Observations, nil when it carries none.
	firstProgress *OfferRecord
}

// batchEvidence collects establishingEvidence per Offer UUID. A progress
// Observation counts toward firstProgress only when it fits the Offer's
// envelope Parent (within its total, on its side, no contradiction), as one
// that is later stored unresolved would not count once stored either.
func batchEvidence(envelope map[string]ParentRecord, observations []ObservationRecord) map[string]establishingEvidence {
	posted := make(map[string]bool)
	departed := make(map[string]bool)
	out := make(map[string]establishingEvidence)
	for _, obs := range observations {
		switch obs.Kind {
		case "posted":
			posted[obs.OfferUUID] = true
		case "departed":
			departed[obs.OfferUUID] = true
			continue
		}
		p, ok := envelope[obs.OfferUUID]
		if !ok || obs.QtyFilled > p.QtyTotal || isBuyState(obs.State) != p.IsBuy {
			continue
		}
		progress := p.OfferRecord
		progress.QtyFilled, progress.State = obs.QtyFilled, obs.State
		if _, _, reason := mergeParent(parentTarget{OfferRecord: p.OfferRecord}, ParentRecord{OfferRecord: progress}); reason != "" {
			continue
		}
		e := out[obs.OfferUUID]
		if e.firstProgress == nil || progressBefore(progress, *e.firstProgress) {
			e.firstProgress = &progress
		}
		out[obs.OfferUUID] = e
	}
	for uuid := range departed {
		if posted[uuid] {
			e := out[uuid]
			e.posterDeparted = true
			out[uuid] = e
		}
	}
	return out
}

func rejected(reason string) ObservationOutcome {
	return ObservationOutcome{Disposition: ObservationRejected, Reason: reason}
}

// storeObservation decides, stores and merges one Observation inside the
// batch transaction.
func (s *Offers) storeObservation(ctx context.Context, conn *sql.Conn, writer ParentWriter, obs ObservationRecord,
	envelope, mismatched map[string]ParentRecord, nowMs int64) (ObservationOutcome, error) {
	// A used event_id is either this exact evidence again or a conflict.
	if stored, found, err := s.loadStoredObservation(ctx, conn, obs.EventID); err != nil {
		return ObservationOutcome{}, err
	} else if found {
		if !stored.sameEvidence(obs, writer.DeviceID) {
			return rejected(fmt.Sprintf("event_id %q is already recorded with different content", obs.EventID)), nil
		}
		if stored.unresolvedReason.Valid {
			return ObservationOutcome{Disposition: ObservationUnresolved, Reason: stored.unresolvedReason.String}, nil
		}
		return ObservationOutcome{Disposition: ObservationTrusted}, nil
	}

	var holder string
	err := conn.QueryRowContext(ctx, `SELECT event_id FROM ge_offer_observations
		WHERE user_id = ? AND device_id = ? AND offer_uuid = ? AND offer_seq = ?`,
		s.owner, writer.DeviceID, obs.OfferUUID, obs.OfferSeq).Scan(&holder)
	if err == nil {
		return rejected(fmt.Sprintf("offer_seq %d of offer %q is already used by event_id %q on this device",
			obs.OfferSeq, obs.OfferUUID, holder)), nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return ObservationOutcome{}, fmt.Errorf("offers: check observation sequence event_id=%s: %w", obs.EventID, err)
	}

	current, found, err := s.loadParentTarget(ctx, conn, obs.OfferUUID)
	if err != nil {
		return ObservationOutcome{}, err
	}
	if !found {
		// Every Parent in the envelope was established above, so an Offer
		// that still does not exist was named by neither.
		return rejected(fmt.Sprintf("offer_uuid %q names no Parent in this batch and no Offer in this Account", obs.OfferUUID)), nil
	}
	bounds := current.OfferRecord
	if p, ok := envelope[obs.OfferUUID]; ok {
		bounds = p.OfferRecord
	}
	if obs.QtyFilled > bounds.QtyTotal {
		return rejected(fmt.Sprintf("qty_filled %d exceeds the Parent's qty_total %d", obs.QtyFilled, bounds.QtyTotal)), nil
	}
	if isBuyState(obs.State) != bounds.IsBuy {
		return rejected(fmt.Sprintf("state %s does not match the Parent's side", obs.State)), nil
	}

	var reason string
	var submitted *string
	var plan evidencePlan
	departure := obs.Kind == "departed"
	evidence := ParentRecord{OfferRecord: current.OfferRecord, Origin: current.Origin}
	evidence.QtyFilled, evidence.Spent, evidence.State = obs.QtyFilled, obs.Spent, obs.State
	evidence.Slot, evidence.PostedAtMs, evidence.CompletedAtMs = nil, nil, nil
	if p, tainted := mismatched[obs.OfferUUID]; tainted {
		reason = UnresolvedIdentityMismatch
		submitted, err = submittedParentJSON(p)
		if err != nil {
			return ObservationOutcome{}, err
		}
	} else {
		switch {
		case current.Pairing == PairingAmbiguous:
			reason = UnresolvedAmbiguousDuplicate
		case !departure:
			if plan, reason, err = s.planEvidence(ctx, conn, current, evidence); err != nil {
				return ObservationOutcome{}, err
			}
		}
		if p, ok := envelope[obs.OfferUUID]; ok && reason != "" {
			if submitted, err = submittedParentJSON(p); err != nil {
				return ObservationOutcome{}, err
			}
		}
	}

	var unresolved *string
	if reason != "" {
		unresolved = &reason
	}
	var qtyFilled *int64
	if !obs.QtyFilledAbsent {
		qtyFilled = &obs.QtyFilled
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO ge_offer_observations
		(user_id, event_id, device_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, spent,
		 state, kind, unresolved_reason, submitted_parent, received_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		s.owner, obs.EventID, writer.DeviceID, obs.OfferUUID, obs.OfferSeq, obs.ObservedAtMs,
		qtyFilled, obs.Spent, obs.State, obs.Kind, unresolved, submitted, nowMs); err != nil {
		return ObservationOutcome{}, fmt.Errorf("offers: insert observation event_id=%s: %w", obs.EventID, err)
	}
	if err := reachObservationStage("observation"); err != nil {
		return ObservationOutcome{}, err
	}
	if reason != "" {
		return ObservationOutcome{Disposition: ObservationUnresolved, Reason: reason}, nil
	}
	if departure {
		if err := s.recordDeparture(ctx, conn, current); err != nil {
			return ObservationOutcome{}, err
		}
		if err := reachObservationStage("progress"); err != nil {
			return ObservationOutcome{}, err
		}
	} else if changed, err := s.writeEvidence(ctx, conn, writer.DeviceID, plan); err != nil {
		return ObservationOutcome{}, err
	} else if changed {
		if err := reachObservationStage("progress"); err != nil {
			return ObservationOutcome{}, err
		}
	}
	return ObservationOutcome{Disposition: ObservationTrusted}, nil
}

// storedObservation is the part of an existing row a retry is compared
// against, plus its stored verdict.
type storedObservation struct {
	ObservationRecord
	deviceID         sql.NullString
	qtyFilled        sql.NullInt64
	unresolvedReason sql.NullString
}

func (s *Offers) loadStoredObservation(ctx context.Context, conn *sql.Conn, eventID string) (storedObservation, bool, error) {
	var st storedObservation
	err := conn.QueryRowContext(ctx, `SELECT event_id, device_id, offer_uuid, offer_seq, observed_at_ms,
			qty_filled, spent, state, kind, unresolved_reason
		FROM ge_offer_observations WHERE user_id = ? AND event_id = ?`, s.owner, eventID,
	).Scan(&st.EventID, &st.deviceID, &st.OfferUUID, &st.OfferSeq, &st.ObservedAtMs,
		&st.qtyFilled, &st.Spent, &st.State, &st.Kind, &st.unresolvedReason)
	if errors.Is(err, sql.ErrNoRows) {
		return storedObservation{}, false, nil
	}
	if err != nil {
		return storedObservation{}, false, fmt.Errorf("offers: load observation event_id=%s: %w", eventID, err)
	}
	return st, true, nil
}

// sameEvidence reports whether obs, submitted by deviceID, is exactly the
// stored observation: every client-supplied field and the device. Server
// facts (receipt time, verdict) are not part of the comparison.
func (st storedObservation) sameEvidence(obs ObservationRecord, deviceID string) bool {
	return st.deviceID.Valid && st.deviceID.String == deviceID &&
		st.OfferUUID == obs.OfferUUID && st.OfferSeq == obs.OfferSeq &&
		st.ObservedAtMs == obs.ObservedAtMs &&
		st.qtyFilled.Valid == !obs.QtyFilledAbsent && (!st.qtyFilled.Valid || st.qtyFilled.Int64 == obs.QtyFilled) &&
		equalInt64Ptr(st.Spent, obs.Spent) && st.State == obs.State && st.Kind == obs.Kind
}

// maxSubmittedParentBytes is ge_offer_observations.submitted_parent's CHECK
// bound.
const maxSubmittedParentBytes = 4096

// submittedParentJSON is the Parent an unresolved row retains for audit.
func submittedParentJSON(p ParentRecord) (*string, error) {
	b, err := json.Marshal(p)
	if err != nil {
		return nil, fmt.Errorf("offers: encode submitted parent uuid=%s: %w", p.UUID, err)
	}
	if len(b) > maxSubmittedParentBytes {
		// The schema bounds the retained copy; an oversized Parent is still
		// retained unresolved, just without its audit copy.
		return nil, nil
	}
	out := string(b)
	return &out, nil
}

func isBuyState(state string) bool {
	return state == "BUYING" || state == "BOUGHT" || state == "CANCELLED_BUY"
}
