package systembackuptrial

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/netip"
	"slices"
	"strings"
	"time"

	"clawreef/internal/config"
	"clawreef/internal/repository"
	"clawreef/internal/services/k8s"
	domain "clawreef/internal/systembackuptrial/records"
	upper "github.com/upper/db/v4"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
)

// Supplied by the target operator, never by the imported backup.
type restoredPoolPlan struct {
	WorkspaceUID string            `json:"workspace_uid"`
	Volume       string            `json:"volume_name"`
	Service      string            `json:"backend_service"`
	Secret       string            `json:"agent_secret"`
	Images       map[string]string `json:"images"`
	ProxyCIDRs   string            `json:"trusted_proxy_cidrs"`
}

func restoredPoolTypes(snapshot domain.Snapshot) ([]string, error) {
	var result []string
	for _, table := range snapshot.Tables {
		if table.Name != "instances" {
			continue
		}
		for _, row := range table.Rows {
			if row["instance_mode"].String() == "pro" {
				continue
			}
			kind := row["type"].String()
			if row["instance_mode"].String() != "lite" || (kind != "hermes" && !supportedNativeHistory(kind)) {
				return nil, repository.ErrRuntimeOperationScopeUnknown
			}
			if row["runtime_security_profile"].String() == "" && !slices.Contains(result, kind) {
				result = append(result, kind)
			}
		}
	}
	slices.Sort(result)
	return result, nil
}

