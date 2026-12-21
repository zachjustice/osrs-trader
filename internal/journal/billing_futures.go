package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/zachjustice/quality-flipping-algorithm/internal/billing"
)

var ErrBillingFutureChanged = errors.New("journal: billing future changed since preview")
var ErrBillingFutureUnavailable = errors.New("journal: no active paid period")

// BillingFuture is the single next-period plan for an Account. Quantity and
// interval stay in the same row as renewal so later edits retain one another.
type BillingFuture struct {
	SubscriptionID   string
	Quantity         int64
	Interval         billing.Interval
	Renew            bool
	EffectiveAtMs    int64
	Revision         int64
	KeptCharacterIDs []string
	Reduction        bool
}

type RenewalState struct {
	Account  BillingAccount
	Future   BillingFuture
	Revision int64
}

// RenewalState reads the current plan, future and revision from one database
// snapshot so a concurrent plan change cannot be paired with its old capacity.
func (b *BillingRepository) RenewalState(ctx context.Context) (RenewalState, error) {
	return b.renewalState(ctx, nil)
}

func (b *BillingRepository) renewalState(ctx context.Context, afterAccount func()) (RenewalState, error) {
	var state RenewalState
	tx, err := b.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return state, err
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, `SELECT coalesce(subscription_id,''),coalesce(interval,''),capacity,coalesce(period_end_ms,0),future_revision FROM billing_accounts WHERE user_id=?`, b.userID).Scan(&state.Account.SubscriptionID, &state.Account.Interval, &state.Account.Capacity, &state.Account.PeriodEndMs, &state.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	if afterAccount != nil {
		afterAccount()
	}
	var renew, reduction int
	var keptJSON string
	err = tx.QueryRowContext(ctx, `SELECT subscription_id,quantity,interval,renew,effective_at_ms,kept_character_ids,reduction FROM billing_futures WHERE user_id=?`, b.userID).Scan(&state.Future.SubscriptionID, &state.Future.Quantity, &state.Future.Interval, &renew, &state.Future.EffectiveAtMs, &keptJSON, &reduction)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return state, err
	}
	state.Future.Renew = renew != 0
	state.Future.Reduction = reduction != 0
	if state.Future.SubscriptionID != "" {
		if err := json.Unmarshal([]byte(keptJSON), &state.Future.KeptCharacterIDs); err != nil {
			return state, err
		}
	}
	return state, tx.Commit()
}

func (b *BillingRepository) Future(ctx context.Context) (BillingFuture, error) {
	return b.future(ctx, b.db)
}

func (b *BillingRepository) future(ctx context.Context, q rowQuerier) (BillingFuture, error) {
	var f BillingFuture
	var renew, reduction int
	var keptJSON string
	err := q.QueryRowContext(ctx, `SELECT f.subscription_id,f.quantity,f.interval,f.renew,f.effective_at_ms,a.future_revision,f.kept_character_ids,f.reduction FROM billing_futures f JOIN billing_accounts a ON a.user_id=f.user_id WHERE f.user_id=?`, b.userID).Scan(&f.SubscriptionID, &f.Quantity, &f.Interval, &renew, &f.EffectiveAtMs, &f.Revision, &keptJSON, &reduction)
	if errors.Is(err, sql.ErrNoRows) {
		return f, nil
	}
	f.Renew = renew != 0
	f.Reduction = reduction != 0
	if err == nil {
		err = json.Unmarshal([]byte(keptJSON), &f.KeptCharacterIDs)
	}
	return f, err
}

func (b *BillingRepository) FutureRevision(ctx context.Context) (int64, error) {
	return b.futureRevision(ctx, b.db)
}

func (b *BillingRepository) futureRevision(ctx context.Context, q rowQuerier) (int64, error) {
	var revision int64
	err := q.QueryRowContext(ctx, `SELECT future_revision FROM billing_accounts WHERE user_id=?`, b.userID).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return revision, err
}

