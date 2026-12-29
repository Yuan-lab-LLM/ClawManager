package systembackuptrial

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"clawreef/internal/services/k8s"
	domain "clawreef/internal/systembackuptrial/records"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	appclient "k8s.io/client-go/kubernetes/typed/apps/v1"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
)

// The platform binds a fresh database and fresh volumes ahead of time. Only
// the registered CM Deployment changes. No files or SQL rows are deleted.
type rotationPlan struct {
	CurrentProfile, NextProfile, Database, NextDatabase, ManagementDatabase string
	Backup, Run, Job                                                        string
	Claims                                                                  map[string]types.UID
	TeamArchives                                                            map[string]string
}

type rotation struct {
	report    func(context.Context, string)
	plan      rotationPlan
	resume    *archiveResume
	old, next trialEnvironment
	app       appclient.DeploymentInterface
	core      coreclient.CoreV1Interface
}

func (r rotation) valid() bool {
	a, b := r.old.Target, r.next.Target
	p := r.plan
	if r.old.Side != "target" || r.next.Side != "target" || r.old.Source.LiteSiteSnapshotUID == "" ||
		r.next.Job == nil || r.next.Revision == r.old.Revision || !reflect.DeepEqual(r.old.Source, r.next.Source) ||
		a.RuntimeActivation == nil || !taskID.MatchString(p.Backup) || !ciphertextDigest.MatchString(p.Run) ||
		p.CurrentProfile == "" || p.NextProfile == "" || p.CurrentProfile == p.NextProfile || p.Job == "" ||
		!preparationDatabaseName.MatchString(p.ManagementDatabase) || strings.HasPrefix(p.ManagementDatabase, "cm_drill_trial_") ||
		!preparationDatabaseName.MatchString(p.Database) || !preparationDatabaseName.MatchString(p.NextDatabase) || p.Database == p.NextDatabase || !strings.HasPrefix(p.Database, "cm_drill_trial_") || !strings.HasPrefix(p.NextDatabase, "cm_drill_trial_") {
		return false
	}
	// A new target must not share any mutable credential or business PVC.
	refs := []string{a.RestoreReadSecret, a.RestoreWriteSecret, a.RuntimeSecret, b.RestoreReadSecret, b.RestoreWriteSecret, b.RuntimeSecret, a.KeySecret}
	if a.TeamRedisSecret != "" {
		refs = append(refs, a.TeamRedisSecret)
	}
	if (a.SkillHubClaim == "") != (b.SkillHubClaim == "") {
		return false
	}
	claims := []string{a.WorkspaceClaim, b.WorkspaceClaim, a.ArtifactClaim}
	if a.SkillHubClaim != "" {
		claims = append(claims, a.SkillHubClaim, b.SkillHubClaim)
	}
	for _, name := range claims {
		if p.Claims[name] == "" {
			return false
		}
	}
	for _, names := range [][]string{refs, claims} {
		slices.Sort(names)
		if names[0] == "" || len(slices.Compact(names)) != len(names) {
			return false
		}
	}
	a.RestoreReadSecret = b.RestoreReadSecret
	a.RestoreWriteSecret = b.RestoreWriteSecret
	a.RuntimeSecret = b.RuntimeSecret
	a.WorkspaceClaim = b.WorkspaceClaim
	a.SkillHubClaim = b.SkillHubClaim
	return reflect.DeepEqual(a, b)
}

