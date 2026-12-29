package systembackuptrial

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"math"
	"net/http"
	"slices"
	"time"

	"clawreef/internal/middleware"
	"github.com/gin-gonic/gin"
	"github.com/go-sql-driver/mysql"
)

const retentionBatch = 10
const defaultWarningPercent = 80
const maxKeepDays = 3650

type retentionScope string

const (
	scheduledOnly retentionScope = "scheduled"
	manualOnly    retentionScope = "manual"
	allBackups    retentionScope = "all"
)

func (scope retentionScope) valid() bool {
	return scope == scheduledOnly || scope == manualOnly || scope == allBackups
}
func (scope retentionScope) includes(scheduled int64) bool {
	if scheduled < 0 {
		return false
	}
	return scope == allBackups || scope == manualOnly && scheduled == 0 || scope == scheduledOnly && scheduled > 0
}

type volumeCapacity struct {
	Total       uint64 `json:"total_bytes"`
	Available   uint64 `json:"available_bytes"`
	UsedPercent int    `json:"used_pct"`
}

func volumeSizes(blocks, available, unit uint64) (*volumeCapacity, error) {
	if unit == 0 || blocks == 0 || available > blocks || blocks > math.MaxUint64/unit {
		return nil, errConfig
	}
	return &volumeCapacity{Total: blocks * unit, Available: available * unit, UsedPercent: int(float64(blocks-available) * 100 / float64(blocks))}, nil
}

type retentionPolicy struct {
	ArchiveBytes *uint64         `json:"archive_bytes"`
	Days         int             `json:"keep_days"`
	Scope        retentionScope  `json:"scope"`
	Revision     string          `json:"revision"`
	Keep         int             `json:"keep_count"`
	Warning      int             `json:"warning_pct"`
	Automatic    bool            `json:"automatic"`
	Stale        bool            `json:"stale,omitempty"`
	Capacity     *volumeCapacity `json:"capacity"`
	LastMS       int64           `json:"last_ms,omitempty"`
	Removed      int             `json:"last_count"`
	Result       string          `json:"last_result,omitempty"`
	profile      string
	actor        int
	effective    int64
}

func (s *Service) loadRetention(ctx context.Context, p trialEnvironment) (retentionPolicy, error) {
	var v retentionPolicy
	err := s.db.QueryRowContext(ctx, `SELECT keep_days,backup_scope,revision,profile_sha256,actor_id,keep_count,warning_pct,automatic,effective_ms,last_ms,last_count,last_result
 FROM trial_backup_retention WHERE placement_id=?`, profilePlacementID(p)).Scan(&v.Days, &v.Scope, &v.Revision, &v.profile, &v.actor, &v.Keep, &v.Warning, &v.Automatic, &v.effective, &v.LastMS, &v.Removed, &v.Result)
	if errors.Is(err, sql.ErrNoRows) {
		return retentionPolicy{Scope: scheduledOnly, Keep: 7, Warning: defaultWarningPercent}, nil
	}
	if err != nil || v.Days < 0 || v.Days > maxKeepDays || !v.Scope.valid() || !taskID.MatchString(v.Revision) || v.Keep < 1 || v.Keep > 100 || v.Warning < 1 || v.Warning > 100 || v.actor <= 0 {
		return v, errConfig
	}
	v.Stale = v.profile != retryFingerprint(p)
	return v, nil
}

func readRetentionInput(c *gin.Context, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 1024))
	dec.DisallowUnknownFields()
	return dec.Decode(v) == nil && dec.Decode(new(any)) == io.EOF
}

