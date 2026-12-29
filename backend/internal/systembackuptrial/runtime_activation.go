package systembackuptrial

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	domain "clawreef/internal/systembackuptrial/records"
	"github.com/gin-gonic/gin"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	appsclient "k8s.io/client-go/kubernetes/typed/apps/v1"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
)

const runtimeActivationHash = "SYSTEM_BACKUP_TRIAL_RUNTIME_ACTIVATION_SHA256"
const runtimeActivationDigest = "RUNTIME_EXPECTED_CIPHERTEXT_SHA256"
const runtimeDSNMount = "/var/run/trial-runtime"

var errTrialActivationWorkspace = errors.New("trial runtime workspace claim is not ready")

type trialRuntimeDeployment struct {
	Deployment         string    `json:"deployment"`
	UID                types.UID `json:"uid"`
	Container          string    `json:"container"`
	EnableRuntimePools bool      `json:"enable_runtime_pools,omitempty"`
}

func (p trialPlacement) validRuntimeActivation() bool {
	a := p.RuntimeActivation
	return a == nil || (len(validation.IsDNS1123Subdomain(a.Deployment)) == 0 &&
		len(validation.IsDNS1123Label(a.Container)) == 0 && trialJobUID.MatchString(string(a.UID)) &&
		p.RuntimeSecret != "" && p.WorkspaceClaim != "" && p.WorkspaceClaim != p.ArtifactClaim)
}

type runtimeActivationRequest struct {
	taskID           string
	Proof            string `json:"proof"`
	CiphertextSHA256 string `json:"ciphertext_sha256"`
}

func activationHash(proof string) string {
	digest := sha256.Sum256([]byte(proof))
	return hex.EncodeToString(digest[:])
}

// An authenticated management session must not survive a change of user
// database. Derive a stable, distinct signer for this activation.
func ActivatedRuntimeJWTSecret(secret, backup, expectedHash string) string {
	if !ciphertextDigest.MatchString(expectedHash) {
		return secret
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = fmt.Fprintf(mac, "clawmanager.trial-runtime-jwt.v1:%s:%s", backup, expectedHash)
	return hex.EncodeToString(mac.Sum(nil))
}

// The process registers this only after admitting the restored database and
// workspace. The browser can check the same-origin startup while the management
// account's session is being replaced by the restored account database.
func RegisterRuntimeActivationProof(api *gin.RouterGroup, backup, namespace, expectedHash string) {
	if !ciphertextDigest.MatchString(expectedHash) {
		return
	}
	api.GET("/trial-runtime/activation", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		proof := c.GetHeader("X-Trial-Activation-Proof")
		if !ciphertextDigest.MatchString(proof) || subtle.ConstantTimeCompare([]byte(activationHash(proof)), []byte(expectedHash)) != 1 {
			c.AbortWithStatus(http.StatusNotFound)
			return
		}
		c.JSON(http.StatusOK, gin.H{"backup_id": backup, "namespace": namespace})
	})
}

