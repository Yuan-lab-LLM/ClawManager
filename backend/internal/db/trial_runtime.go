package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	upper "github.com/upper/db/v4"
	"github.com/upper/db/v4/adapter/mysql"
)

// InitializeVerifiedTrialRuntime adopts a dedicated pool after checking the
// installed schema and obtaining the trial's independent admission proof.
// It never applies migrations. Ordinary business connections reject drill schemas.
func InitializeVerifiedTrialRuntime(ctx context.Context, pool *sql.DB, database, serverUUID string, admit func() error) (upper.Session, error) {
	if pool == nil || admit == nil || !strings.HasPrefix(database, "cm_drill_trial_") || serverUUID == "" || SQLGateScope() != "" {
		return nil, errors.New("verified trial runtime database required")
	}
	var actualDB, actualUUID string
	if pool.QueryRowContext(ctx, "SELECT DATABASE(), @@server_uuid").Scan(&actualDB, &actualUUID) != nil ||
		actualDB != database || actualUUID != serverUUID {
		return nil, errors.New("trial runtime database identity mismatch")
	}
	session, err := mysql.New(pool)
	if err != nil {
		return nil, err
	}
	if err := verifyEmbeddedMigrationsApplied(session); err != nil {
		_ = session.Close()
		return nil, err
	}
	if err := admit(); err != nil {
		_ = session.Close()
		return nil, err
	}
	if err := ensureTrialObservationState(ctx, pool); err != nil {
		_ = session.Close()
		return nil, fmt.Errorf("initialize restored observation state: %w", err)
	}
	Session = session
	return session, nil
}

// A blank drill target retains migration filenames but no local control rows.
// Recreate only missing observation defaults after admission, before any writer
// or replay worker starts. Never reset progress on a subsequent activation.
func ensureTrialObservationState(ctx context.Context, pool *sql.DB) error {
	tx, err := pool.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, stmt := range []string{
		`INSERT IGNORE INTO observation_summary_day_locks(day_slot)
		 WITH RECURSIVE slots AS (SELECT 0 n UNION ALL SELECT n+1 FROM slots WHERE n<255) SELECT n FROM slots`,
		`INSERT IGNORE INTO observation_summary_state(id,target_id,ready)
		 SELECT 1,COALESCE(MAX(id),0),COALESCE(MAX(id),0)=0 FROM model_invocations
		 UNION ALL SELECT 2,COALESCE(MAX(id),0),COALESCE(MAX(id),0)=0 FROM cost_records`,
		`INSERT IGNORE INTO observation_audit_backfill(source,target_id,updated_at)
		 SELECT 'model_invocations',COALESCE(MAX(id),0),UTC_TIMESTAMP(6) FROM model_invocations
		 UNION ALL SELECT 'observation_invocation_summaries',COALESCE(MAX(id),0),UTC_TIMESTAMP(6) FROM observation_invocation_summaries
		 UNION ALL SELECT 'audit_events',COALESCE(MAX(id),0),UTC_TIMESTAMP(6) FROM audit_events
		 UNION ALL SELECT 'archive_invocations',COALESCE(MAX(original_id),0),UTC_TIMESTAMP(6) FROM history_archive_records WHERE kind='model_invocations'
		 UNION ALL SELECT 'archive_audits',COALESCE(MAX(original_id),0),UTC_TIMESTAMP(6) FROM history_archive_records WHERE kind='audit_events'`,
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return tx.Commit()
}
