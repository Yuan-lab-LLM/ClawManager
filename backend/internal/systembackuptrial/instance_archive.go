package systembackuptrial

import (
	"context"
	"io"

	domain "clawreef/internal/systembackuptrial/records"
)

type instanceContentOption struct {
	nativeHistorySourceBinding
	Mode      string           `json:"mode"`
	Workspace *workspaceSource `json:"workspace,omitempty"`
}

type instanceContentSelection struct {
	nativeHistorySourceBinding
	SessionIDs  []string `json:"session_ids,omitempty"`
	RelativeDir string   `json:"relative_dir,omitempty"`
}

func (s backupSelection) validInstanceContents() bool {
	if len(s.Contents) == 0 {
		return true
	}
	if len(s.Contents) > maxInstanceContents || s.hasSingleContent() {
		return false
	}
	seen := make(map[int]bool, len(s.Contents))
	for _, item := range s.Contents {
		if !supportedWorkspaceRuntime(item.Runtime) || item.UserID <= 0 || item.InstanceID <= 0 ||
			seen[item.InstanceID] || (len(item.SessionIDs) == 0 && item.RelativeDir == "") ||
			(item.RelativeDir != "" && !validWorkspaceSelection(item.RelativeDir)) {
			return false
		}
		seen[item.InstanceID] = true
		if len(item.SessionIDs) == 0 {
			continue
		}
		selection := historySessionSelection{item.historySourceBinding, item.SessionIDs}
		if item.Runtime == "hermes" {
			if !selection.valid() {
				return false
			}
		} else if !(nativeHistorySelection{item.Runtime, selection}).valid() {
			return false
		}
	}
	return true
}

func (s backupSelection) hasSingleContent() bool {
	return s.HistorySHA256 != "" || s.WorkspaceSHA256 != "" ||
		s.HistorySessions != nil || s.NativeSessions != nil || s.WorkspaceDir != nil
}

type instanceContentManifest struct {
	nativeHistorySourceBinding
	Pro       bool                   `json:"pro,omitempty"`
	Hermes    *historyManifest       `json:"hermes_history,omitempty"`
	Native    *nativeHistoryManifest `json:"native_history,omitempty"`
	Workspace *workspaceManifest     `json:"workspace_files,omitempty"`
}

func (d instanceContentManifest) single() manifest {
	m := manifest{Hermes: d.Hermes, NativeHistory: d.Native, Workspace: d.Workspace}
	if d.Pro {
		if d.Runtime == "hermes" {
			m.HermesPro = &d.historySourceBinding
		} else {
			m.NativePro = &d.nativeHistorySourceBinding
		}
	}
	return m
}

func (d instanceContentManifest) valid() bool {
	if !supportedWorkspaceRuntime(d.Runtime) || d.UserID <= 0 || d.InstanceID <= 0 ||
		(d.Hermes == nil && d.Native == nil && d.Workspace == nil) {
		return false
	}
	return (d.Hermes == nil || (d.Runtime == "hermes" && d.matches(d.Hermes.UserID, d.Hermes.InstanceID))) &&
		(d.Native == nil || (d.Runtime != "hermes" && d.Runtime == d.Native.Runtime && d.matches(d.Native.UserID, d.Native.InstanceID))) &&
		(d.Workspace == nil || (d.Runtime == d.Workspace.Runtime && d.matches(d.Workspace.UserID, d.Workspace.InstanceID)))
}

type instanceArchiveContent struct {
	descriptor         instanceContentManifest
	history, workspace []byte
}

func (d instanceArchiveContent) write(w io.Writer) error {
	for _, data := range [][]byte{d.history, d.workspace} {
		if len(data) > 0 {
			if _, err := w.Write(data); err != nil {
				return err
			}
		}
	}
	return nil
}

func clearInstanceContents(contents []instanceArchiveContent) {
	for _, item := range contents {
		clear(item.history)
		clear(item.workspace)
	}
}

