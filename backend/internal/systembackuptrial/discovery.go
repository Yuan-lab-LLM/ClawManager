package systembackuptrial

import (
	"context"
	"net/http"
	"strings"
	"time"

	appdb "clawreef/internal/db"
	"github.com/gin-gonic/gin"
)

func (s *Service) canDiscover() bool {
	for _, setting := range []string{"ENVIRONMENT_PROFILE_FILE", "RUNTIME_BACKUP_ID", "SOURCE_DSN_FILE", "RESTORE_DSN_FILE", "RESTORE_READ_DSN_FILE", "KEY_FILE", "WRITE_DIR", "READ_DIR", "RESTORE_NAMESPACE"} {
		if s.value(setting) != "" {
			return false
		}
	}
	return s.instanceProfile == nil
}

// The operator supplies resource names separately. Never return the CM DSN,
// account names, environment variables or Kubernetes credentials.
func (s *Service) discoverSource(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !s.canDiscover() {
		c.AbortWithStatus(http.StatusConflict)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	var database, uuid string
	if s.db == nil || s.db.QueryRowContext(ctx, "SELECT DATABASE(), @@server_uuid").Scan(&database, &uuid) != nil || database == "" || !preparationUUID.MatchString(uuid) {
		c.JSON(503, gin.H{"code": "database"})
		return
	}
	catalog, err := appdb.EmbeddedMigrationCatalog()
	if err != nil {
		c.JSON(503, gin.H{"code": "catalog"})
		return
	}
	ns, _ := readSetting("/var/run/secrets/kubernetes.io/serviceaccount/namespace", 128)
	c.JSON(200, gin.H{"kind": "clawmanager.source-setup.v1", "namespace": strings.TrimSpace(string(ns)), "database": database, "server_uuid": uuid, "migration_catalog_sha256": catalog.Hash})
}
