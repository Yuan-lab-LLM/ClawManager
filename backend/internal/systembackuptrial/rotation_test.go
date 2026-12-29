package systembackuptrial

import (
	"reflect"
	"strings"
	"testing"

	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestRotateAdmittedTargetTemplate(t *testing.T) {
	_, old, _ := trialEnvironmentFixture(t)
	old.Source.LiteSiteSnapshotUID = "33333333-2222-4333-8444-555555555555"
	old.Target.RuntimeSecret = "runtime"
	old.Target.RuntimeActivation = &trialRuntimeDeployment{Deployment: "manager", UID: "55555555-2222-4333-8444-555555555555", Container: "cm"}
	next := old
	next.Revision = "next"
	next.Job = &trialJob{Name: "prepare-next", UID: "11111111-2222-4333-8444-555555555556"}
	next.Target.WorkspaceClaim = "fresh"
	next.Target.RestoreReadSecret = "read-next"
	next.Target.RestoreWriteSecret = "write-next"
	next.Target.RuntimeSecret = "runtime-next"
	a := old.Target
	p := rotationPlan{CurrentProfile: "old", NextProfile: "next", Database: "cm_drill_trial_one", NextDatabase: "cm_drill_trial_two", ManagementDatabase: "control", Backup: strings.Repeat("a", 32), Run: strings.Repeat("b", 64), Job: "rotate", Claims: map[string]types.UID{a.WorkspaceClaim: "original", a.ArtifactClaim: "import", "fresh": "fresh"}}
	r := rotation{plan: p, old: old, next: next}
	if !r.valid() {
		t.Fatal("valid plan rejected")
	}
	for _, mutate := range []func(*rotation){
		func(x *rotation) { x.next.Target.WorkspaceClaim = a.WorkspaceClaim },
		func(x *rotation) { x.next.Target.RuntimeSecret = a.RestoreReadSecret },
		func(x *rotation) { x.next.Target.Namespace = "cm-drill-other" },
		func(x *rotation) { x.plan.NextDatabase = p.Database },
		func(x *rotation) { x.next.Source.Cluster = "different" },
	} {
		x := r
		mutate(&x)
		if x.valid() {
			t.Fatal("unsafe plan accepted")
		}
	}
	one := int32(1)
	d := &apps.Deployment{ObjectMeta: meta.ObjectMeta{Name: "manager", Namespace: a.Namespace, UID: a.RuntimeActivation.UID, ResourceVersion: "42"}, Spec: apps.DeploymentSpec{Replicas: &one, Strategy: apps.DeploymentStrategy{Type: apps.RecreateDeploymentStrategyType}}, Status: apps.DeploymentStatus{ReadyReplicas: 1, UpdatedReplicas: 1, Replicas: 1}}
	pod := &d.Spec.Template.Spec
	pod.ServiceAccountName = a.ServiceAccount
	pod.Containers = []core.Container{{Name: "cm", Image: a.Image}, {Name: "sidecar", Image: "unchanged"}}
	for k, v := range map[string]string{"DB_NAME": p.Database, "SYSTEM_BACKUP_TRIAL_" + runtimeActivationDigest: strings.Repeat("e", 64), "SYSTEM_BACKUP_TRIAL_ARCHIVE_RESUME": "expired", "SYSTEM_BACKUP_TRIAL_RUNTIME_BACKUP_ID": p.Backup, runtimeActivationHash: strings.Repeat("c", 64), "SYSTEM_BACKUP_TRIAL_REPREPARE_JOB_NAME": p.Job, "SYSTEM_BACKUP_TRIAL_REPREPARE_JOB_UID": "44444444-2222-4333-8444-555555555555", "SYSTEM_BACKUP_TRIAL_RESTORE_ISOLATED": "true", "RUNTIME_WORKSPACE_PVC_CLAIM": a.WorkspaceClaim, "RUNTIME_ENABLED": "true", "RUNTIME_SCHEDULER_ENABLED": "true"} {
		pod.Containers[0].Env = append(pod.Containers[0].Env, core.EnvVar{Name: k, Value: v})
	}
	pod.Volumes = []core.Volume{{VolumeSource: core.VolumeSource{ConfigMap: &core.ConfigMapVolumeSource{LocalObjectReference: core.LocalObjectReference{Name: "old"}}}}}
	for _, v := range []string{a.WorkspaceClaim, a.ArtifactClaim} {
		pod.Volumes = append(pod.Volumes, core.Volume{VolumeSource: core.VolumeSource{PersistentVolumeClaim: &core.PersistentVolumeClaimVolumeSource{ClaimName: v}}})
	}
	for _, v := range []string{a.RestoreReadSecret, a.RestoreWriteSecret, a.RuntimeSecret} {
		pod.Volumes = append(pod.Volumes, core.Volume{VolumeSource: core.VolumeSource{Secret: &core.SecretVolumeSource{SecretName: v}}})
	}
	pod.Containers[0].Env = append(pod.Containers[0].Env, core.EnvVar{Name: "SYSTEM_BACKUP_TRIAL_GATEWAY_REUSE", Value: "previous"}, core.EnvVar{Name: "SYSTEM_BACKUP_TRIAL_GATEWAY_REUSE_DSN_FILE", Value: "/previous/dsn"})
	pod.Containers[0].VolumeMounts = []core.VolumeMount{{Name: "trial-app-gateway-reuse", MountPath: "/previous", ReadOnly: true}}
	pod.Volumes = append(pod.Volumes, core.Volume{Name: "trial-app-gateway-reuse", VolumeSource: core.VolumeSource{Secret: &core.SecretVolumeSource{SecretName: "previous"}}})
	before := d.DeepCopy()
	got, err := r.managementTemplate(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Spec.Containers[0].VolumeMounts) != 0 || len(got.Spec.Volumes) != len(pod.Volumes)-1 {
		t.Fatal("prior reader leaked across rotation")
	}
	env := map[string]string{}
	for _, v := range got.Spec.Containers[0].Env {
		env[v.Name] = v.Value
	}
	svc := Service{env: func(k string) string { return env[k] }}
	idx, err := svc.archiveCatalog(next)
	if err != nil || len(idx.Items) != 1 || !idx.Items[0].Pending || idx.Items[0].Backup != p.Backup || idx.Items[0].Run != p.Run || idx.Items[0].Revision != old.Revision || idx.Items[0].Digest != strings.Repeat("e", 64) {
		t.Fatal(idx, err)
	}
	delete(env, additionsEnv)
	want := map[string]string{"DB_NAME": "control", "RUNTIME_ENABLED": "false", "RUNTIME_SCHEDULER_ENABLED": "false", "RUNTIME_WORKSPACE_PVC_CLAIM": "fresh", "SYSTEM_BACKUP_TRIAL_RESTORE_ISOLATED": "true"}
	v := got.Spec.Volumes
	if !reflect.DeepEqual(d, before) || !reflect.DeepEqual(env, want) || got.Spec.Containers[1].Image != "unchanged" || v[0].ConfigMap.Name != "next" || v[1].PersistentVolumeClaim.ClaimName != "fresh" || v[2].PersistentVolumeClaim.ClaimName != a.ArtifactClaim || v[3].Secret.SecretName != "read-next" || v[4].Secret.SecretName != "write-next" || v[5].Secret.SecretName != "runtime-next" {
		t.Fatal("handoff changed protected state or retained old bindings")
	}
	checkArchiveResume(t, r, d, got)
	d.UID = "other"
	if _, err = r.managementTemplate(d); err == nil {
		t.Fatal("accepted replaced deployment")
	}
}

func checkArchiveResume(t *testing.T, r rotation, d *apps.Deployment, management *core.PodTemplateSpec) {
	t.Helper()
	d = d.DeepCopy()
	d.Generation = 7
	d.Status.ObservedGeneration = 7
	d.Spec.Template = *management.DeepCopy()
	pod := &d.Spec.Template.Spec
	pod.Volumes[1].Name = "workspace"
	mode := int32(0440)
	pod.Volumes[5].Name = "trial-runtime-dsn"
	pod.Volumes[5].Secret.DefaultMode = &mode
	pod.Volumes[5].Secret.Items = []core.KeyToPath{{Key: "dsn", Path: "dsn"}}
	c := &pod.Containers[0]
	c.VolumeMounts = []core.VolumeMount{{Name: "workspace", MountPath: "/workspace"}, {Name: "trial-runtime-dsn", ReadOnly: true, MountPath: runtimeDSNMount}}
	c.Env = append(c.Env, core.EnvVar{Name: "SYSTEM_BACKUP_TRIAL_RESTORE_NAMESPACE", Value: r.next.Target.Namespace}, core.EnvVar{Name: "SYSTEM_BACKUP_TRIAL_WORKSPACE_FILES_TARGET_ROOT", Value: "/workspace"})
	r.resume = &archiveResume{Generation: 7, Task: strings.Repeat("2", 32), Digest: strings.Repeat("3", 64), Run: r.plan.Run}
	before := d.DeepCopy()
	hash := strings.Repeat("4", 64)
	got, err := r.archiveTemplate(d, hash)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	for _, v := range got.Spec.Containers[0].Env {
		env[v.Name] = v.Value
	}
	v := got.Spec.Volumes
	if !reflect.DeepEqual(before, d) || v[0].ConfigMap.Name != "old" || v[1].PersistentVolumeClaim.ClaimName != r.old.Target.WorkspaceClaim ||
		v[2].PersistentVolumeClaim.ClaimName != r.old.Target.ArtifactClaim || v[5].Secret.SecretName != r.old.Target.RuntimeSecret ||
		env["DB_NAME"] != r.plan.Database || env[runtimeActivationHash] != hash || env["SYSTEM_BACKUP_TRIAL_RUNTIME_BACKUP_ID"] != r.plan.Backup ||
		env["SYSTEM_BACKUP_TRIAL_"+runtimeActivationDigest] != r.resume.Digest || got.Annotations["clawmanager.io/trial-resumed-run"] != r.plan.Run ||
		!reflect.DeepEqual(got.Spec.Containers[1], pod.Containers[1]) {
		t.Fatal("unexpected archive handoff")
	}
	for _, change := range []func(*apps.Deployment){
		func(x *apps.Deployment) { x.Generation++; x.Status.ObservedGeneration++ },
		func(x *apps.Deployment) { x.Spec.Template.Spec.Volumes[1].PersistentVolumeClaim.ClaimName = "another" },
		func(x *apps.Deployment) { x.Spec.Template.Spec.Volumes[5].Secret.SecretName = "another" },
		func(x *apps.Deployment) {
			x.Spec.Template.Spec.Containers[0].Env = append(c.Env, core.EnvVar{Name: runtimeActivationHash, Value: hash})
		},
		func(x *apps.Deployment) { x.Spec.Template.Spec.Containers[0].VolumeMounts[0].ReadOnly = true },
	} {
		x := d.DeepCopy()
		change(x)
		if _, err := r.archiveTemplate(x, hash); err == nil {
			t.Fatal("accepted changed management environment")
		}
	}
	r.resume.Run = strings.Repeat("e", 64)
	if _, err := r.archiveTemplate(d, hash); err == nil {
		t.Fatal("accepted different archive")
	}
}

func TestRestoreTeamBinding(t *testing.T) {
	digest := strings.Repeat("a", 64)
	current := &core.Secret{ObjectMeta: meta.ObjectMeta{Annotations: map[string]string{trialMaterialOwner: "trial"}}}
	saved := &core.Secret{ObjectMeta: meta.ObjectMeta{Annotations: map[string]string{trialTeamRestoreDigest: digest}}, Type: core.SecretTypeOpaque, Data: map[string][]byte{"CLAWMANAGER_TEAM_REDIS_URL": []byte("url"), "CLAWMANAGER_TEAM_TOKEN": []byte("token")}}
	if restoreTeamBinding(current, saved, strings.Repeat("b", 64)) == nil {
		t.Fatal("accepted wrong backup")
	}
	if err := restoreTeamBinding(current, saved, digest); err != nil {
		t.Fatal(err)
	}
	if current.Annotations[trialMaterialOwner] != "trial" || !reflect.DeepEqual(current.Data, saved.Data) {
		t.Fatal("team identity changed")
	}
	if restoreTeamBinding(current, saved, digest) == nil {
		t.Fatal("overwrote existing team")
	}
	current.Data["CLAWMANAGER_TEAM_TOKEN"][0] = 'X'
	if string(saved.Data["CLAWMANAGER_TEAM_TOKEN"]) != "token" {
		t.Fatal("archive mutated")
	}
}

func TestResumeRequiresExactRun(t *testing.T) {
	s := New(func(key string) string {
		if key == "SYSTEM_BACKUP_TRIAL_ARCHIVE_RUN" {
			return strings.Repeat("a", 64)
		}
		return ""
	})
	if err := s.ResumeArchivedTarget(t.Context(), false); err != errConfig {
		t.Fatal("missing confirmation")
	}
}