func (s *Service) handleActivateRuntime(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id := c.Param("id")
	var request runtimeActivationRequest
	decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 1024))
	decoder.DisallowUnknownFields()
	if !taskID.MatchString(id) || c.Request.URL.RawQuery != "" || decoder.Decode(&request) != nil ||
		decoder.Decode(new(any)) != io.EOF || !ciphertextDigest.MatchString(request.Proof) ||
		!ciphertextDigest.MatchString(request.CiphertextSHA256) {
		c.JSON(http.StatusBadRequest, gin.H{"code": "invalid_trial_activation"})
		return
	}
	s.mu.Lock()
	task := s.task
	if s.checking || task == nil || task.ID == id || task.BackupID != id || task.Status != "succeeded" ||
		!task.Readback || task.CiphertextSHA256 != request.CiphertextSHA256 {
		s.mu.Unlock()
		c.JSON(http.StatusConflict, gin.H{"code": "trial_activation_restore_required"})
		return
	}
	s.checking = true
	s.mu.Unlock()
	accepted := false
	defer func() {
		if !accepted {
			s.mu.Lock()
			s.checking = false
			s.mu.Unlock()
		}
	}()

	ctx, cancel := context.WithTimeout(c.Request.Context(), 25*time.Second)
	defer cancel()
	environment := s.environment(ctx, false)
	if environment.Profile == nil || environment.State != "prepared" || environment.Profile.Side != "target" ||
		environment.Profile.Target.RuntimeActivation == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"code": "trial_activation_unregistered"})
		return
	}
	profile := *environment.Profile
	if err := s.checkTrialTargetReset(profile); err != nil {
		c.JSON(http.StatusConflict, gin.H{"code": category(err)})
		return
	}
	bundle, err := s.readRestoreArtifact(ctx, id)
	if err != nil || bundle.ciphertextSHA256 != request.CiphertextSHA256 {
		bundle.clearContent()
		c.JSON(http.StatusConflict, gin.H{"code": "trial_activation_artifact_changed"})
		return
	}
	team := bundle.manifest.isTeamBackup()
	lite, hasGateway := bundle.manifest.Lite != nil, domain.HasTrialAIGateway(bundle.snapshot)
	bundle.clearContent()
	reader, database, err := s.checkedRestoreReader(ctx, profile.Target)
	if err != nil {
		if errors.Is(err, errRestoreMigrations) || errors.Is(err, errRestoreMigrationRead) {
			c.JSON(http.StatusConflict, gin.H{"code": category(err)})
			return
		}
		c.JSON(http.StatusServiceUnavailable, gin.H{"code": "trial_activation_unavailable"})
		return
	}
	reader.Close()
	if s.value("GATEWAY_REUSE") != "" {
		target := domain.DrillTarget{Database: database, ServerUUID: s.value("RESTORE_UUID"), CheckIsolation: func(ctx context.Context) error { return ctx.Err() }}
		if !lite {
			err = errGatewayReuse
		} else {
			_, err = s.prepareGatewayReuse(ctx, nil, target, id, profile.Target, nil, hasGateway)
		}
		if err != nil {
			c.JSON(http.StatusConflict, gin.H{"code": "trial_gateway_reuse_unavailable"})
			return
		}
	}
	request.taskID = task.ID
	if err := s.activateRuntimeDeployment(ctx, profile, database, id, request, team); err != nil {
		if errors.Is(err, errTrialActivationWorkspace) {
			c.JSON(http.StatusServiceUnavailable, gin.H{"code": "trial_activation_workspace_unavailable"})
			return
		}
		c.JSON(http.StatusServiceUnavailable, gin.H{"code": "trial_activation_unavailable"})
		return
	}
	accepted = true
	c.JSON(http.StatusAccepted, gin.H{"backup_id": id, "namespace": profile.Target.Namespace})
}

func (s *Service) activateRuntimeDeployment(ctx context.Context, profile trialEnvironment, database, backup string, request runtimeActivationRequest, team bool) error {
	target := profile.Target
	config, err := inClusterEnvironmentConfig(target.Namespace)
	if err != nil {
		return err
	}
	planJSON := s.value("RUNTIME_POOLS")
	if team || planJSON != "" {
		// Model and pool availability is checked when starting a member. The
		// restored management entry must be usable to configure those dependencies.
		client, err := coreclient.NewForConfig(config)
		if err != nil {
			return err
		}
		claims := client.PersistentVolumeClaims(target.Namespace)
		if planJSON != "" {
			// Never activate a previous registration against a rotated workspace.
			var plan restoredPoolPlan
			claim, err := claims.Get(ctx, target.WorkspaceClaim, meta.GetOptions{})
			if err != nil || json.Unmarshal([]byte(planJSON), &plan) != nil || plan.WorkspaceUID != string(claim.UID) || plan.Volume != claim.Spec.VolumeName {
				return errTrialActivationWorkspace
			}
		}
		if checkRestoreStartVolume(ctx, claims, target.WorkspaceClaim, target.WorkspaceStorageClass, "lite").Code != "workspace_bound" {
			return errTrialActivationWorkspace
		}
	}
	client, err := appsclient.NewForConfig(config)
	if err != nil {
		return err
	}
	deployments := client.Deployments(target.Namespace)
	name := target.RuntimeActivation.Deployment
	deployment, err := deployments.Get(ctx, name, meta.GetOptions{})
	if err != nil {
		return err
	}
	patch, err := runtimeDeploymentPatch(profile, deployment, database, backup, request)
	if err != nil {
		return err
	}
	_, err = deployments.Patch(ctx, name, types.JSONPatchType, patch, meta.PatchOptions{})
	if err == nil {
		return nil
	}
	// A lost response can follow a committed patch. Reconcile against the
	// same Deployment and proof before reporting that the request failed.
	observed, readErr := deployments.Get(ctx, name, meta.GetOptions{})
	if readErr == nil && observed.UID == deployment.UID {
		for _, container := range observed.Spec.Template.Spec.Containers {
			if container.Name == target.RuntimeActivation.Container && slices.ContainsFunc(container.Env, func(entry core.EnvVar) bool {
				return entry.Name == runtimeActivationHash && entry.Value == activationHash(request.Proof)
			}) {
				return nil
			}
		}
	}
	return err
}