func (r rotation) managementTemplate(d *apps.Deployment) (*core.PodTemplateSpec, error) {
	a, b := r.old.Target, r.next.Target
	p := r.plan
	act := a.RuntimeActivation
	if d == nil || act == nil || d.Name != act.Deployment || d.UID != act.UID || d.Namespace != a.Namespace || d.DeletionTimestamp != nil ||
		d.ResourceVersion == "" || d.Spec.Strategy.Type != apps.RecreateDeploymentStrategyType ||
		d.Spec.Template.Spec.ServiceAccountName != a.ServiceAccount || d.Spec.Replicas == nil || *d.Spec.Replicas != 1 ||
		d.Status.ObservedGeneration != d.Generation || d.Status.ReadyReplicas != 1 || d.Status.UpdatedReplicas != 1 || d.Status.Replicas != 1 {
		return nil, errConfig
	}
	t := d.Spec.Template.DeepCopy()
	i := slices.IndexFunc(t.Spec.Containers, func(c core.Container) bool { return c.Name == act.Container })
	if i < 0 || t.Spec.Containers[i].Image != a.Image {
		return nil, errConfig
	}
	c := &t.Spec.Containers[i]
	env := map[string]string{}
	var keep []core.EnvVar
	for _, e := range c.Env {
		if _, dup := env[e.Name]; dup {
			return nil, errConfig
		}
		env[e.Name] = e.Value
		switch e.Name {
		case additionsEnv, "SYSTEM_BACKUP_TRIAL_ARCHIVE_CLEANUP", "SYSTEM_BACKUP_TRIAL_ARCHIVE_RESUME", resumedJobEnv, "SYSTEM_BACKUP_TRIAL_RUNTIME_BACKUP_ID", "SYSTEM_BACKUP_TRIAL_RESTORE_TASK_ID", runtimeActivationHash,
			"SYSTEM_BACKUP_TRIAL_GATEWAY_REUSE", "SYSTEM_BACKUP_TRIAL_GATEWAY_REUSE_DSN_FILE",
			"SYSTEM_BACKUP_TRIAL_RUNTIME_DSN_FILE", "SYSTEM_BACKUP_TRIAL_" + runtimeActivationDigest,
			"SYSTEM_BACKUP_TRIAL_REPREPARE_JOB_NAME", "SYSTEM_BACKUP_TRIAL_REPREPARE_JOB_UID":
			continue
		case "DB_NAME":
			e.Value = p.ManagementDatabase
		case "RUNTIME_ENABLED", "RUNTIME_SCHEDULER_ENABLED":
			e.Value = "false"
		case "RUNTIME_WORKSPACE_PVC_CLAIM":
			e.Value = b.WorkspaceClaim
		}
		keep = append(keep, e)
	}
	if !ciphertextDigest.MatchString(env[runtimeActivationHash]) || env["DB_NAME"] != p.Database || env["SYSTEM_BACKUP_TRIAL_RUNTIME_BACKUP_ID"] != p.Backup ||
		env["SYSTEM_BACKUP_TRIAL_REPREPARE_JOB_NAME"] != p.Job || !trialJobUID.MatchString(env["SYSTEM_BACKUP_TRIAL_REPREPARE_JOB_UID"]) ||
		env["SYSTEM_BACKUP_TRIAL_RESTORE_ISOLATED"] != "true" || env["RUNTIME_WORKSPACE_PVC_CLAIM"] != a.WorkspaceClaim ||
		env["RUNTIME_ENABLED"] == "" || env["RUNTIME_SCHEDULER_ENABLED"] == "" {
		return nil, errConfig
	}
	additions, err := r.archiveAdditions(env)
	if err != nil {
		return nil, err
	}
	c.Env = append(keep, core.EnvVar{Name: additionsEnv, Value: additions})
	// A previous reader is authorized for one activation only. Do not carry
	// its Secret into management mode or a subsequent restore.
	if env["SYSTEM_BACKUP_TRIAL_GATEWAY_REUSE_DSN_FILE"] != "" {
		c.VolumeMounts = slices.DeleteFunc(c.VolumeMounts, func(m core.VolumeMount) bool { return m.Name == "trial-app-gateway-reuse" })
		t.Spec.Volumes = slices.DeleteFunc(t.Spec.Volumes, func(v core.Volume) bool { return v.Name == "trial-app-gateway-reuse" })
	}
	if err := r.switchVolumes(t, a, b, p.CurrentProfile, p.NextProfile); err != nil {
		return nil, err
	}
	if t.Annotations == nil {
		t.Annotations = map[string]string{}
	}
	delete(t.Annotations, "clawmanager.io/trial-resumed-run")
	t.Annotations["clawmanager.io/trial-archived-run"] = p.Run
	return t, nil
}

func (r rotation) switchVolumes(t *core.PodTemplateSpec, a, b trialPlacement, from, to string) error {
	changes := map[string]string{a.WorkspaceClaim: b.WorkspaceClaim, a.ArtifactClaim: a.ArtifactClaim}
	if a.SkillHubClaim != "" {
		changes[a.SkillHubClaim] = b.SkillHubClaim
	}
	secrets := map[string]string{a.RestoreReadSecret: b.RestoreReadSecret, a.RestoreWriteSecret: b.RestoreWriteSecret, a.RuntimeSecret: b.RuntimeSecret}
	profile := false
	for i := range t.Spec.Volumes {
		v := &t.Spec.Volumes[i]
		if v.ConfigMap != nil && v.ConfigMap.Name == from {
			if profile {
				return errConfig
			}
			profile = true
			v.ConfigMap.Name = to
		}
		if pvc := v.PersistentVolumeClaim; pvc != nil {
			if next, ok := changes[pvc.ClaimName]; ok {
				delete(changes, pvc.ClaimName)
				pvc.ClaimName = next
			} else if r.plan.Claims[pvc.ClaimName] != "" {
				return errConfig
			}
		}
		if src := v.Secret; src != nil {
			if next, ok := secrets[src.SecretName]; ok {
				delete(secrets, src.SecretName)
				src.SecretName = next
			}
		}
	}
	if !profile || len(changes) != 0 || len(secrets) != 0 {
		return errConfig
	}
	return nil
}

