package systembackuptrial

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"

	"time"

	"clawreef/internal/middleware"
	"clawreef/internal/repository"
	staging "clawreef/internal/systembackuptrial/envelope"
	domain "clawreef/internal/systembackuptrial/records"

	"github.com/gin-gonic/gin"
)

func trialAdminGroup(api *gin.RouterGroup, users repository.UserRepository) *gin.RouterGroup {
	admin := api.Group("/admin/system-backup/trial")
	admin.Use(middleware.Auth(), middleware.SetUserInfo(users), middleware.NewAdminAuth(users), func(c *gin.Context) {
		user := middleware.GetCurrentUser(c)
		if user == nil || !user.IsActive {
			c.AbortWithStatus(http.StatusForbidden)
		}
	})
	return admin
}

func (s *Service) Register(api *gin.RouterGroup, users repository.UserRepository) {
	api.GET("/admin/system-backup/trial/backups/:id/delivery", s.handleTicketedDownload)
	admin := trialAdminGroup(api, users)
	admin.GET("/archives/:id/resume", s.archiveAction(""))
	admin.POST("/archives/:id/check", s.audited("archive_check", s.archiveAction("resume-check")))
	admin.POST("/archives/:id/resume", s.audited("archive_resume", s.archiveAction("resume-apply")))
	admin.POST("/archives/:id/cleanup", s.audited("archive_cleanup", s.submitCleanup))
	admin.Use(s.guardResume)
	admin.GET("/readiness", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.JSON(http.StatusOK, s.readiness(c.Request.Context()))
	})
	admin.GET("/environment/discovery", s.discoverSource)
	admin.GET("/offsite", s.offsiteSettings)
	admin.GET("/offsite/retention", s.manageRemotePolicy)
	admin.POST("/offsite/retention/preview", s.manageRemotePolicy)
	admin.PUT("/offsite/retention", s.audited("offsite_retention", s.manageRemotePolicy))
	admin.GET("/offsite/backups", s.listRecoveryObjects)
	admin.POST("/offsite/import", s.audited("offsite_import", s.importRecoveryObject))
	admin.POST("/offsite/test", s.audited("offsite_test", s.offsiteSettings))
	admin.PUT("/offsite", s.audited("offsite_save", s.offsiteSettings))
	admin.GET("/retention", s.retention)
	admin.PUT("/retention", s.audited("retention", s.retention))
	admin.POST("/retention/preview", s.previewRetention)
	admin.POST("/retention/cleanup", s.audited("cleanup", s.cleanupRetention))
	admin.GET("/verification", s.verification)
	admin.PUT("/verification", s.audited("verification_plan", s.verification))
	admin.POST("/verification/run", s.audited("verify_all", s.verifyNow))
	admin.GET("/schedule", s.schedule)
	admin.PUT("/schedule", s.audited("schedule", s.schedule))
	admin.GET("/overview", s.overview)
	admin.GET("/alerts", s.alerts)
	admin.GET("/audit", s.auditHistory)
	admin.GET("/history", s.history)
	admin.GET("/history/:id", s.history)
	admin.POST("/history/:id/verify", s.audited("verify", s.history))
	admin.PUT("/history/:id", s.audited("edit", s.editHistory))
	admin.PUT("/history/:id/lock", s.audited("lock", s.lockArchive))
	admin.DELETE("/history/:id", s.audited("delete", s.deleteArchive))
	admin.POST("/history/:id/retry", s.audited("retry", s.retryBackup))
	admin.GET("/task", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		s.mu.Lock()
		task := s.task
		s.mu.Unlock()
		c.JSON(http.StatusOK, gin.H{"task": task})
	})
	admin.POST("/environment/prepare", s.handlePrepareEnvironment)
	admin.POST("/environment/reset-restore", s.audited("reset_restore", s.handleResetRestore))
	admin.GET("/backup-options", s.handleBackupOptions)
	admin.GET("/backup-history", s.handleBackupHistory)
	admin.GET("/backup-native-history/:runtime", s.handleBackupNativeHistory)
	admin.GET("/backup-workspaces", s.handleBackupWorkspaces)
	admin.POST("/teams/backups", s.audited("backup", s.handleTeamBackup))
	admin.GET("/backups/:id/transfer", s.audited("download", s.handleExport))
	admin.POST("/backups/:id/transfer-ticket", s.handleDownloadTicket)
	admin.GET("/archives", s.archiveHistory)
	admin.GET("/imports", s.listImports)
	admin.POST("/imports/:id/verify", s.audited("verify_import", s.manageImport))
	admin.DELETE("/imports/:id", s.audited("delete_import", s.manageImport))
	admin.POST("/artifacts/import", s.audited("import", s.handleImport))
	admin.POST("/backups/preview", s.handleBackupRequest(true))
	admin.POST("/backups", s.audited("backup", s.handleBackupRequest(false)))
	admin.POST("/backups/:id/preflight", s.handleRestorePreflight)
	admin.POST("/backups/:id/activate-runtime", s.audited("activate", s.handleActivateRuntime))
	admin.POST("/backups/:id/restore", s.audited("restore", func(c *gin.Context) {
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
	}))
}