func runtimeDeploymentPatch(profile trialEnvironment, deployment *apps.Deployment, database, backup string, request runtimeActivationRequest) ([]byte, error) {
	target := profile.Target
	activation := target.RuntimeActivation
	if profile.Side != "target" || activation == nil || !target.validRuntimeActivation() || deployment == nil ||
		deployment.Name != activation.Deployment || deployment.Namespace != target.Namespace ||
		deployment.UID != activation.UID || deployment.ResourceVersion == "" || deployment.DeletionTimestamp != nil ||
		!strings.HasPrefix(database, "cm_drill_trial_") {
		return nil, errConfig
	}
	pod := deployment.Spec.Template.Spec
	index := slices.IndexFunc(pod.Containers, func(c core.Container) bool { return c.Name == activation.Container })
	if index == -1 || pod.ServiceAccountName != target.ServiceAccount || pod.Containers[index].Image != target.Image {
		return nil, errConfig
	}
	container := pod.Containers[index]
	mode := int32(0o440)
	dsnVolume := core.Volume{Name: "trial-runtime-dsn", VolumeSource: core.VolumeSource{Secret: &core.SecretVolumeSource{
		SecretName: target.RuntimeSecret, DefaultMode: &mode, Items: []core.KeyToPath{{Key: "dsn", Path: "dsn"}},
	}}}
	dsnMount := core.VolumeMount{Name: dsnVolume.Name, MountPath: runtimeDSNMount, ReadOnly: true}
	var volumeExists, mountExists bool
	workspace := ""
	for _, volume := range pod.Volumes {
		if volume.Name == dsnVolume.Name {
			if volumeExists || !reflect.DeepEqual(volume, dsnVolume) {
				return nil, errConfig
			}
			volumeExists = true
		}
		if claim := volume.PersistentVolumeClaim; claim != nil && claim.ClaimName == target.WorkspaceClaim && !claim.ReadOnly {
			for _, mount := range container.VolumeMounts {
				if mount.Name == volume.Name && !mount.ReadOnly && mount.SubPath == "" && mount.SubPathExpr == "" {
					if workspace != "" {
						return nil, errConfig
					}
					workspace = mount.MountPath
				}
			}
		}
	}
	for _, mount := range container.VolumeMounts {
		if mount.MountPath == dsnMount.MountPath || mount.Name == dsnMount.Name {
			if mountExists || !volumeExists || !reflect.DeepEqual(mount, dsnMount) {
				return nil, errConfig
			}
			mountExists = true
		}
	}
	if !filepath.IsAbs(workspace) || filepath.Clean(workspace) != workspace || filepath.Dir(workspace) == workspace ||
		slices.ContainsFunc(container.Env, func(e core.EnvVar) bool {
			return e.Name == runtimeActivationHash ||
				(e.Name == "SYSTEM_BACKUP_TRIAL_RUNTIME_BACKUP_ID" && (e.Value != "" || e.ValueFrom != nil))
		}) {
		return nil, errConfig
	}
	namespace := target.Namespace
	if pro := profile.Source.proWorkspace(); pro != nil {
		namespace = proNamespacePrefix(namespace, pro.UserID)
		if namespace == "" {
			return nil, errConfig
		}
	}
	environment := activationEnvironment(container.Env, target, namespace, workspace, database, backup, request.taskID, activationHash(request.Proof), request.CiphertextSHA256)
	const spec = "/spec/template/spec"
	path := fmt.Sprintf("%s/containers/%d", spec, index)
	type operation struct {
		Op    string `json:"op"`
		Path  string `json:"path"`
		Value any    `json:"value"`
	}
	patch := []operation{
		{"test", "/metadata/uid", activation.UID},
		{"test", "/metadata/resourceVersion", deployment.ResourceVersion},
	}
	if !volumeExists {
		patch = append(patch, operation{"add", spec + "/volumes/-", dsnVolume})
	}
	if !mountExists {
		patch = append(patch, operation{"add", path + "/volumeMounts/-", dsnMount})
	}
	return json.Marshal(append(patch, operation{"add", path + "/env", environment}))
}

