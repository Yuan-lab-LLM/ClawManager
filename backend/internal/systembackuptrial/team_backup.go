package systembackuptrial

import (
	"archive/tar"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"

	domain "clawreef/internal/systembackuptrial/records"
	"clawreef/internal/systembackuptrial/workspace"
)

const teamBackupMagic = "clawmanager-trial-team.v1\n"

var errTeamConfiguration = errors.New("trial Team backup or target configuration unavailable")

type teamBackupSource struct {
	domain.TrialTeamScope
	StopOperation string `json:"stop_operation_id"`
	SnapshotAt    string `json:"snapshot_at"`
	SnapshotUID   string `json:"snapshot_claim_uid"`
}

func (t teamBackupSource) valid() bool {
	_, err := time.Parse(time.RFC3339, t.SnapshotAt)
	return t.ID > 0 && t.ID < 1<<31 && t.UserID > 0 && t.UserID < 1<<31 &&
		len(validation.IsDNS1123Subdomain(t.SourceClaim)) == 0 && trialJobUID.MatchString(t.SnapshotUID) &&
		trialJobUID.MatchString(t.StopOperation) && err == nil
}

func (p trialEnvironment) validTeamBackup() bool {
	if p.Source.TeamRedisSecret != "" || p.Source.TeamManagerService != "" || p.Target.TeamBackup != nil ||
		len(p.Target.TeamBackups) != 0 || (p.Source.TeamBackup != nil && len(p.Source.TeamBackups) != 0) {
		return false
	}
	teams := p.Source.teamSources()
	if len(teams) == 0 {
		return p.Target.TeamRedisSecret == "" && p.Target.TeamManagerService == ""
	}
	if len(teams) > domain.MaxTrialTeams {
		return false
	}
	seen := make(map[int64]bool, len(teams))
	for _, team := range teams {
		if !team.valid() || seen[team.ID] || team.SnapshotUID != teams[0].SnapshotUID || p.Source.WorkspaceClaim == team.SourceClaim ||
			(p.Source.LiteSiteSnapshotUID != "" && p.Source.LiteSiteSnapshotUID != team.SnapshotUID) ||
			(!p.sourceOnly() && len(validation.IsDNS1123Label(p.Target.Namespace+"-user-"+strconv.FormatInt(team.UserID, 10))) != 0) {
			return false
		}
		seen[team.ID] = true
	}
	return p.Source.WorkspaceClaim != "" && p.Source.WorkspaceClaim != p.Source.ArtifactClaim &&
		(p.sourceOnly() || (p.Target.WorkspaceClaim != "" &&
			p.Target.WorkspaceClaim != p.Target.ArtifactClaim && p.Target.WorkspaceStorageClass == p.Target.InstanceStorageClass &&
			p.Target.RuntimeSecret != "" && (p.Target.TeamManagerService == "" || len(validation.IsDNS1123Label(p.Target.TeamManagerService)) == 0) &&
			p.Target.TeamRedisSecret != "" && p.Target.RuntimeActivation != nil)) &&
		len(p.Contents) == 0 && p.Source.HermesHistory == nil && p.Source.NativeHistory == nil && p.Source.WorkspaceFiles == nil
}

func (p trialPlacement) teamSources() []teamBackupSource {
	if p.TeamBackup != nil {
		return []teamBackupSource{*p.TeamBackup}
	}
	return p.TeamBackups
}

type teamBackupManifest struct {
	teamBackupSource
	Combined     bool   `json:"combined,omitempty"`
	CapturedAt   string `json:"captured_at"`
	ArchiveBytes int    `json:"archive_bytes"`
	workspaceFileReceipt
}

func (m teamBackupManifest) verify(snapshot domain.Snapshot, archive []byte) error {
	if err := domain.ValidateTrialTeam(snapshot, m.TrialTeamScope, m.Combined); err != nil {
		return err
	}
	return m.verifyWorkspace(archive)
}

