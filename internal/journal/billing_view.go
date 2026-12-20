package journal

import (
	"context"
	"database/sql"
	"fmt"
)

// BillingView is an Account's billing read model: its Characters, slots and
// grace beside its plan, next-period choice, pending changes and restoration.
// Every field comes from one database snapshot, so a reconciliation commits
// wholly before or wholly after it; expired grace is never paired with the
// paid capacity a restoration brought back.
type BillingView struct {
	Characters     CharacterList
	Account        BillingAccount
	FutureRevision int64
	Future         BillingFuture
	Increases      []BillingIncrease
	Restored       *RestoredPlan
}

// View reads the Account's BillingView as of nowMs in one read transaction.
// afterCharacters, when non-nil, runs inside that snapshot once the
// Characters are read, so a test can commit a concurrent change there.
func (b *BillingRepository) View(ctx context.Context, nowMs int64, afterCharacters func()) (BillingView, error) {
	var v BillingView
	tx, err := b.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return v, fmt.Errorf("journal: billing view: %w", err)
	}
	defer tx.Rollback()
	if v.Characters, err = listCharacters(ctx, tx, b.userID, nowMs); err != nil {
		return v, err
	}
	if afterCharacters != nil {
		afterCharacters()
	}
	if v.Account, err = b.snapshot(ctx, tx); err != nil {
		return v, err
	}
	if v.FutureRevision, err = b.futureRevision(ctx, tx); err != nil {
		return v, err
	}
	if v.Future, err = b.future(ctx, tx); err != nil {
		return v, err
	}
	if v.Increases, err = b.increases(ctx, tx); err != nil {
		return v, err
	}
	if v.Restored, err = b.restored(ctx, tx); err != nil {
		return v, err
	}
	return v, tx.Commit()
}