func (s *Service) retention(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	p, placement, ok := s.scheduleSource()
	if !ok {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	ctx := c.Request.Context()
	if c.Request.Method == http.MethodPut {
		var in struct {
			Days      *int           `json:"keep_days"`
			Scope     retentionScope `json:"scope"`
			Revision  string         `json:"revision"`
			Keep      int            `json:"keep_count"`
			Warning   int            `json:"warning_pct"`
			Automatic *bool          `json:"automatic"`
			Confirm   bool           `json:"confirm_deletion"`
		}
		in.Scope = scheduledOnly
		if !readRetentionInput(c, &in) || in.Days != nil && (*in.Days < 0 || *in.Days > maxKeepDays) || !in.Scope.valid() || in.Keep < 1 || in.Keep > 100 || in.Warning < 1 || in.Warning > 100 || in.Automatic == nil || *in.Automatic && !in.Confirm || in.Revision != "" && !taskID.MatchString(in.Revision) {
			c.AbortWithStatus(http.StatusBadRequest)
			return
		}
		if !s.retentionMu.TryLock() {
			c.AbortWithStatus(http.StatusConflict)
			return
		}
		defer s.retentionMu.Unlock()
		actor := middleware.GetCurrentUser(c)
		if actor == nil || !actor.IsActive || actor.Role != "admin" {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		args := []any{in.Days, in.Scope, newID(), retryFingerprint(p), actor.ID, in.Keep, in.Warning, *in.Automatic, time.Now().UnixMilli(), placement}
		var result sql.Result
		var err error
		if in.Revision == "" {
			result, err = s.db.ExecContext(ctx, `INSERT INTO trial_backup_retention
    (keep_days,backup_scope,revision,profile_sha256,actor_id,keep_count,warning_pct,automatic,effective_ms,placement_id) VALUES(COALESCE(?,0),?,?,?,?,?,?,?,?,?)`, args...)
		} else {
			result, err = s.db.ExecContext(ctx, `UPDATE trial_backup_retention SET keep_days=COALESCE(?,keep_days),backup_scope=?,revision=?,profile_sha256=?,actor_id=?,keep_count=?,warning_pct=?,automatic=?,effective_ms=?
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
			e.Details = auditDetails{Enabled: in.Automatic, Scope: in.Scope, Keep: in.Keep, Warning: in.Warning, Days: in.Days}
		}
	}
	v, err := s.loadRetention(ctx, p)
	if err != nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	if store, err := s.storage(); err == nil {
		defer store.close()
		v.Capacity, _ = archiveCapacity(store.writer)
		v.ArchiveBytes = archiveUsage(ctx, store.reader)
	}
	c.JSON(http.StatusOK, v)
}

// The Lite archive format is shared by entire sites and custom selections.
// Old manual Lite rows lack selection evidence. Never infer it from file size.
func (e historyEntry) backupCoverage() string {
	switch e.Mode {
	case "lite_site":
		if e.Scheduled > 0 && (e.Coverage == "" || e.Coverage == "full") {
			return "full"
		}
		if e.Scheduled == 0 && (e.Coverage == "full" || e.Coverage == "partial") {
			return e.Coverage
		}
	case "team", "selected":
		return "partial"
	}
	// An older non-Lite "all" archive cannot replace an entire Lite site.
	return ""
}

type retentionItem struct {
	Coverage  string `json:"backup_coverage"`
	Scheduled bool   `json:"scheduled"`
	ID        string `json:"id"`
	Name      string `json:"name,omitempty"`
	Started   int64  `json:"started_ms"`
	Bytes     int64  `json:"bytes"`
}
type retentionPlan struct {
	Full     int `json:"kept_full"`
	Partial  int `json:"kept_partial"`
	Unknown  int `json:"unknown_count"`
	Locked   int `json:"locked_count"`
	Recent   int `json:"recent_count"`
	cutoff   int64
	Count    int             `json:"count"`
	Bytes    int64           `json:"bytes"`
	Items    []retentionItem `json:"items"`
	More     bool            `json:"more"`
	Token    string          `json:"token"`
	retained []historyEntry
	remove   []historyEntry
}

func eligibleForRetention(e historyEntry, scope retentionScope) bool {
	if !e.Offsite.ready() || !scope.includes(e.Scheduled) {
		return false
	}
	switch e.Mode {
	case "lite_site":
		if !ciphertextDigest.MatchString(e.LiteDigest) {
			return false
		}
	case "team", "selected", "all":
		if e.Scheduled != 0 || e.LiteDigest != "" {
			return false
		}
	default:
		return false
	}
	return e.Kind == "backup" && e.Started > 0 && e.Started >= e.Scheduled && e.Finished >= e.Started &&
		e.Status == "succeeded" && e.Verified && taskID.MatchString(e.ID) && e.BackupID == e.ID && ciphertextDigest.MatchString(e.Digest) &&
		e.Bytes > 0 && (e.Archive == "" || e.Archive == "verified" || e.Archive == "present")
}

// Rows arrive newest first. Keep a prefix per coverage and a bounded
// window of the oldest eligible archives, regardless of history page size.
func (plan *retentionPlan) add(e historyEntry, keep int, scope retentionScope) {
	if !eligibleForRetention(e, scope) {
		return
	}
	plan.Count++
	if e.LockedBy != 0 {
		plan.Locked++
		return
	}
	kept := &plan.Full
	switch e.backupCoverage() {
	case "partial":
		kept = &plan.Partial
	case "full":
	default:
		plan.Unknown++
		return
	}
	if *kept < keep {
		(*kept)++
		plan.retained = append(plan.retained, e)
		return
	}
	if plan.cutoff != 0 && e.Finished > plan.cutoff {
		plan.Recent++
		return
	}
	if len(plan.remove) == retentionBatch {
		plan.More = true
		plan.remove = append(plan.remove[:0], plan.remove[1:]...)
	}
	plan.remove = append(plan.remove, e)
}

func (s *Service) retentionPreview(ctx context.Context, p trialEnvironment, keep, days int, revision string, scope retentionScope) (retentionPlan, error) {
	plan := retentionPlan{Items: []retentionItem{}}
	if days < 0 || days > maxKeepDays || !scope.valid() || keep < 1 || keep > 100 {
		return plan, errConfig
	}
	if days > 0 {
		plan.cutoff = time.Now().Add(-time.Duration(days) * 24 * time.Hour).UnixMilli()
	}
	placement := profilePlacementID(p)
	rows, err := s.db.QueryContext(ctx, `SELECT task_id,summary FROM trial_backup_history WHERE placement_id=?
 AND summary->>'$.kind'='backup' AND summary->>'$.status'='succeeded'
 AND COALESCE(summary->>'$.archive','') NOT IN ('deleted','deleting','changed')
 ORDER BY started_ms DESC,task_id DESC`, placement)
	if err != nil {
		return plan, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		var e historyEntry
		var id string
		if rows.Scan(&id, &raw) != nil || json.Unmarshal(raw, &e) != nil || e.ID != id {
			return plan, errReadback
		}
		plan.add(e, keep, scope)
	}
	if err := rows.Err(); err != nil {
		return plan, err
	}
	slices.Reverse(plan.remove)
	for _, e := range plan.remove {
		if e.Bytes > math.MaxInt64-plan.Bytes {
			return plan, errReadback
		}
		plan.Bytes += e.Bytes
		plan.Items = append(plan.Items, retentionItem{Coverage: e.backupCoverage(), Scheduled: e.Scheduled > 0, ID: e.ID, Name: e.Name, Started: e.Started, Bytes: e.Bytes})
	}
	raw, _ := json.Marshal([]any{retryFingerprint(p), revision, scope, keep, days, plan.Locked, plan.Recent, plan.Count, plan.Unknown, plan.retained, plan.remove})
	plan.Token = sourceMaterialSHA256(raw)
	return plan, nil
}

func (s *Service) previewRetention(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	p, _, ok := s.scheduleSource()
	if !ok {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	var in struct {
		Days     *int           `json:"keep_days"`
		Scope    retentionScope `json:"scope"`
		Keep     int            `json:"keep_count"`
		Revision string         `json:"revision"`
	}
	in.Scope = scheduledOnly
	if !readRetentionInput(c, &in) || !in.Scope.valid() || in.Days != nil && (*in.Days < 0 || *in.Days > maxKeepDays) || in.Keep < 1 || in.Keep > 100 {
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}
	ctx := c.Request.Context()
	v, err := s.loadRetention(ctx, p)
	if err != nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	if v.Revision != in.Revision {
		c.AbortWithStatus(http.StatusConflict)
		return
	}
	days := v.Days
	if in.Days != nil {
		days = *in.Days
	}
	plan, err := s.retentionPreview(ctx, p, in.Keep, days, v.Revision, in.Scope)
	if err != nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	c.JSON(http.StatusOK, plan)
}

// The API only accepts a preview token. No path, digest, actor or deletion
// list can be supplied by the caller.
func (s *Service) cleanupRetention(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	p, _, ok := s.scheduleSource()
	if !ok {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	var in struct {
		Token   string `json:"token"`
		Confirm bool   `json:"confirm_deletion"`
	}
	if !readRetentionInput(c, &in) || !in.Confirm || !ciphertextDigest.MatchString(in.Token) {
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}
	user := middleware.GetCurrentUser(c)
	if user == nil || !user.IsActive || user.Role != "admin" {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	count, result := s.executeRetention(c.Request.Context(), p, user.ID, in.Token, nil)
	if e := requestAudit(c); e != nil {
		e.Details.Count = &count
		if result != "complete" && count > 0 {
			e.Result = "partial"
		}
	}
	code := http.StatusOK
	if result != "complete" {
		code = http.StatusConflict
	}
	c.JSON(code, gin.H{"removed": count, "result": result})
}

func (s *Service) afterBackup(t Task) {
	p, placement, ok := s.scheduleSource()
	if !ok || placement != t.placement || (t.retryProfile != "" && retryFingerprint(p) != t.retryProfile) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	_, status := s.executeRetention(ctx, p, 0, "", &t)
	if status != "complete" && status != "disabled" {
		log.Printf("trial retention did not finish: %s", status)
	}
}

func (s *Service) executeRetention(ctx context.Context, p trialEnvironment, actor int, token string, trigger *Task) (int, string) {
	if !s.retentionMu.TryLock() {
		return 0, "busy"
	}
	defer s.retentionMu.Unlock()
	v, err := s.loadRetention(ctx, p)
	if err != nil {
		return 0, "unavailable"
	}
	if v.Revision == "" || v.Stale || trigger != nil && (!v.Automatic || !v.Scope.includes(trigger.Scheduled) || trigger.Started < v.effective) {
		return 0, "disabled"
	}
	placement := profilePlacementID(p)
	if trigger != nil {
		actor = v.actor
	}
	count, status := s.prune(ctx, p, v, actor, token, trigger)
	if status == "stale" {
		return count, status
	}
	recordCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := s.db.ExecContext(recordCtx, `UPDATE trial_backup_retention SET last_ms=?,last_count=?,last_result=?,automatic=IF(?='unauthorized',0,automatic)
 WHERE placement_id=? AND revision=?`, time.Now().UnixMilli(), count, status, status, placement, v.Revision); err != nil {
		return count, "unavailable"
	}
	return count, status
}

func (s *Service) prune(ctx context.Context, p trialEnvironment, v retentionPolicy, actor int, token string, trigger *Task) (int, string) {
	s.mu.Lock()
	if s.checking || s.task != nil && s.task.Status == "running" {
		s.mu.Unlock()
		return 0, "busy"
	}
	s.checking = true
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.checking = false; s.mu.Unlock() }()
	if !s.archiveMu.TryLock() {
		return 0, "busy"
	}
	defer s.archiveMu.Unlock()
	var admin bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE id=? AND role='admin' AND is_active=1)", actor).Scan(&admin); err != nil {
		return 0, "unavailable"
	}
	if !admin {
		return 0, "unauthorized"
	}
	plan, err := s.retentionPreview(ctx, p, v.Keep, v.Days, v.Revision, v.Scope)
	if err != nil {
		return 0, "unavailable"
	}
	if trigger != nil {
		if len(plan.retained) == 0 || plan.retained[0].ID != trigger.ID {
			return 0, "blocked"
		}
	} else if token == "" || token != plan.Token || len(plan.remove) == 0 {
		return 0, "stale"
	}
	if len(plan.remove) == 0 {
		return 0, "complete"
	}
	store, err := s.storage()
	if err != nil {
		return 0, "blocked"
	}
	defer store.close()
	// Re-read every retained payload. Missing or corrupt recent copies must
	// never justify deleting the last good older copy.
	for _, e := range plan.retained {
		if s.archiveState(ctx, e, true) != "verified" {
			return 0, "blocked"
		}
	}
	for i, e := range plan.remove {
		active, placement, ok := s.scheduleSource()
		if !ok || retryFingerprint(active) != v.profile || ctx.Err() != nil {
			return i, "blocked"
		}
		err := s.removeHistoryArchive(ctx, store, e, placement, actor)
		outcome := "succeeded"
		if err != nil {
			outcome = "failed"
		}
		s.appendAudit(placement, auditEvent{Actor: actor, Action: "prune", Object: e.ID, Result: outcome, Automatic: trigger != nil})
		if err != nil {
			return i, "blocked"
		}
	}
	return len(plan.remove), "complete"
}
