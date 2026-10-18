package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// offer_merge.go is issue #120's monotonic merge of normalized Parent
// uploads (plans/userlogin/contracts/api.md step 06). An Offer's current
// state is a pure function of the SET of Parents any of the Account's Linked
// devices have uploaded, whatever the order or device they arrive from:
//
//   - item, side, typed price and total quantity are fixed by the first
//     Parent that establishes the Offer; slot is set once from null. Origin
//     is also kept from first establishment but is not compared: a later
//     Parent carrying a different origin (an Offer imported or adopted, then
//     re-uploaded as posted) still merges, and the stored origin wins.
//   - cumulative fill and spend take their furthest value.
//   - state moves open -> terminal at most once, and terminal is final.
//   - posted_at_ms and completed_at_ms keep their earliest non-null value.
//
// A Parent that is simply behind current state is accepted and changes
// nothing -- in particular it never moves the Offer's device_id, which is the
// latest Linked device whose evidence CHANGED the row (an import, having no
// device, changes facts but never device_id). A Parent that contradicts
// fixed identity or a terminal outcome leaves the Offer untouched and is
// counted as unresolved with its reason; a Parent carries no event id, so
// unlike an Observation it has nowhere to be retained.

// ParentRecord is the normalized Parent DTO: an OfferRecord plus the
// immutable origin.
type ParentRecord struct {
	OfferRecord
	Origin string `json:"origin"`
}

// Unresolved reasons, the schema's allowlist. A Parent can only be
// identity_mismatch or inconsistent_progress; ambiguous_duplicate is an
// Observation of an Offer whose pairing is ambiguous (offer_pairing.go).
const (
	UnresolvedIdentityMismatch     = "identity_mismatch"
	UnresolvedInconsistentProgress = "inconsistent_progress"
	UnresolvedAmbiguousDuplicate   = "ambiguous_duplicate"
)

// ImportInvalidRecord is MergeImported's reason for a record that fails
// ValidateParent: never stored, so outside the schema's allowlist.
const ImportInvalidRecord = "invalid_record"

// ParentWriter names the Plugin credential a Parent merge was authorized
// under. MergeParents rechecks it inside the write transaction, so a
// revocation that lands between authentication and commit still wins. The
// zero ParentWriter is MergeImported's: an empty DeviceID means "no Linked
// device", stored as a NULL device_id on insert and leaving an existing
// Offer's device_id as it was on advance (insertParent, writeMerged).
type ParentWriter struct {
	SessionID string
	DeviceID  string
}

// ErrParentWriterRevoked is MergeParents' refusal when the Account is no
// longer active and verified, or the Plugin session or Linked device is
// revoked or expired, at the moment of the write.
var ErrParentWriterRevoked = errors.New("journal: plugin writer is no longer authorized")

// ParentMergeResult is returned only after the merge transaction commits.
// Accepted counts Parents merged or acknowledged as no-ops; Unresolved counts
// the ones that contradicted the stored Offer and were not applied.
// Reasons parallels the input: "" for a Parent that was accepted, otherwise
// its unresolved reason.
type ParentMergeResult struct {
	Accepted   int
	Unresolved int
	Reasons    []string
}

// MergeParents merges parents into this Character's Offers in one immediate
// transaction, after rechecking the Account, Plugin session and Linked device
// inside it.
func (s *Offers) MergeParents(ctx context.Context, writer ParentWriter, parents []ParentRecord, nowMs int64) (ParentMergeResult, error) {
	return s.mergeParents(ctx, &writer, parents, nowMs)
}