// Only the initial verified admission may bootstrap. A later restart must not
// undo a deliberate pool deletion or interfere with a replacement/upgrade.
func (s *Service) bootstrapRestoredPools(ctx context.Context, session upper.Session, target trialPlacement, cfg config.RuntimePoolConfig, snapshot domain.Snapshot) {
	raw := s.value("RUNTIME_POOLS")
	if raw == "" {
		return
	}
	kinds, err := restoredPoolTypes(snapshot)
	if err != nil {
		log.Printf("trial pool bootstrap: %v", err)
		return
	}
	if len(kinds) == 0 {
		return
	}
	var plan restoredPoolPlan
	if json.Unmarshal([]byte(raw), &plan) != nil || !plan.valid(target, cfg) || s.env("CLAWMANAGER_OPENCLAW_RUNTIME_RECEIPT_PVC_BINDINGS") != "" {
		log.Print("trial pool bootstrap: incompatible target registration")
		return
	}
	cluster, err := inClusterEnvironmentConfig(target.Namespace)
	if err != nil {
		log.Print("trial pool bootstrap: unverified namespace")
		return
	}
	client, err := kubernetes.NewForConfig(cluster)
	if err != nil {
		log.Print("trial pool bootstrap: client unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	admit := func(ctx context.Context, kind string) error {
		// Complete the short DB admission transaction before any Kubernetes write.
		return session.TxContext(ctx, func(tx upper.Session) error {
			if err := repository.LockRuntimeManagementAdmission(ctx, tx); err != nil {
				return err
			}
			if err := repository.CheckRuntimeControlAdmission(ctx, tx, kind, ""); err != nil {
				return err
			}
			row, err := tx.SQL().QueryRowContext(ctx, `SELECT EXISTS(
            SELECT 1 FROM runtime_pods WHERE runtime_type=?
            OR COALESCE(runtime_type,'') NOT IN ('hermes','openclaw','opencode','deepseek-harness')
        ) OR EXISTS(
            SELECT 1 FROM instance_runtime_bindings WHERE runtime_type=?
            OR COALESCE(runtime_type,'') NOT IN ('hermes','openclaw','opencode','deepseek-harness')
        )`, kind, kind)
			if err != nil {
				return err
			}
			var occupied bool
			if err := row.Scan(&occupied); err != nil {
				return err
			}
			if occupied {
				return fmt.Errorf("existing or unscoped runtime state")
			}
			return nil
		}, nil)
	}
	for _, kind := range kinds {
		poolCtx, stop := context.WithTimeout(ctx, 3*time.Second)
		result := plan.createMissing(poolCtx, client, target, cfg, s.env(runtimeActivationHash), kind, admit)
		stop()
		log.Printf("trial pool bootstrap: %s %s", kind, result)
	}
}

func (p restoredPoolPlan) valid(t trialPlacement, c config.RuntimePoolConfig) bool {
	if t.RuntimeActivation == nil || !t.RuntimeActivation.EnableRuntimePools || !t.validRuntimeActivation() ||
		!strings.HasPrefix(t.Namespace, "cm-drill-") || t.Namespace != c.Namespace || t.WorkspaceClaim != c.WorkspacePVCClaimName ||
		!trialJobUID.MatchString(p.WorkspaceUID) || len(validation.IsDNS1123Subdomain(p.Volume)) != 0 ||
		len(validation.IsDNS1035Label(p.Service)) != 0 || len(validation.IsDNS1123Subdomain(p.Secret)) != 0 ||
		!c.SchedulerEnabled || c.ContainerSlots != 0 || c.NetworkIsolation || c.PodUserNamespaces || c.SandboxProfile != "" ||
		c.WorkspaceNFSServer != "" || len(c.AgentControlToken) < 32 || len(c.AgentReportToken) < 32 ||
		c.AgentControlToken == c.AgentReportToken || !strings.HasPrefix(c.WorkspaceRoot, "/") || c.WorkspaceRoot == "/" {
		return false
	}
	for _, cidr := range strings.Split(p.ProxyCIDRs, ",") {
		prefix, err := netip.ParsePrefix(cidr)
		if err != nil || prefix.Bits() == 0 {
			return false
		}
	}
	return true
}

func (p restoredPoolPlan) matchesCM(d *apps.Deployment, t trialPlacement, c config.RuntimePoolConfig, hash string) bool {
	act := t.RuntimeActivation
	pod := d.Spec.Template.Spec
	if d.UID != act.UID || d.DeletionTimestamp != nil || pod.ServiceAccountName != t.ServiceAccount ||
		d.Spec.Replicas == nil || *d.Spec.Replicas != 1 || !ciphertextDigest.MatchString(hash) {
		return false
	}
	for _, cm := range pod.Containers {
		if cm.Name != act.Container || cm.Image != t.Image {
			continue
		}
		for name, want := range map[string]string{runtimeActivationHash: hash, "RUNTIME_WORKSPACE_ROOT": c.WorkspaceRoot, "RUNTIME_AGENT_CONTROL_TOKEN": "runtime-agent-control-token", "RUNTIME_AGENT_REPORT_TOKEN": "runtime-agent-report-token"} {
			found := false
			for _, v := range cm.Env {
				if v.Name != name {
					continue
				}
				if found {
					return false
				}
				found = true
				if strings.HasPrefix(name, "RUNTIME_AGENT_") {
					if v.ValueFrom == nil || v.ValueFrom.SecretKeyRef == nil || v.ValueFrom.SecretKeyRef.Name != p.Secret || v.ValueFrom.SecretKeyRef.Key != want {
						return false
					}
				} else if v.Value != want || v.ValueFrom != nil {
					return false
				}
			}
			if !found {
				return false
			}
		}
		for _, m := range cm.VolumeMounts {
			if m.MountPath != c.WorkspaceRoot || m.ReadOnly || m.SubPath != "" || m.SubPathExpr != "" {
				continue
			}
			for _, v := range pod.Volumes {
				if v.Name == m.Name && v.PersistentVolumeClaim != nil && !v.PersistentVolumeClaim.ReadOnly && v.PersistentVolumeClaim.ClaimName == t.WorkspaceClaim {
					return true
				}
			}
		}
	}
	return false
}

func (p restoredPoolPlan) createMissing(ctx context.Context, client kubernetes.Interface, t trialPlacement, c config.RuntimePoolConfig, hash, kind string, admit func(context.Context, string) error) string {
	name := k8s.RuntimeSlotPoolName(c.SlotPoolPrefix, kind)
	if (kind != "hermes" && !supportedNativeHistory(kind)) || !p.valid(t, c) || len(validation.IsDNS1123Label(name)) != 0 || !trialImage.MatchString(p.Images[kind]) {
		return "unregistered"
	}
	deps := client.AppsV1().Deployments(t.Namespace)
	observed, err := deps.List(ctx, meta.ListOptions{})
	if err != nil {
		return "deployment_list_failed"
	}
	var cm *apps.Deployment
	for i := range observed.Items {
		d := &observed.Items[i]
		if d.Name == name || d.Labels["clawmanager.io/runtime-type"] == kind || d.Spec.Template.Labels["clawmanager.io/runtime-type"] == kind {
			return "existing_pool_preserved"
		}
		if d.Name == t.RuntimeActivation.Deployment {
			cm = d
		}
	}
	if cm == nil || !p.matchesCM(cm, t, c, hash) {
		return "manager_changed"
	}
	api := client.CoreV1()
	svc, err := api.Services(t.Namespace).Get(ctx, p.Service, meta.GetOptions{})
	if err != nil || svc.DeletionTimestamp != nil || svc.Spec.Type == core.ServiceTypeExternalName || len(svc.Spec.Selector) == 0 ||
		!labels.SelectorFromSet(svc.Spec.Selector).Matches(labels.Set(cm.Spec.Template.Labels)) ||
		!slices.ContainsFunc(svc.Spec.Ports, func(port core.ServicePort) bool { return port.Port == 9001 && port.Protocol == core.ProtocolTCP }) {
		return "backend_service_mismatch"
	}
	pvc, err := api.PersistentVolumeClaims(t.Namespace).Get(ctx, t.WorkspaceClaim, meta.GetOptions{})
	if err != nil || pvc.DeletionTimestamp != nil || pvc.Status.Phase != core.ClaimBound || string(pvc.UID) != p.WorkspaceUID ||
		pvc.Spec.VolumeName != p.Volume || pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName != t.WorkspaceStorageClass ||
		(pvc.Spec.VolumeMode != nil && *pvc.Spec.VolumeMode != core.PersistentVolumeFilesystem) {
		return "workspace_changed"
	}
	node := cm.Spec.Template.Spec.NodeSelector[core.LabelHostname]
	if !slices.Contains(pvc.Spec.AccessModes, core.ReadWriteMany) && (!slices.Contains(pvc.Spec.AccessModes, core.ReadWriteOnce) || node == "") {
		return "workspace_not_shareable"
	}
	backend := "http://" + p.Service + "." + t.Namespace + ".svc.cluster.local:9001"
	desired := k8s.BuildRuntimeDeployment(k8s.RuntimeDeploymentSpec{Name: name, Namespace: t.Namespace, RuntimeType: kind, Image: p.Images[kind], Replicas: 1,
		WorkspacePVCClaimName: t.WorkspaceClaim, WorkspaceMountPath: c.WorkspaceRoot, GatewayPortStart: c.GatewayPortStart, GatewayPortEnd: c.GatewayPortEnd,
		BackendURL: backend, TrustedProxyCIDRs: p.ProxyCIDRs})
	pod := &desired.Spec.Template.Spec
	off := false
	pod.AutomountServiceAccountToken = &off
	if security := cm.Spec.Template.Spec.SecurityContext; security != nil && security.FSGroup != nil {
		policy := core.FSGroupChangeOnRootMismatch
		if security.FSGroupChangePolicy == nil || *security.FSGroupChangePolicy != policy {
			return "unsafe_workspace_permissions"
		}
		pod.SecurityContext = &core.PodSecurityContext{FSGroup: security.FSGroup, FSGroupChangePolicy: &policy}
	}
	pod.NodeSelector = cm.Spec.Template.Spec.NodeSelector
	pod.Tolerations = cm.Spec.Template.Spec.Tolerations
	pod.ImagePullSecrets = cm.Spec.Template.Spec.ImagePullSecrets
	agent := &pod.Containers[0]
	agent.Env = append(agent.Env, core.EnvVar{Name: "POD_UID", ValueFrom: &core.EnvVarSource{
		FieldRef: &core.ObjectFieldSelector{APIVersion: "v1", FieldPath: "metadata.uid"},
	}})
	for i := range agent.Env {
		v := &agent.Env[i]
		if strings.HasSuffix(v.Name, "_AGENT_CONTROL_TOKEN") || strings.HasSuffix(v.Name, "_AGENT_REPORT_TOKEN") {
			key := "runtime-agent-control-token"
			if strings.HasSuffix(v.Name, "_REPORT_TOKEN") {
				key = "runtime-agent-report-token"
			}
			v.ValueFrom = &core.EnvVarSource{SecretKeyRef: &core.SecretKeySelector{LocalObjectReference: core.LocalObjectReference{Name: p.Secret}, Key: key}}
		}
	}
	if kind == "hermes" {
		agent.Env = append(agent.Env, core.EnvVar{Name: "CLAWMANAGER_CONTROL_UI_ORIGIN", Value: backend})
	}
	if err := admit(ctx, kind); err != nil {
		if errors.Is(err, repository.ErrRuntimeOperationScopeUnknown) {
			return "unknown_runtime_scope"
		}
		return "runtime_admission_blocked"
	}
	// Ensure also updates existing objects. Use atomic Create so a competing
	// controller always wins and its identity, image and capacity stay intact.
	_, err = deps.Create(ctx, desired, meta.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return "existing_pool_preserved"
	}
	if err != nil {
		return "create_failed"
	}
	return "created"
}
