package systembackuptrial

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"time"

	"clawreef/internal/middleware"
	"github.com/gin-gonic/gin"
)

// Only server-selected fields are persisted. In particular, never serialize
// a request, URL, ticket, digest, filename, user-entered note or raw error.
type auditDetails struct {
	Enabled *bool          `json:"enabled,omitempty"`
	Time    string         `json:"time,omitempty"`
	Weekday *int           `json:"weekday,omitempty"`
	Scope   retentionScope `json:"scope,omitempty"`
	Keep    int            `json:"keep,omitempty"`
	Days    *int           `json:"days,omitempty"`
	Warning int            `json:"warning,omitempty"`
	Count   *int           `json:"count,omitempty"`
}

type auditEvent struct {
	Seq       int64        `json:"seq,string"`
	At        int64        `json:"at_ms"`
	Actor     int          `json:"actor_id"`
	Action    string       `json:"action"`
	Result    string       `json:"result"`
	Object    string       `json:"object_id,omitempty"`
	Automatic bool         `json:"automatic"`
	Details   auditDetails `json:"details"`
}

const auditInsert = `INSERT INTO trial_backup_audit
 (placement_id,event_ms,actor_id,action_name,outcome,object_id,automated,details)
 VALUES(?,?,?,?,?,?,?,?)`

func (s *Service) appendAudit(placement string, e auditEvent) {
	if s.db == nil || placement == "" || e.Actor <= 0 {
		return
	}
	if !taskID.MatchString(e.Object) {
		e.Object = ""
	}
	e.At = time.Now().UnixMilli()
	details, err := json.Marshal(e.Details)
	if err == nil {
		// A client can disconnect midway through an export. Keep the write
		// bounded and independent of the request cancellation.
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, err = s.db.ExecContext(ctx, auditInsert, placement, e.At, e.Actor, e.Action, e.Result, e.Object, e.Automatic, details)
	}
	if err != nil {
		// An already streamed download or completed removal cannot be rolled back.
		raw, _ := json.Marshal(e)
		log.Printf("trial backup audit persistence failed placement=%s event=%s", placement, raw)
	}
}

const auditContextKey = "trial.audit"

func requestAudit(c *gin.Context) *auditEvent {
	if v, ok := c.Get(auditContextKey); ok {
		return v.(*auditEvent)
	}
	return nil
}

func (s *Service) audited(action string, handler gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		actor := 0
		if user := middleware.GetCurrentUser(c); user != nil {
			actor = user.ID
		}
		s.auditRequest(c, action, actor, handler)
	}
}

func (s *Service) auditRequest(c *gin.Context, action string, actor int, handler gin.HandlerFunc) {
	placement := s.placementID()
	e := &auditEvent{Actor: actor, Action: action, Object: c.Param("id")}
	c.Set(auditContextKey, e)
	handler(c)
	// Accepted tasks record their own lifecycle, including scheduled work.
	if e.Result == "delegated" {
		return
	}
	if e.Result == "" {
		switch status := c.Writer.Status(); {
		case status == http.StatusAccepted:
			e.Result = "accepted"
		case status >= 200 && status < 300:
			e.Result = "succeeded"
		case status >= 400 && status < 500:
			e.Result = "rejected"
		default:
			e.Result = "failed"
		}
	}
	s.appendAudit(placement, *e)
}

func (s *Service) auditTask(t Task) {
	object := t.BackupID
	if object == "" {
		object = t.ID
	}
	action := t.Kind
	if t.RetryOf != "" {
		action = "retry"
	}
	s.appendAudit(t.placement, auditEvent{Actor: t.Actor, Action: action, Object: object, Result: t.Status, Automatic: t.Scheduled > 0})
}

// Keyset pagination keeps subsequent pages stable as new actions arrive.
var auditFilters = map[string]string{
	"":         "",
	"download": " AND action_name='download'",
	"delete":   " AND action_name IN ('delete','cleanup','prune','delete_import')",
	"restore":  " AND action_name IN ('restore','import','offsite_import','activate','reset_restore','verify_import','delete_import','archive_check','archive_resume','archive_cleanup')",
	"policy":   " AND action_name IN ('schedule','retention','verification_plan','offsite_test','offsite_save','offsite_retention')",
}

func (s *Service) auditHistory(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	placement := s.placementID()
	if placement == "" || s.db == nil || s.value("RUNTIME_BACKUP_ID") != "" {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	filter, ok := auditFilters[c.Query("filter")]
	if !ok {
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}
	query := `SELECT seq,event_ms,actor_id,action_name,outcome,object_id,automated,details
 FROM trial_backup_audit WHERE placement_id=?` + filter
	args := []any{placement}
	if raw, present := c.GetQuery("before"); present {
		before, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || before <= 0 {
			c.AbortWithStatus(http.StatusBadRequest)
			return
		}
		query += " AND seq<?"
		args = append(args, before)
	}
	const size = 10
	rows, err := s.db.QueryContext(c.Request.Context(), query+" ORDER BY seq DESC LIMIT 11", args...)
	if err != nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	defer rows.Close()
	items := make([]auditEvent, 0, size)
	more := false
	for rows.Next() {
		if len(items) == size {
			more = true
			break
		}
		var e auditEvent
		var raw []byte
		if rows.Scan(&e.Seq, &e.At, &e.Actor, &e.Action, &e.Result, &e.Object, &e.Automatic, &raw) != nil || json.Unmarshal(raw, &e.Details) != nil {
			c.AbortWithStatus(http.StatusServiceUnavailable)
			return
		}
		items = append(items, e)
	}
	if rows.Err() != nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "more": more})
}