func (s *Service) start(c *gin.Context, task Task, run func(context.Context, *Task) error) {
	if user := middleware.GetCurrentUser(c); user != nil {
		task.Actor = user.ID
	}
	accepted, code := s.enqueue(task, run)
	switch code {
	case "trial_task_running":
		c.JSON(http.StatusConflict, gin.H{"code": code})
	case "":
		if e := requestAudit(c); e != nil {
			e.Result = "delegated"
		}
		c.JSON(http.StatusAccepted, accepted)
	default:
		c.JSON(http.StatusServiceUnavailable, gin.H{"code": code})
	}
}

// Both manual and scheduled work use the same exclusion and history path.
func (s *Service) enqueue(task Task, run func(context.Context, *Task) error) (Task, string) {
	profile, profileErr := s.environmentProfile()
	if profileErr == nil {
		task.placement = profilePlacementID(profile)
	}
	task.Started = time.Now().UnixMilli()
	task.Kind = "backup"
	task.LiveWorkspace = task.Scheduled != 0 || task.LiveWorkspace
	if task.BackupID != "" {
		task.Kind = "restore"
	} else if task.Operation != "" {
		task.Kind = task.Operation
	}
	s.mu.Lock()
	if s.checking || (s.task != nil && s.task.Status == "running") {
		s.mu.Unlock()
		return Task{}, "trial_task_running"
	}
	if task.ID == "" {
		task.ID = newID()
	}
	task.Status, task.Stage = "running", "prepare"
	s.publishLocked(task)
	s.mu.Unlock()
	// Seal once before the first durable checkpoint. Never expose the selection in task polling.
	if task.Kind == "backup" && len(task.retryRequest) > 0 && task.placement != "" && s.db != nil {
		task.retryPayload, _ = s.sealRetry(task)
		task.retryRequest = nil
	}
	if err := s.record(task); err != nil {
		task.Status, task.Error, task.Finished, task.HistoryError = "failed", "history_unavailable", time.Now().UnixMilli(), true
		s.mu.Lock()
		s.publishLocked(task)
		s.mu.Unlock()
		return Task{}, "history_unavailable"
	}
	s.auditTask(task)
	go func(task Task) {
		deadline := 10 * time.Minute
		if profile, err := s.environmentProfile(); err == nil && profile.Source.LiteSiteSnapshotUID != "" {
			deadline = liteSiteDeadline
		}
		ctx, cancel := context.WithTimeout(context.Background(), deadline)
		defer cancel()
		if err := run(ctx, &task); err != nil {
			task.Status, task.Error = "failed", category(err)
		} else {
			task.Status, task.Stage = "succeeded", "done"
			if task.Kind == "backup" && task.Readback && profile.Side == "source" && profile.Source.OffsiteSecret != "" {
				lookup, stop := context.WithTimeout(context.Background(), 10*time.Second)
				store, err := s.configuredOffsite(lookup, profile, nil)
				stop()
				// Only an explicitly unconfigured managed Secret means local-only.
				// An unreadable configuration must still protect the local copy.
				if err != nil || store.client != nil {
					task.Offsite = &offsiteCopy{Status: "pending", Binding: offsiteBinding(profile), Destination: store.destination}
				}
			}
		}
		task.Finished = time.Now().UnixMilli()
		saved := s.publish(task)
		s.auditTask(task)
		if saved && eligibleForRetention(historySummary(task), allBackups) {
			s.afterBackup(task)
		}
	}(task)
	return task, ""
}

func (s *Service) publish(task Task) bool {
	task.HistoryError = s.record(task) != nil
	s.mu.Lock()
	defer s.mu.Unlock()
	s.publishLocked(task)
	return !task.HistoryError
}

