package systembackuptrial

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	domain "clawreef/internal/systembackuptrial/records"
	"clawreef/internal/systembackuptrial/workspace"
)

var errLiveWorkspace = errors.New("scheduled source workspace unavailable")
var errLiveChanged = errors.New("scheduled source workspace changed")

const scheduledMount = "/var/run/clawmanager-trial/schedule-source"

func (p trialPlacement) validLiveWorkspace() bool {
	return p.LiteSiteSnapshotUID != "" && p.ScheduleWorkspaceClaim != "" &&
		p.ScheduleWorkspaceClaim != p.WorkspaceClaim && p.ScheduleWorkspaceClaim != p.ArtifactClaim &&
		trialJobUID.MatchString(p.ScheduleWorkspaceUID) && p.ScheduleWorkspaceUID != p.LiteSiteSnapshotUID
}

// The manual snapshot is never a fallback for a scheduled occurrence or retry.
// The live mount is provisioned with the source Deployment, not from HTTP input.
func (s *Service) openLiveWorkspace(ctx context.Context, p trialPlacement) (*os.Root, error) {
	if !p.validLiveWorkspace() || s.value("SCHEDULE_WORKSPACE_ROOT") != scheduledMount {
		return nil, errLiveWorkspace
	}
	p.WorkspaceClaim = p.ScheduleWorkspaceClaim
	if checkTeamSnapshotClaim(ctx, p, p.ScheduleWorkspaceUID) != nil {
		return nil, errLiveWorkspace
	}
	root, err := openRegisteredWorkspace(scheduledMount)
	if err != nil {
		return nil, errLiveWorkspace
	}
	info, err := root.Stat(".")
	manual, manualErr := os.Stat(s.value("LITE_SITE_SOURCE_ROOT"))
	if err != nil || manualErr != nil || os.SameFile(info, manual) {
		root.Close()
		return nil, errLiveWorkspace
	}
	return root, nil
}

func (s *Service) liveWorkspaceReady(ctx context.Context, p trialPlacement) bool {
	root, err := s.openLiveWorkspace(ctx, p)
	if err != nil {
		return false
	}
	root.Close()
	return true
}

func teamLivePath(team teamBackupSource) string {
	return fmt.Sprintf("teams/user-%d/team-%d-shared", team.UserID, team.ID)
}

// Reuse the validated current stop proof, not the operation/time recorded for
// the historical manual snapshot. Never modify the registered team slice.
func captureLiveTeams(ctx context.Context, root *os.Root, uid string, teams []teamBackupSource, proofs map[int64]domain.TrialTeamProof) ([]teamArchive, error) {
	var archives []teamArchive
	var total int
	complete := false
	defer func() {
		if !complete {
			clearTeamArchives(archives)
		}
	}()
	at := time.Now().UTC()
	for _, team := range teams {
		proof := proofs[team.ID]
		team.SnapshotAt = at.Format(time.RFC3339Nano)
		team.SnapshotUID = uid
		team.StopOperation = proof.Operation
		if !team.valid() {
			return nil, domain.ErrTeamNotStopped
		}
		mount, err := openWorkspaceDirectory(root, teamLivePath(team))
		if err != nil {
			return nil, errLiveWorkspace
		}
		archive, err := captureMountedTeam(ctx, mount, team, proof, true, at)
		mount.Close()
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

func verifyLiveTeams(ctx context.Context, root *os.Root, archives []teamArchive) error {
	for _, item := range archives {
		mount, err := openWorkspaceDirectory(root, teamLivePath(item.manifest.teamBackupSource))
		if err != nil {
			return errLiveChanged
		}
		_, err = workspace.VerifyFiltered(ctx, mount, bytes.NewReader(item.files), workspaceFileLimits, "", teamArchivePath)
		mount.Close()
		if err != nil {
			return errLiveChanged
		}
	}
	return nil
}

func verifyLiveInstance(ctx context.Context, root *os.Root, location string, src io.Reader, teamInstances map[string]bool) error {
	home, err := openWorkspaceDirectory(root, location)
	if err != nil {
		return errLiveChanged
	}
	defer home.Close()
	if teamInstances[strings.TrimPrefix(filepath.Base(location), "instance-")] {
		_, err = workspace.VerifyFiltered(ctx, home, src, liteWorkspaceLimits, liteWorkspaceLayout(location), portableLiteTeamPath)
	} else {
		_, err = workspace.VerifyWithLayout(ctx, home, src, liteWorkspaceLimits, true, liteWorkspaceLayout(location))
	}
	if err != nil {
		return errLiveChanged
	}
	return nil
}
