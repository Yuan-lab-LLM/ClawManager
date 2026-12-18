package systembackuptrial

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	domain "clawreef/internal/systembackuptrial/records"

	"k8s.io/apimachinery/pkg/util/validation"
)

func (b historySourceBinding) instanceChoice() domain.TrialInstanceChoice {
	return domain.TrialInstanceChoice{ID: int64(b.InstanceID), UserID: int64(b.UserID)}
}

func (h *trialHermesPlacement) isPro() bool {
	return h != nil && h.ProSourceClaim != ""
}

type registeredProWorkspace struct {
	nativeHistorySourceBinding
	claim string
}

func (p trialPlacement) proWorkspace() *registeredProWorkspace {
	if n := p.NativeHistory; n != nil && n.isPro() {
		return &registeredProWorkspace{
			nativeHistorySourceBinding{Runtime: n.Runtime, historySourceBinding: n.historySourceBinding}, n.ProSourceClaim,
		}
	}
	if h := p.HermesHistory; h.isPro() {
		return &registeredProWorkspace{
			nativeHistorySourceBinding{Runtime: "hermes", historySourceBinding: h.historySourceBinding}, h.ProSourceClaim,
		}
	}
	return nil
}

func (p trialEnvironment) validProWorkspace() bool {
	pro := p.Source.proWorkspace()
	if pro == nil {
		return true
	}
	if len(validation.IsDNS1123Subdomain(pro.claim)) != 0 ||
		pro.claim == p.Source.WorkspaceClaim || pro.claim == p.Source.ArtifactClaim ||
		p.Target.WorkspaceClaim == "" || p.Target.WorkspaceClaim == p.Target.ArtifactClaim ||
		p.Target.WorkspaceStorageClass == "" || p.Target.WorkspaceStorageClass != p.Target.InstanceStorageClass ||
		proNamespacePrefix(p.Target.Namespace, pro.UserID) == "" {
		return false
	}
	if n := p.Source.NativeHistory; n != nil && (!proProjectRoot(n.SourceProjectRoot) || !proProjectRoot(n.TargetProjectRoot)) {
		return false
	}
	w := p.Source.WorkspaceFiles
	return w == nil || (w.Runtime == pro.Runtime && pro.matches(w.UserID, w.InstanceID) && strings.HasPrefix(w.RelativeRoot, "home/"))
}

func proProjectRoot(root string) bool {
	return root == "/config" || strings.HasPrefix(root, "/config/")
}

func proNamespacePrefix(namespace string, userID int) string {
	prefix, ok := strings.CutSuffix(namespace, fmt.Sprintf("-user-%d", userID))
	if !ok || !strings.HasPrefix(prefix, "cm-drill-") || len(validation.IsDNS1123Label(prefix)) != 0 ||
		strings.Contains(prefix, "--") {
		return ""
	}
	return prefix
}

func (b historySourceBinding) matches(userID, instanceID int) bool {
	return b.UserID == userID && b.InstanceID == instanceID
}

func (b nativeHistorySourceBinding) workspaceHome() string {
	return fmt.Sprintf("%s/user-%d/instance-%d/home", b.Runtime, b.UserID, b.InstanceID)
}

func (s *Service) checkContentOwner(ctx context.Context, source *sql.DB, database string, profile *trialEnvironment, binding historySourceBinding, runtime string) error {
	uuid := s.value("SOURCE_UUID")
	if pro := profile.Source.proWorkspace(); pro != nil {
		if pro.Runtime != runtime || pro.historySourceBinding != binding {
			return domain.ErrTrialScope
		}
		return domain.CheckTrialProOwner(ctx, source, database, uuid, pro.instancePVC(pro.claim))
	}
	return domain.CheckTrialLiteOwner(ctx, source, database, uuid, binding.instanceChoice(), runtime)
}

func (b nativeHistorySourceBinding) instancePVC(claim string) domain.TrialInstancePVC {
	return domain.TrialInstancePVC{TrialInstanceChoice: b.instanceChoice(), Runtime: b.Runtime, Claim: claim}
}