func (s *Service) publishLocked(task Task) {
	task.retryRequest = nil
	task.retryPayload = nil
	task.Counts = maps.Clone(task.Counts)
	task.Checks = slices.Clone(task.Checks)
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
	var catalogs domain.TrialCatalogContent
	if task.selection != nil {
		if task.selection.Mode == "selected" {
			selected = &task.selection.TrialScope
		}
		catalogs = domain.TrialCatalogContent{
			AIGateway: task.selection.AIGateway, SkillHub: task.selection.SkillHub, Resources: task.selection.Resources,
			OpenClawConfig: task.selection.openClawConfig, SiteSettings: task.selection.siteSettings,
		}
	}
	profile, profileErr := s.environmentProfile()
	liteRegistered := profileErr == nil && profile.Side == "source" && profile.Source.LiteSiteSnapshotUID != ""
	if task.LiveWorkspace && (!liteRegistered || retryFingerprint(profile) != task.retryProfile || selected != nil || task.BackupMode != "all") {
		return errScheduleReadiness
	}
	liteSelected := task.selection != nil && task.selection.LiteSite
	if liteSelected && !liteRegistered {
		return domain.ErrTrialScope
	}
	if liteRegistered && task.BackupMode != "team" && (selected == nil || liteSelected) {
		if task.selection == nil {
			catalogs = profile.Source.catalogContent()
		}
		var teams []int64
		if selected != nil {
			teams = task.selection.TeamIDs
			if task.selection.TeamID != 0 {
				teams = []int64{task.selection.TeamID}
			}
		}
		return s.backupLiteSite(ctx, task, profile, source, database, uuid, key, store, selected, catalogs, teams)
	}
	var snapshot domain.Snapshot
	var teams []teamArchive
	defer func() { clearTeamArchives(teams) }()
	var files []byte
	defer func() { clear(files) }()
	snapshot, teams, err = s.captureBackupRecords(ctx, task, source, database, uuid, selected, catalogs, claims, pro, false)
	if err != nil {
		return err
	}
	var skillData []byte
	var skillHub *skillHubManifest
	if catalogs.SkillHub {
		skillData, skillHub, err = s.captureSkillHubPackages(ctx, snapshot)
		if err != nil {
			return err
		}
		defer clear(skillData)
	}
	digest, err := domain.Digest(snapshot)
	if err != nil {
		return err
	}
	m := manifest{SourceImage: profile.Source.Image, SourceStorage: profile.Source.WorkspaceStorageClass, SourceUUID: uuid, SHA256: digest, Counts: counts(snapshot), SkillHub: skillHub}
	if len(teams) != 0 {
		if task.selection == nil || task.selection.TeamID != 0 {
			m.Team = &teams[0].manifest
		} else {
			for _, team := range teams {
				m.Teams = append(m.Teams, team.manifest)
			}
		}
	}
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
	switch {
	case len(teams) != 0:
		// Team chat is in the SQL snapshot.
	case task.selection != nil && task.selection.NativeSessions != nil:
		history, m.NativeHistory, err = s.captureNativeHistory(ctx, *task.selection.NativeSessions, snapshot, m.NativePro)
		if err != nil {
			return err
		}
	default:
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
	if len(teams) == 0 {
		switch {
		case task.selection == nil:
			files, m.Workspace, err = s.captureWorkspaceFiles(ctx, snapshot)
		case task.selection.WorkspaceDir != nil:
			files, m.Workspace, err = s.captureRegisteredWorkspace(ctx, snapshot, *task.selection.WorkspaceDir, m.proWorkspace())
		case task.selection.WorkspaceSHA256 != "":
			files, m.Workspace, err = s.captureSelectedWorkspaceFiles(ctx, snapshot, task.selection.WorkspaceSHA256)
		}
	}
	if err != nil {
		return err
	}
	task.Counts = m.Counts
	task.Stage = "encrypt"
	s.publish(*task)
	b := binding(task.ID)
	derived := taskKey(key, task.ID)
	defer clear(derived)
	receipt, err := staging.SealFile(ctx, store.writer, b.Path, derived, b, func(w io.Writer) error {
		if m.isTeamBackup() {
			if _, err := io.WriteString(w, teamBackupMagic); err != nil {
				return err
			}
		}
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
		for _, team := range teams {
			if _, err := w.Write(team.files); err != nil {
				return err
			}
		}
		for _, item := range contents {
			if err := item.write(w); err != nil {
				return err
			}
		}
		if len(skillData) != 0 {
			if _, err := w.Write(skillData); err != nil {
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
	task.ArchiveBytes = receipt.Size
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
		!reflect.DeepEqual(verified.manifest.Contents, m.Contents) || !reflect.DeepEqual(verified.manifest.Team, m.Team) ||
		!reflect.DeepEqual(verified.manifest.Teams, m.Teams) ||
		!reflect.DeepEqual(verified.manifest.SkillHub, m.SkillHub) {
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
	task.Team = m.Team
	task.Teams = m.Teams
	return nil
}

func (s *Service) restore(ctx context.Context, task *Task) error {
	profile, profileErr := s.environmentProfile()
	if profileErr == nil {
		if s.runtimeAdmitted(profile) {
			return domain.ErrTrialResetActive
		}
		if err := s.checkTrialTargetReset(profile); err != nil {
			return err
		}
	}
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
	task.CiphertextSHA256 = bundle.ciphertextSHA256
	source, m := bundle.snapshot, bundle.manifest
	if s.value("RESTORE_UUID") == m.SourceUUID {
		return domain.ErrIsolation
	}
	if m.Lite != nil {
		profile, err := s.environmentProfile()
		if err != nil || profile.Side != "target" || profile.Source.LiteSiteSnapshotUID == "" {
			return domain.ErrIsolation
		}
		if err := s.checkLitePublication(ctx, source); err != nil {
			return err
		}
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
	reader, readDatabase, err := s.checkedRestoreReader(ctx, profile.Target)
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
	if m.SkillHub != nil {
		root, err := s.openSkillHubTarget()
		if err != nil {
			return err
		}
		defer root.Close()
		if err := restoreSkillHubFiles(ctx, root, bundle, true); err != nil {
			return err
		}
	}
	placement := domain.Placement{
		Namespace:    s.value("RESTORE_NAMESPACE"),
		StorageClass: s.value("RESTORE_STORAGE_CLASS"),
		ProPVC:       targets.proPVC,
		ProPVCs:      items.claims(),
	}
	if m.isTeamBackup() {
		if err := s.restoreTeam(ctx, task, bundle, db, reader, target, placement); err != nil {
			return err
		}
		return nil
	}
	plan, err := domain.RestoreTrial(ctx, db, target, source, placement)
	db.Close()
	task.Stage = "verify"
	s.publish(*task)
	if err == nil {
		err = domain.VerifyDrill(ctx, reader, target, plan)
	} else if (sessions != nil || m.Workspace != nil || len(items) != 0 || m.SkillHub != nil || m.Lite != nil) && errors.Is(err, domain.ErrNotEmpty) {
		// A previous attempt may have committed SQL before importing user content.
		// Resume only when the target still exactly matches the sealed SQL.
		err = checkTrialRestoreResume(ctx, reader, target, source, placement)
	}
	if err != nil {
		return err
	}
	if m.Lite != nil {
		task.BackupMode, task.Stage = "lite_site", "restore_workspace_files"
		s.publish(*task)
		return s.finishRestore(ctx, task, reader, target, bundle, placement, nil)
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
	if sessions != nil {
		if err := s.verifyPart(task, "session_history", func() error {
			if err := targets.history.run(ctx, "verify", *sessions, bundle.history); err != nil {
				if m.NativeHistory != nil {
					return errNativeHistory
				}
				return errHistory
			}
			return nil
		}); err != nil {
			return err
		}
	}
	if m.Workspace != nil {
		if err := s.verifyPart(task, "workspace_files", func() error {
			return verifyWorkspaceFiles(ctx, targets.workspace, *m.Workspace, bundle.workspace)
		}); err != nil {
			return err
		}
	}
	if len(items) != 0 {
		if err := s.verifyPart(task, "instance_contents", func() error { return items.apply(ctx, "verify") }); err != nil {
			return err
		}
	}
	return s.finishRestore(ctx, task, reader, target, bundle, placement, nil)
}

func (s *Service) captureBackupRecords(ctx context.Context, task *Task, source *sql.DB, database, uuid string, selected *domain.TrialScope, catalogs domain.TrialCatalogContent, claims []domain.TrialInstancePVC, pro *registeredProWorkspace, preview bool) (snapshot domain.Snapshot, teams []teamArchive, err error) {
	if task.BackupMode == "team" {
		snapshot, teams, err = s.captureTeams(ctx, source, database, uuid, nil, nil, catalogs, preview)
	} else if task.selection != nil && (task.selection.TeamID != 0 || len(task.selection.TeamIDs) != 0) {
		if pro != nil || len(task.selection.Contents) != 0 || task.selection.hasSingleContent() {
			return snapshot, nil, domain.ErrTrialScope
		}
		ids := task.selection.TeamIDs
		if task.selection.TeamID != 0 {
			ids = []int64{task.selection.TeamID}
		}
		snapshot, teams, err = s.captureTeams(ctx, source, database, uuid, ids, selected, catalogs, preview)
	} else if catalogs != (domain.TrialCatalogContent{}) {
		if pro != nil {
			claims = append(claims, pro.instancePVC(pro.claim))
		}
		snapshot, err = domain.CaptureTrialCatalogs(ctx, source, limits, database, uuid, selected, claims, catalogs)
	} else if len(claims) != 0 {
		snapshot, err = domain.CaptureTrialWithProClaims(ctx, source, limits, database, uuid, selected, claims)
	} else if pro != nil {
		snapshot, err = domain.CaptureProTrial(ctx, source, limits, database, uuid, selected, pro.instancePVC(pro.claim))
	} else if selected != nil {
		snapshot, err = domain.CaptureSelectedTrial(ctx, source, limits, database, uuid, *selected)
	} else {
		snapshot, err = domain.CaptureTrial(ctx, source, limits, database, uuid)
	}

	return snapshot, teams, err
}
