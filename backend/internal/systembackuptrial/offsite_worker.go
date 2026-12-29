package systembackuptrial

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"
)

// Only a completed local backup explicitly marked for copying can enter the
// queue. Failed copies survive restarts without re-running the backup.
func (s *Service) runOffsite(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if p, err := s.environmentProfile(); err == nil && p.Side == "source" && p.Source.OffsiteSecret != "" {
			if err := s.copyNext(ctx, p, nil); err != nil && ctx.Err() == nil {
				log.Print("trial offsite backup queue unavailable")
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Use a compare-and-swap lease across replicas. A crashed worker cannot
// publish its result after another worker has reclaimed the row.
const copyDue = ` placement_id=? AND summary->>'$.kind'='backup' AND summary->>'$.status'='succeeded'
 AND summary->>'$.offsite.status' IN ('pending','failed')
 AND COALESCE(summary->>'$.archive','') NOT IN ('deleted','deleting')
 AND CAST(COALESCE(summary->>'$.offsite.retry_after_ms','0') AS UNSIGNED)<=?`

func (s *Service) copyNext(ctx context.Context, p trialEnvironment, transport http.RoundTripper) error {
	placement := profilePlacementID(p)
	now := time.Now()
	lease := now.Add(31 * time.Minute).UnixMilli()
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var id string
	var raw []byte
	err := s.db.QueryRowContext(probe, `SELECT task_id,summary FROM trial_backup_history WHERE `+copyDue+`
 ORDER BY CAST(COALESCE(summary->>'$.offsite.retry_after_ms','0') AS UNSIGNED),started_ms LIMIT 1`, placement, now.UnixMilli()).Scan(&id, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var e historyEntry
	if json.Unmarshal(raw, &e) != nil || e.Offsite == nil || e.ID != id {
		return errReadback
	}
	claim, err := s.db.ExecContext(probe, `UPDATE trial_backup_history SET summary=JSON_SET(summary,'$.offsite.retry_after_ms',CAST(? AS UNSIGNED))
 WHERE task_id=? AND `+copyDue, lease, id, placement, now.UnixMilli())
	if err != nil {
		return err
	}
	if n, err := claim.RowsAffected(); err != nil || n != 1 {
		return err
	}
	cancel()
	transfer, stop := context.WithTimeout(ctx, 30*time.Minute)
	store, _ := s.configuredOffsite(transfer, p, transport)
	result := s.copyOffsite(transfer, p, e, store)
	stop()
	if result.Status != "verified" {
		result.RetryAfter = time.Now().Add(5 * time.Minute).UnixMilli()
	}
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	save, finish := context.WithTimeout(context.Background(), 5*time.Second)
	defer finish()
	updated, err := s.db.ExecContext(save, `UPDATE trial_backup_history SET summary=JSON_SET(summary,'$.offsite',CAST(? AS JSON))
 WHERE placement_id=? AND task_id=? AND CAST(summary->>'$.offsite.retry_after_ms' AS UNSIGNED)=?`, string(data), placement, id, lease)
	if err != nil {
		return err
	}
	if n, err := updated.RowsAffected(); err != nil || n != 1 {
		return errReadback
	}
	s.mu.Lock()
	if s.task != nil && s.task.ID == id {
		task := *s.task
		task.Offsite = &result
		s.publishLocked(task)
	}
	s.mu.Unlock()
	e.Offsite = &result
	if ctx.Err() == nil && eligibleForRetention(e, allBackups) {
		s.afterBackup(Task{ID: id, placement: placement, Started: e.Started, Scheduled: e.Scheduled, retryProfile: retryFingerprint(p)})
	}
	return nil
}
