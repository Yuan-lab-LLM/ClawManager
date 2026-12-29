package systembackuptrial

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"clawreef/internal/middleware"
	staging "clawreef/internal/systembackuptrial/envelope"
	"github.com/gin-gonic/gin"
)

func retryFingerprint(p trialEnvironment) string {
	raw, _ := json.Marshal(p)
	return sourceMaterialSHA256(raw)
}

func (s *Service) retryCipher(id string) (cipher.AEAD, error) {
	master, err := s.key()
	if err != nil {
		return nil, err
	}
	defer clear(master)
	key := taskKey(master, "retry:"+id)
	defer clear(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (s *Service) sealRetry(t Task) ([]byte, error) {
	a, err := s.retryCipher(t.ID)
	if err != nil {
		return nil, err
	}
	return a.Seal(nil, nil, t.retryRequest, []byte(t.placement+t.retryProfile)), nil
}

func (s *Service) historyItem(c *gin.Context) (historyEntry, []byte, string, bool) {
	return s.loadHistoryItem(c, false)
}

func (s *Service) loadHistoryItem(c *gin.Context, allowInterruptedBackup bool) (historyEntry, []byte, string, bool) {
	placement, id := s.placementID(), c.Param("id")
	var e historyEntry
	var raw, payload []byte
	if s.db == nil || placement == "" || !taskID.MatchString(id) {
		c.AbortWithStatus(http.StatusBadRequest)
		return e, nil, "", false
	}
	// A running job can finish while its previous checkpoint is being read.
	// Reject retries that raced that transition, even if the old row still says running.
	if allowInterruptedBackup && s.activeHistoryTask() == id {
		c.AbortWithStatus(http.StatusConflict)
		return e, nil, "", false
	}
	err := s.db.QueryRowContext(c.Request.Context(), "SELECT summary,retry_payload FROM trial_backup_history WHERE placement_id=? AND task_id=?", placement, id).Scan(&raw, &payload)
	if err != nil || json.Unmarshal(raw, &e) != nil || e.ID != id {
		c.AbortWithStatus(http.StatusConflict)
		return e, nil, "", false
	}
	if allowInterruptedBackup && e.Kind == "backup" && e.Finished == 0 && (e.Status == "running" || e.Status == "unknown") && s.activeHistoryTask() != id {
		e.Status = "unknown"
	} else if e.Finished == 0 || e.Status == "running" || e.Status == "unknown" {
		c.AbortWithStatus(http.StatusConflict)
		return e, nil, "", false
	}
	return e, payload, placement, true
}

// Re-enter normal admission, including scope validation, readiness and task exclusion.
func (s *Service) retryBackup(c *gin.Context) {
	e, payload, placement, ok := s.loadHistoryItem(c, true)
	if !ok {
		return
	}
	p, err := s.environmentProfile()
	if err != nil || p.Side != "source" || e.Kind != "backup" || (e.Status != "failed" && e.Status != "unknown") || !e.Retryable || len(payload) == 0 {
		c.AbortWithStatus(http.StatusConflict)
		return
	}
	a, err := s.retryCipher(e.ID)
	if err != nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	fingerprint := retryFingerprint(p)
	raw, err := a.Open(nil, nil, payload, []byte(placement+fingerprint))
	if err != nil || len(raw) == 0 {
		c.AbortWithStatus(http.StatusConflict)
		return
	}
	defer clear(raw)
	c.Set("trialLiveWorkspace", e.Scheduled != 0 || e.LiveWorkspace)
	c.Set("trialRetryOf", e.ID)
	c.Set("trialRetryProfile", fingerprint)
	c.Request.Body = io.NopCloser(bytes.NewReader(raw))
	s.handleBackupRequest(false)(c)
}

func (s *Service) editHistory(c *gin.Context) {
	e, _, placement, ok := s.historyItem(c)
	if !ok {
		return
	}
	var input struct {
		Name  *string `json:"name"`
		Notes *string `json:"notes"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8192)
	if c.ShouldBindJSON(&input) != nil || input.Name == nil || input.Notes == nil || utf8.RuneCountInString(*input.Name) > 80 || utf8.RuneCountInString(*input.Notes) > 500 || strings.ContainsAny(*input.Name, "\r\n") {
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}
	_, err := s.db.ExecContext(c.Request.Context(), "UPDATE trial_backup_history SET summary=JSON_SET(summary,'$.name',?,'$.notes',?) WHERE placement_id=? AND task_id=?", strings.TrimSpace(*input.Name), strings.TrimSpace(*input.Notes), placement, e.ID)
	if err != nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	c.Status(http.StatusNoContent)
}

// Claim the same archive state as deletion. The revision prevents a stale
// unlock from undoing a later administrator's lock.
func (s *Service) lockArchive(c *gin.Context) {
	var in struct {
		Locked   *bool  `json:"locked"`
		Revision string `json:"revision"`
	}
	if !readRetentionInput(c, &in) || in.Locked == nil || (in.Revision != "" && !taskID.MatchString(in.Revision)) {
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}
	if audit := requestAudit(c); audit != nil && !*in.Locked {
		audit.Action = "unlock"
	}
	if !s.archiveMu.TryLock() {
		c.AbortWithStatus(http.StatusConflict)
		return
	}
	defer s.archiveMu.Unlock()
	e, _, placement, ok := s.historyItem(c)
	if !ok {
		return
	}
	user := middleware.GetCurrentUser(c)
	p, err := s.environmentProfile()
	if err != nil || p.Side != "source" || user == nil || user.ID <= 0 || user.Role != "admin" || !user.IsActive ||
		e.Kind != "backup" || e.Status != "succeeded" || !e.Verified || e.ID != e.BackupID || e.Archive == "deleted" || e.Archive == "deleting" ||
		!ciphertextDigest.MatchString(e.Digest) || c.GetHeader("If-Match") != "\""+e.Digest+"\"" ||
		e.LockRevision != in.Revision || (e.LockedBy != 0) == *in.Locked {
		c.AbortWithStatus(http.StatusConflict)
		return
	}
	actor := 0
	if *in.Locked {
		actor = user.ID
	}
	rev := newID()
	result, err := s.db.ExecContext(c.Request.Context(), `UPDATE trial_backup_history
 SET summary=JSON_SET(summary,'$.locked_by',?,'$.lock_revision',?)
 WHERE placement_id=? AND task_id=? AND COALESCE(summary->>'$.lock_revision','')=?
 AND COALESCE(summary->>'$.archive','') NOT IN ('deleting','deleted')`, actor, rev, placement, e.ID, e.LockRevision)
	if err != nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		c.AbortWithStatus(http.StatusConflict)
		return
	}
	c.JSON(http.StatusOK, gin.H{"locked_by": actor, "lock_revision": rev})
}

// Single-file deletion bypasses retention, so independently verify another
// complete backup of the same format while holding the archive write lock.
func (s *Service) hasOtherFull(ctx context.Context, placement string, target historyEntry) (bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT task_id,summary FROM trial_backup_history WHERE placement_id=?
 AND summary->>'$.kind'='backup' AND summary->>'$.status'='succeeded'
 AND summary->>'$.backup_mode'=? AND task_id<>?
 ORDER BY started_ms DESC,task_id DESC`, placement, target.Mode, target.ID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		var e historyEntry
		var id string
		if rows.Scan(&id, &raw) != nil || json.Unmarshal(raw, &e) != nil || e.ID != id {
			return false, errReadback
		}
		if e.ID != target.ID && e.Mode == target.Mode && (e.backupCoverage() == "full" || e.Mode == "all") && eligibleForRetention(e, allBackups) && s.archiveState(ctx, e, true) == "verified" {
			return true, nil
		}
	}
	return false, rows.Err()
}

func (s *Service) deleteArchive(c *gin.Context) {
	s.mu.Lock()
	if s.checking || s.task != nil && s.task.Status == "running" {
		s.mu.Unlock()
		c.AbortWithStatus(http.StatusConflict)
		return
	}
	s.checking = true
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.checking = false; s.mu.Unlock() }()
	e, _, placement, ok := s.historyItem(c)
	if !ok {
		return
	}
	user := middleware.GetCurrentUser(c)
	profile, err := s.environmentProfile()
	if err != nil || profile.Side != "source" || user == nil || e.LockedBy != 0 || e.Kind != "backup" || e.Status != "succeeded" || !e.Verified || e.ID != e.BackupID || e.Archive == "deleted" || !ciphertextDigest.MatchString(e.Digest) || c.GetHeader("If-Match") != "\""+e.Digest+"\"" {
		c.AbortWithStatus(http.StatusConflict)
		return
	}
	if !s.archiveMu.TryLock() {
		c.AbortWithStatus(http.StatusConflict)
		return
	}
	defer s.archiveMu.Unlock()
	ctx := c.Request.Context()
	store, err := s.storage()
	if err != nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	defer store.close()
	if e.Archive != "deleting" && e.backupCoverage() != "partial" {
		other, err := s.hasOtherFull(ctx, placement, e)
		if err != nil {
			c.AbortWithStatus(http.StatusServiceUnavailable)
			return
		}
		if !other {
			c.AbortWithStatusJSON(http.StatusConflict, gin.H{"code": "another_full_backup_required"})
			return
		}
	}
	if err := s.removeHistoryArchive(ctx, store, e, placement, user.ID); err != nil {
		if errors.Is(err, errConfig) {
			c.AbortWithStatus(http.StatusServiceUnavailable)
		} else {
			c.AbortWithStatus(http.StatusConflict)
		}
		return
	}
	c.Status(http.StatusNoContent)
}

func (s *Service) removeHistoryArchive(ctx context.Context, store storage, e historyEntry, placement string, actor int) error {
	if e.LockedBy != 0 || !s.offsiteAvailable(ctx, e) {
		return errReadback
	}
	var err error
	if e.Archive != "deleting" {
		if s.archiveState(ctx, e, true) != "verified" {
			return errReadback
		}
		result, err := s.db.ExecContext(ctx, "UPDATE trial_backup_history SET summary=JSON_SET(summary,'$.archive','deleting','$.deleted_by',?) WHERE placement_id=? AND task_id=? AND COALESCE(summary->>'$.archive','') NOT IN ('deleting','deleted') AND COALESCE(summary->>'$.locked_by','0')='0' AND COALESCE(summary->>'$.lock_revision','')=?", actor, placement, e.ID, e.LockRevision)
		if err != nil {
			return errConfig
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return errReadback
		}
	}
	s.mu.Lock()
	if s.task != nil && s.task.ID == e.ID {
		t := *s.task
		t.ArchiveDeleted = true
		s.publishLocked(t)
	}
	s.mu.Unlock()
	if err = store.removeArchive(ctx, e); err != nil {
		return errReadback
	}
	_, err = s.db.ExecContext(ctx, "UPDATE trial_backup_history SET summary=JSON_SET(summary,'$.archive','deleted','$.deleted_ms',?) WHERE placement_id=? AND task_id=?", time.Now().UnixMilli(), placement, e.ID)
	if err != nil {
		return errConfig
	}
	return nil
}

// Remove only server-derived names. Leave the receipt until both payloads
// are gone so an interrupted deletion can verify every remaining file.
func (store storage) removeArchive(ctx context.Context, e historyEntry) error {
	if !taskID.MatchString(e.ID) {
		return errReadback
	}
	parts := []staging.Receipt{{Name: binding(e.ID).Path, SHA256: e.Digest}}
	if e.Mode == "lite_site" {
		parts = append(parts, staging.Receipt{Name: liteBinding(e.ID).Path, SHA256: e.LiteDigest})
	}
	parts = append(parts, staging.Receipt{Name: e.ID + ".receipt"})
	for i, part := range parts {
		info, err := store.reader.Lstat(part.Name)
		other, werr := store.writer.Lstat(part.Name)
		if errors.Is(err, os.ErrNotExist) && errors.Is(werr, os.ErrNotExist) {
			continue
		}
		if err != nil || werr != nil || !info.Mode().IsRegular() || !os.SameFile(info, other) {
			return errReadback
		}
		if i < len(parts)-1 {
			part.Size = info.Size()
			f, err := staging.OpenFile(ctx, store.reader, part)
			if err != nil {
				return err
			}
			f.Close()
		} else if a, err := store.metadata(e.ID); err != nil || a.Receipt.SHA256 != e.Digest || a.Receipt.Name != binding(e.ID).Path {
			return errReadback
		}
		if err := store.writer.Remove(part.Name); err != nil {
			return err
		}
	}
	return nil
}