// MergeImported merges records into this Character's Offers as origin=imported
// with no Linked device, through the same monotonic merge and pairing as
// MergeParents, in one immediate transaction. It is the write path of the
// one-time Offer History File import: there is no Plugin session to
// recheck, and an Offer it advances keeps whatever device last wrote it.
// Like any Parent, a record only ever establishes an Offer or advances it;
// running it again over the same records, or over Offers the journal
// already holds at or beyond the file's progress, changes nothing.
//
// The legacy parser is lenient (a missing state is "", a side need not match
// it), so each record must first pass ValidateParent, as an uploaded Parent
// does; one that fails is never merged and counts as unresolved with reason
// ImportInvalidRecord.
func (s *Offers) MergeImported(ctx context.Context, records []OfferRecord, nowMs int64) (ParentMergeResult, error) {
	var parents []ParentRecord
	var at []int
	invalid := make(map[int]bool)
	for i, rec := range records {
		if ValidateParent(rec) != nil {
			invalid[i] = true
			continue
		}
		parents = append(parents, ParentRecord{OfferRecord: rec, Origin: "imported"})
		at = append(at, i)
	}
	merged, err := s.mergeParents(ctx, nil, parents, nowMs)
	if err != nil {
		return ParentMergeResult{}, err
	}
	result := ParentMergeResult{
		Accepted:   merged.Accepted,
		Unresolved: merged.Unresolved + len(invalid),
		Reasons:    make([]string, len(records)),
	}
	for i := range invalid {
		result.Reasons[i] = ImportInvalidRecord
	}
	for j, reason := range merged.Reasons {
		result.Reasons[at[j]] = reason
	}
	return result, nil
}

// mergeParents is MergeParents and MergeImported's one transaction. A nil
// writer is the import's: nothing to recheck, and the zero ParentWriter
// (no device) as every write's latest writer.
func (s *Offers) mergeParents(ctx context.Context, writer *ParentWriter, parents []ParentRecord, nowMs int64) (ParentMergeResult, error) {
	result := ParentMergeResult{Reasons: make([]string, len(parents))}
	err := withImmediateTx(ctx, s.db, func(ctx context.Context, conn *sql.Conn) error {
		var w ParentWriter
		if writer != nil {
			if err := s.recheckWriter(ctx, conn, *writer, nowMs); err != nil {
				return err
			}
			w = *writer
		}
		evidence, err := s.batchEstablishingEvidence(ctx, conn, w, parents, nil, nowMs)
		if err != nil {
			return err
		}
		var established []string
		for idx, in := range parents {
			e := evidence[in.UUID]
			reason, isNew, err := s.mergeParentConn(ctx, conn, w, in, &e, nowMs)
			if err != nil {
				return err
			}
			if isNew {
				established = append(established, in.UUID)
			}
			if reason != "" {
				result.Unresolved++
				result.Reasons[idx] = reason
				continue
			}
			result.Accepted++
		}
		if writer == nil {
			return nil // an import is history, neither a Decision's Offer nor a use.
		}
		if err := s.linkAcceptedDecisions(ctx, conn, parents, result.Reasons); err != nil {
			return err
		}
		return s.allocateEstablishedBuys(ctx, conn, established, nowMs)
	})
	if err != nil {
		return ParentMergeResult{}, err
	}
	return result, nil
}

// recheckWriter refuses the write with ErrParentWriterRevoked unless, at
// this moment and inside conn's transaction, the Account is active and
// verified and the Plugin session and Linked device are live.
func (s *Offers) recheckWriter(ctx context.Context, conn *sql.Conn, writer ParentWriter, nowMs int64) error {
	var ok int
	err := conn.QueryRowContext(ctx, `SELECT 1
		FROM plugin_sessions ps
		JOIN plugin_devices d ON d.user_id = ps.user_id AND d.device_id = ps.device_id
		JOIN users u ON u.user_id = ps.user_id
		WHERE ps.user_id = ? AND ps.session_id = ? AND ps.device_id = ?
		  AND ps.revoked_at_ms IS NULL AND ps.expires_at_ms > ?
		  AND d.revoked_at_ms IS NULL
		  AND u.status = 'active' AND u.email_verified_at_ms IS NOT NULL`,
		s.owner, writer.SessionID, writer.DeviceID, nowMs).Scan(&ok)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrParentWriterRevoked
	}
	if err != nil {
		return fmt.Errorf("offers: recheck plugin writer: %w", err)
	}
	return nil
}

