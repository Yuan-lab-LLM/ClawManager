package systembackuptrial

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"clawreef/internal/middleware"
	"github.com/gin-gonic/gin"
	"github.com/go-sql-driver/mysql"
)

var errCheckBusy = errors.New("archive check busy")

const checkDeadline = time.Hour

type verificationPlan struct {
	backupSchedule
	Verified    int            `json:"verified_count"`
	Changed     int            `json:"changed_count"`
	Unavailable int            `json:"unavailable_count"`
	Issues      []archiveIssue `json:"issues"`
	until       int64
}

type archiveIssue struct {
	ID      string `json:"id"`
	Started int64  `json:"started_ms"`
	State   string `json:"state"`
}

func (s *Service) readVerification(ctx context.Context, placement string, now time.Time) (verificationPlan, error) {
	var v verificationPlan
	err := s.db.QueryRowContext(ctx, `SELECT revision,profile_sha256,actor_id,enabled,clock_time,weekday_no,next_ms,last_ms,run_until_ms,last_status,verified_count,changed_count,unavailable_count
 FROM trial_archive_checks WHERE placement_id=?`, placement).Scan(&v.Revision, &v.profile, &v.actor, &v.Enabled, &v.Time, &v.Weekday, &v.Next, &v.Last, &v.until, &v.LastStatus, &v.Verified, &v.Changed, &v.Unavailable)
	if errors.Is(err, sql.ErrNoRows) {
		return verificationPlan{backupSchedule: backupSchedule{Time: "03:00", Weekday: -1}}, nil
	}
	if err != nil {
		return v, err
	}
	if v.LastStatus == "running" && v.until <= now.UnixMilli() {
		v.LastStatus = "interrupted"
	}
	return v, nil
}

