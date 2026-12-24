package journal

import (
	"context"
	"database/sql"
	"fmt"
)

// HistoryEvidence is one Character's counted Portfolio and classifications from one SQLite read transaction. Date selection happens after this read.
type HistoryEvidence struct {
	holdings  *holdingEvidence
	Offers    []Offer
	Overrides map[string]string
}

func (u *Portfolio) HistoryEvidence(ctx context.Context) (HistoryEvidence, error) {
	return u.ReadHistory(ctx, false)
}

// ReadHistory includes outstanding purchases in the same snapshot when requested.
// An arriving sale cannot remove units before the ledger recognizes the sale.
func (u *Portfolio) ReadHistory(ctx context.Context, includeHeld bool) (HistoryEvidence, error) {
	tx, err := u.j.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return HistoryEvidence{}, err
	}
	defer tx.Rollback()
	result := HistoryEvidence{Offers: []Offer{}, Overrides: map[string]string{}}
	rows, err := tx.QueryContext(ctx, `SELECT `+offerColumns+` FROM ge_offers WHERE user_id=? AND character_id=? `+pairingNoneSQL+` ORDER BY COALESCE(completed_at_ms, posted_at_ms, 0) DESC, uuid`, u.userID, u.characterID)
	if err != nil {
		return result, fmt.Errorf("history offers: %w", err)
	}
	for rows.Next() {
		o, scanErr := scanOfferRow(rows)
		if scanErr != nil {
			rows.Close()
			return result, scanErr
		}
		result.Offers = append(result.Offers, o)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return result, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT uuid, override FROM flip_overrides WHERE user_id=? AND character_id=? ORDER BY uuid`, u.userID, u.characterID)
	if err != nil {
		return result, err
	}
	for rows.Next() {
		var uuid, override string
		if scanErr := rows.Scan(&uuid, &override); scanErr != nil {
			rows.Close()
			return result, scanErr
		}
		result.Overrides[uuid] = override
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return result, err
	}
	if includeHeld {
		result.holdings, err = u.Offers().holdingEvidence(ctx, tx, result.Offers)
		if err != nil {
			return result, err
		}
	}
	if err := tx.Commit(); err != nil {
		return result, err
	}
	return result, nil
}