func activationEnvironment(existing []core.EnvVar, target trialPlacement, namespace, workspace, database, backup, task, hash, digest string) []core.EnvVar {
	values := []core.EnvVar{
		{Name: "DB_NAME", Value: database},
		{Name: "K8S_NAMESPACE", Value: namespace},
		{Name: "RUNTIME_NAMESPACE", Value: namespace},
		{Name: "K8S_STORAGE_CLASS", Value: target.InstanceStorageClass},
		{Name: "K8S_INSTANCE_STORAGE_CLASS", Value: target.InstanceStorageClass},
		{Name: "K8S_WORKSPACE_STORAGE_CLASS", Value: target.InstanceStorageClass},
		{Name: "RUNTIME_WORKSPACE_ROOT", Value: workspace},
		{Name: "RUNTIME_WORKSPACE_PVC_CLAIM", Value: target.WorkspaceClaim},
		{Name: "RUNTIME_ENABLED", Value: strconv.FormatBool(target.RuntimeActivation.EnableRuntimePools)},
		{Name: "RUNTIME_SCHEDULER_ENABLED", Value: strconv.FormatBool(target.RuntimeActivation.EnableRuntimePools)},
		{Name: "AUTH_ENTERPRISE_ENABLED", Value: "false"},
		{Name: "CLAWMANAGER_NORTHBOUND_ENABLED", Value: "false"},
		{Name: "IEISYSTEM_SSO_ENABLED", Value: "false"},
		{Name: "SYSTEM_BACKUP_SQL_GATE_SCOPE"},
		{Name: "SYSTEM_BACKUP_READ_SESSIONS_ENABLED", Value: "false"},
		{Name: "SYSTEM_BACKUP_READ_LIVE_ENABLED", Value: "false"},
		{Name: "SYSTEM_BACKUP_CONFIG_MUTATION_ENABLED", Value: "false"},
		{Name: "SYSTEM_BACKUP_V2_EXECUTION_ENABLED", Value: "false"},
		{Name: "SYSTEM_BACKUP_TRIAL_RUNTIME_BACKUP_ID", Value: backup},
		{Name: "SYSTEM_BACKUP_TRIAL_RUNTIME_DSN_FILE", Value: runtimeDSNMount + "/dsn"},
		{Name: "SYSTEM_BACKUP_TRIAL_RESTORE_TASK_ID", Value: task},
		{Name: runtimeActivationHash, Value: hash},
		{Name: "SYSTEM_BACKUP_TRIAL_" + runtimeActivationDigest, Value: digest},
	}
	var environment []core.EnvVar
	for _, entry := range existing {
		if !slices.ContainsFunc(values, func(value core.EnvVar) bool { return entry.Name == value.Name }) {
			environment = append(environment, entry)
		}
	}
	environment = append(environment, values...)
	return environment
}
