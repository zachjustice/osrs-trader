package journal

import (
	"context"
	"database/sql"
)

// A consumed target records which way it closed. The old flag did not say,
// so a target whose Character was assigned after the increase began counts
// as assigned. An open target of a Subscription that is no longer the
// Account's could only be consumed by capacity it did not pay for.
func upgradeV46ToV47(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	for _, stmt := range []string{
		`ALTER TABLE billing_increases ADD COLUMN target_state TEXT NOT NULL DEFAULT 'open'
        CHECK (target_state IN ('open','assigned','superseded','retired'))`,
		`UPDATE billing_increases SET target_state=CASE WHEN EXISTS(SELECT 1 FROM character_assignments a
          WHERE a.user_id=billing_increases.user_id AND a.character_id=billing_increases.target_character_id AND a.assigned_at_ms>=billing_increases.created_at_ms)
          THEN 'assigned' ELSE 'superseded' END WHERE target_superseded!=0`,
		`UPDATE billing_increases SET target_state='retired' WHERE target_state='open' AND status='completed'
          AND subscription_id IS NOT (SELECT subscription_id FROM billing_accounts a WHERE a.user_id=billing_increases.user_id)`,
		`ALTER TABLE billing_increases DROP COLUMN target_superseded`,
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}