// SetRenewal checks the previewed revision and records one durable future.
// Replaying a key returns its original revision even after later changes.
func (b *BillingRepository) SetRenewal(ctx context.Context, key string, expected int64, renew bool, nowMs int64) (int64, error) {
	var result int64
	err := withImmediateTx(ctx, b.db, func(ctx context.Context, conn *sql.Conn) error {
		var priorExpected, priorResult int64
		var priorRenew int
		err := conn.QueryRowContext(ctx, `SELECT revision,renew,result_revision FROM billing_future_mutations WHERE user_id=? AND mutation_key=?`, b.userID, key).Scan(&priorExpected, &priorRenew, &priorResult)
		if err == nil {
			if priorExpected != expected || (priorRenew != 0) != renew {
				return ErrBillingMutationConflict
			}
			result = priorResult
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var used int
		err = conn.QueryRowContext(ctx, `SELECT 1 FROM billing_interval_mutations WHERE user_id=? AND mutation_key=?`, b.userID, key).Scan(&used)
		if err == nil {
			return ErrBillingMutationConflict
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var sub, interval string
		var capacity int
		var end, revision int64
		if err := conn.QueryRowContext(ctx, `SELECT coalesce(subscription_id,''),coalesce(interval,''),capacity,coalesce(period_end_ms,0),future_revision FROM billing_accounts WHERE user_id=?`, b.userID).Scan(&sub, &interval, &capacity, &end, &revision); errors.Is(err, sql.ErrNoRows) {
			return ErrBillingFutureUnavailable
		} else if err != nil {
			return err
		}
		if sub == "" || capacity == 0 || end <= nowMs {
			return ErrBillingFutureUnavailable
		}
		if revision != expected {
			return ErrBillingFutureChanged
		}
		var quantity int64 = int64((capacity + 1) / 2)
		var futureInterval = interval
		err = conn.QueryRowContext(ctx, `SELECT quantity,interval FROM billing_futures WHERE user_id=?`, b.userID).Scan(&quantity, &futureInterval)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		result = revision + 1
		if renew && quantity == int64((capacity+1)/2) && futureInterval == interval {
			if _, err := conn.ExecContext(ctx, `DELETE FROM billing_futures WHERE user_id=?`, b.userID); err != nil {
				return err
			}
		} else {
			if _, err := conn.ExecContext(ctx, `INSERT INTO billing_futures(user_id,subscription_id,quantity,interval,renew,effective_at_ms) VALUES(?,?,?,?,?,?) ON CONFLICT(user_id) DO UPDATE SET subscription_id=excluded.subscription_id,quantity=excluded.quantity,interval=excluded.interval,renew=excluded.renew,effective_at_ms=excluded.effective_at_ms`, b.userID, sub, quantity, futureInterval, renew, end); err != nil {
				return err
			}
		}
		if _, err := conn.ExecContext(ctx, `UPDATE billing_accounts SET future_revision=? WHERE user_id=?`, result, b.userID); err != nil {
			return err
		}
		_, err = conn.ExecContext(ctx, `INSERT INTO billing_future_mutations(user_id,mutation_key,revision,renew,result_revision) VALUES(?,?,?,?,?)`, b.userID, key, expected, renew, result)
		return err
	})
	return result, err
}

// SetFutureInterval edits the same next-period choice as SetRenewal. The
// conditional revision also protects an existing quantity and renewal choice.
func (b *BillingRepository) SetFutureInterval(ctx context.Context, key string, expected int64, interval billing.Interval, nowMs int64) (int64, error) {
	if _, err := billing.ParsePlan(1, string(interval)); err != nil {
		return 0, err
	}
	var result int64
	err := withImmediateTx(ctx, b.db, func(ctx context.Context, conn *sql.Conn) error {
		var priorExpected, priorResult int64
		var priorInterval string
		err := conn.QueryRowContext(ctx, `SELECT revision,interval,result_revision FROM billing_interval_mutations WHERE user_id=? AND mutation_key=?`, b.userID, key).Scan(&priorExpected, &priorInterval, &priorResult)
		if err == nil {
			if priorExpected != expected || priorInterval != string(interval) {
				return ErrBillingMutationConflict
			}
			result = priorResult
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var used int
		err = conn.QueryRowContext(ctx, `SELECT 1 FROM billing_future_mutations WHERE user_id=? AND mutation_key=?`, b.userID, key).Scan(&used)
		if err == nil {
			return ErrBillingMutationConflict
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var sub, currentInterval string
		var capacity int
		var end, revision int64
		if err := conn.QueryRowContext(ctx, `SELECT coalesce(subscription_id,''),coalesce(interval,''),capacity,coalesce(period_end_ms,0),future_revision FROM billing_accounts WHERE user_id=?`, b.userID).Scan(&sub, &currentInterval, &capacity, &end, &revision); errors.Is(err, sql.ErrNoRows) {
			return ErrBillingFutureUnavailable
		} else if err != nil {
			return err
		}
		if sub == "" || capacity == 0 || end <= nowMs {
			return ErrBillingFutureUnavailable
		}
		if revision != expected {
			return ErrBillingFutureChanged
		}
		quantity := int64((capacity + 1) / 2)
		renew := true
		var storedRenew int
		err = conn.QueryRowContext(ctx, `SELECT quantity,renew FROM billing_futures WHERE user_id=? AND subscription_id=?`, b.userID, sub).Scan(&quantity, &storedRenew)
		if err == nil {
			renew = storedRenew != 0
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		result = revision + 1
		if renew && quantity == int64((capacity+1)/2) && string(interval) == currentInterval {
			if _, err := conn.ExecContext(ctx, `DELETE FROM billing_futures WHERE user_id=?`, b.userID); err != nil {
				return err
			}
		} else {
			if _, err := conn.ExecContext(ctx, `INSERT INTO billing_futures(user_id,subscription_id,quantity,interval,renew,effective_at_ms) VALUES(?,?,?,?,?,?) ON CONFLICT(user_id) DO UPDATE SET subscription_id=excluded.subscription_id,quantity=excluded.quantity,interval=excluded.interval,renew=excluded.renew,effective_at_ms=excluded.effective_at_ms`, b.userID, sub, quantity, interval, renew, end); err != nil {
				return err
			}
		}
		if _, err := conn.ExecContext(ctx, `UPDATE billing_accounts SET future_revision=? WHERE user_id=?`, result, b.userID); err != nil {
			return err
		}
		_, err = conn.ExecContext(ctx, `INSERT INTO billing_interval_mutations(user_id,mutation_key,revision,interval,result_revision) VALUES(?,?,?,?,?)`, b.userID, key, expected, interval, result)
		return err
	})
	return result, err
}

var ErrBillingInvalidReduction = errors.New("journal: invalid capacity reduction or selection")

// SetReduction changes the capacity and named Characters in the one future.
// Quantity zero clears only the reduction, leaving interval and renewal intact.
func (b *BillingRepository) SetReduction(ctx context.Context, key string, expected int64, quantity int64, kept []string, nowMs int64) (int64, error) {
	result, _, err := b.SetReductionWithResponse(ctx, key, expected, quantity, kept, "", nowMs)
	return result, err
}

// ReductionReplay finds a recorded mutation before current capacity and
// Character state are checked. Its response is the one originally committed.
func (b *BillingRepository) ReductionReplay(ctx context.Context, key string, expected, quantity int64, kept []string) (string, bool, error) {
	ids := append([]string(nil), kept...)
	slices.Sort(ids)
	encoded, _ := json.Marshal(ids)
	var priorExpected, priorQuantity int64
	var priorIDs, response string
	err := b.db.QueryRowContext(ctx, `SELECT revision,quantity,kept_character_ids,result_json FROM billing_reduction_mutations WHERE user_id=? AND mutation_key=?`, b.userID, key).Scan(&priorExpected, &priorQuantity, &priorIDs, &response)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if priorExpected != expected || priorQuantity != quantity || priorIDs != string(encoded) {
		return "", true, ErrBillingMutationConflict
	}
	return response, true, nil
}

// SetReductionWithResponse stores the response with the mutation so a retry
// after a boundary or later edit can return the original result.
func (b *BillingRepository) SetReductionWithResponse(ctx context.Context, key string, expected int64, quantity int64, kept []string, responseJSON string, nowMs int64) (int64, string, error) {
	var result int64
	var replayJSON string
	ids := append([]string(nil), kept...)
	slices.Sort(ids)
	if len(ids) > 0 && ids[0] == "" {
		return 0, "", ErrBillingInvalidReduction
	}
	for i := 1; i < len(ids); i++ {
		if ids[i] == ids[i-1] {
			return 0, "", ErrBillingInvalidReduction
		}
	}
	encoded, _ := json.Marshal(ids)
	err := withImmediateTx(ctx, b.db, func(ctx context.Context, conn *sql.Conn) error {
		var priorExpected, priorQuantity, priorResult int64
		var priorIDs string
		err := conn.QueryRowContext(ctx, `SELECT revision,quantity,kept_character_ids,result_revision,result_json FROM billing_reduction_mutations WHERE user_id=? AND mutation_key=?`, b.userID, key).Scan(&priorExpected, &priorQuantity, &priorIDs, &priorResult, &replayJSON)
		if err == nil {
			if priorExpected != expected || priorQuantity != quantity || priorIDs != string(encoded) {
				return ErrBillingMutationConflict
			}
			result = priorResult
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var sub, interval string
		var capacity int
		var end, revision int64
		err = conn.QueryRowContext(ctx, `SELECT coalesce(subscription_id,''),coalesce(interval,''),capacity,coalesce(period_end_ms,0),future_revision FROM billing_accounts WHERE user_id=?`, b.userID).Scan(&sub, &interval, &capacity, &end, &revision)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrBillingFutureUnavailable
		}
		if err != nil {
			return err
		}
		if sub == "" || capacity == 0 || end <= nowMs {
			return ErrBillingFutureUnavailable
		}
		if revision != expected {
			return ErrBillingFutureChanged
		}
		currentQuantity := int64((capacity + 1) / 2)
		if quantity != 0 && (quantity < 1 || quantity >= currentQuantity || len(ids) > billing.CapacityForQuantity(quantity)) {
			return ErrBillingInvalidReduction
		}
		if quantity == 0 && len(ids) != 0 {
			return ErrBillingInvalidReduction
		}
		for _, id := range ids {
			var n int
			if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM characters WHERE user_id=? AND character_id=?`, b.userID, id).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				return ErrCharacterNotFound
			}
		}
		futureQuantity := currentQuantity
		futureInterval := interval
		renew := 1
		err = conn.QueryRowContext(ctx, `SELECT quantity,interval,renew FROM billing_futures WHERE user_id=?`, b.userID).Scan(&futureQuantity, &futureInterval, &renew)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		requestedQuantity := quantity
		if quantity == 0 {
			quantity = currentQuantity
		}
		result = revision + 1
		if quantity == currentQuantity && renew == 1 && futureInterval == interval {
			_, err = conn.ExecContext(ctx, `DELETE FROM billing_futures WHERE user_id=?`, b.userID)
		} else {
			_, err = conn.ExecContext(ctx, `INSERT INTO billing_futures(user_id,subscription_id,quantity,interval,renew,effective_at_ms,kept_character_ids,reduction) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(user_id) DO UPDATE SET subscription_id=excluded.subscription_id,quantity=excluded.quantity,interval=excluded.interval,renew=excluded.renew,effective_at_ms=excluded.effective_at_ms,kept_character_ids=excluded.kept_character_ids,reduction=excluded.reduction`, b.userID, sub, quantity, futureInterval, renew, end, string(encoded), requestedQuantity != 0)
		}
		if err != nil {
			return err
		}
		if _, err = conn.ExecContext(ctx, `UPDATE billing_accounts SET future_revision=? WHERE user_id=?`, result, b.userID); err != nil {
			return err
		}
		_, err = conn.ExecContext(ctx, `INSERT INTO billing_reduction_mutations(user_id,mutation_key,revision,quantity,kept_character_ids,result_revision,result_json) VALUES(?,?,?,?,?,?,?)`, b.userID, key, expected, requestedQuantity, string(encoded), result, responseJSON)
		return err
	})
	return result, replayJSON, err
}
