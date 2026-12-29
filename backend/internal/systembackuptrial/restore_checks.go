package systembackuptrial

import (
	"context"
	"database/sql"

	domain "clawreef/internal/systembackuptrial/records"
)

type restoreCheck struct {
	Kind   string `json:"kind"`
	Passed bool   `json:"passed"`
}

func (s *Service) verifyPart(task *Task, kind string, check func() error) error {
	task.Stage = "verify_" + kind
	s.publish(*task)
	err := check()
	task.Checks = append(task.Checks, restoreCheck{Kind: kind, Passed: err == nil})
	return err
}

// Run after content writes, including on resume. The Lite proof must never be
// published until these reads of the final target state have succeeded.
func (s *Service) finishRestore(ctx context.Context, task *Task, reader *sql.DB, drill domain.DrillTarget, bundle restoredArtifact, placement domain.Placement, teams trialTeamRestores) error {
	verify := func() error {
		if len(teams) > 0 {
			if err := s.verifyPart(task, "team_files", func() error {
				root, err := s.openWorkspaceTarget()
				if err != nil {
					return err
				}
				defer root.Close()
				for _, team := range teams {
					if err := verifyWorkspaceAt(ctx, root, team.sharedLocation(), team.artifact.manifest.Team.workspaceFileReceipt, team.artifact.workspace); err != nil {
						return err
					}
					if !team.lite {
						if err := team.memberWorkspaces(ctx, root, false); err != nil {
							return err
						}
					}
				}
				return nil
			}); err != nil {
				return err
			}
		}
		if bundle.manifest.SkillHub != nil {
			if err := s.verifyPart(task, "skill_files", func() error {
				root, err := s.openSkillHubTarget()
				if err != nil {
					return err
				}
				defer root.Close()
				return restoreSkillHubFiles(ctx, root, bundle, false)
			}); err != nil {
				return err
			}
		}
		return s.verifyPart(task, "database", func() error {
			return domain.VerifyRestoredTrial(ctx, reader, drill, bundle.snapshot, placement)
		})
	}
	if bundle.manifest.Lite != nil {
		return s.restoreLiteWorkspaces(ctx, task, task.BackupID, drill.Database, bundle, teams, verify)
	}
	return verify()
}
