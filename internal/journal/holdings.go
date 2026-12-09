package journal

import (
	"context"
	"fmt"

	"slices"
)

// HoldingQuantities derives unsold tracked purchases from shared Offer evidence.
// Cumulative progress is counted once per physical Offer, including paired
// duplicates and adopted Offers. Sales consume only purchases already observed;
// unrelated earlier sales cannot cancel later buys. Missing local history and
// Slot departure say nothing about ownership of purchased units.
//
// "Earlier" is each device's own observed time, the same ordering Flip
// matching uses (tradelog/matching): server receipt time never stands in for
// a client time. A sale stamped before the purchase it sold, by a device
// whose clock runs behind by more than the gap between them, is therefore an
// unrelated earlier sale, and those units stay held until a later sale.
func (s *Offers) HoldingQuantities() (map[int64]int64, error) {
	lots, _, err := s.heldLots()
	if err != nil {
		return nil, err
	}
	return heldQuantities(lots), nil
}

func heldQuantities(lots map[int64][]heldLot) map[int64]int64 {
	held := map[int64]int64{}
	for id, queue := range lots {
		for _, l := range queue {
			held[id] = min(MaxSafeInteger, held[id]+l.qty)
		}
	}
	return held
}

// heldLot is the unsold remainder of one counted buy Offer's fill, in the
// order HoldingQuantities lets sales consume it.
type heldLot struct {
	uuid string
	qty  int64
}

// heldLots is HoldingQuantities by lot: each item's unsold purchases, oldest
// first, after every sale consumed the earliest lots still held. offers holds
// every counted Offer by UUID.
func (s *Offers) heldLots() (map[int64][]heldLot, map[string]Offer, error) {
	return s.heldLotsOn(context.Background(), s.db)
}

func (s *Offers) heldLotsOn(ctx context.Context, q rowQuerier) (map[int64][]heldLot, map[string]Offer, error) {
	all, err := s.allOffersOn(ctx, q)
	if err != nil {
		return nil, nil, err
	}
	type fill struct {
		uuid    string
		at, qty int64
	}
	var fills []fill
	// Paired observations also advance the counted parent. Read their evidence
	// under that parent's identity; unresolved observations never contribute.
	rows, err := q.QueryContext(ctx, `SELECT COALESCE(p.duplicate_of, p.uuid), o.observed_at_ms, o.qty_filled
 FROM ge_offer_observations o
 JOIN ge_offers p ON p.user_id=o.user_id AND p.character_id=o.character_id AND p.uuid=o.offer_uuid
 WHERE o.user_id=? AND o.character_id=? AND o.unresolved_reason IS NULL AND o.kind<>'departed'
 AND p.pairing IN ('none','paired') ORDER BY o.observed_at_ms, o.offer_seq, o.event_id`, s.owner, s.character)
	if err != nil {
		return nil, nil, fmt.Errorf("offers: holding evidence: %w", err)
	}
	for rows.Next() {
		var f fill
		if err = rows.Scan(&f.uuid, &f.at, &f.qty); err != nil {
			rows.Close()
			return nil, nil, err
		}
		fills = append(fills, f)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, nil, err
	}
	offers := map[string]Offer{}
	observed := map[string]int64{}
	for _, f := range fills {
		observed[f.uuid] = max(observed[f.uuid], f.qty)
	}
	for _, o := range all {
		offers[o.UUID] = o
		// Imported/legacy rows may have no observations, or a final cumulative
		// total beyond the samples. Fill the gap from their recorded outcome.
		if o.QtyFilled > observed[o.UUID] || (o.QtyFilled > 0 && o.CompletedAtMs != nil) {
			at := o.ImportedAtMs
			if o.CompletedAtMs != nil {
				at = *o.CompletedAtMs
			} else if o.PostedAtMs != nil {
				at = *o.PostedAtMs
			}
			fills = append(fills, fill{o.UUID, at, o.QtyFilled})
		}
	}
	slices.SortStableFunc(fills, func(a, b fill) int {
		if a.at < b.at {
			return -1
		}
		if a.at > b.at {
			return 1
		}
		// At equal times, an evidenced buy is available to an evidenced sale.
		if offers[a.uuid].IsBuy != offers[b.uuid].IsBuy {
			if offers[a.uuid].IsBuy {
				return -1
			}
			return 1
		}
		return 0
	})
	progress := map[string]int64{}
	lots := map[int64][]heldLot{}
	for _, f := range fills {
		o, ok := offers[f.uuid]
		if !ok || f.qty <= progress[f.uuid] {
			continue
		}
		delta := f.qty - progress[f.uuid]
		progress[f.uuid] = f.qty
		if o.IsBuy {
			lots[o.ItemID] = append(lots[o.ItemID], heldLot{f.uuid, delta})
			continue
		}
		lots[o.ItemID] = consumeLots(lots[o.ItemID], delta)
	}
	return lots, offers, nil
}

// consumeLots sells qty units from the front of queue; a sale beyond what is
// held consumes nothing more.
func consumeLots(queue []heldLot, qty int64) []heldLot {
	for len(queue) > 0 && qty > 0 {
		take := min(qty, queue[0].qty)
		qty -= take
		if take == queue[0].qty {
			queue = queue[1:]
			continue
		}
		queue = append([]heldLot{{queue[0].uuid, queue[0].qty - take}}, queue[1:]...)
	}
	return queue
}
