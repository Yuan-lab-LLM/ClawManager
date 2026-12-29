package systembackuptrial

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	staging "clawreef/internal/systembackuptrial/envelope"
	"github.com/gin-gonic/gin"
)

type importedBackup struct {
	ID        string `json:"id"`
	Stamp     int64  `json:"receipt_ms,omitempty"`
	Bytes     int64  `json:"bytes,omitempty"`
	Lite      bool   `json:"lite"`
	Digest    string `json:"ciphertext_sha256,omitempty"`
	Revision  string `json:"revision,omitempty"`
	State     string `json:"state"`
	Checked   int64  `json:"checked_ms,omitempty"`
	Archives  int    `json:"archives,omitempty"`
	Protected bool   `json:"protected,omitempty"`
	parts     []staging.Receipt
}

type importList struct {
	Items             []importedBackup `json:"items"`
	Total             int              `json:"total"`
	Matched           int              `json:"matched"`
	Page              int              `json:"page"`
	Verified          int              `json:"verified"`
	Issues            int              `json:"issues"`
	Bytes             int64            `json:"bytes"`
	Capacity          *volumeCapacity  `json:"capacity,omitempty"`
	LastStatus        string           `json:"last_status,omitempty"`
	LastMS            int64            `json:"last_ms,omitempty"`
	ProtectionUnknown bool             `json:"archive_protection_unknown,omitempty"`
	CanDelete         bool             `json:"can_delete"`
}

// The receipt is published last. Never infer a package from a staging
// directory or expose arbitrary files on the mounted claim.
func inspectImport(root *os.Root, p trialEnvironment, id string) importedBackup {
	v := importedBackup{ID: id, State: "incomplete"}
	if !taskID.MatchString(id) {
		return v
	}
	info, err := root.Lstat(id + ".receipt")
	if err != nil || !info.Mode().IsRegular() || info.Size() > 2048 {
		return v
	}
	v.Stamp = info.ModTime().UnixMilli()
	a, raw, err := (storage{reader: root}).metadataBytes(id)
	if err != nil || !ciphertextDigest.MatchString(a.Receipt.SHA256) || !newDeliveryHandoff(p, id, a.Receipt.SHA256).matchesArtifact(a, p) {
		return v
	}
	v.Lite = a.Lite != nil
	parts := []staging.Receipt{a.Receipt}
	if a.Lite != nil {
		parts = append(parts, *a.Lite)
	}
	version := string(raw) + ":" + strconv.FormatInt(info.ModTime().UnixNano(), 10)
	var size int64
	for _, part := range parts {
		stat, err := root.Lstat(part.Name)
		if err != nil || !stat.Mode().IsRegular() || stat.Size() != part.Size {
			return v
		}
		size += part.Size
		version += ":" + strconv.FormatInt(stat.ModTime().UnixNano(), 10)
	}
	v.Bytes = size + info.Size()
	v.parts = parts
	v.Revision = sourceMaterialSHA256([]byte(version))
	v.Digest = a.Receipt.SHA256
	v.State = "pending"
	return v
}

func (s *Service) importTarget() (trialEnvironment, string, bool) {
	if s.db == nil || s.value("RUNTIME_BACKUP_ID") != "" {
		return trialEnvironment{}, "", false
	}
	p, err := s.environmentProfile()
	if err != nil || p.Side != "target" {
		return trialEnvironment{}, "", false
	}
	return p, profilePlacementID(p), true
}

// Protect the most recent successful restore across server restarts until
// a successful reset or a newer successful restore supersedes it.
func (s *Service) protectedImport(ctx context.Context, placement string) (string, error) {
	var raw []byte
	err := s.db.QueryRowContext(ctx, `SELECT summary FROM trial_backup_history
 WHERE placement_id=? AND summary->>'$.kind' IN ('restore','reset_restore') AND summary->>'$.status'='succeeded'
 ORDER BY started_ms DESC,task_id DESC LIMIT 1`, placement).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var e historyEntry
	if json.Unmarshal(raw, &e) != nil {
		return "", errReadback
	}
	if e.Kind == "reset_restore" {
		return "", nil
	}
	if e.Kind != "restore" || !taskID.MatchString(e.BackupID) {
		return "", errReadback
	}
	return e.BackupID, nil
}

