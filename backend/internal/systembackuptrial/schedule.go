package systembackuptrial

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"clawreef/internal/middleware"
	"github.com/gin-gonic/gin"
	"github.com/go-sql-driver/mysql"
)

var errScheduleReadiness = errors.New("scheduled backup not ready")

var scheduleZone = time.FixedZone("UTC+8", 8*3600)

type scheduleInput struct {
	Revision string `json:"revision"`
	Enabled  *bool  `json:"enabled"`
	Time     string `json:"time"`
	Weekday  *int   `json:"weekday"` // -1 daily, otherwise Sunday=0 through Saturday=6
}

type backupSchedule struct {
	LastStaticSnapshot   bool   `json:"last_static_snapshot,omitempty"`
	WorkspaceUnavailable bool   `json:"workspace_unavailable,omitempty"`
	Revision             string `json:"revision"`
	Enabled              bool   `json:"enabled"`
	Time                 string `json:"time"`
	Weekday              int    `json:"weekday"`
	Next                 int64  `json:"next_ms"`
	Last                 int64  `json:"last_ms,omitempty"`
	LastTask             string `json:"last_task_id,omitempty"`
	LastStatus           string `json:"last_status,omitempty"`
	Stale                bool   `json:"stale,omitempty"`
	actor                int
	profile              string
}

func nextOccurrence(now time.Time, clock string, weekday int) (int64, error) {
	t, err := time.Parse("15:04", clock)
	if err != nil || len(clock) != 5 || weekday < -1 || weekday > 6 {
		return 0, errConfig
	}
	now = now.In(scheduleZone)
	next := time.Date(now.Year(), now.Month(), now.Day(), t.Hour(), t.Minute(), 0, 0, scheduleZone)
	if !next.After(now) {
		next = next.AddDate(0, 0, 1)
	}
	if weekday >= 0 {
		next = next.AddDate(0, 0, (weekday-int(next.Weekday())+7)%7)
	}
	return next.UnixMilli(), nil
}

func (s *Service) scheduleSource() (trialEnvironment, string, bool) {
	if s.db == nil || s.value("RUNTIME_BACKUP_ID") != "" {
		return trialEnvironment{}, "", false
	}
	p, err := s.environmentProfile()
	if err != nil || p.Side != "source" || p.Source.LiteSiteSnapshotUID == "" {
		return trialEnvironment{}, "", false
	}
	return p, profilePlacementID(p), true
}

// A release may explicitly name one source image transition. The old plan
// must still match every other field, including the snapshot and both sites.
func (s *Service) scheduleMatches(p trialEnvironment, saved string) bool {
	if retryFingerprint(p) == saved {
		return true
	}
	from, to, ok := strings.Cut(s.value("SCHEDULE_IMAGE_TRANSITION"), ",")
	if !ok || !trialImage.MatchString(from) || to != p.Source.Image || strings.SplitN(from, "@", 2)[0] != strings.SplitN(to, "@", 2)[0] {
		return false
	}
	p.Source.Image = from
	return retryFingerprint(p) == saved
}

// A first managed destination changes where new backups are sent. Require a
// separate, exact authorization for this step. The local-only predecessor must
// itself be authorized, including any prior image and first live mount change.
func (s *Service) backupScheduleMatches(p trialEnvironment, saved string) bool {
	if s.matchesBackupSource(p, saved) {
		return true
	}
	if p.Side != "source" || p.Source.OffsiteSecret == "" || !validOffsiteEndpoint(p.Source.OffsiteEndpoint) {
		return false
	}
	current := retryFingerprint(p)
	p.Source.OffsiteSecret, p.Source.OffsiteEndpoint = "", ""
	return s.value("SCHEDULE_OFFSITE_TRANSITION") == retryFingerprint(p)+","+current &&
		s.matchesBackupSource(p, saved)
}