// mergeParentConn merges one Parent inside conn's transaction: it
// establishes the Offer (and decides its pairing), advances it (and, for a
// paired duplicate, its counted Offer), or (returning a non-empty reason)
// leaves it untouched because the Parent contradicts it. batch is what the
// request carrying in leaves of in's Offer once stored (see pairEstablished);
// nil establishes it without pairing. established reports that this call
// first stored the Offer.
func (s *Offers) mergeParentConn(ctx context.Context, conn *sql.Conn, writer ParentWriter, in ParentRecord, batch *establishingEvidence, nowMs int64) (reason string, established bool, err error) {
	existing, found, err := s.loadParentTarget(ctx, conn, in.UUID)
	if err != nil {
		return "", false, err
	}
	if !found {
		if err := s.insertParent(ctx, conn, writer.DeviceID, in, nowMs); err != nil {
			return "", false, err
		}
		if batch == nil {
			return "", true, nil
		}
		return "", true, s.pairEstablished(ctx, conn, writer.DeviceID, in, *batch)
	}
	plan, reason, err := s.planEvidence(ctx, conn, existing, in)
	if err != nil || reason != "" {
		return reason, false, err
	}
	_, err = s.writeEvidence(ctx, conn, writer.DeviceID, plan)
	return "", false, err
}

// writeMerged stores an Offer's advanced facts and makes deviceID its latest
// writer; an empty deviceID (an import) leaves device_id as it was. Callers
// only reach it when mergeParent reported a change.
func (s *Offers) writeMerged(ctx context.Context, conn *sql.Conn, deviceID string, merged OfferRecord) error {
	if _, err := conn.ExecContext(ctx, `UPDATE ge_offers
		SET qty_filled = ?, spent = ?, slot = ?, state = ?,
		    completed_at_ms = ?, posted_at_ms = ?, device_id = COALESCE(NULLIF(?, ''), device_id)
		WHERE user_id = ? AND character_id = ? AND uuid = ?`,
		merged.QtyFilled, merged.Spent, merged.Slot, merged.State,
		merged.CompletedAtMs, merged.PostedAtMs, deviceID,
		s.owner, s.character, merged.UUID); err != nil {
		return fmt.Errorf("offers: merge parent uuid=%s: %w", merged.UUID, err)
	}
	return nil
}

// parentTarget is the stored half of a merge: the Offer's current facts, its
// immutable origin, and its pairing (DuplicateOf is set exactly when Pairing
// is "paired").
type parentTarget struct {
	OfferRecord
	Origin      string
	Pairing     string
	DuplicateOf *string
	// FirstProgress is an adopted Offer's establishing progress (nil for any
	// other origin); only State and QtyFilled are set.
	FirstProgress *OfferRecord
}

func (s *Offers) loadParentTarget(ctx context.Context, conn *sql.Conn, uuid string) (parentTarget, bool, error) {
	var t parentTarget
	var isBuy int
	var firstState *string
	var firstQty *int64
	err := conn.QueryRowContext(ctx, `SELECT uuid, item_id, item_name, is_buy, price, qty_filled,
			qty_total, slot, state, completed_at_ms, posted_at_ms, spent, origin, pairing, duplicate_of,
			first_state, first_qty_filled
		FROM ge_offers WHERE user_id = ? AND character_id = ? AND uuid = ?`, s.owner, s.character, uuid,
	).Scan(&t.UUID, &t.ItemID, &t.ItemName, &isBuy, &t.Price, &t.QtyFilled, &t.QtyTotal,
		&t.Slot, &t.State, &t.CompletedAtMs, &t.PostedAtMs, &t.Spent, &t.Origin, &t.Pairing, &t.DuplicateOf,
		&firstState, &firstQty)
	if errors.Is(err, sql.ErrNoRows) {
		return parentTarget{}, false, nil
	}
	if err != nil {
		return parentTarget{}, false, fmt.Errorf("offers: load parent target uuid=%s: %w", uuid, err)
	}
	t.IsBuy = isBuy == 1
	if firstState != nil && firstQty != nil {
		t.FirstProgress = &OfferRecord{State: *firstState, QtyFilled: *firstQty}
	}
	return t, true, nil
}

