package systembackuptrial

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	staging "clawreef/internal/systembackuptrial/envelope"
	"github.com/gin-gonic/gin"
)

// The management database is separate from the read-only capture connection.
// History is descriptive only and never authorizes runtime activation.
func (s *Service) placementID() string {
	p, err := s.environmentProfile()
	if err != nil {
		return ""
	}
	return profilePlacementID(p)
}

func profilePlacementID(p trialEnvironment) string {
	local := p.Source
	if p.Side == "target" {
		local = p.Target
	}
	raw, _ := json.Marshal([]string{p.Side, local.Cluster, local.Namespace, local.ArtifactClaim})
	return sourceMaterialSHA256(raw)
}

type historyEntry struct {
	Offsite       *offsiteCopy      `json:"offsite,omitempty"`
	LiveWorkspace bool              `json:"live_workspace,omitempty"`
	Checks        []restoreCheck    `json:"restore_checks,omitempty"`
	Checked       int64             `json:"checked_ms,omitempty"`
	CheckResult   string            `json:"check_result,omitempty"`
	LockedBy      int               `json:"locked_by,omitempty"`
	LockRevision  string            `json:"lock_revision,omitempty"`
	Scheduled     int64             `json:"scheduled_ms,omitempty"`
	Name          string            `json:"name,omitempty"`
	Notes         string            `json:"notes,omitempty"`
	DeletedBy     int               `json:"deleted_by,omitempty"`
	DeletedAt     int64             `json:"deleted_ms,omitempty"`
	RetryOf       string            `json:"retry_of,omitempty"`
	Retryable     bool              `json:"retryable,omitempty"`
	Progress      WorkspaceProgress `json:"progress"`
	ID            string            `json:"id"`
	BackupID      string            `json:"backup_id,omitempty"`
	Kind          string            `json:"kind"`
	Coverage      string            `json:"backup_coverage,omitempty"`
	Mode          string            `json:"backup_mode,omitempty"`
	Started       int64             `json:"started_ms"`
	Finished      int64             `json:"finished_ms,omitempty"`
	Actor         int               `json:"actor_id"`
	Stage         string            `json:"stage"`
	Status        string            `json:"status"`
	Error         string            `json:"error,omitempty"`
	Verified      bool              `json:"readback_verified"`
	Counts        map[string]int    `json:"counts,omitempty"`
	Digest        string            `json:"ciphertext_sha256,omitempty"`
	Bytes         int64             `json:"archive_bytes,omitempty"`
	Archive       string            `json:"archive,omitempty"`
	LiteDigest    string            `json:"lite_sha256,omitempty"`
}

func historySummary(t Task) historyEntry {
	var coverage string
	if t.Kind == "backup" && t.BackupMode == "lite_site" {
		coverage = "full"
		if t.selection != nil && t.selection.Mode != "all" {
			coverage = "partial"
		}
	}
	return historyEntry{Offsite: t.Offsite, LiveWorkspace: t.LiveWorkspace, Coverage: coverage, Checks: t.Checks, Scheduled: t.Scheduled, RetryOf: t.RetryOf, Progress: t.Progress, ID: t.ID, BackupID: t.BackupID, Kind: t.Kind, Mode: t.BackupMode, Started: t.Started, Finished: t.Finished, Actor: t.Actor,
		Stage: t.Stage, Status: t.Status, Error: t.Error, Verified: t.Readback, Counts: t.Counts, Digest: t.CiphertextSHA256, Bytes: t.ArchiveBytes, LiteDigest: t.liteDigest}
}

