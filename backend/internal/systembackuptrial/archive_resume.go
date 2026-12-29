package systembackuptrial

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"

	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
)

// Resume is a separate, operator-provisioned operation. Never infer direction
// from the existence of a file or from the current number of replicas.
type archiveResume struct {
	Generation int64  `json:"generation"`
	Task       string `json:"task_id"`
	Digest     string `json:"ciphertext_sha256"`
	Run        string `json:"restore_run_id"`
}

func (s *Service) ResumeArchivedTarget(ctx context.Context, checkOnly bool) error {
	if !checkOnly && (!ciphertextDigest.MatchString(s.value("CONFIRM_ARCHIVE_RUN")) || s.value("CONFIRM_ARCHIVE_RUN") != s.value("ARCHIVE_RUN")) {
		return errConfig
	}
	return s.runRotation(ctx, checkOnly, true)
}

func (r rotation) archiveTemplate(d *apps.Deployment, hash string) (*core.PodTemplateSpec, error) {
	a, b := r.old.Target, r.next.Target
	act, p, bind := b.RuntimeActivation, r.plan, r.resume
	if d == nil || act == nil || bind == nil || !r.valid() || bind.Generation <= 0 || bind.Generation != d.Generation ||
		bind.Run != p.Run || !taskID.MatchString(bind.Task) || !ciphertextDigest.MatchString(bind.Digest) || !ciphertextDigest.MatchString(hash) ||
		d.Name != act.Deployment || d.Namespace != b.Namespace || d.UID != act.UID || d.ResourceVersion == "" || d.DeletionTimestamp != nil ||
		d.Spec.Strategy.Type != apps.RecreateDeploymentStrategyType || d.Spec.Replicas == nil || *d.Spec.Replicas != 1 ||
		d.Status.ObservedGeneration != d.Generation || d.Status.Replicas != 1 || d.Status.ReadyReplicas != 1 || d.Status.UpdatedReplicas != 1 ||
		d.Spec.Template.Spec.ServiceAccountName != b.ServiceAccount {
		return nil, errConfig
	}
	t := d.Spec.Template.DeepCopy()
	i := slices.IndexFunc(t.Spec.Containers, func(c core.Container) bool { return c.Name == act.Container })
	if i < 0 || t.Spec.Containers[i].Image != b.Image {
		return nil, errConfig
	}
	c := &t.Spec.Containers[i]
	env := map[string]string{}
	for _, e := range c.Env {
		if _, dup := env[e.Name]; dup {
			return nil, errConfig
		}
		if strings.HasPrefix(e.Name, "SYSTEM_BACKUP_TRIAL_REPREPARE_") || e.Name == resumedJobEnv || e.Name == runtimeActivationHash ||
			e.Name == "SYSTEM_BACKUP_TRIAL_RUNTIME_BACKUP_ID" || e.Name == "SYSTEM_BACKUP_TRIAL_RESTORE_TASK_ID" ||
			e.Name == "SYSTEM_BACKUP_TRIAL_RUNTIME_DSN_FILE" || e.Name == "SYSTEM_BACKUP_TRIAL_"+runtimeActivationDigest {
			return nil, errConfig
		}
		env[e.Name] = e.Value
	}
	if env["DB_NAME"] != p.ManagementDatabase || env["SYSTEM_BACKUP_TRIAL_RESTORE_ISOLATED"] != "true" ||
		env["RUNTIME_ENABLED"] != "false" || env["RUNTIME_SCHEDULER_ENABLED"] != "false" || env["RUNTIME_WORKSPACE_PVC_CLAIM"] != b.WorkspaceClaim ||
		env["SYSTEM_BACKUP_TRIAL_RESTORE_NAMESPACE"] != b.Namespace {
		return nil, errConfig
	}
	if err := r.switchVolumes(t, b, a, p.NextProfile, p.CurrentProfile); err != nil {
		return nil, err
	}
	// Validate the mounted workspace and runtime DSN exactly as normal activation does.
	probe := d.DeepCopy()
	probe.Spec.Template = *t
	if _, err := runtimeDeploymentPatch(r.old, probe, p.Database, p.Backup, runtimeActivationRequest{}); err != nil {
		return nil, err
	}
	workspace := env["SYSTEM_BACKUP_TRIAL_WORKSPACE_FILES_TARGET_ROOT"]
	mounted := false
	for _, v := range t.Spec.Volumes {
		if v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == a.WorkspaceClaim {
			mounted = slices.ContainsFunc(c.VolumeMounts, func(m core.VolumeMount) bool { return m.Name == v.Name && m.MountPath == workspace })
		}
	}
	if !mounted || !slices.ContainsFunc(c.VolumeMounts, func(m core.VolumeMount) bool {
		return m.Name == "trial-runtime-dsn" && m.MountPath == runtimeDSNMount && m.ReadOnly
	}) {
		return nil, errConfig
	}
	c.Env = activationEnvironment(c.Env, a, a.Namespace, workspace, p.Database, p.Backup, bind.Task, hash, bind.Digest)
	if t.Annotations == nil {
		t.Annotations = map[string]string{}
	}
	delete(t.Annotations, "clawmanager.io/trial-archived-run")
	t.Annotations["clawmanager.io/trial-resumed-run"] = p.Run
	return t, nil
}

