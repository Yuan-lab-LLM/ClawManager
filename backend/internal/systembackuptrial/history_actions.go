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
	placement, id := s.placementID(), c.Param("id")
	var e historyEntry
	var raw, payload []byte
	if s.db == nil || placement == "" || !taskID.MatchString(id) {
		c.AbortWithStatus(http.StatusBadRequest)
		return e, nil, "", false
	}
	err := s.db.QueryRowContext(c.Request.Context(), "SELECT summary,retry_payload FROM trial_backup_history WHERE placement_id=? AND task_id=?", placement, id).Scan(&raw, &payload)
	if err != nil || json.Unmarshal(raw, &e) != nil || e.ID != id || e.Finished == 0 {
		c.AbortWithStatus(http.StatusConflict)
		return e, nil, "", false
	}
	return e, payload, placement, true
}

// Re-enter normal admission, including scope validation, readiness and task exclusion.
func (s *Service) retryBackup(c *gin.Context) {
	e, payload, placement, ok := s.historyItem(c)
	if !ok {
		return
	}
	p, err := s.environmentProfile()
	if err != nil || p.Side != "source" || e.Kind != "backup" || e.Status != "failed" || !e.Retryable {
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
	if err != nil || profile.Side != "source" || user == nil || e.Kind != "backup" || e.Status != "succeeded" || !e.Verified || e.ID != e.BackupID || e.Archive == "deleted" || !ciphertextDigest.MatchString(e.Digest) || c.GetHeader("If-Match") != "\""+e.Digest+"\"" {
		c.AbortWithStatus(http.StatusConflict)
		return
	}
	ctx := c.Request.Context()
	store, err := s.storage()
	if err != nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	defer store.close()
	if e.Archive != "deleting" {
		if s.archiveState(ctx, e, true) != "verified" {
			c.AbortWithStatus(http.StatusConflict)
			return
		}
		if _, err = s.db.ExecContext(ctx, "UPDATE trial_backup_history SET summary=JSON_SET(summary,'$.archive','deleting','$.deleted_by',?) WHERE placement_id=? AND task_id=?", user.ID, placement, e.ID); err != nil {
			c.AbortWithStatus(http.StatusServiceUnavailable)
			return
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
		c.AbortWithStatus(http.StatusConflict)
		return
	}
	_, err = s.db.ExecContext(ctx, "UPDATE trial_backup_history SET summary=JSON_SET(summary,'$.archive','deleted','$.deleted_ms',?) WHERE placement_id=? AND task_id=?", time.Now().UnixMilli(), placement, e.ID)
	if err != nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	c.Status(http.StatusNoContent)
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
