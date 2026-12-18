package systembackuptrial

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	domain "clawreef/internal/systembackuptrial/records"
	"k8s.io/apimachinery/pkg/util/validation"
)

const maxInstanceContents = 16

type trialInstancePlacement struct {
	SourceClaim string                `json:"source_workspace_claim"`
	TargetClaim string                `json:"target_workspace_claim"`
	Hermes      *trialHermesPlacement `json:"hermes_history,omitempty"`
	Native      *trialNativePlacement `json:"native_history,omitempty"`
	Workspace   *workspaceSource      `json:"workspace_files,omitempty"`
}

func (p trialInstancePlacement) binding() nativeHistorySourceBinding {
	if p.Hermes != nil {
		return nativeHistorySourceBinding{Runtime: "hermes", historySourceBinding: p.Hermes.historySourceBinding}
	}
	if p.Native != nil {
		return nativeHistorySourceBinding{Runtime: p.Native.Runtime, historySourceBinding: p.Native.historySourceBinding}
	}
	return nativeHistorySourceBinding{}
}

func (p trialEnvironment) forInstance(entry trialInstancePlacement) trialEnvironment {
	p.Contents = nil
	p.Source.WorkspaceClaim = entry.SourceClaim
	p.Source.HermesHistory, p.Source.NativeHistory, p.Source.WorkspaceFiles = entry.Hermes, entry.Native, entry.Workspace
	p.Target.WorkspaceClaim = entry.TargetClaim
	return p
}

func (p trialEnvironment) validInstancePlacements() bool {
	if len(p.Contents) == 0 {
		return true
	}
	if len(p.Contents) > maxInstanceContents || p.Source.HermesHistory != nil ||
		p.Source.NativeHistory != nil || p.Source.WorkspaceFiles != nil || p.Target.WorkspaceClaim == "" ||
		p.Target.WorkspaceClaim == p.Target.ArtifactClaim {
		return false
	}
	instances, sourceProClaims, targetProClaims := map[int]bool{}, map[string]bool{}, map[string]bool{}
	for _, entry := range p.Contents {
		binding := entry.binding()
		if binding.InstanceID <= 0 || instances[binding.InstanceID] ||
			len(validation.IsDNS1123Subdomain(entry.SourceClaim)) != 0 ||
			len(validation.IsDNS1123Subdomain(entry.TargetClaim)) != 0 ||
			entry.SourceClaim == p.Source.ArtifactClaim || entry.TargetClaim == p.Target.ArtifactClaim {
			return false
		}
		instances[binding.InstanceID] = true
		view := p.forInstance(entry)
		if !view.Source.validHermesSource() || !view.Source.validNativeSource() || !view.validProWorkspace() {
			return false
		}
		if w := entry.Workspace; w != nil && (!w.valid(view.Source) || w.Runtime != binding.Runtime ||
			!binding.matches(w.UserID, w.InstanceID)) {
			return false
		}
		if pro := view.Source.proWorkspace(); pro != nil {
			if sourceProClaims[pro.claim] || targetProClaims[entry.TargetClaim] || entry.TargetClaim == p.Target.WorkspaceClaim {
				return false
			}
			sourceProClaims[pro.claim], targetProClaims[entry.TargetClaim] = true, true
		} else if entry.TargetClaim != p.Target.WorkspaceClaim {
			return false
		}
	}
	for _, entry := range p.Contents {
		if sourceProClaims[entry.SourceClaim] {
			return false
		}
	}
	return true
}

func (s *Service) instanceService(p trialEnvironment, id int) (*Service, trialEnvironment, error) {
	for _, entry := range p.Contents {
		if entry.binding().InstanceID != id {
			continue
		}
		view := p.forInstance(entry)
		prefix := fmt.Sprintf("SYSTEM_BACKUP_TRIAL_CONTENT_%d_", id)
		scoped := New(func(name string) string {
			key := strings.TrimPrefix(name, "SYSTEM_BACKUP_TRIAL_")
			if strings.HasPrefix(key, "HERMES_HISTORY_") || strings.HasPrefix(key, "NATIVE_HISTORY_") ||
				strings.HasPrefix(key, "WORKSPACE_FILES_") {
				return s.env(prefix + key)
			}
			return s.env(name)
		})
		scoped.instanceProfile = &view
		return scoped, view, nil
	}
	return nil, trialEnvironment{}, domain.ErrTrialScope
}

// The legacy endpoints still accept unqualified inventory requests.
func (s *Service) inventoryService(p trialEnvironment, query url.Values) (*Service, trialEnvironment, error) {
	ids, present := query["instance_id"]
	if !present && len(p.Contents) == 0 {
		return s, p, nil
	}
	if len(ids) != 1 {
		return nil, trialEnvironment{}, domain.ErrTrialScope
	}
	id, err := strconv.Atoi(ids[0])
	if err != nil || id <= 0 || strconv.Itoa(id) != ids[0] {
		return nil, trialEnvironment{}, domain.ErrTrialScope
	}
	return s.instanceService(p, id)
}