func restoreTeamBinding(current, saved *core.Secret, digest string) error {
	if len(current.Data) != 0 || current.Annotations[trialTeamRestoreDigest] != "" || saved.Type != core.SecretTypeOpaque ||
		saved.Annotations[trialTeamRestoreDigest] != digest || len(saved.Data) != 2 ||
		len(saved.Data["CLAWMANAGER_TEAM_REDIS_URL"]) == 0 || len(saved.Data["CLAWMANAGER_TEAM_TOKEN"]) == 0 {
		return errTeamResources
	}
	current.Data = saved.DeepCopy().Data
	current.Annotations[trialTeamRestoreDigest] = digest
	return nil
}

// Called before the dry run and again after CM has fully stopped. This path
// must only verify existing proofs. It must never initialize a missing marker.
func (s *Service) verifyArchiveData(ctx context.Context, r rotation) error {
	if s.value("ARCHIVE_RUN") != r.plan.Run {
		return errConfig
	}
	var proof []byte
	if err := s.db.QueryRowContext(ctx, "SELECT proof FROM trial_runtime_admission WHERE id=1").Scan(&proof); err != nil ||
		len(proof) != 32 || runtimeResultID(proof, s.env(runtimeActivationHash)) != r.plan.Run {
		return errRuntimeAdmission
	}
	if r.old.Target.SkillHubClaim != "" {
		r.stage(ctx, "skills")
		root, err := os.OpenRoot("/rotation/old-skills")
		if err != nil {
			return errSkillHubTarget
		}
		defer root.Close()
		if err := verifySkillHubRuntimeVolume(root, proof, false); err != nil {
			return err
		}
	}
	r.stage(ctx, "package")
	root, err := s.readerRoot()
	if err != nil {
		return errConfig
	}
	defer root.Close()
	if ro, err := restoreMountReadOnly(root); err != nil || !ro {
		return errConfig
	}
	id := r.plan.Backup
	copy := inspectImport(root, r.old, id)
	if copy.Digest == "" || !copy.Lite {
		return errors.New("archive import missing or incomplete; check read-only mount, permissions and receipt")
	}
	if copy.Digest != r.resume.Digest {
		return errArtifactChanged
	}
	key, err := s.key()
	if err != nil {
		return errConfig
	}
	defer clear(key)
	store := storage{reader: root}
	a, err := store.metadata(id)
	if err != nil {
		return errors.New("archive receipt unreadable")
	}
	if a.Receipt.SHA256 != r.resume.Digest {
		return errArtifactChanged
	}
	bundle, err := store.snapshot(ctx, id, a, key)
	if err != nil {
		return errors.New("archive package readback failed")
	}
	defer bundle.clearContent()
	if bundle.manifest.Lite == nil {
		return errConfig
	}
	r.stage(ctx, "workspace")
	workspace, err := s.openWorkspaceTarget()
	if err != nil {
		return errWorkspaceFiles
	}
	defer workspace.Close()
	valid, err := readRuntimeProof(workspace, liteRestoreProof, s.liteSiteProof(r.old, key, id, r.plan.Database, bundle))
	if err != nil || !valid {
		return errRuntimeAdmission
	}
	return nil
}
