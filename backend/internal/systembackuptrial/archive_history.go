package systembackuptrial

import (
	"net/http"
	"sort"

	"github.com/gin-gonic/gin"
	"k8s.io/apimachinery/pkg/util/validation"
)

// Platform inventory is a snapshot. The current import is inspected separately
// on each request and normal restore preflight remains mandatory.
type archiveInventory struct {
	Namespace     string            `json:"namespace"`
	DeploymentUID string            `json:"deployment_uid"`
	ArtifactClaim string            `json:"artifact_claim"`
	Captured      int64             `json:"captured_ms"`
	Items         []archiveSnapshot `json:"items"`
}

type archiveSnapshot struct {
	Revision       string `json:"revision"`
	Backup         string `json:"backup_id"`
	Run            string `json:"restore_run_id"`
	Archived       int64  `json:"archived_ms"`
	WorkspaceBytes int64  `json:"workspace_bytes"`
	SkillsBytes    int64  `json:"skills_bytes"`
	DatabaseBytes  int64  `json:"database_bytes"`
	Pending        bool   `json:"stats_pending,omitempty"`
	Digest         string `json:"ciphertext_sha256,omitempty"`
}

func (s *Service) archiveHistory(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	p, err := s.environmentProfile()
	if err != nil || p.Side != "target" || p.Target.RuntimeActivation == nil || !s.hasArchiveCatalog() {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	index, err := s.readArchiveIndex(p)
	if err != nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	status, _, _ := s.cleanupJob(c.Request.Context(), p)
	result := gin.H{"captured_ms": index.Captured, "items": s.cleanupReviews(p, index, status), "cleanup": status, "revision": p.Revision}
	if reg, ok := s.registeredResume(p); ok {
		result["resume_run"] = reg.Run
	} else if s.value("ARCHIVE_RESUME") != "" {
		result["registration_invalid"] = true
	}
	c.JSON(http.StatusOK, result)
}

func (s *Service) readArchiveIndex(p trialEnvironment) (archiveInventory, error) {
	index, err := s.archiveCatalog(p)
	if err != nil || index.Items == nil {
		return index, errConfig
	}
	sort.Slice(index.Items, func(i, j int) bool { return index.Items[i].Archived > index.Items[j].Archived })
	root, err := s.readerRoot()
	if err == nil {
		defer root.Close()
	}
	for i, item := range index.Items {
		if item.Digest != "" && (err != nil || inspectImport(root, p, item.Backup).Digest != item.Digest) {
			index.Items[i].Digest = ""
		}
	}
	return index, nil
}

func (index archiveInventory) validFor(p trialEnvironment) bool {
	if p.Target.RuntimeActivation == nil || index.Namespace != p.Target.Namespace || index.ArtifactClaim != p.Target.ArtifactClaim ||
		!trialJobUID.MatchString(index.DeploymentUID) || index.DeploymentUID != string(p.Target.RuntimeActivation.UID) ||
		index.Captured <= 0 || index.Items == nil || len(index.Items) > 500 {
		return false
	}
	seen := map[string]bool{}
	for _, a := range index.Items {
		if len(validation.IsDNS1123Label(a.Revision)) > 0 || a.Revision == p.Revision || seen[a.Run] ||
			!taskID.MatchString(a.Backup) || !ciphertextDigest.MatchString(a.Run) ||
			a.Digest != "" && !ciphertextDigest.MatchString(a.Digest) || a.Archived <= 0 || a.Archived > index.Captured ||
			a.WorkspaceBytes < 0 || a.SkillsBytes < 0 || a.DatabaseBytes < 0 {
			return false
		}
		seen[a.Run] = true
	}
	return true
}