func (s *Offers) insertParent(ctx context.Context, conn *sql.Conn, deviceID string, in ParentRecord, nowMs int64) error {
	// An adopted Offer records its establishing Parent's progress, which no
	// later merge rewrites (see firstObservedProgress).
	var firstState *string
	var firstQty *int64
	if in.Origin == "adopted" {
		firstState, firstQty = &in.State, &in.QtyFilled
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO ge_offers
		(user_id, character_id, uuid, device_id, item_id, item_name, is_buy, price, qty_filled, qty_total,
		 slot, state, completed_at_ms, posted_at_ms, imported_at_ms, spent, origin, departed, pairing,
		 first_state, first_qty_filled)
		VALUES (?, ?, ?, NULLIF(?, ''), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 'none', ?, ?)`,
		s.owner, s.character, in.UUID, deviceID, in.ItemID, in.ItemName, boolToInt(in.IsBuy), in.Price,
		in.QtyFilled, in.QtyTotal, in.Slot, in.State, in.CompletedAtMs, in.PostedAtMs, nowMs,
		in.Spent, in.Origin, firstState, firstQty); err != nil {
		return fmt.Errorf("offers: insert parent uuid=%s: %w", in.UUID, err)
	}
	return nil
}

func isOpenState(state string) bool {
	return state == "BUYING" || state == "SELLING" || state == ""
}

// mergeParent is the pure merge rule. It returns the merged facts and whether
// they differ from the stored ones; a non-empty reason means the Parent
// contradicts the stored Offer and nothing may be applied.
func mergeParent(cur parentTarget, in ParentRecord) (merged OfferRecord, changed bool, reason string) {
	if in.ItemID != cur.ItemID || in.IsBuy != cur.IsBuy || in.Price != cur.Price ||
		in.QtyTotal != cur.QtyTotal ||
		(cur.Slot != nil && in.Slot != nil && *cur.Slot != *in.Slot) {
		return OfferRecord{}, false, UnresolvedIdentityMismatch
	}

	curTerminal, inTerminal := !isOpenState(cur.State), !isOpenState(in.State)
	switch {
	case curTerminal && inTerminal:
		// A terminal outcome is final: the same outcome is a duplicate, any
		// other outcome or final fill is a contradiction.
		if in.State != cur.State || in.QtyFilled != cur.QtyFilled {
			return OfferRecord{}, false, UnresolvedInconsistentProgress
		}
	case curTerminal:
		// An open Parent can only be behind a terminal Offer, never ahead.
		if in.QtyFilled > cur.QtyFilled {
			return OfferRecord{}, false, UnresolvedInconsistentProgress
		}
	case inTerminal:
		// The outcome closes the Offer; it cannot have filled less than
		// evidence already seen.
		if in.QtyFilled < cur.QtyFilled {
			return OfferRecord{}, false, UnresolvedInconsistentProgress
		}
	}

	merged = cur.OfferRecord
	if in.QtyFilled > merged.QtyFilled {
		merged.QtyFilled = in.QtyFilled
	}
	if in.Spent != nil && (merged.Spent == nil || *in.Spent > *merged.Spent) {
		merged.Spent = in.Spent
	}
	if merged.Slot == nil {
		merged.Slot = in.Slot
	}
	if !curTerminal && inTerminal {
		merged.State = in.State
	}
	// The earliest stamp of each event wins, whichever device's Parent
	// arrived first: an adopting login stamps a terminal Offer with its own
	// later observation time, never earlier than the true event.
	merged.PostedAtMs = earliestInt64Ptr(merged.PostedAtMs, in.PostedAtMs)
	merged.CompletedAtMs = earliestInt64Ptr(merged.CompletedAtMs, in.CompletedAtMs)
	changed = merged.QtyFilled != cur.QtyFilled || merged.State != cur.State ||
		!equalInt64Ptr(merged.Spent, cur.Spent) || !equalInt64Ptr(merged.Slot, cur.Slot) ||
		!equalInt64Ptr(merged.PostedAtMs, cur.PostedAtMs) ||
		!equalInt64Ptr(merged.CompletedAtMs, cur.CompletedAtMs)
	return merged, changed, ""
}

// earliestInt64Ptr is the earlier of two optional stamps, either when the
// other is absent.
func earliestInt64Ptr(a, b *int64) *int64 {
	if a == nil || (b != nil && *b < *a) {
		return b
	}
	return a
}

func equalInt64Ptr(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