func (r rotation) patch(ctx context.Context, d *apps.Deployment, replicas int, t *core.PodTemplateSpec, dry bool) (*apps.Deployment, error) {
	ops := []map[string]any{
		{"op": "test", "path": "/metadata/uid", "value": d.UID},
		{"op": "test", "path": "/metadata/resourceVersion", "value": d.ResourceVersion},
		{"op": "replace", "path": "/spec/replicas", "value": replicas},
	}
	if t != nil {
		ops = append(ops, map[string]any{"op": "replace", "path": "/spec/template", "value": t})
	}
	data, err := json.Marshal(ops)
	if err != nil {
		return nil, err
	}
	options := meta.PatchOptions{}
	if dry {
		options.DryRun = []string{meta.DryRunAll}
	}
	return r.app.Patch(ctx, d.Name, types.JSONPatchType, data, options)
}

func (r rotation) waitFor(ctx context.Context, requested *apps.Deployment) (*apps.Deployment, error) {
	var current *apps.Deployment
	selector, err := meta.LabelSelectorAsSelector(requested.Spec.Selector)
	if err != nil || selector.Empty() {
		return nil, errConfig
	}
	err = wait.PollUntilContextTimeout(ctx, 2*time.Second, 3*time.Minute, true, func(ctx context.Context) (bool, error) {
		d, err := r.app.Get(ctx, requested.Name, meta.GetOptions{})
		if err != nil {
			return false, err
		}
		if d.UID != requested.UID || d.Generation != requested.Generation || d.DeletionTimestamp != nil {
			return false, errConfig
		}
		current = d
		n := *requested.Spec.Replicas
		if d.Status.ObservedGeneration != d.Generation || d.Status.Replicas != n || d.Status.UpdatedReplicas != n || d.Status.ReadyReplicas != n {
			return false, nil
		}
		if n == 0 {
			pods, err := r.core.Pods(d.Namespace).List(ctx, meta.ListOptions{LabelSelector: selector.String()})
			if err != nil {
				return false, err
			}
			return len(pods.Items) == 0, nil
		}
		return d.Status.AvailableReplicas == n, nil
	})
	return current, err
}

func (r rotation) verifyTeams(ctx context.Context, apply bool) error {
	names := &k8s.Client{Namespace: r.old.Target.Namespace}
	for _, team := range r.old.Source.teamSources() {
		ns := names.GetNamespace(int(team.UserID))
		name := names.GetTeamSecretName(int(team.ID))
		client := r.core.Secrets(ns)
		archive := r.plan.TeamArchives[ns+"/"+name]
		if archive == "" || archive == name {
			return errTeamResources
		}
		current, err := client.Get(ctx, name, meta.GetOptions{})
		if err != nil || current.DeletionTimestamp != nil || current.Type != core.SecretTypeOpaque ||
			current.Annotations[trialMaterialOwner] != r.old.Target.Namespace || current.Labels["team-id"] != fmt.Sprint(team.ID) ||
			current.Labels["managed-by"] != "clawreef" || current.Immutable != nil && *current.Immutable {
			return errTeamResources
		}
		saved, err := client.Get(ctx, archive, meta.GetOptions{})
		if err != nil || saved.DeletionTimestamp != nil || saved.Immutable == nil || !*saved.Immutable ||
			saved.Annotations["clawmanager.io/trial-archived-run"] != r.plan.Run ||
			saved.Annotations["clawmanager.io/trial-original-uid"] != string(current.UID) {
			return errTeamResources
		}
		if r.resume != nil {
			if err := restoreTeamBinding(current, saved, r.resume.Digest); err != nil {
				return err
			}
			opts := meta.UpdateOptions{}
			if !apply {
				opts.DryRun = []string{meta.DryRunAll}
			}
			if _, err := client.Update(ctx, current, opts); err != nil {
				return errTeamResources
			}
			continue
		}
		if saved.Annotations[trialTeamRestoreDigest] != current.Annotations[trialTeamRestoreDigest] ||
			!reflect.DeepEqual(saved.Data, current.Data) {
			return errTeamResources
		}
		if len(current.Data) == 0 {
			continue
		}
		if !ciphertextDigest.MatchString(current.Annotations[trialTeamRestoreDigest]) || len(current.Data) != 2 ||
			len(current.Data["CLAWMANAGER_TEAM_REDIS_URL"]) == 0 || len(current.Data["CLAWMANAGER_TEAM_TOKEN"]) == 0 {
			return errTeamResources
		}
		if apply {
			delete(current.Annotations, trialTeamRestoreDigest)
			current.Data = nil
			if _, err := client.Update(ctx, current, meta.UpdateOptions{}); err != nil {
				return errTeamResources
			}
		}
	}
	return nil
}

