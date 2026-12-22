package systembackuptrial

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"slices"
	"strings"

	"clawreef/internal/services/k8s"
	staging "clawreef/internal/systembackuptrial/envelope"
	domain "clawreef/internal/systembackuptrial/records"

	"github.com/gin-gonic/gin"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	appsclient "k8s.io/client-go/kubernetes/typed/apps/v1"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
)

const trialResetMarker = ".clawmanager-trial-reset-pending"

var errTrialResetPending = errors.New("trial reset must be completed before restoration or activation")

func checkTrialResetComplete(root *os.Root) error {
	_, err := root.Lstat(trialResetMarker)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return errWorkspaceFiles
	default:
		return errTrialResetPending
	}
}

func (s *Service) checkTrialTargetReset(profile trialEnvironment) error {
	if profile.Side != "target" || profile.Source.LiteSiteSnapshotUID == "" {
		return nil
	}
	root, err := s.openWorkspaceTarget()
	if err != nil {
		return err
	}
	defer root.Close()
	return checkTrialResetComplete(root)
}

func markTrialResetPending(root *os.Root) error {
	if err := root.Mkdir(trialResetMarker, 0700); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			return errWorkspaceFiles
		}
		if info, err := root.Lstat(trialResetMarker); err != nil || !info.IsDir() {
			return errWorkspaceFiles
		}
	}
	if err := staging.SyncDirectory(root); err != nil {
		return errWorkspaceFiles
	}
	return nil
}

func checkTrialRestoreResume(ctx context.Context, reader *sql.DB, target domain.DrillTarget, source domain.Snapshot, placement domain.Placement) error {
	err := domain.VerifyRestoredTrial(ctx, reader, target, source, placement)
	if errors.Is(err, domain.ErrData) || errors.Is(err, domain.ErrNotEmpty) {
		return errRestoreTargetConflict
	}
	return err
}