// An operator can pin the exact before/after profiles for a first live mount.
// The prior plan must have had no live source. Never apply this exception to
// verification schedules, cleanup policies, or replacements of a live volume.
func (s *Service) matchesBackupSource(p trialEnvironment, saved string) bool {
	if s.scheduleMatches(p, saved) {
		return true
	}
	if !p.Source.validLiveWorkspace() || s.value("SCHEDULE_WORKSPACE_TRANSITION") != saved+","+retryFingerprint(p) {
		return false
	}
	p.Source.ScheduleWorkspaceClaim = ""
	p.Source.ScheduleWorkspaceUID = ""
	return s.scheduleMatches(p, saved)
}

func (s *Service) readSchedule(ctx context.Context, placement string) (backupSchedule, error) {
	var b backupSchedule
	var summary []byte
	err := s.db.QueryRowContext(ctx, `SELECT b.revision,b.enabled,b.clock_time,b.weekday_no,b.next_ms,b.last_ms,b.last_task_id,b.last_skip,b.actor_id,b.profile_sha256,h.summary
 FROM trial_backup_schedules b LEFT JOIN trial_backup_history h ON b.placement_id=h.placement_id AND b.last_task_id=h.task_id
 WHERE b.placement_id=?`, placement).Scan(&b.Revision, &b.Enabled, &b.Time, &b.Weekday, &b.Next, &b.Last, &b.LastTask, &b.LastStatus, &b.actor, &b.profile, &summary)
	if errors.Is(err, sql.ErrNoRows) {
		return backupSchedule{Weekday: -1, Time: "02:00"}, nil
	}
	if err != nil {
		return b, err
	}
	if b.LastTask != "" && b.LastStatus == "" {
		var entry historyEntry
		b.LastStatus = "unknown"
		if json.Unmarshal(summary, &entry) == nil && entry.ID == b.LastTask && entry.Scheduled == b.Last {
			switch entry.Status {
			case "failed", "succeeded":
				b.LastStatus = entry.Status
				b.LastStaticSnapshot = entry.Status == "succeeded" && !entry.LiveWorkspace
			case "running":
				s.mu.Lock()
				if s.task != nil && s.task.ID == b.LastTask && s.task.Status == "running" {
					b.LastStatus = "running"
				}
				s.mu.Unlock()
			}
		}
	}
	return b, nil
}

func (s *Service) schedule(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	p, placement, ok := s.scheduleSource()
	if !ok {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	ctx := c.Request.Context()
	fingerprint := retryFingerprint(p)
	if c.Request.Method == http.MethodPut {
		var in scheduleInput
		dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 1024))
		dec.DisallowUnknownFields()
		if dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF || in.Enabled == nil || in.Weekday == nil || in.Revision != "" && !taskID.MatchString(in.Revision) {
			c.AbortWithStatus(http.StatusBadRequest)
			return
		}
		next, err := nextOccurrence(time.Now(), in.Time, *in.Weekday)
		if err != nil {
			c.AbortWithStatus(http.StatusBadRequest)
			return
		}
		actor := middleware.GetCurrentUser(c)
		if actor == nil || !actor.IsActive || actor.Role != "admin" {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		if !*in.Enabled {
			next = 0
		}
		if *in.Enabled && !s.liveWorkspaceReady(ctx, p.Source) {
			c.JSON(http.StatusConflict, gin.H{"code": "schedule_workspace_unavailable"})
			return
		}
		var result sql.Result
		args := []any{newID(), fingerprint, actor.ID, *in.Enabled, in.Time, *in.Weekday, next, placement}
		if in.Revision == "" {
			result, err = s.db.ExecContext(ctx, `INSERT INTO trial_backup_schedules
   (revision,profile_sha256,actor_id,enabled,clock_time,weekday_no,next_ms,placement_id) VALUES(?,?,?,?,?,?,?,?)`, args...)
		} else {
			result, err = s.db.ExecContext(ctx, `UPDATE trial_backup_schedules SET revision=?,profile_sha256=?,actor_id=?,enabled=?,clock_time=?,weekday_no=?,next_ms=?
   WHERE placement_id=? AND revision=?`, append(args, in.Revision)...)
		}
		var duplicate *mysql.MySQLError
		if errors.As(err, &duplicate) && duplicate.Number == 1062 {
			c.AbortWithStatus(http.StatusConflict)
			return
		}
		if err != nil {
			c.AbortWithStatus(http.StatusServiceUnavailable)
			return
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			c.AbortWithStatus(http.StatusConflict)
			return
		}
		if e := requestAudit(c); e != nil {
			e.Result = "succeeded"
			e.Details = auditDetails{Enabled: in.Enabled, Time: in.Time, Weekday: in.Weekday}
		}
	}
	b, err := s.readSchedule(ctx, placement)
	if err != nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	if b.Revision != "" && !s.backupScheduleMatches(p, b.profile) {
		b.Stale = true
		b.Next = 0
	}
	b.WorkspaceUnavailable = !s.liveWorkspaceReady(ctx, p.Source)
	c.JSON(http.StatusOK, b)
}

