package records

import (
	"context"
	"database/sql"
)

// CheckReprepareIdle inspects the entire admitted Lite site, including instances
// created after restore. The archive worker must fence writers and recheck before
// switching storage. This read-only transaction is not a maintenance lock.
func CheckReprepareIdle(ctx context.Context, tx *sql.Tx) error {
	if err := checkTrialLiteStopped(ctx, tx, capturePredicate{clause: "TRUE"}); err != nil {
		return err
	}
	var busy bool
	if err := tx.QueryRowContext(ctx, `SELECT
        EXISTS(SELECT 1 FROM instances WHERE NOT(instance_mode <=> 'lite') OR status IS NULL OR owner IS NOT NULL)
        OR EXISTS(SELECT 1 FROM instance_model_activity WHERE COALESCE(stop_operation_id,'')<>'' OR start_deadline_at IS NOT NULL)
        OR EXISTS(SELECT 1 FROM teams t LEFT JOIN team_runtime_lifecycle l ON t.id=l.team_id
          WHERE t.status='running' AND (l.team_id IS NULL OR NOT(l.state <=> 'stopped') OR NOT(l.desired_state <=> 'stopped')
          OR COALESCE(l.fault_recovery_operation_id,'')<>''
          OR (l.stopped_at IS NULL AND NOT (l.operation_id <=> '' AND l.progress <=> 0 AND l.members_json IS NULL))))
        OR EXISTS(SELECT 1 FROM team_tasks WHERE status NOT IN ('succeeded','failed','cancelled','skipped','superseded'))
        OR EXISTS(SELECT 1 FROM team_event_outbox WHERE status<>'delivered')
        OR EXISTS(SELECT 1 FROM team_workspace_write_intents)`).Scan(&busy); err != nil {
		return ErrDatabase
	}
	if busy {
		return ErrLiteSiteNotStopped
	}
	return nil
}