func (m teamBackupManifest) verifyWorkspace(archive []byte) error {
	captured, err := time.Parse(time.RFC3339Nano, m.CapturedAt)
	if !m.teamBackupSource.valid() || err != nil {
		return errReadback
	}
	snapshotAt, _ := time.Parse(time.RFC3339, m.SnapshotAt)
	if captured.Before(snapshotAt) {
		return errReadback
	}
	receipt, err := describeWorkspaceFiles(archive)
	if err != nil || m.ArchiveBytes != len(archive) || receipt != m.workspaceFileReceipt {
		return errWorkspaceFiles
	}
	reader := tar.NewReader(bytes.NewReader(archive))
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil || !teamArchivePath(header.Name) || (header.Typeflag != tar.TypeDir && header.Typeflag != tar.TypeReg) {
			return errWorkspaceFiles
		}
	}
}

func teamArchivePath(name string) bool {
	for _, part := range strings.Split(path.Clean(name), "/") {
		switch part {
		case ".openclaw-redis-team", ".hermes-redis-team", ".clawmanager-team-worker":
			return false
		}
	}
	return true
}

func (s *Service) handleTeamBackup(c *gin.Context) {
	env := s.environment(c.Request.Context(), false)
	if missing := env.missing("source"); missing != "" {
		c.JSON(http.StatusServiceUnavailable, Readiness{Missing: []string{missing}})
		return
	}
	if env.Profile == nil || env.Profile.Source.TeamBackup == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"code": "team_configuration"})
		return
	}
	if missing := s.backupReadiness(c.Request.Context()); len(missing) != 0 {
		c.JSON(http.StatusServiceUnavailable, Readiness{Missing: missing})
		return
	}
	s.start(c, Task{BackupMode: "team"}, s.backup)
}

type teamArchive struct {
	manifest teamBackupManifest
	files    []byte
}

func clearTeamArchives(archives []teamArchive) {
	for _, archive := range archives {
		clear(archive.files)
	}
}

func (s *Service) captureTeams(ctx context.Context, source *sql.DB, database, uuid string, ids []int64, selected *domain.TrialScope, content domain.TrialCatalogContent, preview bool) (domain.Snapshot, []teamArchive, error) {
	profile, err := s.environmentProfile()
	if err != nil || profile.Side != "source" || !profile.validTeamBackup() {
		return domain.Snapshot{}, nil, errTeamConfiguration
	}
	var registrations []teamBackupSource
	var scopes []domain.TrialTeamScope
	combined := len(ids) != 0
	for _, team := range profile.Source.teamSources() {
		if slices.Contains(ids, team.ID) || (!combined && profile.Source.TeamBackup != nil) {
			registrations = append(registrations, team)
			scopes = append(scopes, team.TrialTeamScope)
		}
	}
	if len(scopes) == 0 || (combined && len(scopes) != len(ids)) {
		return domain.Snapshot{}, nil, domain.ErrTrialScope
	}
	if err := checkTeamSnapshotClaim(ctx, profile.Source, registrations[0].SnapshotUID); err != nil {
		return domain.Snapshot{}, nil, err
	}
	snapshot, proofs, err := domain.CaptureTrialTeams(ctx, source, limits, database, uuid, scopes, combined, selected, content)
	if err != nil {
		return domain.Snapshot{}, nil, err
	}
	if preview {
		return snapshot, nil, nil
	}
	archives, err := s.captureTeamArchives(ctx, profile.Source, registrations, proofs, combined)
	if err != nil {
		return domain.Snapshot{}, nil, err
	}
	complete := false
	defer func() {
		if !complete {
			clearTeamArchives(archives)
		}
	}()
	if err := checkTeamSnapshotClaim(ctx, profile.Source, registrations[0].SnapshotUID); err != nil {
		return domain.Snapshot{}, nil, err
	}
	for _, scope := range scopes {
		current, err := domain.CheckTrialTeamSource(ctx, source, database, uuid, scope)
		if err != nil {
			return domain.Snapshot{}, nil, err
		}
		if proofs[scope.ID] != current {
			return domain.Snapshot{}, nil, domain.ErrTeamNotStopped
		}
	}
	complete = true
	return snapshot, archives, nil
}

