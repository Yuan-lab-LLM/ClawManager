package systembackuptrial

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"time"

	"clawreef/internal/middleware"
	"clawreef/internal/repository"
	staging "clawreef/internal/systembackuptrial/envelope"
	domain "clawreef/internal/systembackuptrial/records"

	"github.com/gin-gonic/gin"
)

func (s *Service) Register(api *gin.RouterGroup, users repository.UserRepository) {
	admin := api.Group("/admin/system-backup/trial")
	admin.Use(middleware.Auth(), middleware.SetUserInfo(users), middleware.NewAdminAuth(users), func(c *gin.Context) {
		user := middleware.GetCurrentUser(c)
		if user == nil || !user.IsActive {
			c.AbortWithStatus(http.StatusForbidden)
		}
	})
	admin.GET("/readiness", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, s.readiness(c.Request.Context()))
	})
	admin.GET("/task", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		s.mu.Lock()
		task := s.task
		s.mu.Unlock()
		c.JSON(http.StatusOK, gin.H{"task": task})
	})
	admin.POST("/environment/prepare", s.handlePrepareEnvironment)
	admin.GET("/backup-options", s.handleBackupOptions)
	admin.GET("/backup-history", s.handleBackupHistory)
	admin.GET("/backup-native-history/:runtime", s.handleBackupNativeHistory)
	admin.GET("/backup-workspaces", s.handleBackupWorkspaces)
	admin.GET("/backups/:id/transfer", s.handleExport)
	admin.POST("/artifacts/import", s.handleImport)
	admin.POST("/backups", func(c *gin.Context) {
		selection, err := readBackupSelection(c)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"code": "invalid_backup_scope"})
			return
		}
		environment := s.environment(c.Request.Context(), false)
		if selection != nil && environment.Profile == nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"code": "trial_environment_source"})
			return
		}
		if missing := environment.missing("source"); missing != "" {
			c.JSON(http.StatusServiceUnavailable, Readiness{Missing: []string{missing}})
			return
		}
		if missing := s.backupReadiness(c.Request.Context()); len(missing) != 0 {
			c.JSON(http.StatusServiceUnavailable, Readiness{Missing: missing})
			return
		}
		task := Task{selection: selection}
		if selection != nil {
			task.BackupMode = selection.Mode
		}
		s.start(c, task, s.backup)
	})
	admin.POST("/backups/:id/preflight", s.handleRestorePreflight)
	admin.POST("/backups/:id/activate-runtime", s.handleActivateRuntime)
	admin.POST("/backups/:id/restore", func(c *gin.Context) {
		id := c.Param("id")
		if !taskID.MatchString(id) {
			c.JSON(http.StatusBadRequest, gin.H{"code": "invalid_backup_id"})
			return
		}
		query, err := url.ParseQuery(c.Request.URL.RawQuery)
		digests := query["expected_ciphertext_sha256"]
		if err != nil || (len(digests) != 0 && (len(digests) != 1 || !ciphertextDigest.MatchString(digests[0]))) {
			c.JSON(http.StatusBadRequest, gin.H{"code": "invalid_trial_ciphertext_digest"})
			return
		}
		if missing := s.environment(c.Request.Context(), false).missing("target"); missing != "" {
			c.JSON(http.StatusServiceUnavailable, Readiness{RestoreMissing: []string{missing}})
			return
		}
		if missing := s.restoreReadiness(c.Request.Context()); len(missing) != 0 {
			c.JSON(http.StatusServiceUnavailable, Readiness{RestoreMissing: missing})
			return
		}
		s.start(c, Task{BackupID: id, expectedCiphertextSHA256: query.Get("expected_ciphertext_sha256")}, s.restore)
	})
}

func (s *Service) start(c *gin.Context, task Task, run func(context.Context, *Task) error) {
	s.mu.Lock()
	if s.checking || (s.task != nil && s.task.Status == "running") {
		s.mu.Unlock()
		c.JSON(http.StatusConflict, gin.H{"code": "trial_task_running"})
		return
	}
	task.ID, task.Status, task.Stage = newID(), "running", "prepare"
	s.publishLocked(task)
	s.mu.Unlock()
	go func(task Task) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		if err := run(ctx, &task); err != nil {
			task.Status, task.Error = "failed", category(err)
		} else {
			task.Status, task.Stage = "succeeded", "done"
		}
		s.publish(task)
	}(task)
	c.JSON(http.StatusAccepted, task)
}

func (s *Service) publish(task Task) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.publishLocked(task)
}

func (s *Service) publishLocked(task Task) {
	task.Counts = maps.Clone(task.Counts)
	s.task = &task
}

func counts(snapshot domain.Snapshot) map[string]int {
	out := make(map[string]int, len(snapshot.Tables))
	for _, t := range snapshot.Tables {
		out[t.Name] = len(t.Rows)
	}
	return out
}

