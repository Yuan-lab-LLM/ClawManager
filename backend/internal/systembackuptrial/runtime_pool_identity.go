package systembackuptrial

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"slices"
	"time"

	"clawreef/internal/config"
	"clawreef/internal/models"
	"clawreef/internal/repository"
	"clawreef/internal/services/k8s"
	upper "github.com/upper/db/v4"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// ConfigureRestoredPoolIdentity supports process pools created before the
// Downward API UID was included. Never roll an existing pool to add an env var.
func (s *Service) ConfigureRestoredPoolIdentity(session upper.Session, repo repository.RuntimePodRepository, cfg config.RuntimePoolConfig) {
	raw := s.value("RUNTIME_POOLS")
	if raw == "" || cfg.ContainerSlots != 0 {
		return
	}
	profile, err := s.environmentProfile()
	var plan restoredPoolPlan
	if err != nil || profile.Side != "target" || json.Unmarshal([]byte(raw), &plan) != nil || !plan.valid(profile.Target, cfg) || s.env("CLAWMANAGER_OPENCLAW_RUNTIME_RECEIPT_PVC_BINDINGS") != "" {
		return
	}
	cluster, err := inClusterEnvironmentConfig(cfg.Namespace)
	if err != nil {
		return
	}
	client, err := kubernetes.NewForConfig(cluster)
	if err != nil {
		return
	}
	verify := func(ctx context.Context, row *models.RuntimePod) error {
		if row.PodUID != nil && *row.PodUID != "" {
			return nil
		}
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		uid, err := plan.verifiedPodUID(ctx, client, profile.Target, cfg, s.env(runtimeActivationHash), row)
		if err != nil {
			return err
		}
		row.PodUID = &uid
		return nil
	}
	// A subsequent authenticated re-registration by an older Agent must not
	// erase the verified UID or silently move an existing identity.
	if setter, ok := repo.(interface {
		SetRuntimePodRegistrationVerifier(func(context.Context, *models.RuntimePod) error)
	}); ok {
		setter.SetRuntimePodRegistrationVerifier(func(ctx context.Context, row *models.RuntimePod) error {
			if row.PodUID != nil && *row.PodUID != "" {
				return nil
			}
			prior, err := repo.GetByNamespaceName(ctx, row.Namespace, row.PodName)
			if err != nil {
				return err
			}
			if prior != nil {
				row.CreatedAt = prior.CreatedAt
			}
			if err := verify(ctx, row); err != nil {
				return err
			}
			if prior != nil && prior.PodUID != nil && *prior.PodUID != "" && *prior.PodUID != *row.PodUID {
				return errors.New("restored pool UID changed")
			}
			return nil
		})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	rows, err := repo.List(ctx, "")
	if err != nil {
		log.Print("trial pool identity: registration list unavailable")
		return
	}
	for i := range rows {
		row := &rows[i]
		if row.Namespace != cfg.Namespace || (row.PodUID != nil && *row.PodUID != "") {
			continue
		}
		err := verify(ctx, row)
		if err == nil {
			err = bindRestoredPodUID(ctx, session, row)
		}
		if err != nil {
			log.Printf("trial pool identity: %s: %v", row.PodName, err)
		}
	}
}

func (p restoredPoolPlan) verifiedPodUID(ctx context.Context, client kubernetes.Interface, t trialPlacement, c config.RuntimePoolConfig, hash string, row *models.RuntimePod) (string, error) {
	kind := row.RuntimeType
	if (kind != "hermes" && !supportedNativeHistory(kind)) || !p.valid(t, c) || row.Namespace != t.Namespace ||
		row.DeploymentName != k8s.RuntimeSlotPoolName(c.SlotPoolPrefix, kind) || !trialImage.MatchString(p.Images[kind]) || row.ImageRef != p.Images[kind] ||
		row.PodIP == nil || net.ParseIP(*row.PodIP) == nil || row.NodeName == nil || *row.NodeName == "" || row.AgentEndpoint == nil ||
		*row.AgentEndpoint != "http://"+net.JoinHostPort(*row.PodIP, "19090") || slices.Contains(row.Capabilities(), "container-slots-v1") {
		return "", errors.New("unverified restored pool registration")
	}
	cm, err := client.AppsV1().Deployments(t.Namespace).Get(ctx, t.RuntimeActivation.Deployment, meta.GetOptions{})
	if err != nil || !p.matchesCM(cm, t, c, hash) {
		return "", errors.New("restored manager changed")
	}
	pod, err := client.CoreV1().Pods(t.Namespace).Get(ctx, row.PodName, meta.GetOptions{})
	if err != nil {
		return "", err
	}
	if pod.UID == "" || pod.DeletionTimestamp != nil || pod.CreationTimestamp.IsZero() || (!row.CreatedAt.IsZero() && pod.CreationTimestamp.Time.After(row.CreatedAt)) ||
		pod.Status.Phase != core.PodRunning || pod.Status.PodIP != *row.PodIP || pod.Spec.NodeName != *row.NodeName ||
		pod.Labels["clawmanager.io/runtime-type"] != kind || len(pod.Spec.Containers) != 1 || pod.Spec.Containers[0].Name != "runtime" || pod.Spec.Containers[0].Image != row.ImageRef {
		return "", errors.New("restored pool Pod changed")
	}
	uid := string(pod.UID)
	resolver := k8s.NewRuntimeDeploymentService(client).(k8s.RuntimePodControllerResolver)
	owner, err := resolver.ResolveRuntimePodController(ctx, t.Namespace, pod.Name, uid)
	if err != nil {
		return "", err
	}
	if owner.DeploymentName != row.DeploymentName || owner.RuntimeType != kind {
		return "", errors.New("restored pool owner changed")
	}
	if _, err := k8s.ResolveRuntimePersistentStorage(ctx, client, t.Namespace, pod.Name, uid, c.WorkspaceRoot); err != nil {
		return "", err
	}
	pvc, err := client.CoreV1().PersistentVolumeClaims(t.Namespace).Get(ctx, t.WorkspaceClaim, meta.GetOptions{})
	if err != nil || pvc.DeletionTimestamp != nil || pvc.Status.Phase != core.ClaimBound || string(pvc.UID) != p.WorkspaceUID || pvc.Spec.VolumeName != p.Volume ||
		!slices.ContainsFunc(pod.Spec.Volumes, func(v core.Volume) bool {
			return v.Name == "workspaces" && v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == t.WorkspaceClaim
		}) ||
		!slices.ContainsFunc(pod.Spec.Containers[0].VolumeMounts, func(m core.VolumeMount) bool {
			return m.Name == "workspaces" && m.MountPath == c.WorkspaceRoot && m.SubPath == "" && m.SubPathExpr == "" && !m.ReadOnly
		}) {
		return "", errors.New("restored pool workspace changed")
	}
	return uid, nil
}

// Keep API reads outside the admission lock. A competing registration or
// management operation wins. Never replay a stale Agent heartbeat or metrics.
func bindRestoredPodUID(ctx context.Context, session upper.Session, row *models.RuntimePod) error {
	return session.TxContext(ctx, func(tx upper.Session) error {
		if err := repository.LockRuntimeManagementAdmission(ctx, tx); err != nil {
			return err
		}
		if err := repository.CheckRuntimeControlAdmission(ctx, tx, row.RuntimeType, ""); err != nil {
			return err
		}
		if err := repository.CheckRuntimePodDeletionIntent(ctx, tx, row.Namespace, row.DeploymentName); err != nil {
			return err
		}
		used, err := tx.SQL().QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM runtime_pods WHERE pod_uid=?)", *row.PodUID)
		if err != nil {
			return err
		}
		var exists bool
		if err := used.Scan(&exists); err != nil {
			return err
		}
		if exists {
			return errors.New("restored Pod UID already registered")
		}
		result, err := tx.SQL().ExecContext(ctx, `UPDATE runtime_pods SET pod_uid=?, observation_json=NULL, observation_at=NULL
 WHERE id=? AND (pod_uid IS NULL OR pod_uid='') AND BINARY namespace=? AND BINARY pod_name=? AND BINARY deployment_name=?
 AND BINARY runtime_type=? AND BINARY pod_ip=? AND BINARY node_name=? AND BINARY agent_endpoint=? AND BINARY image_ref=? AND created_at=?`,
			*row.PodUID, row.ID, row.Namespace, row.PodName, row.DeploymentName, row.RuntimeType, *row.PodIP, *row.NodeName, *row.AgentEndpoint, row.ImageRef, row.CreatedAt)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return fmt.Errorf("restored registration changed (%d rows)", n)
		}
		return nil
	}, nil)
}