func (s *Service) captureTeamArchives(ctx context.Context, placement trialPlacement, registrations []teamBackupSource, proofs map[int64]domain.TrialTeamProof, combined bool) ([]teamArchive, error) {
	if len(registrations) == 0 {
		return nil, nil
	}
	root := s.value("TEAM_WORKSPACE_SOURCE_ROOT")
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || filepath.Dir(root) == root {
		return nil, errTeamConfiguration
	}
	captured := time.Now().UTC()
	archives := make([]teamArchive, 0, len(registrations))
	var total int
	complete := false
	defer func() {
		if !complete {
			clearTeamArchives(archives)
		}
	}()
	for _, team := range registrations {
		mount := root
		if placement.TeamBackup == nil {
			mount = filepath.Join(root, strconv.FormatInt(team.ID, 10))
		}
		archive, err := captureTeamArchive(ctx, mount, team, proofs[team.ID], combined, captured)
		if err != nil {
			return nil, err
		}
		archives = append(archives, archive)
		total += len(archive.files)
		if total > maxWorkspaceArchive {
			return nil, domain.ErrCapacity
		}
	}
	complete = true
	return archives, nil
}

func captureTeamArchive(ctx context.Context, root string, scope teamBackupSource, proof domain.TrialTeamProof, combined bool, captured time.Time) (teamArchive, error) {
	mount, err := openRegisteredWorkspace(root)
	if err != nil {
		return teamArchive{}, err
	}
	defer mount.Close()
	return captureMountedTeam(ctx, mount, scope, proof, combined, captured)
}

func captureMountedTeam(ctx context.Context, mount *os.Root, scope teamBackupSource, proof domain.TrialTeamProof, combined bool, captured time.Time) (teamArchive, error) {
	snapshotAt, _ := time.Parse(time.RFC3339, scope.SnapshotAt)
	stoppedAt, stoppedErr := time.Parse(time.RFC3339Nano, proof.StoppedAt)
	if proof.Operation != scope.StopOperation || stoppedErr != nil || snapshotAt.Before(stoppedAt) || captured.Before(snapshotAt) {
		return teamArchive{}, domain.ErrTeamNotStopped
	}
	var archive workspaceArchiveBuffer
	if _, err := workspace.ArchiveFiltered(ctx, mount, &archive, workspaceFileLimits, "", teamArchivePath); err != nil {
		clear(archive.Bytes())
		return teamArchive{}, errWorkspaceFiles
	}
	receipt, err := describeWorkspaceFiles(archive.Bytes())
	if err != nil {
		clear(archive.Bytes())
		return teamArchive{}, err
	}
	m := teamBackupManifest{teamBackupSource: scope, Combined: combined, CapturedAt: captured.Format(time.RFC3339Nano),
		ArchiveBytes: archive.Len(), workspaceFileReceipt: receipt}
	return teamArchive{manifest: m, files: archive.Bytes()}, nil
}

func checkTeamSnapshotClaim(ctx context.Context, placement trialPlacement, snapshotUID string) error {
	config, err := inClusterEnvironmentConfig(placement.Namespace)
	if err != nil {
		return errTeamConfiguration
	}
	kube, err := coreclient.NewForConfig(config)
	if err != nil {
		return errTeamConfiguration
	}
	claim, err := kube.PersistentVolumeClaims(placement.Namespace).Get(ctx, placement.WorkspaceClaim, meta.GetOptions{})
	if err != nil || claim.Status.Phase != core.ClaimBound || claim.DeletionTimestamp != nil ||
		string(claim.UID) != snapshotUID {
		return errWorkspaceFiles
	}
	return nil
}