func (s *Service) backup(ctx context.Context, task *Task) error {
	source, database, err := s.database("SOURCE")
	if err != nil {
		return err
	}
	defer source.Close()
	key, err := s.key()
	if err != nil {
		return err
	}
	defer clear(key)
	store, err := s.storage()
	if err != nil {
		return err
	}
	defer store.close()

	task.Stage = "capture"
	s.publish(*task)
	uuid := s.value("SOURCE_UUID")
	pro, err := s.selectedProWorkspace(task.selection)
	if err != nil {
		return err
	}
	items, claims, err := s.prepareInstanceCaptures(task.selection)
	if err != nil {
		return err
	}
	var selected *domain.TrialScope
	if task.selection != nil && task.selection.Mode == "selected" {
		selected = &task.selection.TrialScope
	}
	var snapshot domain.Snapshot
	if len(claims) != 0 {
		snapshot, err = domain.CaptureTrialWithProClaims(ctx, source, limits, database, uuid, selected, claims)
	} else if pro != nil {
		snapshot, err = domain.CaptureProTrial(ctx, source, limits, database, uuid, selected, pro.instancePVC(pro.claim))
	} else if selected != nil {
		snapshot, err = domain.CaptureSelectedTrial(ctx, source, limits, database, uuid, *selected)
	} else {
		snapshot, err = domain.CaptureTrial(ctx, source, limits, database, uuid)
	}
	if err != nil {
		return err
	}
	digest, err := domain.Digest(snapshot)
	if err != nil {
		return err
	}
	m := manifest{SourceUUID: uuid, SHA256: digest, Counts: counts(snapshot)}
	if pro != nil {
		if pro.Runtime == "hermes" {
			m.HermesPro = &pro.historySourceBinding
		} else {
			m.NativePro = &pro.nativeHistorySourceBinding
		}
	}
	contents, err := captureInstanceContents(ctx, snapshot, items)
	if err != nil {
		return err
	}
	defer clearInstanceContents(contents)
	for _, item := range contents {
		m.Contents = append(m.Contents, item.descriptor)
	}
	var history []byte
	defer func() { clear(history) }()
	if task.selection != nil && task.selection.NativeSessions != nil {
		history, m.NativeHistory, err = s.captureNativeHistory(ctx, *task.selection.NativeSessions, snapshot, m.NativePro)
		if err != nil {
			return err
		}
	} else {
		history, err = s.selectedHistory(ctx, task.selection, snapshot, m.HermesPro)
		if err != nil {
			return err
		}
		if len(history) != 0 {
			descriptor, err := describeHistory(history, snapshot, m.HermesPro)
			if err != nil {
				return err
			}
			m.Hermes = &descriptor
		}
	}
	var files []byte
	if task.selection == nil {
		files, m.Workspace, err = s.captureWorkspaceFiles(ctx, snapshot)
	} else if task.selection.WorkspaceDir != nil {
		files, m.Workspace, err = s.captureRegisteredWorkspace(ctx, snapshot, *task.selection.WorkspaceDir, m.proWorkspace())
	} else if task.selection.WorkspaceSHA256 != "" {
		files, m.Workspace, err = s.captureSelectedWorkspaceFiles(ctx, snapshot, task.selection.WorkspaceSHA256)
	}
	if err != nil {
		return err
	}
	defer clear(files)
	task.Stage = "encrypt"
	s.publish(*task)
	b := binding(task.ID)
	derived := taskKey(key, task.ID)
	defer clear(derived)
	receipt, err := staging.SealFile(ctx, store.writer, b.Path, derived, b, func(w io.Writer) error {
		if err := json.NewEncoder(w).Encode(m); err != nil {
			return err
		}
		if len(history) != 0 {
			if _, err := w.Write(history); err != nil {
				return err
			}
		}
		if len(files) != 0 {
			if _, err := w.Write(files); err != nil {
				return err
			}
		}
		for _, item := range contents {
			if err := item.write(w); err != nil {
				return err
			}
		}
		return domain.Encode(w, snapshot)
	})
	if err != nil {
		return err
	}
	complete := false
	defer func() {
		if !complete {
			_ = removeOwned(store.writer, receipt.Name)
		}
	}()
	task.Stage = "readback"
	s.publish(*task)
	a := artifact{Receipt: receipt}
	verified, err := store.snapshot(ctx, task.ID, a, key)
	if err != nil {
		return err
	}
	defer verified.clearContent()
	if verified.manifest.SHA256 != m.SHA256 || verified.manifest.SourceUUID != uuid ||
		(m.HermesPro != nil && (verified.manifest.HermesPro == nil || *verified.manifest.HermesPro != *m.HermesPro)) ||
		(m.NativePro != nil && (verified.manifest.NativePro == nil || *verified.manifest.NativePro != *m.NativePro)) ||
		(m.Hermes != nil && (verified.manifest.Hermes == nil || *verified.manifest.Hermes != *m.Hermes)) ||
		(m.NativeHistory != nil && (verified.manifest.NativeHistory == nil || *verified.manifest.NativeHistory != *m.NativeHistory)) ||
		(m.Workspace != nil && (verified.manifest.Workspace == nil || *verified.manifest.Workspace != *m.Workspace)) ||
		!reflect.DeepEqual(verified.manifest.Contents, m.Contents) {
		return errReadback
	}
	if _, err := staging.WriteUnpublishedFile(ctx, store.writer, task.ID+".receipt", func(w io.Writer) error {
		return json.NewEncoder(w).Encode(a)
	}); err != nil {
		return err
	}
	complete = true
	task.BackupID, task.Counts, task.Readback = task.ID, m.Counts, true
	task.CiphertextSHA256 = receipt.SHA256
	if m.Hermes != nil {
		task.Hermes = &m.Hermes.historyReceipt
	}
	if m.NativeHistory != nil {
		task.NativeHistory = m.NativeHistory.receipt()
	}
	if m.Workspace != nil {
		task.Workspace = &m.Workspace.workspaceFileReceipt
	}
	task.InstanceContents = m.contentReceipts()
	return nil
}