func readInstanceContents(r io.Reader, descriptors []instanceContentManifest) (_ []instanceArchiveContent, err error) {
	var out []instanceArchiveContent
	defer func() {
		if err != nil {
			clearInstanceContents(out)
		}
	}()
	seen := make(map[int]bool, len(descriptors))
	var total int
	for _, descriptor := range descriptors {
		if !descriptor.valid() || seen[descriptor.InstanceID] {
			return nil, errReadback
		}
		seen[descriptor.InstanceID] = true
		out = append(out, instanceArchiveContent{descriptor: descriptor})
		item := &out[len(out)-1]
		if _, section := descriptor.single().historySection(); section != nil {
			item.history, err = readArtifactSection(r, section.Bytes, maxHermesHistory)
			if err != nil {
				return nil, err
			}
		}
		if descriptor.Workspace != nil {
			item.workspace, err = readArtifactSection(r, descriptor.Workspace.ArchiveBytes, maxWorkspaceArchive)
			if err != nil {
				return nil, err
			}
		}
		total += len(item.history) + len(item.workspace)
		if total > maxHermesHistory+maxWorkspaceArchive {
			return nil, errReadback
		}
	}
	return out, nil
}

type instanceCapture struct {
	instanceContentSelection
	service *Service
	pro     bool
}

func (s *Service) prepareInstanceCaptures(selection *backupSelection) ([]instanceCapture, []domain.TrialInstancePVC, error) {
	if selection == nil || len(selection.Contents) == 0 {
		return nil, nil, nil
	}
	profile, err := s.environmentProfile()
	if err != nil || profile.Side != "source" {
		return nil, nil, domain.ErrTrialScope
	}
	items := make([]instanceCapture, 0, len(selection.Contents))
	var claims []domain.TrialInstancePVC
	for _, item := range selection.Contents {
		scoped, view, err := s.instanceService(profile, item.InstanceID)
		if err != nil {
			return nil, nil, err
		}
		worker, err := scoped.historySourceFor(item.Runtime)
		if err != nil || worker.binding != item.historySourceBinding {
			return nil, nil, domain.ErrTrialScope
		}
		pro := view.Source.proWorkspace()
		if pro != nil {
			claims = append(claims, pro.instancePVC(pro.claim))
		}
		items = append(items, instanceCapture{item, scoped, pro != nil})
	}
	return items, claims, nil
}

func captureInstanceContents(ctx context.Context, snapshot domain.Snapshot, requests []instanceCapture) (_ []instanceArchiveContent, err error) {
	out := make([]instanceArchiveContent, 0, len(requests))
	defer func() {
		if err != nil {
			clearInstanceContents(out)
		}
	}()
	var total int
	for _, request := range requests {
		descriptor := instanceContentManifest{nativeHistorySourceBinding: request.nativeHistorySourceBinding, Pro: request.pro}
		out = append(out, instanceArchiveContent{descriptor: descriptor})
		item := &out[len(out)-1]
		m := descriptor.single()
		if len(request.SessionIDs) != 0 {
			history := historySessionSelection{request.historySourceBinding, request.SessionIDs}
			if request.Runtime == "hermes" {
				item.history, err = request.service.selectedHistory(ctx, &backupSelection{HistorySessions: &history}, snapshot, m.HermesPro)
				if err == nil {
					value, describeErr := describeHistory(item.history, snapshot, m.HermesPro)
					item.descriptor.Hermes, err = &value, describeErr
				}
			} else {
				item.history, item.descriptor.Native, err = request.service.captureNativeHistory(ctx,
					nativeHistorySelection{request.Runtime, history}, snapshot, m.NativePro)
			}
			if err != nil {
				return nil, err
			}
		}
		if request.RelativeDir != "" {
			item.workspace, item.descriptor.Workspace, err = request.service.captureRegisteredWorkspace(ctx, snapshot,
				workspaceSelection{UserID: request.UserID, InstanceID: request.InstanceID, RelativeDir: request.RelativeDir}, m.proWorkspace())
			if err != nil {
				return nil, err
			}
		}
		total += len(item.history) + len(item.workspace)
		if total > maxHermesHistory+maxWorkspaceArchive || !item.descriptor.valid() {
			return nil, errReadback
		}
	}
	return out, nil
}
