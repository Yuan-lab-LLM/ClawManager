package systembackuptrial

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"clawreef/internal/middleware"
	"clawreef/internal/repository"
	"github.com/gin-gonic/gin"
)

type review struct {
	InstanceID int    `json:"instance_id"`
	Item       string `json:"item"`
	ReviewerID int    `json:"reviewer_id"`
	CheckedMS  int64  `json:"checked_ms"`
}

func (s *Service) reviews(ctx context.Context, backup string, user int, all bool) ([]review, error) {
	query := "SELECT instance_id,item,reviewer_id,checked_ms FROM trial_restore_checks WHERE run_id=? AND backup_id=?"
	args := []any{s.runtimeResultID, backup}
	if !all {
		query += " AND reviewer_id=?"
		args = append(args, user)
	}
	rows, err := s.db.QueryContext(ctx, query+" ORDER BY instance_id,item,reviewer_id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []review{}
	for rows.Next() {
		var r review
		if err := rows.Scan(&r.InstanceID, &r.Item, &r.ReviewerID, &r.CheckedMS); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) canReview(user int, admin bool, id int, item string) bool {
	for _, instance := range s.runtimeResult {
		if instance.ID == id && (admin || instance.UserID == user) {
			return item == "history" && (len(instance.Sessions) > 0 || instance.SiteWorkspace) || item == "workspace" && (instance.WorkspacePath != "" || instance.SiteWorkspace)
		}
	}
	return false
}

func (s *Service) registerAcceptance(api *gin.RouterGroup, users repository.UserRepository, backup string) {
	group := api.Group("/trial-runtime", middleware.Auth(), middleware.SetUserInfo(users), func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		u := middleware.GetCurrentUser(c)
		if u == nil || !u.IsActive {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		if s.db == nil || !ciphertextDigest.MatchString(s.runtimeResultID) {
			c.AbortWithStatus(http.StatusServiceUnavailable)
		}
	})
	group.PUT("/checks", func(c *gin.Context) {
		user := middleware.GetCurrentUser(c)
		var input struct {
			Run     string `json:"restore_run_id"`
			ID      int    `json:"instance_id"`
			Item    string `json:"item"`
			Checked *bool  `json:"checked"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 1024))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF || input.Checked == nil {
			c.AbortWithStatus(http.StatusBadRequest)
			return
		}
		if input.Run != s.runtimeResultID {
			c.AbortWithStatus(http.StatusConflict)
			return
		}
		if !s.canReview(user.ID, user.Role == "admin", input.ID, input.Item) {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		if err := s.saveReview(c.Request.Context(), backup, user.ID, input.ID, input.Item, *input.Checked); err != nil {
			c.AbortWithStatus(http.StatusServiceUnavailable)
			return
		}
		c.Status(http.StatusNoContent)
	})
	group.GET("/report", func(c *gin.Context) {
		user := middleware.GetCurrentUser(c)
		if c.Query("restore_run_id") != s.runtimeResultID {
			c.AbortWithStatus(http.StatusConflict)
			return
		}
		admin := user.Role == "admin"
		checks, err := s.reviews(c.Request.Context(), backup, user.ID, admin)
		if err != nil {
			c.AbortWithStatus(http.StatusServiceUnavailable)
			return
		}
		states := map[int]string{}
		query := "SELECT id,status FROM instances"
		var args []any
		if !admin {
			query += " WHERE user_id=?"
			args = append(args, user.ID)
		}
		rows, err := s.db.QueryContext(c.Request.Context(), query, args...)
		if err != nil {
			c.AbortWithStatus(http.StatusServiceUnavailable)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var id int
			var state string
			if rows.Scan(&id, &state) != nil {
				c.AbortWithStatus(http.StatusServiceUnavailable)
				return
			}
			states[id] = state
		}
		if rows.Err() != nil {
			c.AbortWithStatus(http.StatusServiceUnavailable)
			return
		}
		instances := []gin.H{}
		for _, item := range s.runtimeResult {
			if !admin && item.UserID != user.ID {
				continue
			}
			state := states[item.ID]
			if state == "" {
				state = "unknown"
			}
			row := gin.H{
				"instance_id": item.ID, "runtime": item.Runtime, "mode": item.Mode, "current_status": state,
				"has_workspace": item.WorkspacePath != "" || item.SiteWorkspace, "site_workspace": item.SiteWorkspace,
			}
			if !item.SiteWorkspace {
				row["indexed_sessions"] = len(item.Sessions)
				if item.WorkspacePath != "" {
					row["workspace_entries"] = item.WorkspaceEntries
				}
			}
			instances = append(instances, row)
		}
		teams := []int{}
		for _, team := range s.runtimeTeams {
			if admin || team.UserID == user.ID {
				teams = append(teams, team.ID)
			}
		}
		if team := s.runtimeTeam; team != nil && (admin || team.UserID == user.ID) {
			teams = append(teams, team.ID)
		}
		report := gin.H{"backup_id": backup, "restore_run_id": s.runtimeResultID, "generated_at": time.Now().UTC(), "reviewer_id": user.ID,
			"runtime_admitted": true, "instances": instances, "teams": teams, "checks": checks}
		if admin {
			report["verified_manifest_counts"] = s.runtimeCounts
		}
		if task := s.value("RESTORE_TASK_ID"); taskID.MatchString(task) {
			report["restore_task_id"] = task
		}
		c.Header("Content-Disposition", "attachment; filename=restore-"+backup+".json")
		c.JSON(http.StatusOK, report)
	})
}

func (s *Service) saveReview(ctx context.Context, backup string, reviewer, instance int, item string, checked bool) error {
	args := []any{s.runtimeResultID, backup, reviewer, instance, item}
	query := "DELETE FROM trial_restore_checks WHERE run_id=? AND backup_id=? AND reviewer_id=? AND instance_id=? AND item=?"
	if checked {
		query = `INSERT INTO trial_restore_checks(run_id,backup_id,reviewer_id,instance_id,item,checked_ms)
 VALUES(?,?,?,?,?,?) ON DUPLICATE KEY UPDATE checked_ms=?`
		now := time.Now().UnixMilli()
		args = append(args, now, now)
	}
	_, err := s.db.ExecContext(ctx, query, args...)
	return err
}
