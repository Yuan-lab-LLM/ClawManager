package systembackuptrial

import (
	"context"
	"errors"
	"net/http"
	"os"
	"time"

	domain "clawreef/internal/systembackuptrial/records"

	"github.com/gin-gonic/gin"
)

type restorePreflight struct {
	BackupID         string                   `json:"backup_id"`
	Readback         bool                     `json:"readback_verified"`
	CiphertextSHA256 string                   `json:"ciphertext_sha256,omitempty"`
	Missing          string                   `json:"missing,omitempty"`
	Counts           map[string]int           `json:"counts,omitempty"`
	Hermes           *historyReceipt          `json:"hermes_history,omitempty"`
	NativeHistory    *nativeHistoryReceipt    `json:"native_history,omitempty"`
	Files            *workspaceFileReceipt    `json:"workspace_files,omitempty"`
	WorkspaceDir     *workspaceSelection      `json:"workspace_directory,omitempty"`
	InstanceContents []instanceContentReceipt `json:"instance_contents,omitempty"`
	InstanceStarts   []restoreInstanceStart   `json:"instance_starts,omitempty"`
	Team             *teamBackupManifest      `json:"team_backup,omitempty"`
	Teams            []teamBackupManifest     `json:"team_backups,omitempty"`
}

func (s *Service) handleRestorePreflight(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id := c.Param("id")
	if !taskID.MatchString(id) {
		c.JSON(http.StatusBadRequest, gin.H{"code": "invalid_backup_id"})
		return
	}
	if missing := s.environment(c.Request.Context(), false).missing("target"); missing != "" {
		c.JSON(http.StatusOK, restorePreflight{BackupID: id, Missing: missing})
		return
	}
	s.mu.Lock()
	if s.checking || (s.task != nil && s.task.Status == "running") {
		s.mu.Unlock()
		c.JSON(http.StatusConflict, gin.H{"code": "trial_task_running"})
		return
	}
	s.checking = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.checking = false
		s.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(c.Request.Context(), 45*time.Second)
	defer cancel()
	c.JSON(http.StatusOK, s.checkRestoreArtifact(ctx, id))
}

func (s *Service) readRestoreArtifact(ctx context.Context, id string) (restoredArtifact, error) {
	key, err := s.key()
	if err != nil {
		return restoredArtifact{}, err
	}
	defer clear(key)
	root, err := s.readerRoot()
	if err != nil {
		return restoredArtifact{}, err
	}
	defer root.Close()
	store := storage{reader: root}
	a, err := store.metadata(id)
	if err != nil {
		return restoredArtifact{}, err
	}
	return store.snapshot(ctx, id, a, key)
}

type restoreContentTargets struct {
	history   historyTarget
	workspace *os.Root
	proPVC    *domain.TrialInstancePVC
}

func (t restoreContentTargets) close() {
	if t.workspace != nil {
		_ = t.workspace.Close()
	}
}

func (s *Service) restoreContentTargets(ctx context.Context, bundle restoredArtifact) (restoreContentTargets, error) {
	return s.restoreTargets(ctx, bundle, true)
}

func (s *Service) restoreTargets(ctx context.Context, bundle restoredArtifact, preflight bool) (restoreContentTargets, error) {
	var target restoreContentTargets
	m := bundle.manifest
	var err error
	target.proPVC, err = s.proRestorePVC(m)
	if err != nil {
		return target, err
	}
	if _, section := m.historySection(); section != nil && preflight {
		worker, err := s.artifactHistoryTarget(m)
		if err != nil {
			if m.NativeHistory != nil {
				return target, errNativeHistory
			}
			return target, err
		}
		timeout := 10 * time.Second
		if m.NativeHistory != nil {
			timeout = 20 * time.Second
		}
		probe, cancel := context.WithTimeout(ctx, timeout)
		err = worker.ready(probe)
		cancel()
		if err != nil {
			if m.NativeHistory != nil {
				return target, errNativeHistory
			}
			return target, err
		}
		target.history = worker
	}
	if m.Workspace != nil {
		mount, err := s.openWorkspaceTarget()
		if err != nil {
			return target, err
		}
		if preflight {
			if err := checkWorkspaceDestination(ctx, mount, *m.Workspace, bundle.workspace); err != nil {
				mount.Close()
				return target, err
			}
		}
		target.workspace = mount
	}
	return target, nil
}

func (s *Service) checkRestoreArtifact(ctx context.Context, id string) (result restorePreflight) {
	result.BackupID = id
	if profile, err := s.environmentProfile(); err == nil {
		if err := s.checkTrialTargetReset(profile); errors.Is(err, errTrialResetPending) {
			result.Missing = category(err)
			return result
		}
	}
	uuid := s.value("RESTORE_UUID")
	if s.value("RESTORE_ISOLATED") != "true" || uuid == "" {
		result.Missing = "restore_isolation"
		return result
	}
	bundle, err := s.readRestoreArtifact(ctx, id)
	if err != nil {
		switch {
		case errors.Is(err, errConfig):
			result.Missing = "restore_artifact_configuration"
		case errors.Is(err, os.ErrNotExist):
			result.Missing = "restore_artifact_missing"
		default:
			result.Missing = "restore_artifact_readback"
		}
		return result
	}
	defer bundle.clearContent()
	m := bundle.manifest
	if uuid == m.SourceUUID {
		result.Missing = "restore_isolation"
		return result
	}
	result.Readback, result.Counts = true, m.Counts
	result.CiphertextSHA256 = bundle.ciphertextSHA256
	if m.Hermes != nil {
		result.Hermes = &m.Hermes.historyReceipt
	}
	if m.NativeHistory != nil {
		result.NativeHistory = m.NativeHistory.receipt()
	}
	if m.Workspace != nil {
		result.Files = &m.Workspace.workspaceFileReceipt
		result.WorkspaceDir = &m.Workspace.workspaceSelection
	}
	result.InstanceContents = m.contentReceipts()
	// A missing target mount may fail content preflight. Keep the registered
	// startup diagnostics visible so the administrator can identify that claim.
	defer func() { result.InstanceStarts = s.checkInstanceStarts(ctx, bundle) }()
	if m.SkillHub != nil {
		root, err := s.openSkillHubTarget()
		if err != nil {
			result.Missing = category(err)
			return result
		}
		root.Close()
	}
	if m.Lite != nil {
		profile, err := s.environmentProfile()
		if err != nil || profile.Source.LiteSiteSnapshotUID == "" {
			result.Missing = "restore_isolation"
			return result
		}
		if err := s.checkLiteWorkspacePart(*m.Lite); err != nil {
			result.Missing = "restore_artifact_readback"
			return result
		}
		root, err := s.openWorkspaceTarget()
		if err != nil {
			result.Missing = category(err)
			return result
		}
		root.Close()
	}
	if m.isTeamBackup() {
		result.Team = m.Team
		result.Teams = m.Teams
		if err := s.checkTeamRestore(ctx, bundle); err != nil {
			result.Missing = category(err)
		}
		return result
	}
	items, err := s.instanceRestoreTargets(ctx, bundle, "")
	if err != nil {
		result.Missing = category(err)
		return result
	}
	defer items.close()
	target, err := s.restoreContentTargets(ctx, bundle)
	if err != nil {
		result.Missing = category(err)
		return result
	}
	defer target.close()
	if runtime, section := m.historySection(); section != nil {
		if err := target.history.run(ctx, "preflight", *section, bundle.history); err != nil {
			result.Missing = "hermes_history"
			if runtime != "hermes" {
				result.Missing = "native_history"
			}
		}
	}
	return result
}