func (s *Service) checkRotation(ctx context.Context, r rotation) error {
	p := r.plan
	r.stage(ctx, "volumes")
	claims := r.core.PersistentVolumeClaims(r.old.Target.Namespace)
	for name, uid := range p.Claims {
		claim, err := claims.Get(ctx, name, meta.GetOptions{})
		if err != nil || claim.UID != uid || claim.Status.Phase != core.ClaimBound || claim.DeletionTimestamp != nil || claim.Spec.VolumeName == "" {
			return errors.New("volume binding changed")
		}
	}
	r.stage(ctx, "admission")
	if err := s.checkReprepareIdle(ctx); err != nil {
		return errors.New("admitted site identity or stop check failed")
	}
	r.stage(ctx, "database")
	next, name, err := s.database("NEXT_READ")
	if err != nil {
		return errors.New("next reader unavailable")
	}
	defer next.Close()
	var db, uuid string
	var empty bool
	if name != p.NextDatabase || next.QueryRowContext(ctx, `SELECT DATABASE(),@@server_uuid,
 NOT EXISTS(SELECT 1 FROM users) AND NOT EXISTS(SELECT 1 FROM teams) AND NOT EXISTS(SELECT 1 FROM instances)
 AND NOT EXISTS(SELECT 1 FROM skills) AND NOT EXISTS(SELECT 1 FROM trial_runtime_admission)`).Scan(&db, &uuid, &empty) != nil ||
		db != p.NextDatabase || uuid != s.value("RESTORE_UUID") {
		return errors.New("fresh database identity or empty check failed")
	}
	if !empty {
		r.stage(ctx, "empty_database")
		return errors.New("next database not empty")
	}
	target := domain.DrillTarget{Database: p.NextDatabase, ServerUUID: s.value("RESTORE_UUID"), CheckIsolation: func(ctx context.Context) error {
		if s.value("RESTORE_ISOLATED") != "true" || s.value("SOURCE_UUID") == "" || s.value("SOURCE_UUID") == uuid {
			return errConfig
		}
		return ctx.Err()
	}}
	if err := domain.CheckTrialTargetReader(ctx, next, target); err != nil {
		return errors.New("next reader isolation check failed")
	}
	if err := checkRuntimeMigrations(ctx, next, r.next.Target); err != nil {
		return err
	}
	r.stage(ctx, "empty_volumes")
	paths := []string{"/rotation/new-workspace"}
	if r.next.Target.SkillHubClaim != "" {
		paths = append(paths, "/rotation/new-skills")
	}
	for _, path := range paths {
		entries, err := os.ReadDir(path)
		if err != nil {
			return errors.New("next volume unreadable")
		}
		for _, item := range entries {
			if item.Name() != "lost+found" || !item.IsDir() {
				return errors.New("next volume not empty")
			}
		}
	}
	if r.resume != nil {
		if err := s.verifyArchiveData(ctx, r); err != nil {
			return err
		}
	}
	r.stage(ctx, "teams")
	return r.verifyTeams(ctx, false)
}

// RotateAdmittedTarget is called only by the platform Job. It never provisions
// database accounts, scales AgentRuntime, or runs the destructive reset routine.
func (s *Service) RotateAdmittedTarget(ctx context.Context, checkOnly bool) error {
	return s.runRotation(ctx, checkOnly, false)
}

