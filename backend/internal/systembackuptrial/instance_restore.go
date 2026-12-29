package systembackuptrial

import (
	"context"
	"fmt"
	"strings"

	domain "clawreef/internal/systembackuptrial/records"
)

type instanceContentReceipt struct {
	nativeHistorySourceBinding
	Hermes    *historyReceipt       `json:"hermes_history,omitempty"`
	Native    *nativeHistoryReceipt `json:"native_history,omitempty"`
	Workspace *workspaceFileReceipt `json:"workspace_files,omitempty"`
	Directory *workspaceSelection   `json:"workspace_directory,omitempty"`
}

func (m manifest) contentReceipts() []instanceContentReceipt {
	var receipts []instanceContentReceipt
	for _, d := range m.Contents {
		receipt := instanceContentReceipt{nativeHistorySourceBinding: d.nativeHistorySourceBinding}
		if d.Hermes != nil {
			receipt.Hermes = &d.Hermes.historyReceipt
		}
		if d.Native != nil {
			receipt.Native = d.Native.receipt()
		}
		if d.Workspace != nil {
			receipt.Workspace, receipt.Directory = &d.Workspace.workspaceFileReceipt, &d.Workspace.workspaceSelection
		}
		receipts = append(receipts, receipt)
	}
	return receipts
}

type instanceRestoreContent struct {
	instanceArchiveContent
	target restoreContentTargets
	worker *Service
}

type instanceRestoreContents []instanceRestoreContent

func (items instanceRestoreContents) close() {
	for _, item := range items {
		item.target.close()
	}
}

func (s *Service) instanceRestoreTargets(ctx context.Context, bundle restoredArtifact, runtimeRoot string) (_ instanceRestoreContents, err error) {
	if len(bundle.contents) == 0 {
		return nil, nil
	}
	profile, err := s.environmentProfile()
	if err != nil || profile.Side != "target" {
		return nil, domain.ErrIsolation
	}
	var targets instanceRestoreContents
	defer func() {
		if err != nil {
			targets.close()
		}
	}()
	for _, item := range bundle.contents {
		d := item.descriptor
		worker, view, err := s.instanceService(profile, d.InstanceID)
		if err != nil {
			return nil, err
		}
		registered := view.Source.proWorkspace()
		if (registered != nil) != d.Pro || (registered != nil && registered.nativeHistorySourceBinding != d.nativeHistorySourceBinding) {
			return nil, domain.ErrIsolation
		}
		var binding nativeHistorySourceBinding
		switch {
		case view.Source.HermesHistory != nil:
			binding = nativeHistorySourceBinding{Runtime: "hermes", historySourceBinding: view.Source.HermesHistory.historySourceBinding}
		case view.Source.NativeHistory != nil:
			binding = nativeHistorySourceBinding{Runtime: view.Source.NativeHistory.Runtime, historySourceBinding: view.Source.NativeHistory.historySourceBinding}
		}
		if binding != d.nativeHistorySourceBinding ||
			(d.Workspace != nil && (view.Source.WorkspaceFiles == nil || !withinRegisteredWorkspace(*view.Source.WorkspaceFiles, d.Workspace.RelativeDir))) {
			return nil, domain.ErrIsolation
		}
		m := d.single()
		if runtimeRoot != "" {
			if m.Hermes != nil && worker.value("HERMES_HISTORY_TARGET_ROOT") != runtimeRoot {
				return nil, errHistory
			}
			if m.NativeHistory != nil && worker.value("NATIVE_HISTORY_TARGET_ROOT") != runtimeRoot {
				return nil, errNativeHistory
			}
			if m.Workspace != nil && worker.value("WORKSPACE_FILES_TARGET_ROOT") != runtimeRoot {
				return nil, errWorkspaceFiles
			}
		}
		sub := restoredArtifact{manifest: m, history: item.history, workspace: item.workspace}
		target, err := worker.restoreTargets(ctx, sub, runtimeRoot == "")
		if err != nil {
			return nil, err
		}
		targets = append(targets, instanceRestoreContent{item, target, worker})
		if runtimeRoot == "" {
			if err := targets[len(targets)-1].applyHistory(ctx, "preflight"); err != nil {
				return nil, err
			}
		}
	}
	return targets, nil
}

func withinRegisteredWorkspace(source workspaceSource, dir string) bool {
	_, ok := source.mountedPath(dir)
	return ok
}

func (items instanceRestoreContents) claims() []domain.TrialInstancePVC {
	var claims []domain.TrialInstancePVC
	for _, item := range items {
		if item.target.proPVC != nil {
			claims = append(claims, *item.target.proPVC)
		}
	}
	return claims
}

func instanceProofClaims(claims []domain.TrialInstancePVC) string {
	var layout strings.Builder
	for _, claim := range claims {
		fmt.Fprintf(&layout, "\x00%d:%s", claim.ID, claim.Claim)
	}
	return layout.String()
}

func (item instanceRestoreContent) applyHistory(ctx context.Context, operation string) error {
	m := item.descriptor.single()
	runtime, section := m.historySection()
	if section == nil {
		return nil
	}
	target := item.target.history
	// An admitted runtime only needs archive and storage identity. An initial
	// startup still verifies the exact restored history using its registered worker.
	if target.socket == "" {
		var err error
		target, err = item.worker.artifactHistoryTarget(m)
		if err != nil {
			return err
		}
	}
	err := target.run(ctx, operation, *section, item.history)
	if operation == "restore" && err != nil {
		err = target.run(ctx, "verify", *section, item.history)
	}
	if err != nil && runtime != "hermes" {
		return errNativeHistory
	}
	return err
}

func (items instanceRestoreContents) apply(ctx context.Context, operation string) error {
	for _, item := range items {
		if err := item.applyHistory(ctx, operation); err != nil {
			return err
		}
		if m := item.descriptor.Workspace; m != nil {
			if operation == "verify" {
				if err := verifyWorkspaceFiles(ctx, item.target.workspace, *m, item.workspace); err != nil {
					return err
				}
			} else if err := restoreWorkspaceFiles(ctx, item.target.workspace, *m, item.workspace); err != nil {
				return err
			}
		}
	}
	return nil
}
