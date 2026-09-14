// Package offers translates the Flip Copilot RuneLite plugin's offer-history
// files into journal records and imports them through Account-scoped journal
// repositories.
package offers

import (
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

// DefaultJournalPath is retained for consumers while persistence moves into
// journal.
const DefaultJournalPath = journal.DefaultJournalPath

// BuyLimitWindowHours is OSRS's fixed GE buy-limit reset window.
const BuyLimitWindowHours = evaluate.BuyLimitWindowHours

// ValidOverrides is retained for consumers while persistence moves into
// journal.
var ValidOverrides = journal.ValidOverrides

// The journal owns the row and record vocabulary. Aliases keep existing
// consumers source-compatible until they migrate to journal directly.
type (
	OfferRecord            = journal.OfferRecord
	OfferRow               = journal.Offer
	ObservationRecord      = journal.ObservationRecord
	ObservationRow         = journal.Observation
	RejectedEvent          = journal.RejectedEvent
	ObservationBatchResult = journal.ObservationBatchResult
	ImportResult           = journal.ImportResult
)

// OfferStore is the compatibility shim for the journal's Offers repository.
type OfferStore struct {
	repository *journal.Offers
}

// NewOfferStore returns a delegating compatibility shim.
func NewOfferStore(u *journal.UserJournal) *OfferStore {
	return &OfferStore{repository: u.Offers()}
}

func (s *OfferStore) UpsertOffers(records []OfferRecord, importedAtMs int64) (int, error) {
	return s.repository.UpsertOffers(records, importedAtMs)
}

func (s *OfferStore) UpsertObservationBatch(parents []OfferRecord, observations []ObservationRecord, importedAtMs int64) (ObservationBatchResult, error) {
	return s.repository.UpsertObservationBatch(parents, observations, importedAtMs)
}

func (s *OfferStore) ObservationsForOffer(offerUUID string) ([]ObservationRow, error) {
	return s.repository.ObservationsForOffer(offerUUID)
}

func (s *OfferStore) AllObservationsByOffer() (map[string][]ObservationRow, error) {
	return s.repository.AllObservationsByOffer()
}

func (s *OfferStore) AllOffers() ([]OfferRow, error) {
	return s.repository.AllOffers()
}

func (s *OfferStore) OpenOffers() ([]OfferRow, error) {
	return s.repository.OpenOffers()
}

func (s *OfferStore) AlreadyNotified(uuids []string) (map[string]bool, error) {
	return s.repository.AlreadyNotified(uuids)
}

func (s *OfferStore) MarkNotified(uuid string, notifiedAtMs int64) error {
	return s.repository.MarkNotified(uuid, notifiedAtMs)
}

func (s *OfferStore) RecentBuyQtyByItem(sinceMs int64) (map[int64]int64, error) {
	return s.repository.RecentBuyQtyByItem(sinceMs)
}

func (s *OfferStore) OfferExists(uuid string) (bool, error) {
	return s.repository.OfferExists(uuid)
}

func (s *OfferStore) LastBuyPrice(itemID int64) (*int64, error) {
	return s.repository.LastBuyPrice(itemID)
}

func (s *OfferStore) LastSellPrice(itemID int64) (*int64, error) {
	return s.repository.LastSellPrice(itemID)
}

// OverrideStore is the compatibility shim for the journal's Overrides
// repository.
type OverrideStore struct {
	repository *journal.Overrides
}

// NewOverrideStore returns a delegating compatibility shim.
func NewOverrideStore(u *journal.UserJournal) *OverrideStore {
	return &OverrideStore{repository: u.Overrides()}
}

func (s *OverrideStore) SetOverride(uuid string, override *string, updatedAtMs int64) error {
	return s.repository.SetOverride(uuid, override, updatedAtMs)
}

func (s *OverrideStore) AllOverrides() (map[string]string, error) {
	return s.repository.AllOverrides()
}

func (s *OverrideStore) NotFlipUUIDs() (map[string]bool, error) {
	return s.repository.NotFlipUUIDs()
}