// Only the process that moves this exact occurrence forward may enqueue it.
// A crash after the claim leaves an unknown result, never a duplicate backup.
func (s *Service) runDueSchedule(ctx context.Context, now time.Time) error {
	p, placement, ok := s.scheduleSource()
	if !ok {
		return nil
	}
	b, err := s.readSchedule(ctx, placement)
	if err != nil || !b.Enabled || b.Next <= 0 || b.Next > now.UnixMilli() || !s.backupScheduleMatches(p, b.profile) {
		return err
	}
	next, err := nextOccurrence(now, b.Time, b.Weekday)
	if err != nil {
		return err
	}
	id, skip := newID(), ""
	if now.Sub(time.UnixMilli(b.Next)) >= 15*time.Minute {
		skip = "missed"
	}
	var admin bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE id=? AND role='admin' AND is_active=1)", b.actor).Scan(&admin); err != nil {
		return err
	}
	if !admin {
		skip = "admin_unavailable"
		next = 0
	}
	if skip != "" {
		id = ""
	}
	res, err := s.db.ExecContext(ctx, `UPDATE trial_backup_schedules SET next_ms=?,last_ms=?,last_task_id=?,last_skip=?,enabled=?
 WHERE placement_id=? AND revision=? AND enabled=1 AND next_ms=?`, next, b.Next, id, skip, admin, placement, b.Revision, b.Next)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 || skip != "" {
		return err
	}
	t := Task{ID: id, Actor: b.actor, Scheduled: b.Next, BackupMode: "all", retryProfile: retryFingerprint(p), retryRequest: []byte(`{"mode":"all"}`)}
	_, reason := s.enqueue(t, func(ctx context.Context, t *Task) error {
		if !s.liveWorkspaceReady(ctx, p.Source) {
			return errLiveWorkspace
		}
		env := s.environment(ctx, false)
		if env.Profile == nil || env.missing("source") != "" || retryFingerprint(*env.Profile) != t.retryProfile || t.placement != placement || len(s.backupReadiness(ctx)) != 0 {
			return errScheduleReadiness
		}
		// Capture every stopped Lite instance and team from the live read-only mount.
		return s.backup(ctx, t)
	})
	if reason != "" {
		_, err = s.db.ExecContext(ctx, "UPDATE trial_backup_schedules SET last_task_id='',last_skip=? WHERE placement_id=? AND last_task_id=?", reason, placement, id)
	}
	return err
}

func (s *Service) RunBackupSchedule(ctx context.Context) {
	if s.value("ENVIRONMENT_PROFILE_FILE") == "" || s.value("RUNTIME_BACKUP_ID") != "" || s.db == nil {
		return
	}
	go s.runOffsite(ctx)
	go s.runRemoteRetention(ctx)
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		probe, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := s.runDueSchedule(probe, time.Now())
		cancel()
		if err != nil && ctx.Err() == nil {
			log.Print("trial backup schedule check failed")
		}
		probe, cancel = context.WithTimeout(ctx, 10*time.Second)
		if err := s.dueVerification(probe, ctx, time.Now()); err != nil && ctx.Err() == nil {
			log.Print("trial archive check schedule unavailable")
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