func (s *Service) importOverview(ctx context.Context, p trialEnvironment, placement string) (importList, error) {
	var out importList
	protected, err := s.protectedImport(ctx, placement)
	if err != nil {
		return out, err
	}
	var raw []byte
	err = s.db.QueryRowContext(ctx, `SELECT summary FROM trial_backup_history WHERE placement_id=? AND summary->>'$.kind'='restore' ORDER BY started_ms DESC,task_id DESC LIMIT 1`, placement).Scan(&raw)
	if err == nil {
		var last historyEntry
		if json.Unmarshal(raw, &last) != nil {
			return out, errReadback
		}
		out.LastStatus, out.LastMS = last.Status, last.Finished
		if last.Status == "running" {
			out.LastMS = last.Started
			if s.activeHistoryTask() != last.ID {
				out.LastStatus = "unknown"
			}
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	root, err := s.readerRoot()
	if err != nil {
		return out, err
	}
	defer root.Close()
	out.Capacity, _ = importCapacity(root)
	refs, refErr := s.archiveReferences(p)
	out.ProtectionUnknown = refErr != nil
	out.CanDelete = !out.ProtectionUnknown && s.importSocketReady() && !s.archiveBusy() && !s.runtimeAdmitted(p) && s.checkTrialTargetReset(p) == nil && out.LastStatus != "unknown"
	dir, err := root.Open(".")
	if err != nil {
		return out, err
	}
	defer dir.Close()
	index := make(map[string]int)
	for {
		names, err := dir.Readdirnames(128)
		if err == io.EOF {
			break
		}
		if err != nil {
			return out, err
		}
		for _, name := range names {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			id, ok := strings.CutSuffix(name, ".receipt")
			if !ok || !taskID.MatchString(id) {
				continue
			}
			item := inspectImport(root, p, id)
			item.Archives = refs[id]
			item.Protected = id == protected || item.Archives > 0
			index[id] = len(out.Items)
			out.Items = append(out.Items, item)
			out.Bytes += item.Bytes
			if item.State == "incomplete" {
				out.Issues++
			}
		}
	}
	rows, err := s.db.QueryContext(ctx, "SELECT backup_id,revision,checked_ms,verified FROM trial_import_checks WHERE placement_id=?", placement)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, revision string
		var stamp int64
		var ok bool
		if err := rows.Scan(&id, &revision, &stamp, &ok); err != nil {
			return out, err
		}
		if i, found := index[id]; found && revision != "" && out.Items[i].Revision == revision {
			out.Items[i].Checked = stamp
			if ok {
				out.Items[i].State = "verified"
				out.Verified++
			} else {
				out.Items[i].State = "changed"
				out.Issues++
			}
		}
	}
	out.Total = len(out.Items)
	return out, rows.Err()
}

func (out *importList) paginate(q, filter string, page int) {
	const size = 10
	items := slices.DeleteFunc(out.Items, func(v importedBackup) bool {
		return !strings.Contains(v.ID, q) || (filter == "issues" && v.State != "incomplete" && v.State != "changed") || (filter != "" && filter != "issues" && filter != v.State)
	})
	slices.SortFunc(items, func(a, b importedBackup) int {
		if a.Stamp > b.Stamp {
			return -1
		}
		if a.Stamp < b.Stamp {
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	out.Matched = len(items)
	out.Page = min(page, max(1, (len(items)+size-1)/size))
	offset := (out.Page - 1) * size
	out.Items = append([]importedBackup{}, items[offset:min(offset+size, len(items))]...)
}

func (s *Service) listImports(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	p, placement, ok := s.importTarget()
	if !ok {
		c.AbortWithStatus(404)
		return
	}
	q := strings.ToLower(strings.TrimSpace(c.Query("q")))
	filter := c.Query("filter")
	page, err := strconv.Atoi(c.DefaultQuery("page", "1"))
	if err != nil || page < 1 || page > 1000000 || len(q) > 32 || !slices.Contains([]string{"", "verified", "pending", "issues"}, filter) {
		c.AbortWithStatus(400)
		return
	}
	out, err := s.importOverview(c.Request.Context(), p, placement)
	if err != nil {
		c.AbortWithStatus(503)
		return
	}
	out.paginate(q, filter, page)
	c.JSON(http.StatusOK, out)
}

// Check all payloads, including the separate Lite workspace archive. The
// ordinary restore preflight remains mandatory and checks the target too.
func (v importedBackup) check(ctx context.Context, root *os.Root) error {
	if len(v.parts) == 0 {
		return errReadback
	}
	for _, part := range v.parts {
		file, err := staging.OpenFile(ctx, root, part)
		if err != nil {
			return err
		}
		if err := file.Close(); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (s *Service) manageImport(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	p, placement, ok := s.importTarget()
	if !ok {
		c.AbortWithStatus(404)
		return
	}
	id := c.Param("id")
	revision := strings.Trim(c.GetHeader("If-Match"), "\"")
	if !taskID.MatchString(id) || !ciphertextDigest.MatchString(revision) || c.GetHeader("If-Match") != "\""+revision+"\"" || c.Request.URL.RawQuery != "" {
		c.AbortWithStatus(400)
		return
	}
	s.mu.Lock()
	if s.checking || (s.task != nil && s.task.Status == "running") {
		s.mu.Unlock()
		c.AbortWithStatus(409)
		return
	}
	s.checking = true
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.checking = false; s.mu.Unlock() }()
	ctx, cancel := context.WithTimeout(c.Request.Context(), p.deliveryDeadline())
	defer cancel()
	root, err := s.readerRoot()
	if err != nil {
		c.AbortWithStatus(503)
		return
	}
	defer root.Close()
	v := inspectImport(root, p, id)
	if v.Revision != revision {
		c.AbortWithStatus(409)
		return
	}
	if c.Request.Method == http.MethodDelete {
		protected, err := s.protectedImport(ctx, placement)
		refs, refErr := s.archiveReferences(p)
		if refErr != nil || refs[id] > 0 || err != nil || protected == id || s.runtimeAdmitted(p) || s.checkTrialTargetReset(p) != nil || !s.importSocketReady() {
			c.AbortWithStatus(409)
			return
		}
		var unresolved bool
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM trial_backup_history WHERE placement_id=? AND summary->>'$.kind'='restore' AND summary->>'$.status'='running')`, placement).Scan(&unresolved); err != nil || unresolved {
			c.AbortWithStatus(409)
			return
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodDelete, "http://trial-import/delivery/"+id, nil)
		if err != nil {
			c.AbortWithStatus(503)
			return
		}
		req.Header.Set("If-Match", c.GetHeader("If-Match"))
		client := privateSocketClient(s.importSocket())
		client.Timeout = p.deliveryDeadline()
		res, err := client.Do(req)
		if err != nil {
			c.AbortWithStatus(503)
			return
		}
		res.Body.Close()
		if res.StatusCode != 204 {
			c.AbortWithStatus(409)
			return
		}
		_, _ = s.db.ExecContext(ctx, "DELETE FROM trial_import_checks WHERE placement_id=? AND backup_id=? AND revision=?", placement, id, revision)
		c.Status(http.StatusNoContent)
		return
	}
	verified := v.check(ctx, root) == nil
	if ctx.Err() != nil || inspectImport(root, p, id).Revision != revision {
		c.AbortWithStatus(409)
		return
	}
	v.Checked = time.Now().UnixMilli()
	_, err = s.db.ExecContext(ctx, `INSERT INTO trial_import_checks (placement_id,backup_id,revision,checked_ms,verified) VALUES(?,?,?,?,?)
 ON DUPLICATE KEY UPDATE revision=?,checked_ms=?,verified=?`, placement, id, revision, v.Checked, verified, revision, v.Checked, verified)
	if err != nil {
		c.AbortWithStatus(503)
		return
	}
	v.State = "verified"
	if !verified {
		v.State = "changed"
		if e := requestAudit(c); e != nil {
			e.Result = "issues"
		}
	}
	c.JSON(http.StatusOK, v)
}
