package systembackuptrial

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

// Active conditions only. No task IDs, errors, paths or administrator details
// are needed on the dashboard or in the operations log.
type backupAlerts struct {
	OffsiteIssues int64  `json:"offsite_issues,omitempty"`
	Pending       bool   `json:"pending,omitempty"`
	Archives      int64  `json:"archive_issues,omitempty"`
	Restore       string `json:"restore_issue,omitempty"`
	target        bool
	Failed        bool   `json:"failed"`
	Skipped       bool   `json:"skipped"`
	Freshness     string `json:"freshness,omitempty"`
	Storage       string `json:"storage,omitempty"`
	Used          int    `json:"used_pct,omitempty"`
	Warning       int    `json:"warning_pct,omitempty"`
}

func activeAlerts(v backupOverview, plan backupSchedule, cap *volumeCapacity, threshold int) backupAlerts {
	a := backupAlerts{Failed: !v.Pending && v.LastFailure > v.LastSuccess, Pending: v.Pending,
		Archives: v.Changed + v.Unavailable + v.Deleting}
	switch {
	case v.LastSuccess == 0:
		a.Freshness = "never"
	case v.Retained == 0:
		a.Freshness = "empty"
	case v.RecentSuccess == 0:
		a.Freshness = "overdue"
	}
	// Missed occurrences have no task record. Do not count them as failed
	// tasks, or report a run that is still executing as skipped.
	if plan.Last > v.LastSuccess && plan.LastTask == "" && plan.LastStatus != "" {
		a.Skipped = true
	}
	switch {
	case cap == nil || threshold <= 0:
		a.Storage = "unknown"
	case cap.UsedPercent >= threshold:
		a.Storage, a.Used, a.Warning = "low", cap.UsedPercent, threshold
	}
	return a
}

// Use the most recent attempt other than the live task. A successful reset
// ends the previous restore cycle. Older problems remain in history.
func (s *Service) latestIssue(ctx context.Context, placement string, target bool) (string, error) {
	kindFilter := backupRecord
	if target {
		kindFilter = "summary->>'$.kind' IN ('restore','reset_restore')"
	}
	var id, kind, status string
	err := s.db.QueryRowContext(ctx, `SELECT task_id,summary->>'$.kind',summary->>'$.status' FROM trial_backup_history
 WHERE placement_id=? AND task_id<>? AND `+kindFilter+` ORDER BY started_ms DESC,task_id DESC LIMIT 1`,
		placement, s.activeHistoryTask()).Scan(&id, &kind, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	switch status {
	case "succeeded":
		return "", nil
	case "running", "unknown":
		// A task may have started while the database query was in flight.
		if id == s.activeHistoryTask() {
			return "", nil
		}
		status = "unknown"
	case "failed":
	default:
		return "", errConfig
	}
	if kind == "reset_restore" {
		status = "reset_" + status
	}
	return status, nil
}

func (s *Service) readAlerts(ctx context.Context) (*backupAlerts, error) {
	if s.value("RUNTIME_BACKUP_ID") != "" || (s.instanceProfile == nil && s.value("ENVIRONMENT_PROFILE_FILE") == "") {
		return nil, nil
	}
	p, err := s.environmentProfile()
	if err != nil || (p.Side != "source" && p.Side != "target") {
		return nil, err
	}
	if s.db == nil {
		return nil, errConfig
	}
	placement := profilePlacementID(p)
	if p.Side == "target" {
		issue, err := s.latestIssue(ctx, placement, true)
		if err != nil {
			return nil, err
		}
		return &backupAlerts{target: true, Restore: issue}, nil
	}
	v, err := s.readOverview(ctx, placement, time.Now())
	if err != nil {
		return nil, err
	}
	var plan backupSchedule
	var capacity *volumeCapacity
	threshold := defaultWarningPercent
	if p.Source.LiteSiteSnapshotUID != "" {
		plan, err = s.readSchedule(ctx, placement)
		if err != nil {
			return nil, err
		}
		policy, err := s.loadRetention(ctx, p)
		if err != nil {
			threshold = 0
		} else {
			threshold = policy.Warning
		}
	}
	// statfs only. Do not enumerate archives or probe the write path.
	if store, err := s.storage(); err == nil {
		defer store.close()
		capacity, _ = archiveCapacity(store.writer)
	}
	a := activeAlerts(v, plan, capacity, threshold)
	if p.Source.OffsiteSecret != "" {
		err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM trial_backup_history WHERE placement_id=?
 AND (summary->>'$.offsite.status' IN ('failed','expiring') OR (summary->>'$.offsite.status'='pending' AND started_ms<?))`, placement, time.Now().Add(-time.Hour).UnixMilli()).Scan(&a.OffsiteIssues)
		if err != nil {
			return nil, err
		}
	}
	return &a, nil
}

func (s *Service) alerts(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	a, err := s.readAlerts(c.Request.Context())
	if err != nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	if a == nil || (a.target && a.Restore == "") {
		c.Status(http.StatusNoContent)
		return
	}
	c.JSON(http.StatusOK, a)
}

// Report state transitions even with no browser open. Keep the previous
// assessment across transient read errors so they cannot signal recovery.
type alertMonitor struct {
	last        backupAlerts
	unavailable bool
}

func (m *alertMonitor) observe(a *backupAlerts, err error, report func(string, ...any)) {
	if (err != nil) != m.unavailable {
		m.unavailable = err != nil
		report("trial backup monitoring unavailable=%t", m.unavailable)
	}
	if err != nil || a == nil {
		return
	}
	if a.Restore != m.last.Restore {
		report("trial restore alerts issue=%q", a.Restore)
	}
	if a.OffsiteIssues != m.last.OffsiteIssues {
		report("trial offsite copies need attention=%d", a.OffsiteIssues)
	}
	if a.Pending != m.last.Pending || a.Archives != m.last.Archives {
		report("trial backup alerts pending=%t archive_issues=%d", a.Pending, a.Archives)
	}
	if a.Failed != m.last.Failed || a.Skipped != m.last.Skipped || a.Freshness != m.last.Freshness || a.Storage != m.last.Storage {
		if a.Storage == "low" {
			report("trial backup alerts failed=%t skipped=%t freshness=%q storage=low used_pct=%d warning_pct=%d", a.Failed, a.Skipped, a.Freshness, a.Used, a.Warning)
		} else {
			report("trial backup alerts failed=%t skipped=%t freshness=%q storage=%q", a.Failed, a.Skipped, a.Freshness, a.Storage)
		}
	}
	m.last = *a
}

func (s *Service) RunBackupAlerts(ctx context.Context) {
	var monitor alertMonitor
	var delivery notificationDelivery
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for ctx.Err() == nil {
		probe, cancel := context.WithTimeout(ctx, 10*time.Second)
		a, err := s.readAlerts(probe)
		cancel()
		if ctx.Err() != nil {
			return
		}
		monitor.observe(a, err, log.Printf)
		if path := s.value("ALERT_WEBHOOK_FILE"); path != "" {
			if p, e := s.environmentProfile(); e == nil && s.value("RUNTIME_BACKUP_ID") == "" {
				if delivery.notify(ctx, path, p, a, err, nil) != nil {
					log.Print("trial administrator notification pending")
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