func (s *Service) selectedProWorkspace(selection *backupSelection) (*registeredProWorkspace, error) {
	if selection == nil || (selection.HistorySessions == nil && selection.NativeSessions == nil && selection.WorkspaceDir == nil) {
		return nil, nil
	}
	profile, err := s.environmentProfile()
	if err != nil || profile.Side != "source" {
		return nil, domain.ErrTrialScope
	}
	pro := profile.Source.proWorkspace()
	if pro == nil {
		return nil, nil
	}
	if selection.HistorySHA256 != "" || selection.WorkspaceSHA256 != "" ||
		(selection.HistorySessions != nil && (pro.Runtime != "hermes" || selection.HistorySessions.historySourceBinding != pro.historySourceBinding)) ||
		(selection.NativeSessions != nil && (selection.NativeSessions.Runtime != pro.Runtime ||
			selection.NativeSessions.historySourceBinding != pro.historySourceBinding)) ||
		(selection.WorkspaceDir != nil && (!pro.matches(selection.WorkspaceDir.UserID, selection.WorkspaceDir.InstanceID) ||
			!strings.HasPrefix(selection.WorkspaceDir.RelativeDir, "home/"))) {
		return nil, domain.ErrTrialScope
	}
	return pro, nil
}

func nativeHistoryOwner(snapshot domain.Snapshot, userID, instanceID int, runtime string, pro *nativeHistorySourceBinding) bool {
	if pro == nil {
		return historyBelongsToRuntime(snapshot, userID, instanceID, runtime)
	}
	return pro.Runtime == runtime && pro.matches(userID, instanceID) &&
		domain.HasTrialProInstance(snapshot, pro.instanceChoice(), runtime)
}

func (m manifest) proWorkspace() *nativeHistorySourceBinding {
	if m.HermesPro != nil {
		return &nativeHistorySourceBinding{Runtime: "hermes", historySourceBinding: *m.HermesPro}
	}
	return m.NativePro
}

func (m manifest) validProWorkspace(snapshot domain.Snapshot) bool {
	if (m.HermesPro != nil && m.NativePro != nil) || (m.NativePro != nil && !supportedNativeHistory(m.NativePro.Runtime)) {
		return false
	}
	b := m.proWorkspace()
	return b == nil || ((m.NativeHistory != nil || m.Hermes != nil || m.Workspace != nil) &&
		domain.HasTrialProInstance(snapshot, b.instanceChoice(), b.Runtime) &&
		(m.Hermes == nil || (b.Runtime == "hermes" && b.matches(m.Hermes.UserID, m.Hermes.InstanceID))) &&
		(m.NativeHistory == nil || (b.Runtime == m.NativeHistory.Runtime && b.matches(m.NativeHistory.UserID, m.NativeHistory.InstanceID) &&
			proProjectRoot(m.NativeHistory.SourceRoot))) &&
		(m.Workspace == nil || (m.Workspace.Runtime == b.Runtime && b.matches(m.Workspace.UserID, m.Workspace.InstanceID) &&
			strings.HasPrefix(m.Workspace.RelativeDir, "home/"))))
}

func (s *Service) proRestorePVC(m manifest) (*domain.TrialInstancePVC, error) {
	binding := m.proWorkspace()
	if m.Hermes == nil && m.Workspace == nil && m.NativeHistory == nil && binding == nil {
		return nil, nil
	}
	profile, err := s.environmentProfile()
	pro := profile.Source.proWorkspace()
	if binding == nil {
		if err == nil && profile.Side == "target" && pro != nil {
			return nil, domain.ErrIsolation
		}
		return nil, nil
	}
	if err != nil || profile.Side != "target" || pro == nil || pro.nativeHistorySourceBinding != *binding {
		return nil, domain.ErrIsolation
	}
	root, err := s.openWorkspaceTarget()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	mount, err := openWorkspaceDirectory(root, binding.workspaceHome())
	if err != nil {
		return nil, errWorkspaceFiles
	}
	defer mount.Close()
	if !writableWorkspaceMount(mount) {
		return nil, errWorkspaceFiles
	}
	pvc := binding.instancePVC(profile.Target.WorkspaceClaim)
	return &pvc, nil
}
