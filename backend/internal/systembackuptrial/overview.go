package systembackuptrial

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

// Keep the drill-down predicates identical to the overview. These refer to
// persisted outcomes only. Reading this page never opens or rechecks files.
const (
	backupRecord   = "summary->>'$.kind'='backup'"
	finishedAt     = "CAST(summary->>'$.finished_ms' AS SIGNED)"
	successRecord  = "summary->>'$.status'='succeeded'"
	failedRecord   = "summary->>'$.status'='failed'"
	retainedRecord = successRecord + " AND COALESCE(summary->>'$.archive','') NOT IN ('deleted','deleting')"
	lockedRecord   = retainedRecord + " AND CAST(summary->>'$.locked_by' AS SIGNED)>0"
	problemRecord  = successRecord + " AND summary->>'$.archive' IN ('changed','unavailable','deleting')"
	recentFailure  = failedRecord + " AND " + finishedAt + " BETWEEN ? AND ?"
	overviewWindow = 7 * 24 * time.Hour
)

type backupOverview struct {
	Pending       bool  `json:"pending,omitempty"`
	Retained      int64 `json:"retained"`
	Scheduled     int64 `json:"scheduled"`
	Locked        int64 `json:"locked"`
	Rechecked     int64 `json:"rechecked"`
	LastSuccess   int64 `json:"last_success_ms"`
	LastFailure   int64 `json:"last_failure_ms"`
	RecentSuccess int64 `json:"recent_success"`
	RecentFailure int64 `json:"recent_failure"`
	Changed       int64 `json:"changed"`
	Unavailable   int64 `json:"unavailable"`
	Deleting      int64 `json:"deleting"`
}

// Task outcomes survive file deletion. Only the inventory counters depend on
// retention. A rolling week uses completion time rather than the task start.
const overviewQuery = `SELECT
 COUNT(CASE WHEN ` + retainedRecord + ` THEN 1 END),
 COUNT(CASE WHEN ` + retainedRecord + ` AND CAST(summary->>'$.scheduled_ms' AS SIGNED)>0 THEN 1 END),
 COUNT(CASE WHEN ` + lockedRecord + ` THEN 1 END),
 COUNT(CASE WHEN ` + retainedRecord + ` AND summary->>'$.archive'='verified' THEN 1 END),
 COALESCE(MAX(CASE WHEN ` + successRecord + ` THEN ` + finishedAt + ` END),0),
 COALESCE(MAX(CASE WHEN ` + failedRecord + ` THEN ` + finishedAt + ` END),0),
 COUNT(CASE WHEN ` + successRecord + ` AND ` + finishedAt + ` BETWEEN ? AND ? THEN 1 END),
 COUNT(CASE WHEN ` + recentFailure + ` THEN 1 END),
 COUNT(CASE WHEN ` + successRecord + ` AND summary->>'$.archive'='changed' THEN 1 END),
 COUNT(CASE WHEN ` + successRecord + ` AND summary->>'$.archive'='unavailable' THEN 1 END),
 COUNT(CASE WHEN ` + successRecord + ` AND summary->>'$.archive'='deleting' THEN 1 END)
 FROM trial_backup_history WHERE placement_id=? AND ` + backupRecord

func (s *Service) overviewSource() string {
	if s.db == nil || s.value("RUNTIME_BACKUP_ID") != "" {
		return ""
	}
	p, err := s.environmentProfile()
	if err != nil || p.Side != "source" {
		return ""
	}
	return profilePlacementID(p)
}

func (s *Service) overview(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	placement := s.overviewSource()
	if placement == "" {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	v, err := s.readOverview(c.Request.Context(), placement, time.Now())
	if err != nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	c.JSON(http.StatusOK, v)
}

func (s *Service) readOverview(ctx context.Context, placement string, now time.Time) (backupOverview, error) {
	from, to := now.Add(-overviewWindow).UnixMilli(), now.UnixMilli()
	var v backupOverview
	err := s.db.QueryRowContext(ctx, overviewQuery, from, to, from, to, placement).Scan(
		&v.Retained, &v.Scheduled, &v.Locked, &v.Rechecked, &v.LastSuccess, &v.LastFailure, &v.RecentSuccess, &v.RecentFailure, &v.Changed, &v.Unavailable, &v.Deleting)
	if err != nil {
		return v, err
	}
	issue, err := s.latestIssue(ctx, placement, false)
	v.Pending = issue == "unknown"
	return v, err
}

func overviewFilter(filter string, now time.Time) (string, []any, bool) {
	switch filter {
	case "issues":
		return problemRecord, nil, true
	case "locked":
		return lockedRecord, nil, true
	case "failures":
		return failedRecord, nil, true
	case "failed":
		return recentFailure, []any{now.Add(-overviewWindow).UnixMilli(), now.UnixMilli()}, true
	}
	return "", nil, false
}