func (s *Service) handleResetRestore(c *gin.Context) {
	var request struct {
		Revision string `json:"revision"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 512))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&request) != nil || decoder.Decode(new(any)) != io.EOF || request.Revision == "" {
		c.JSON(http.StatusBadRequest, gin.H{"code": "invalid_trial_reset"})
		return
	}
	environment := s.environment(c.Request.Context(), false)
	profile := environment.Profile
	if profile == nil || environment.State != "prepared" || profile.Side != "target" ||
		profile.Source.LiteSiteSnapshotUID == "" || profile.Target.RuntimeActivation == nil ||
		profile.Revision != request.Revision {
		c.JSON(http.StatusConflict, gin.H{"code": "reset_target_unavailable"})
		return
	}
	s.start(c, Task{Operation: "reset_restore"}, func(ctx context.Context, task *Task) error {
		task.Stage = "reset_restore"
		s.publish(*task)
		return s.resetRestore(ctx, *profile)
	})
}

func (s *Service) resetRestore(ctx context.Context, profile trialEnvironment) error {
	uuid := s.value("RESTORE_UUID")
	if s.value("RESTORE_ISOLATED") != "true" || uuid == "" || uuid == s.value("SOURCE_UUID") {
		return domain.ErrIsolation
	}
	config, err := inClusterEnvironmentConfig(profile.Target.Namespace)
	if err != nil {
		return err
	}
	apps, err := appsclient.NewForConfig(config)
	if err != nil {
		return errConfig
	}
	client, err := coreclient.NewForConfig(config)
	if err != nil {
		return errConfig
	}
	writer, database, err := s.database("RESTORE")
	if err != nil {
		return err
	}
	defer writer.Close()
	reader, readDatabase, err := s.database("RESTORE_READ")
	if err != nil {
		return err
	}
	defer reader.Close()
	if database != readDatabase {
		return domain.ErrIsolation
	}
	root, err := s.openWorkspaceTarget()
	if err != nil {
		return err
	}
	defer root.Close()
	if !writableWorkspaceMount(root) {
		return errWorkspaceFiles
	}
	check := func(ctx context.Context) error {
		deployment, err := apps.Deployments(profile.Target.Namespace).Get(ctx, profile.Target.RuntimeActivation.Deployment, meta.GetOptions{})
		if err != nil {
			return errConfig
		}
		return checkTrialResetDeployment(profile.Target, deployment, root.Name(), database)
	}
	if err := check(ctx); err != nil {
		return err
	}
	target := domain.DrillTarget{
		Database: database, ServerUUID: uuid, CheckIsolation: check,
	}
	if err := domain.CheckTrialRuntimeWriter(ctx, writer, target); err != nil {
		return err
	}
	if err := domain.CheckTrialTargetReader(ctx, reader, target); err != nil {
		return err
	}
	if _, err := root.Lstat(runtimeAdmissionFile); !errors.Is(err, fs.ErrNotExist) {
		return domain.ErrTrialResetActive
	}
	if err := domain.ResetTrialLite(ctx, writer, target, func(instances []domain.TrialResetInstance, teams []domain.TrialResetTeam) error {
		if err := check(ctx); err != nil {
			return err
		}
		// SQL can roll back even after a workspace or Secret has changed.
		// Keep the restore target locked until an idempotent reset commits.
		if err := markTrialResetPending(root); err != nil {
			return err
		}
		return resetTrialLiteResources(ctx, root, client, profile, instances, teams)
	}); err != nil {
		return err
	}
	if err := root.Remove(trialResetMarker); err != nil {
		return errWorkspaceFiles
	}
	if err := staging.SyncDirectory(root); err != nil {
		return errWorkspaceFiles
	}
	return nil
}

func checkTrialResetDeployment(target trialPlacement, deployment *apps.Deployment, workspace, database string) error {
	registered := target.RuntimeActivation
	if registered == nil || deployment.Name != registered.Deployment || deployment.UID != registered.UID ||
		deployment.Namespace != target.Namespace || deployment.DeletionTimestamp != nil {
		return domain.ErrIsolation
	}
	pod := deployment.Spec.Template.Spec
	for _, container := range pod.Containers {
		if container.Name != registered.Container {
			continue
		}
		for _, env := range container.Env {
			if env.Name == runtimeActivationHash || (env.Name == "SYSTEM_BACKUP_TRIAL_RUNTIME_BACKUP_ID" && (env.Value != "" || env.ValueFrom != nil)) ||
				(env.Name == "DB_NAME" && env.Value == database) {
				return domain.ErrTrialResetActive
			}
		}
		if container.Image != target.Image || pod.ServiceAccountName != target.ServiceAccount ||
			target.WorkspaceClaim == "" || target.WorkspaceClaim == target.ArtifactClaim ||
			(target.SkillHubClaim != "" && target.WorkspaceClaim == target.SkillHubClaim) ||
			deployment.Spec.Replicas == nil || *deployment.Spec.Replicas != 1 || deployment.Status.Replicas != 1 ||
			deployment.Status.UpdatedReplicas != 1 || deployment.Status.ObservedGeneration != deployment.Generation {
			return domain.ErrIsolation
		}
		for _, mount := range container.VolumeMounts {
			if strings.HasPrefix(mount.MountPath, workspace+"/") {
				return domain.ErrIsolation
			}
		}
		for _, mount := range container.VolumeMounts {
			if mount.MountPath != workspace || mount.ReadOnly || mount.SubPath != "" || mount.SubPathExpr != "" {
				continue
			}
			for _, volume := range pod.Volumes {
				if claim := volume.PersistentVolumeClaim; volume.Name == mount.Name &&
					claim != nil && claim.ClaimName == target.WorkspaceClaim && !claim.ReadOnly {
					return nil
				}
			}
		}
	}
	return domain.ErrIsolation
}

func resetTrialLiteResources(ctx context.Context, root *os.Root, client *coreclient.CoreV1Client, profile trialEnvironment, instances []domain.TrialResetInstance, teams []domain.TrialResetTeam) error {
	dirs := make([]string, 0, len(instances)+len(teams))
	for _, instance := range instances {
		if !supportedWorkspaceRuntime(instance.Runtime) && instance.Runtime != "workbuddy" {
			return domain.ErrTrialScope
		}
		dirs = append(dirs, fmt.Sprintf("%s/user-%d/instance-%d", instance.Runtime, instance.UserID, instance.ID))
	}
	names := &k8s.Client{Namespace: profile.Target.Namespace}
	for _, team := range teams {
		if !slices.ContainsFunc(profile.Source.teamSources(), func(source teamBackupSource) bool {
			return source.ID == int64(team.ID) && source.UserID == int64(team.UserID)
		}) {
			return domain.ErrTeamScope
		}
		secrets := client.Secrets(names.GetNamespace(team.UserID))
		secret, err := secrets.Get(ctx, names.GetTeamSecretName(team.ID), meta.GetOptions{})
		if !apierrors.IsNotFound(err) {
			if err != nil || secret.DeletionTimestamp != nil || secret.Type != core.SecretTypeOpaque ||
				secret.Annotations[trialMaterialOwner] != profile.Target.Namespace ||
				secret.Labels["team-id"] != fmt.Sprint(team.ID) || secret.Labels["managed-by"] != "clawreef" {
				return errTeamResources
			}
			if digest := secret.Annotations[trialTeamRestoreDigest]; digest != "" || len(secret.Data) != 0 {
				if !ciphertextDigest.MatchString(digest) || len(secret.Data) != 2 || len(secret.Data["CLAWMANAGER_TEAM_REDIS_URL"]) == 0 ||
					len(secret.Data["CLAWMANAGER_TEAM_TOKEN"]) == 0 {
					return errTeamResources
				}
				delete(secret.Annotations, trialTeamRestoreDigest)
				secret.Data = nil
				if _, err := secrets.Update(ctx, secret, meta.UpdateOptions{}); err != nil {
					return errTeamResources
				}
			}
		}
		dirs = append(dirs, k8s.TeamSharedWorkspaceRelativePath(team.UserID, team.ID))
	}
	parents := make(map[string]struct{})
	for _, dir := range dirs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := removeTrialWorkspace(root, dir); err != nil {
			return err
		}
		parents[path.Dir(dir)] = struct{}{}
	}
	for relative := range parents {
		parent, err := openWorkspaceDirectory(root, relative)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return errWorkspaceFiles
		}
		err = staging.SyncDirectory(parent)
		parent.Close()
		if err != nil {
			return errWorkspaceFiles
		}
	}
	if err := root.Remove(liteRestoreProof); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errWorkspaceFiles
	}
	if err := staging.SyncDirectory(root); err != nil {
		return errWorkspaceFiles
	}
	return nil
}

func removeTrialWorkspace(root *os.Root, relative string) error {
	parent, err := openWorkspaceDirectory(root, path.Dir(relative))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errWorkspaceFiles
	}
	defer parent.Close()
	name := path.Base(relative)
	info, err := parent.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil || !info.IsDir() || parent.RemoveAll(name) != nil {
		return errWorkspaceFiles
	}
	return nil
}