// Active warnings come from the latest full check of each live backup.
// A later successful single-file recheck clears its own warning.
func (s *Service) verificationIssues(ctx context.Context, placement string) ([]archiveIssue, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT task_id,started_ms,summary->>'$.archive' FROM trial_backup_history
 WHERE placement_id=? AND summary->>'$.kind'='backup' AND summary->>'$.status'='succeeded'
 AND summary->>'$.archive' IN ('changed','unavailable') ORDER BY started_ms DESC,task_id DESC LIMIT 6`, placement)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []archiveIssue{}
	for rows.Next() {
		var i archiveIssue
		if err := rows.Scan(&i.ID, &i.Started, &i.State); err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

func (s *Service) saveVerification(ctx context.Context, p trialEnvironment, placement string, actor int, in scheduleInput, now time.Time) error {
	next, err := nextOccurrence(now, in.Time, *in.Weekday)
	if err != nil {
		return errConfig
	}
	if !*in.Enabled {
		next = 0
	}
	args := []any{newID(), retryFingerprint(p), actor, *in.Enabled, in.Time, *in.Weekday, next, placement}
	var result sql.Result
	if in.Revision == "" {
		result, err = s.db.ExecContext(ctx, `INSERT INTO trial_archive_checks
 (revision,profile_sha256,actor_id,enabled,clock_time,weekday_no,next_ms,placement_id) VALUES(?,?,?,?,?,?,?,?)`, args...)
	} else {
		result, err = s.db.ExecContext(ctx, `UPDATE trial_archive_checks SET revision=?,profile_sha256=?,actor_id=?,enabled=?,clock_time=?,weekday_no=?,next_ms=?
 WHERE placement_id=? AND revision=?`, append(args, in.Revision)...)
	}
	var duplicate *mysql.MySQLError
	if errors.As(err, &duplicate) && duplicate.Number == 1062 {
		return errCheckBusy
	}
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errCheckBusy
	}
	return nil
}

func (s *Service) verification(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	p, placement, ok := s.scheduleSource()
	if !ok {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	ctx := c.Request.Context()
	if c.Request.Method == http.MethodPut {
		var in scheduleInput
		if !readRetentionInput(c, &in) || in.Enabled == nil || in.Weekday == nil || in.Revision != "" && !taskID.MatchString(in.Revision) {
			c.AbortWithStatus(http.StatusBadRequest)
			return
		}
		err := s.saveVerification(ctx, p, placement, middleware.GetCurrentUser(c).ID, in, time.Now())
		if err != nil {
			checkError(c, err)
			return
		}
		if e := requestAudit(c); e != nil {
			e.Result = "succeeded"
			e.Details = auditDetails{Enabled: in.Enabled, Time: in.Time, Weekday: in.Weekday}
		}
	}
	v, err := s.readVerification(ctx, placement, time.Now())
	if err == nil {
		v.Issues, err = s.verificationIssues(ctx, placement)
	}
	if err != nil {
		checkError(c, err)
		return
	}
	if v.Enabled && !s.scheduleMatches(p, v.profile) {
		v.Stale = true
		v.Next = 0
	}
	c.JSON(http.StatusOK, v)
}

func checkError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, errConfig):
		c.AbortWithStatus(http.StatusBadRequest)
	case errors.Is(err, errCheckBusy):
		c.AbortWithStatus(http.StatusConflict)
	default:
		c.AbortWithStatus(http.StatusServiceUnavailable)
	}
}

func (s *Service) verifyNow(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	p, placement, ok := s.scheduleSource()
	if !ok {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	var in struct {
		Revision string `json:"revision"`
		Last     *int64 `json:"last_ms"`
	}
	if !readRetentionInput(c, &in) || in.Last == nil || *in.Last < 0 || in.Revision != "" && !taskID.MatchString(in.Revision) {
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}
	ctx := c.Request.Context()
	actor := middleware.GetCurrentUser(c).ID
	now := time.Now()
	v, err := s.readVerification(ctx, placement, now)
	if err != nil {
		checkError(c, err)
		return
	}
	if v.Revision != in.Revision || v.Last != *in.Last || v.LastStatus == "running" {
		checkError(c, errCheckBusy)
		return
	}
	if v.Revision == "" {
		enabled := false
		if err := s.saveVerification(ctx, p, placement, actor, scheduleInput{Time: v.Time, Weekday: &v.Weekday, Enabled: &enabled}, now); err != nil {
			checkError(c, err)
			return
		}
		v, err = s.readVerification(ctx, placement, now)
		if err != nil {
			checkError(c, err)
			return
		}
		if v.Last != 0 || v.Revision == "" {
			checkError(c, errCheckBusy)
			return
		}
	}
	if err := s.claimVerification(ctx, context.Background(), p, v, actor, false, now); err != nil {
		checkError(c, err)
		return
	}
	c.Status(http.StatusAccepted)
}

func (s *Service) dueVerification(ctx, parent context.Context, now time.Time) error {
	p, placement, ok := s.scheduleSource()
	if !ok {
		return nil
	}
	v, err := s.readVerification(ctx, placement, now)
	if err != nil || !v.Enabled || v.Next <= 0 || v.Next > now.UnixMilli() || v.LastStatus == "running" || !s.scheduleMatches(p, v.profile) {
		return err
	}
	err = s.claimVerification(ctx, parent, p, v, v.actor, true, now)
	if errors.Is(err, errCheckBusy) {
		return nil
	}
	return err
}

func (s *Service) archiveBusy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.checking || s.task != nil && s.task.Status == "running"
}

// Atomically consume the scheduled occurrence or start a manual check without
// moving its next occurrence. A dead worker's claim expires after the deadline.
func (s *Service) claimVerification(ctx, parent context.Context, p trialEnvironment, v verificationPlan, actor int, scheduled bool, now time.Time) error {
	placement := profilePlacementID(p)
	ms := now.UnixMilli()
	next, enabled := v.Next, v.Enabled
	status := "running"
	until := now.Add(checkDeadline).UnixMilli()
	if scheduled {
		var err error
		next, err = nextOccurrence(now, v.Time, v.Weekday)
		if err != nil {
			return err
		}
		if now.Sub(time.UnixMilli(v.Next)) >= 15*time.Minute {
			status = "missed"
		}
		var admin bool
		if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE id=? AND role='admin' AND is_active=1)", actor).Scan(&admin); err != nil {
			return err
		}
		if !admin {
			enabled = false
			next = 0
			status = "admin_unavailable"
		}
	}
	if status == "running" && s.archiveBusy() {
		return errCheckBusy
	}
	if status != "running" {
		until = 0
	}
	id := newID()
	result, err := s.db.ExecContext(ctx, `UPDATE trial_archive_checks SET last_ms=?,run_id=?,run_actor=?,run_until_ms=?,last_status=?,next_ms=?,enabled=?,verified_count=0,changed_count=0,unavailable_count=0
 WHERE placement_id=? AND revision=? AND next_ms=? AND last_ms=? AND run_until_ms<=?`, ms, id, actor, until, status, next, enabled, placement, v.Revision, v.Next, v.Last, ms)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errCheckBusy
	}
	if status == "running" {
		go func() {
			work, cancel := context.WithDeadline(parent, time.UnixMilli(until))
			defer cancel()
			outcome := s.runVerification(work, p, id, ms)
			s.appendAudit(placement, auditEvent{Actor: actor, Action: "verify_all", Result: outcome, Automatic: scheduled})
		}()
	}
	return nil
}

// Share full-read checks with the single-archive action. No paths, digests
// or work lists are accepted from the client.
func (s *Service) checkArchive(ctx context.Context, placement string, e *historyEntry) error {
	if !s.checkFileMu.TryLock() {
		return errCheckBusy
	}
	defer s.checkFileMu.Unlock()
	if !s.archiveMu.TryRLock() {
		return errCheckBusy
	}
	defer s.archiveMu.RUnlock()
	p, err := s.environmentProfile()
	if err != nil || p.Side != "source" || profilePlacementID(p) != placement || !taskID.MatchString(e.ID) || e.ID != e.BackupID || e.Archive == "deleting" || e.Archive == "deleted" {
		return errCheckBusy
	}
	stamp := time.Now().UnixMilli()
	state := s.archiveState(ctx, *e, true)
	if err := ctx.Err(); err != nil {
		return err
	}
	result, err := s.db.ExecContext(ctx, `UPDATE trial_backup_history SET summary=JSON_SET(summary,'$.archive',?,'$.checked_ms',CAST(? AS UNSIGNED),'$.check_result',?)
 WHERE placement_id=? AND task_id=? AND COALESCE(summary->>'$.archive','') NOT IN ('deleting','deleted')
 AND COALESCE(CAST(summary->>'$.checked_ms' AS UNSIGNED),0)<=?`, state, stamp, state, placement, e.ID, stamp)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errCheckBusy
	}
	e.Checked, e.CheckResult, e.Archive = stamp, state, state
	return nil
}

// Read a bounded page and release its connection before checking files.
func (s *Service) verificationBatch(ctx context.Context, placement string, started int64, cursor string) ([]historyEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT task_id,summary FROM trial_backup_history
 WHERE placement_id=? AND (started_ms<? OR (started_ms=? AND task_id<?))
 AND summary->>'$.kind'='backup' AND summary->>'$.status'='succeeded'
 AND COALESCE(summary->>'$.archive','') NOT IN ('deleted','deleting')
 ORDER BY started_ms DESC,task_id DESC LIMIT 25`, placement, started, started, cursor)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var batch []historyEntry
	for rows.Next() {
		var id string
		var raw []byte
		var e historyEntry
		if rows.Scan(&id, &raw) != nil || json.Unmarshal(raw, &e) != nil || !taskID.MatchString(id) || e.ID != id || e.BackupID != id || e.Kind != "backup" || !e.Verified || e.Status != "succeeded" || e.Started <= 0 || e.Started > started || e.Started == started && id >= cursor {
			return nil, errReadback
		}
		batch = append(batch, e)
	}
	return batch, rows.Err()
}