func (s *Service) runRotation(ctx context.Context, checkOnly, resume bool) error {
	var r rotation
	raw, err := readSetting("/rotation/plan/plan.json", 65536)
	if err != nil || json.Unmarshal(raw, &r.plan) != nil {
		return errConfig
	}
	p := r.plan
	profile := func(path string) (trialEnvironment, error) {
		return New(func(key string) string {
			if key == "SYSTEM_BACKUP_TRIAL_ENVIRONMENT_PROFILE_FILE" {
				return path
			}
			return s.env(key)
		}).environmentProfile()
	}
	r.old, err = profile("/rotation/current/environment.json")
	if err != nil {
		return errConfig
	}
	r.next, err = profile("/rotation/next/environment.json")
	if err != nil || !r.valid() || p.Database != s.env("DB_NAME") || s.value("RESTORE_ISOLATED") != "true" || s.value("RESTORE_UUID") == s.value("SOURCE_UUID") {
		return errConfig
	}
	target := r.old.Target
	cfg, err := inClusterEnvironmentConfig(target.Namespace)
	if err != nil {
		return errConfig
	}
	r.core, err = coreclient.NewForConfig(cfg)
	if err != nil {
		return errConfig
	}
	appsClient, err := appclient.NewForConfig(cfg)
	if err != nil {
		return errConfig
	}
	r.app = appsClient.Deployments(target.Namespace)
	d, err := r.app.Get(ctx, target.RuntimeActivation.Deployment, meta.GetOptions{})
	if err != nil {
		return errConfig
	}
	var template *core.PodTemplateSpec
	if resume {
		raw, err := readSetting("/rotation/plan/resume.json", 65536)
		var binding archiveResume
		if err != nil || json.Unmarshal(raw, &binding) != nil {
			return errConfig
		}
		r.resume = &binding
		r.report = s.resumeReporter(target.Namespace)
		r.stage(ctx, "binding")
		template, err = r.archiveTemplate(d, s.env(runtimeActivationHash))
		if err != nil {
			return errors.New("management deployment no longer matches archive return plan")
		}
		if uid := s.env("JOB_UID"); trialJobUID.MatchString(uid) {
			for i := range template.Spec.Containers {
				c := &template.Spec.Containers[i]
				if c.Name == target.RuntimeActivation.Container {
					c.Env = append(c.Env, core.EnvVar{Name: resumedJobEnv, Value: uid})
				}
			}
		}
	} else {
		template, err = r.managementTemplate(d)
		if err != nil {
			return errors.New("active deployment no longer matches plan")
		}
		for _, c := range d.Spec.Template.Spec.Containers {
			if c.Name != target.RuntimeActivation.Container {
				continue
			}
			for _, v := range c.Env {
				if v.Name == runtimeActivationHash && v.Value != s.env(runtimeActivationHash) {
					return errRuntimeAdmission
				}
				if v.Name == "SYSTEM_BACKUP_TRIAL_REPREPARE_JOB_UID" && v.Value != s.env("JOB_UID") {
					return errConfig
				}
			}
		}
	}
	s.runtimeResultID = p.Run
	reader, name, err := s.database("RESTORE_READ")
	if err != nil {
		return errConfig
	}
	defer reader.Close()
	if name != p.Database {
		return errConfig
	}
	s.db = reader
	if err := s.checkRotation(ctx, r); err != nil {
		return err
	}
	r.stage(ctx, "simulation")
	if _, err := r.patch(ctx, d, 1, template, true); err != nil {
		return errors.New("CM deployment dry run rejected")
	}
	if checkOnly {
		return nil
	}
	// The Deployment resource version is the exclusive transition guard. No
	// second Job may pass the original replica/generation checks after this patch.
	r.stage(ctx, "pause")
	stopped, err := r.patch(ctx, d, 0, nil, false)
	if err != nil {
		return errors.New("could not pause CM; inspect deployment")
	}
	stopped, err = r.waitFor(ctx, stopped)
	if err != nil {
		return errors.New("could not confirm CM stopped; inspect deployment")
	}
	if err := s.checkRotation(ctx, r); err != nil {
		// Neither the template nor team credentials have changed at this point.
		if _, resumeErr := r.patch(ctx, stopped, 1, nil, false); resumeErr != nil {
			return errors.New("final check failed; CM requires manual recovery")
		}
		return errors.New("final check failed; original site restart requested")
	}
	r.stage(ctx, "handoff")
	if err := r.verifyTeams(ctx, true); err != nil {
		return errors.New("team credential handoff failed; retain archives and inspect paused CM")
	}
	r.stage(ctx, "startup")
	changed, err := r.patch(ctx, stopped, 1, template, false)
	if err != nil {
		return errors.New("CM handoff unconfirmed; retain archives and inspect CM")
	}
	if _, err = r.waitFor(ctx, changed); err != nil {
		return errors.New("CM rollout unconfirmed; inspect CM")
	}
	return nil
}
