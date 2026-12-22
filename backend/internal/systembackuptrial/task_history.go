package systembackuptrial

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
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
	local := p.Source
	if p.Side == "target" {
		local = p.Target
	}
	raw, _ := json.Marshal([]string{p.Side, local.Cluster, local.Namespace, local.ArtifactClaim})
	return sourceMaterialSHA256(raw)
}

type historyEntry struct {
	Name       string            `json:"name,omitempty"`
	Notes      string            `json:"notes,omitempty"`
	DeletedBy  int               `json:"deleted_by,omitempty"`
	DeletedAt  int64             `json:"deleted_ms,omitempty"`
	RetryOf    string            `json:"retry_of,omitempty"`
	Retryable  bool              `json:"retryable,omitempty"`
	Progress   WorkspaceProgress `json:"progress"`
	ID         string            `json:"id"`
	BackupID   string            `json:"backup_id,omitempty"`
	Kind       string            `json:"kind"`
	Mode       string            `json:"backup_mode,omitempty"`
	Started    int64             `json:"started_ms"`
	Finished   int64             `json:"finished_ms,omitempty"`
	Actor      int               `json:"actor_id"`
	Stage      string            `json:"stage"`
	Status     string            `json:"status"`
	Error      string            `json:"error,omitempty"`
	Verified   bool              `json:"readback_verified"`
	Counts     map[string]int    `json:"counts,omitempty"`
	Digest     string            `json:"ciphertext_sha256,omitempty"`
	Bytes      int64             `json:"archive_bytes,omitempty"`
	Archive    string            `json:"archive,omitempty"`
	LiteDigest string            `json:"lite_sha256,omitempty"`
}

func historySummary(t Task) historyEntry {
	return historyEntry{RetryOf: t.RetryOf, Progress: t.Progress, ID: t.ID, BackupID: t.BackupID, Kind: t.Kind, Mode: t.BackupMode, Started: t.Started, Finished: t.Finished, Actor: t.Actor,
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
	if t.Status == "failed" {
		if t.Kind == "backup" && len(t.retryRequest) > 0 {
			payload, _ = s.sealRetry(t)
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
		if e.Status == "running" {
			s.mu.Lock()
			active := s.task != nil && s.task.ID == e.ID && s.task.Status == "running"
			s.mu.Unlock()
			if !active {
				e.Status = "unknown"
			}
		}
		if e.Archive == "deleted" || e.Archive == "deleting" {
			continue
		}
		if e.Kind == "backup" && e.Status == "succeeded" && e.Verified && e.ID == e.BackupID {
			verify := c.Request.Method == http.MethodPost
			state := s.archiveState(c.Request.Context(), *e, verify)
			// A quick size check cannot clear a previous digest failure.
			if !verify && state == "present" && e.Archive == "changed" {
				state = "changed"
			}
			if verify && (state == "changed" || state == "verified") {
				if _, err := s.db.ExecContext(c.Request.Context(), "UPDATE trial_backup_history SET summary=JSON_SET(summary,'$.archive',?) WHERE placement_id=? AND task_id=? AND COALESCE(summary->>'$.archive','') NOT IN ('deleting','deleted')", state, placement, e.ID); err != nil {
					c.AbortWithStatus(http.StatusServiceUnavailable)
					return
				}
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