func (s *Service) runVerification(ctx context.Context, p trialEnvironment, id string, ms int64) (status string) {
	placement := profilePlacementID(p)
	status = "failed"
	var verified, changed, unavailable int
	defer func() {
		finish, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := s.db.ExecContext(finish, `UPDATE trial_archive_checks SET last_status=?,run_until_ms=0,verified_count=?,changed_count=?,unavailable_count=?
 WHERE placement_id=? AND run_id=?`, status, verified, changed, unavailable, placement, id)
		if err != nil {
			log.Print("trial archive check result unavailable")
		}
	}()
	started, cursor := ms+1, ""
	for ctx.Err() == nil {
		batch, err := s.verificationBatch(ctx, placement, started, cursor)
		if err != nil {
			return
		}
		if len(batch) == 0 {
			switch {
			case changed+unavailable > 0:
				status = "issues"
			case verified == 0:
				status = "empty"
			default:
				status = "succeeded"
			}
			return
		}
		for _, e := range batch {
			active, _, ok := s.scheduleSource()
			if !ok || retryFingerprint(active) != retryFingerprint(p) || ctx.Err() != nil {
				return
			}
			if s.archiveBusy() {
				status = "busy"
				return
			}
			if err := s.checkArchive(ctx, placement, &e); err != nil {
				if errors.Is(err, errCheckBusy) {
					status = "busy"
				}
				return
			}
			switch e.Archive {
			case "verified":
				verified++
			case "changed":
				changed++
			case "unavailable":
				unavailable++
			default:
				return
			}
			started, cursor = e.Started, e.ID
			res, err := s.db.ExecContext(ctx, `UPDATE trial_archive_checks SET verified_count=?,changed_count=?,unavailable_count=? WHERE placement_id=? AND run_id=?`, verified, changed, unavailable, placement, id)
			if err != nil {
				return
			}
			if n, err := res.RowsAffected(); err != nil || n != 1 {
				return
			}
		}
	}
	return
}