func (s *Service) restore(ctx context.Context, task *Task) error {
	if len(s.restoreSettings()) != 0 {
		return errConfig
	}
	task.Stage = "readback"
	s.publish(*task)
	bundle, err := s.readRestoreArtifact(ctx, task.BackupID)
	if err != nil {
		return err
	}
	defer bundle.clearContent()
	if task.expectedCiphertextSHA256 != "" && bundle.ciphertextSHA256 != task.expectedCiphertextSHA256 {
		return errArtifactChanged
	}
	source, m := bundle.snapshot, bundle.manifest
	if s.value("RESTORE_UUID") == m.SourceUUID {
		return domain.ErrIsolation
	}
	targets, err := s.restoreContentTargets(ctx, bundle)
	if err != nil {
		return err
	}
	defer targets.close()
	items, err := s.instanceRestoreTargets(ctx, bundle, "")
	if err != nil {
		return err
	}
	defer items.close()
	runtime, sessions := m.historySection()
	if m.NativeHistory != nil || (m.HermesPro != nil && sessions != nil) {
		if err := targets.history.run(ctx, "preflight", *sessions, bundle.history); err != nil {
			if m.NativeHistory != nil {
				return errNativeHistory
			}
			return errHistory
		}
	}
	task.Counts, task.Readback = m.Counts, true
	task.CiphertextSHA256 = bundle.ciphertextSHA256
	task.Stage = "restore"
	s.publish(*task)
	db, database, err := s.database("RESTORE")
	if err != nil {
		return err
	}
	defer db.Close()
	reader, readDatabase, err := s.database("RESTORE_READ")
	if err != nil {
		return err
	}
	defer reader.Close()
	if database != readDatabase {
		return domain.ErrIsolation
	}
	target := domain.DrillTarget{Database: database, ServerUUID: s.value("RESTORE_UUID"), CheckIsolation: func(ctx context.Context) error {
		if ctx.Err() != nil || s.value("RESTORE_ISOLATED") != "true" {
			return domain.ErrIsolation
		}
		return nil
	}}
	if err := domain.CheckTrialTargetReader(ctx, reader, target); err != nil {
		return err
	}
	placement := domain.Placement{
		Namespace:    s.value("RESTORE_NAMESPACE"),
		StorageClass: s.value("RESTORE_STORAGE_CLASS"),
		ProPVC:       targets.proPVC,
		ProPVCs:      items.claims(),
	}
	plan, err := domain.RestoreTrial(ctx, db, target, source, placement)
	db.Close()
	task.Stage = "verify"
	s.publish(*task)
	if err == nil {
		err = domain.VerifyDrill(ctx, reader, target, plan)
	} else if (sessions != nil || m.Workspace != nil || len(items) != 0) && errors.Is(err, domain.ErrNotEmpty) {
		// A previous attempt may have committed SQL before importing user content.
		// Resume only when the target still exactly matches the sealed SQL.
		err = domain.VerifyRestoredTrial(ctx, reader, target, source, placement)
	}
	if err != nil {
		return err
	}
	if sessions != nil {
		task.Stage = "restore_hermes_history"
		if runtime != "hermes" {
			task.Stage = "restore_native_history"
		}
		s.publish(*task)
		if err := targets.history.run(ctx, "restore", *sessions, bundle.history); err != nil {
			if err := targets.history.run(ctx, "verify", *sessions, bundle.history); err != nil {
				if runtime != "hermes" {
					return errNativeHistory
				}
				return err
			}
		}
		if m.NativeHistory != nil {
			task.NativeHistory = m.NativeHistory.receipt()
		} else {
			task.Hermes = &sessions.historyReceipt
		}
	}
	if m.Workspace != nil {
		task.Stage = "restore_workspace_files"
		s.publish(*task)
		if err := restoreWorkspaceFiles(ctx, targets.workspace, *m.Workspace, bundle.workspace); err != nil {
			return err
		}
		task.Workspace = &m.Workspace.workspaceFileReceipt
	}
	if len(items) != 0 {
		task.Stage = "restore_instance_contents"
		s.publish(*task)
		if err := items.apply(ctx, "restore"); err != nil {
			return err
		}
		task.InstanceContents = m.contentReceipts()
	}
	return nil
}
