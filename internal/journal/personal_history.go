package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"sync"
)

// PersonalHistory is what advice reads from a Character's counted Offer
// history: Held is HoldingQuantities, and BoughtSince sums, by item, the
// filled units of buy Offers whose completion time, else posting time, is at
// or after the moment asked for.
type PersonalHistory struct {
	Held        map[int64]int64
	BoughtSince map[int64]int64
}

// PersonalHistory reads the Character's PersonalHistory as of sinceMs.
//
// Every Recommendation and Quote reads it, and deriving it walks the
// Character's whole Offer and Observation history, so the result is kept per
// Character and reused while its offer_revision stands. The revision moves in
// the same transaction as any change to that history, whichever process makes
// it, so a reused result is always the one a fresh read would give. A reused
// result also needs sinceMs no earlier than the one it was derived for: it
// keeps only the buys from that moment on.
func (s *Offers) PersonalHistory(ctx context.Context, sinceMs int64) (PersonalHistory, error) {
	key := historyKey{owner: s.owner, character: s.character}
	if s.history != nil {
		var revision int64
		err := s.db.QueryRowContext(ctx, `SELECT offer_revision FROM characters WHERE user_id = ? AND character_id = ?`,
			s.owner, s.character).Scan(&revision)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return PersonalHistory{}, fmt.Errorf("offers: offer revision: %w", err)
		}
		if e := s.history.get(key); err == nil && e != nil && e.revision == revision && sinceMs >= e.sinceMs {
			return e.read(sinceMs), nil
		}
	}
	e, err := s.readHistory(ctx, sinceMs)
	if err != nil {
		return PersonalHistory{}, err
	}
	if s.history != nil {
		s.history.put(key, e)
	}
	return e.read(sinceMs), nil
}

// readHistory derives the history and the revision it stands at from one
// read transaction, so the two always describe the same state.
func (s *Offers) readHistory(ctx context.Context, sinceMs int64) (*historyEntry, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("offers: personal history: %w", err)
	}
	defer tx.Rollback()
	e := &historyEntry{sinceMs: sinceMs}
	if err := tx.QueryRowContext(ctx, `SELECT offer_revision FROM characters WHERE user_id = ? AND character_id = ?`,
		s.owner, s.character).Scan(&e.revision); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("offers: offer revision: %w", err)
	}
	lots, offers, err := s.heldLotsOn(ctx, tx)
	if err != nil {
		return nil, err
	}
	e.held = heldQuantities(lots)
	for _, o := range offers {
		if o.IsBuy && o.QtyFilled > 0 && o.effectiveAtMs() >= sinceMs {
			e.buys = append(e.buys, timedBuy{itemID: o.ItemID, qty: o.QtyFilled, atMs: o.effectiveAtMs()})
		}
	}
	return e, nil
}

// effectiveAtMs is when the Offer last moved: its completion, else its
// posting, else never.
func (o Offer) effectiveAtMs() int64 {
	if o.CompletedAtMs != nil {
		return *o.CompletedAtMs
	}
	if o.PostedAtMs != nil {
		return *o.PostedAtMs
	}
	return 0
}

type historyKey struct{ owner, character string }

// historyEntry is one Character's derived history at revision. buys holds
// every counted buy with filled units effective at or after sinceMs. An entry
// is never changed once cached; read copies out of it.
type historyEntry struct {
	revision int64
	sinceMs  int64
	held     map[int64]int64
	buys     []timedBuy
}

type timedBuy struct{ itemID, qty, atMs int64 }

func (e *historyEntry) read(sinceMs int64) PersonalHistory {
	bought := map[int64]int64{}
	for _, b := range e.buys {
		if b.atMs >= sinceMs {
			bought[b.itemID] = min(MaxSafeInteger, bought[b.itemID]+b.qty)
		}
	}
	return PersonalHistory{Held: maps.Clone(e.held), BoughtSince: bought}
}

// maxHistoryEntries bounds the cache. An entry holds derived totals, never
// Offer rows, so even a full cache is small.
const maxHistoryEntries = 4096

// historyCache is each Character's most recent PersonalHistory derivation.
type historyCache struct {
	mu      sync.Mutex
	entries map[historyKey]*historyEntry
}

func newHistoryCache() *historyCache {
	return &historyCache{entries: map[historyKey]*historyEntry{}}
}

func (c *historyCache) get(k historyKey) *historyEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.entries[k]
}

// put keeps e unless a concurrent read already cached a later revision.
func (c *historyCache) put(k historyKey, e *historyEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if prior, ok := c.entries[k]; ok && prior.revision > e.revision {
		return
	}
	if _, ok := c.entries[k]; !ok && len(c.entries) >= maxHistoryEntries {
		for evict := range c.entries {
			delete(c.entries, evict)
			break
		}
	}
	c.entries[k] = e
}
