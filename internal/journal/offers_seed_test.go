package journal

import "fmt"

// seedOffers is how this package's fixtures write Offers: upsertOffersTx in
// a transaction of its own, so every record passes ValidateParent exactly as
// UpsertObservationBatch's parents do.
func (s *Offers) seedOffers(records []OfferRecord, importedAtMs int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("offers: begin seed tx: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed
	if err := s.upsertOffersTx(tx, records, importedAtMs); err != nil {
		return err
	}
	return tx.Commit()
}
