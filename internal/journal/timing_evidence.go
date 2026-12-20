package journal

import (
	"fmt"
)

// timing_evidence.go is the read for timing and calibration: the
// trusted observations whose intervals can be believed, with every excluded
// sample counted. The ledger itself is untouched -- raw timestamps and
// cumulative values stay as stored for audit; only this read filters.
//
// Rows are read in (offer_uuid, device_id, offer_seq) order (imported
// null-device evidence sorts first and keeps its own sequence order). An
// interval is two consecutive trusted observations of one Offer in that
// order. It is usable only when both come from the same Linked device (or both
// are imported) and the later one is not earlier than the first: clocks of
// different devices are not comparable, and a device whose clock regressed
// says nothing reliable about elapsed time. Server receipt time is never
// substituted for observation time.
//
// Each Offer's series is cut into maximal segments at every unusable
// interval; the longest segment (the first, on a tie) is the Offer's timing
// series, the rest are excluded. A cut is counted by its cause.

// TimingExclusions counts what TimingObservations left out. Unresolved and
// Duplicate count observations; CrossDevice and ClockRegression count
// intervals. A departed observation is a slot fact, not a sample, and is
// counted nowhere. Observations dropped only because their segment lost to a
// longer one are counted in Unselected. Unanchored counts Offers, and is set
// by calibration rather than this read: a device-backed series with no posted
// row of its own, whose horizon boundary has no same-clock anchor.
type TimingExclusions struct {
	Unresolved      int `json:"unresolved"`
	Duplicate       int `json:"duplicate"`
	CrossDevice     int `json:"cross_device"`
	ClockRegression int `json:"clock_regression"`
	Unselected      int `json:"unselected"`
	Unanchored      int `json:"unanchored"`
}

// TimingEvidence is one Portfolio's usable timing observations by Offer UUID,
// each in observation order, with the exclusion counts.
type TimingEvidence struct {
	ByOffer    map[string][]Observation
	Exclusions TimingExclusions
}

// TimingObservations limits both the timing series and exclusion counts
// to the selected Offer UUIDs. A nil selection reads the whole Portfolio.
func (s *Offers) TimingObservations(selected map[string]bool) (TimingEvidence, error) {
	rows, err := s.db.Query(`SELECT o.event_id, o.device_id, o.offer_uuid, o.offer_seq, o.observed_at_ms,
			COALESCE(o.qty_filled, 0), o.spent, o.state, o.kind, o.received_at_ms,
			o.unresolved_reason IS NOT NULL, p.pairing <> 'none'
		FROM ge_offer_observations o
		JOIN ge_offers p ON p.user_id = o.user_id AND p.character_id = o.character_id AND p.uuid = o.offer_uuid
		WHERE o.user_id = ? AND o.character_id = ? AND o.kind <> 'departed'
		ORDER BY o.offer_uuid, o.device_id, o.offer_seq`, s.owner, s.character)
	if err != nil {
		return TimingEvidence{}, fmt.Errorf("offers: timing observations: %w", err)
	}
	defer rows.Close()

	out := TimingEvidence{ByOffer: map[string][]Observation{}}
	trusted := map[string][]Observation{}
	var order []string
	for rows.Next() {
		var o Observation
		var unresolved, duplicate bool
		if err := rows.Scan(&o.EventID, &o.DeviceID, &o.OfferUUID, &o.OfferSeq, &o.ObservedAtMs,
			&o.QtyFilled, &o.Spent, &o.State, &o.Kind, &o.ReceivedAtMs, &unresolved, &duplicate); err != nil {
			return TimingEvidence{}, fmt.Errorf("offers: scan timing observation: %w", err)
		}
		if selected != nil && !selected[o.OfferUUID] {
			continue
		}
		switch {
		case duplicate:
			out.Exclusions.Duplicate++
		case unresolved:
			out.Exclusions.Unresolved++
		default:
			if _, seen := trusted[o.OfferUUID]; !seen {
				order = append(order, o.OfferUUID)
			}
			trusted[o.OfferUUID] = append(trusted[o.OfferUUID], o)
		}
	}
	if err := rows.Err(); err != nil {
		return TimingEvidence{}, fmt.Errorf("offers: read timing observations: %w", err)
	}
	for _, uuid := range order {
		series := trusted[uuid]
		best, from := 0, 0
		start := 0
		for i := 1; i <= len(series); i++ {
			if i < len(series) {
				prev, cur := series[i-1], series[i]
				switch {
				case !sameDevice(prev.DeviceID, cur.DeviceID):
					out.Exclusions.CrossDevice++
				case cur.ObservedAtMs < prev.ObservedAtMs:
					out.Exclusions.ClockRegression++
				default:
					continue
				}
			}
			if i-start > best {
				best, from = i-start, start
			}
			start = i
		}
		out.Exclusions.Unselected += len(series) - best
		out.ByOffer[uuid] = series[from : from+best]
	}
	return out, nil
}

func sameDevice(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