func (s *Service) record(t Task) error {
	if s.db == nil || t.placement == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	entry := historySummary(t)
	var payload []byte
	if t.Status == "running" || t.Status == "failed" {
		if t.Kind == "backup" {
			payload = t.retryPayload
			entry.Retryable = len(payload) > 0
		}
		if t.Kind == "restore" {
			if entry.Digest == "" {
				entry.Digest = t.expectedCiphertextSHA256
			}
			entry.Retryable = taskID.MatchString(entry.BackupID) && ciphertextDigest.MatchString(entry.Digest)
		}
	}
	data, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO trial_backup_history (task_id,placement_id,started_ms,summary,retry_payload)
 VALUES(?,?,?,?,?) ON DUPLICATE KEY UPDATE summary=?, retry_payload=?`, t.ID, t.placement, t.Started, data, payload, data, payload)
	return err
}

// The active task only lives in this process. A stored running row without
// a matching active task is unresolved, never a successful or failed restore.
func (s *Service) activeHistoryTask() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.task != nil && s.task.Status == "running" {
		return s.task.ID
	}
	return ""
}

const unresolvedRecord = "summary->>'$.status' IN ('running','unknown') AND task_id<>?"

func (s *Service) history(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	placement := s.placementID()
	if placement == "" || s.db == nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	page, err := strconv.Atoi(c.DefaultQuery("page", "1"))
	id := c.Param("id")
	if err != nil || page < 1 || page > 1000000 || (id != "" && !taskID.MatchString(id)) {
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}
	const size = 10
	query := "SELECT summary FROM trial_backup_history WHERE placement_id=?"
	args := []any{placement}
	result, q := c.Query("result"), strings.ToLower(strings.TrimSpace(c.Query("q")))
	if result != "" || q != "" {
		_, target, ok := s.importTarget()
		if !ok || target != placement || c.Request.Method != http.MethodGet || id != "" || c.Query("filter") != "" ||
			len(q) > 32 || strings.Trim(q, "0123456789abcdef") != "" {
			c.AbortWithStatus(http.StatusBadRequest)
			return
		}
		switch result {
		case "":
		case "succeeded", "failed":
			query += " AND summary->>'$.kind'='restore' AND summary->>'$.status'=?"
			args = append(args, result)
		case "unknown":
			query += " AND summary->>'$.kind'='restore' AND " + unresolvedRecord
			args = append(args, s.activeHistoryTask())
		case "reset":
			query += " AND summary->>'$.kind'='reset_restore'"
		default:
			c.AbortWithStatus(http.StatusBadRequest)
			return
		}
		if q != "" {
			query += " AND (LOCATE(?,task_id)>0 OR LOCATE(?,summary->>'$.backup_id')>0)"
			args = append(args, q, q)
		}
	}
	if filter := c.Query("filter"); filter != "" {
		predicate, values, valid := overviewFilter(filter, time.Now())
		if filter == "unknown" {
			predicate, values, valid = unresolvedRecord, []any{s.activeHistoryTask()}, true
		}
		if !valid || id != "" || c.Request.Method != http.MethodGet || s.overviewSource() != placement {
			c.AbortWithStatus(http.StatusBadRequest)
			return
		}
		query += " AND " + backupRecord + " AND " + predicate
		args = append(args, values...)
	}
	if id != "" {
		query += " AND task_id=?"
		args = append(args, id)
	}
	query += " ORDER BY started_ms DESC,task_id DESC LIMIT ? OFFSET ?"
	rows, err := s.db.QueryContext(c.Request.Context(), query, append(args, size+1, (page-1)*size)...)
	if err != nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	defer rows.Close()
	entries := []historyEntry{}
	for rows.Next() {
		var raw []byte
		var entry historyEntry
		if rows.Scan(&raw) != nil || json.Unmarshal(raw, &entry) != nil || !taskID.MatchString(entry.ID) {
			c.AbortWithStatus(http.StatusInternalServerError)
			return
		}
		entries = append(entries, entry)
	}
	if rows.Err() != nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	more := len(entries) > size
	if more {
		entries = entries[:size]
	}
	for i := range entries {
		e := &entries[i]
		if e.Status == "running" || e.Status == "unknown" {
			if s.activeHistoryTask() == e.ID {
				e.Status, e.Retryable = "running", false
			} else {
				e.Status = "unknown"
				if e.Kind == "restore" {
					e.Retryable = taskID.MatchString(e.BackupID) && ciphertextDigest.MatchString(e.Digest)
				}
			}
		}
		if e.Archive == "deleted" || e.Archive == "deleting" {
			continue
		}
		if e.Kind == "backup" && e.Status == "succeeded" && e.Verified && e.ID == e.BackupID {
			if c.Request.Method == http.MethodPost {
				if err := s.checkArchive(c.Request.Context(), placement, e); err != nil {
					if errors.Is(err, errCheckBusy) {
						c.AbortWithStatus(http.StatusConflict)
					} else {
						c.AbortWithStatus(http.StatusServiceUnavailable)
					}
					return
				}
				if audit := requestAudit(c); audit != nil && e.Archive != "verified" {
					audit.Result = "issues"
				}
				continue
			}
			state := s.archiveState(c.Request.Context(), *e, false)
			// Only a full check can clear a previous failure.
			if state == "present" && (e.Archive == "changed" || e.Archive == "unavailable") {
				state = e.Archive
			}
			e.Archive = state
		}
	}
	if id != "" {
		if len(entries) == 0 {
			c.AbortWithStatus(http.StatusNotFound)
			return
		}
		c.JSON(http.StatusOK, entries[0])
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": entries, "more": more})
}

func (s *Service) archiveState(ctx context.Context, e historyEntry, verify bool) string {
	profile, err := s.environmentProfile()
	if err != nil || profile.Side != "source" || !taskID.MatchString(e.ID) {
		return "unavailable"
	}
	root, err := s.readerRoot()
	if err != nil {
		return "unavailable"
	}
	defer root.Close()
	a, err := (storage{reader: root}).metadata(e.ID)
	if errors.Is(err, errReadback) {
		return "changed"
	}
	if err != nil {
		return "unavailable"
	}
	if !newDeliveryHandoff(profile, e.ID, e.Digest).matchesArtifact(a, profile) || (a.Lite != nil) != (e.Mode == "lite_site") {
		return "changed"
	}
	parts := []staging.Receipt{a.Receipt}
	if a.Lite != nil {
		if a.Lite.SHA256 != e.LiteDigest {
			return "changed"
		}
		parts = append(parts, *a.Lite)
	}
	for _, part := range parts {
		info, err := root.Lstat(part.Name)
		if err != nil {
			return "unavailable"
		}
		if !info.Mode().IsRegular() || info.Size() != part.Size {
			return "changed"
		}
		if verify {
			file, err := staging.OpenFile(ctx, root, part)
			if err != nil {
				if ctx.Err() != nil {
					return "unavailable"
				}
				return "changed"
			}
			file.Close()
		}
	}
	if verify {
		return "verified"
	}
	return "present"
}
