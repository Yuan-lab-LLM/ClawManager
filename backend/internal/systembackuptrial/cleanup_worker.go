package systembackuptrial

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	domain "clawreef/internal/systembackuptrial/records"
	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	appclient "k8s.io/client-go/kubernetes/typed/apps/v1"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
)

// The worker has no HTTP entry point. The management server can only release
// the registered Job. Only its dedicated service account can remove the two
// named PVCs. PV and Longhorn resources are observed, never deleted directly.
const cleanupStage = "clawmanager.io/cleanup-stage"

type retiredClaim struct {
	name  string
	uid   types.UID
	pv    string
	pvUID types.UID
}

type cleanupScope struct {
	registration                                        cleanupRegistration
	generation                                          int64
	namespace, deployment, database, server, activation string
	claims                                              [2]retiredClaim
}

type cleanupWorker struct {
	core                                coreclient.CoreV1Interface
	apps                                appclient.DeploymentInterface
	jobs                                environmentJobs
	volumes                             dynamic.ResourceInterface
	job                                 trialJob
	namespace, deployment, confirmation string
}

func (s *Service) RunArchiveCleanup(ctx context.Context) error {
	ns := s.value("RESTORE_NAMESPACE")
	if !strings.HasPrefix(ns, "cm-drill-") || !ciphertextDigest.MatchString(s.value("CONFIRM_CLEANUP_RUN")) || !trialJobUID.MatchString(s.env("JOB_UID")) || s.env("JOB_NAME") == "" || s.value("CLEANUP_DEPLOYMENT") == "" {
		return errConfig
	}
	cfg, err := inClusterEnvironmentConfig(ns)
	if err != nil {
		return errConfig
	}
	w := cleanupWorker{namespace: ns, deployment: s.value("CLEANUP_DEPLOYMENT"), confirmation: s.value("CONFIRM_CLEANUP_RUN"), job: trialJob{Name: s.env("JOB_NAME"), UID: types.UID(s.env("JOB_UID"))}}
	if w.core, err = coreclient.NewForConfig(cfg); err != nil {
		return errConfig
	}
	apps, err := appclient.NewForConfig(cfg)
	if err != nil {
		return errConfig
	}
	w.apps = apps.Deployments(ns)
	if w.jobs, err = inClusterEnvironmentJobs(ns); err != nil {
		return errConfig
	}
	client, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return errConfig
	}
	w.volumes = client.Resource(schema.GroupVersionResource{Group: "longhorn.io", Version: "v1beta2", Resource: "volumes"}).Namespace("longhorn-system")
	target, _, err := w.site(ctx)
	if err != nil {
		return errors.New("archive binding not confirmed")
	}
	for i := range target.claims {
		if _, err = w.volume(ctx, &target.claims[i]); err != nil {
			return errors.New("volume not detached, not disposable or identity changed")
		}
	}
	db, name, err := s.database("CLEANUP")
	if err != nil {
		return errConfig
	}
	defer db.Close()
	if name != target.database {
		return errConfig
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return errConfig
	}
	defer conn.Close()
	// Reclamation must not start with a read-only or globally privileged
	// credential. Require direct grants for the exact archive schema.
	var grantOK bool
	err = conn.QueryRowContext(ctx, `SELECT
  (SELECT COUNT(DISTINCT PRIVILEGE_TYPE) FROM information_schema.SCHEMA_PRIVILEGES
   WHERE REPLACE(GRANTEE,CHAR(39),'')=CURRENT_USER() AND REPLACE(TABLE_SCHEMA,CHAR(92),'')=DATABASE()
   AND PRIVILEGE_TYPE IN ('SELECT','DROP'))=2
  AND NOT EXISTS(SELECT 1 FROM information_schema.USER_PRIVILEGES
   WHERE REPLACE(GRANTEE,CHAR(39),'')=CURRENT_USER() AND PRIVILEGE_TYPE<>'USAGE')
  AND NOT EXISTS(SELECT 1 FROM information_schema.SCHEMA_PRIVILEGES
   WHERE REPLACE(GRANTEE,CHAR(39),'')=CURRENT_USER() AND
   (REPLACE(TABLE_SCHEMA,CHAR(92),'')<>DATABASE() OR PRIVILEGE_TYPE NOT IN ('SELECT','DROP') OR IS_GRANTABLE='YES'))
  AND CURRENT_ROLE()='NONE' AND @@global.read_only=0`).Scan(&grantOK)
	if err != nil || !grantOK {
		return errors.New("expected a dedicated archive schema cleanup account")
	}
	return executeCleanup(ctx, &w, target, retiredDatabase{conn})
}

func (w *cleanupWorker) config(ctx context.Context, name, key string, out any) error {
	if name == "" {
		return errConfig
	}
	cm, err := w.core.ConfigMaps(w.namespace).Get(ctx, name, meta.GetOptions{})
	if err != nil || cm.DeletionTimestamp != nil || cm.Immutable == nil || !*cm.Immutable || json.Unmarshal([]byte(cm.Data[key]), out) != nil {
		return errConfig
	}
	return nil
}

func cleanupEnv(pod core.PodSpec, name string) map[string]string {
	for _, c := range pod.Containers {
		if c.Name != name {
			continue
		}
		values := map[string]string{}
		for _, v := range c.Env {
			if _, dup := values[v.Name]; dup {
				return nil
			}
			values[v.Name] = v.Value
		}
		return values
	}
	return nil
}

// Require a newer completed rotation that produced the live management
// placement. A timestamp supplied by the browser is insufficient evidence.
func (w *cleanupWorker) rotation(ctx context.Context, name string, uid types.UID) (rotation, *batch.Job, error) {
	var r rotation
	if name == "" || !trialJobUID.MatchString(string(uid)) {
		return r, nil, errConfig
	}
	j, err := w.jobs.Get(ctx, name, meta.GetOptions{})
	if err != nil || j.UID != uid || j.DeletionTimestamp != nil || j.Status.CompletionTime == nil || j.Status.Succeeded != 1 ||
		w.config(ctx, name, "plan.json", &r.plan) != nil || r.plan.Job != name ||
		w.config(ctx, r.plan.CurrentProfile, "environment.json", &r.old) != nil || w.config(ctx, r.plan.NextProfile, "environment.json", &r.next) != nil || !r.valid() {
		return r, nil, errConfig
	}
	a := j.Spec.Template.Annotations
	if a["clawmanager.io/trial-operation"] != "archive-and-reprepare" || a["clawmanager.io/trial-restore-run"] != r.plan.Run ||
		a["clawmanager.io/trial-backup"] != r.plan.Backup || a[trialEnvironmentRevision] != r.old.Revision ||
		a["clawmanager.io/trial-deployment-uid"] != string(r.old.Target.RuntimeActivation.UID) {
		return r, nil, errConfig
	}
	return r, j, nil
}

func (w *cleanupWorker) site(ctx context.Context) (cleanupScope, *batch.Job, error) {
	var scope cleanupScope
	d, err := w.apps.Get(ctx, w.deployment, meta.GetOptions{})
	if err != nil || d.DeletionTimestamp != nil || d.Spec.Replicas == nil || *d.Spec.Replicas != 1 || d.Status.ObservedGeneration != d.Generation || d.Status.ReadyReplicas != 1 || d.Status.UpdatedReplicas != 1 || d.Status.Replicas != 1 {
		return scope, nil, errConfig
	}
	pod := d.Spec.Template.Spec
	var active trialEnvironment
	var indexName string
	mounted := map[string]bool{}
	for _, v := range pod.Volumes {
		if v.Name == "trial-archive-history" && v.ConfigMap != nil {
			indexName = v.ConfigMap.Name
		}
		if v.Name == "trial-app-profile" && v.ConfigMap != nil {
			if err = w.config(ctx, v.ConfigMap.Name, "environment.json", &active); err != nil {
				return scope, nil, errConfig
			}
		}
		if v.PersistentVolumeClaim != nil {
			mounted[v.PersistentVolumeClaim.ClaimName] = true
		}
	}
	t := active.Target
	act := t.RuntimeActivation
	if act == nil || act.Deployment != d.Name || act.UID != d.UID || t.Namespace != w.namespace || !mounted[t.WorkspaceClaim] || !mounted[t.SkillHubClaim] || !mounted[t.ArtifactClaim] {
		return scope, nil, errConfig
	}
	env := cleanupEnv(pod, act.Container)
	svc := New(func(k string) string { return env[k] })
	reg, err := svc.cleanupRegistration(active)
	if err != nil || reg.Run != w.confirmation || reg.Job != w.job || env["RUNTIME_ENABLED"] != "false" || env["RUNTIME_SCHEDULER_ENABLED"] != "false" ||
		svc.value("RESTORE_UUID") == "" || svc.value("SOURCE_UUID") == "" || svc.value("RESTORE_UUID") == svc.value("SOURCE_UUID") {
		return scope, nil, errConfig
	}
	j, err := w.jobs.Get(ctx, w.job.Name, meta.GetOptions{})
	if err != nil || reg.state(active, j) != "running" || j.Status.Failed != 0 || j.Status.Succeeded != 0 {
		return scope, nil, errConfig
	}
	a := j.Spec.Template.Annotations
	old, archived, err := w.rotation(ctx, a["clawmanager.io/trial-rotation"], types.UID(a["clawmanager.io/trial-rotation-uid"]))
	if err != nil {
		return scope, nil, errConfig
	}
	latest, current, err := w.rotation(ctx, a["clawmanager.io/trial-current-rotation"], types.UID(a["clawmanager.io/trial-current-rotation-uid"]))
	if err != nil || !archived.Status.CompletionTime.Before(current.Status.CompletionTime) || archived.Status.CompletionTime.UnixMilli() != reg.Archived ||
		latest.next.Revision != active.Revision || latest.next.Target.RuntimeActivation.UID != d.UID || latest.next.Target.WorkspaceClaim != t.WorkspaceClaim || latest.next.Target.SkillHubClaim != t.SkillHubClaim ||
		old.old.Revision == active.Revision || old.old.Target.RuntimeActivation.UID != d.UID || old.old.Target.ArtifactClaim != t.ArtifactClaim ||
		old.old.Target.Namespace != w.namespace || old.old.Target.Cluster != t.Cluster || old.plan.Run != reg.Run || old.plan.Backup != reg.Backup ||
		old.plan.ManagementDatabase != env["DB_NAME"] || latest.plan.ManagementDatabase != env["DB_NAME"] || old.plan.Database == latest.plan.NextDatabase || old.plan.Database == latest.plan.Database ||
		len(archived.Spec.Template.Spec.Containers) != 1 {
		return scope, nil, errConfig
	}
	source := cleanupEnv(archived.Spec.Template.Spec, archived.Spec.Template.Spec.Containers[0].Name)
	hash := source[runtimeActivationHash]
	if !ciphertextDigest.MatchString(hash) || source["SYSTEM_BACKUP_TRIAL_RESTORE_UUID"] != svc.value("RESTORE_UUID") || source["DB_NAME"] != old.plan.Database {
		return scope, nil, errConfig
	}
	if indexName == "" {
		return scope, nil, errConfig
	}
	cm, err := w.core.ConfigMaps(w.namespace).Get(ctx, indexName, meta.GetOptions{})
	if err != nil || cm.DeletionTimestamp != nil || !cleanupListed(active, reg, old.old.Revision, latest.plan.Run, cm.Data["index.json"], svc.value("ARCHIVE_ADDITIONS")) {
		return scope, nil, errConfig
	}
	scope = cleanupScope{registration: reg, generation: d.Generation, namespace: w.namespace, deployment: w.deployment, database: old.plan.Database, server: svc.value("RESTORE_UUID"), activation: hash}
	for i, name := range []string{old.old.Target.WorkspaceClaim, old.old.Target.SkillHubClaim} {
		uid := old.plan.Claims[name]
		if name == "" || mounted[name] || !trialJobUID.MatchString(string(uid)) || name == latest.old.Target.WorkspaceClaim || name == latest.old.Target.SkillHubClaim {
			return scope, nil, errConfig
		}
		label := []string{"workspace", "skills"}[i]
		pv := a["clawmanager.io/trial-"+label+"-pv"]
		pvUID := types.UID(a["clawmanager.io/trial-"+label+"-pv-uid"])
		if pv == "" || !trialJobUID.MatchString(string(pvUID)) {
			return scope, nil, errConfig
		}
		scope.claims[i] = retiredClaim{name: name, uid: uid, pv: pv, pvUID: pvUID}
	}
	return scope, j, nil
}

// Read the current API object on every phase, including the automatic
// additions that may supersede the measured snapshot.
func cleanupListed(active trialEnvironment, reg cleanupRegistration, revision, latest, raw, additions string) bool {
	var index archiveInventory
	if json.Unmarshal([]byte(raw), &index) != nil || !index.validFor(active) {
		return false
	}
	index, err := mergeArchiveAdditions(active, index, additions)
	if err != nil {
		return false
	}
	var target, newer bool
	for _, item := range index.Items {
		if item.Run == reg.Run {
			target = item.Archived == reg.Archived && item.Backup == reg.Backup && item.Digest == reg.Digest && item.Revision == revision && !item.Pending
		} else if item.Revision == revision {
			return false
		}
		if item.Run == latest && item.Archived > reg.Archived {
			newer = true
		}
	}
	return target && newer
}

func disposablePV(v *core.PersistentVolume, claim *core.PersistentVolumeClaim) bool {
	return v.Spec.PersistentVolumeReclaimPolicy == core.PersistentVolumeReclaimDelete && v.Status.Phase == core.VolumeBound &&
		v.DeletionTimestamp == nil && v.UID != "" && v.Spec.ClaimRef != nil && v.Spec.ClaimRef.UID == claim.UID &&
		v.Spec.ClaimRef.Namespace == claim.Namespace && v.Spec.ClaimRef.Name == claim.Name && v.Spec.CSI != nil &&
		v.Spec.CSI.Driver == "driver.longhorn.io" && v.Spec.CSI.VolumeHandle == v.Name
}

func (w *cleanupWorker) volume(ctx context.Context, ref *retiredClaim) (*core.PersistentVolumeClaim, error) {
	claim, err := w.core.PersistentVolumeClaims(w.namespace).Get(ctx, ref.name, meta.GetOptions{})
	if err != nil || claim.UID != ref.uid || claim.ResourceVersion == "" || claim.DeletionTimestamp != nil || claim.Status.Phase != core.ClaimBound || claim.Spec.VolumeName == "" {
		return nil, errConfig
	}
	pv, err := w.core.PersistentVolumes().Get(ctx, claim.Spec.VolumeName, meta.GetOptions{})
	if err != nil || !disposablePV(pv, claim) || ref.pv != "" && (ref.pv != pv.Name || ref.pvUID != pv.UID) {
		return nil, errConfig
	}
	lh, err := w.volumes.Get(ctx, pv.Name, meta.GetOptions{})
	if err != nil || lh.GetDeletionTimestamp() != nil {
		return nil, errConfig
	}
	state, _, _ := unstructured.NestedString(lh.Object, "status", "state")
	if state != "detached" {
		return nil, errConfig
	}
	pods, err := w.core.Pods(w.namespace).List(ctx, meta.ListOptions{})
	if err != nil {
		return nil, errConfig
	}
	for _, pod := range pods.Items {
		for _, volume := range pod.Spec.Volumes {
			if volume.PersistentVolumeClaim != nil && volume.PersistentVolumeClaim.ClaimName == ref.name {
				return nil, errConfig
			}
		}
	}
	ref.pv, ref.pvUID = pv.Name, pv.UID
	return claim, nil
}

func (w *cleanupWorker) gone(ctx context.Context, ref retiredClaim) (bool, error) {
	claim, err := w.core.PersistentVolumeClaims(w.namespace).Get(ctx, ref.name, meta.GetOptions{})
	if err == nil {
		if claim.UID != ref.uid {
			return false, errConfig
		}
		return false, nil
	}
	if !apierrors.IsNotFound(err) {
		return false, errConfig
	}
	pv, err := w.core.PersistentVolumes().Get(ctx, ref.pv, meta.GetOptions{})
	if err == nil {
		if pv.UID != ref.pvUID {
			return false, errConfig
		}
		return false, nil
	}
	if !apierrors.IsNotFound(err) {
		return false, errConfig
	}
	_, err = w.volumes.Get(ctx, ref.pv, meta.GetOptions{})
	if apierrors.IsNotFound(err) {
		return true, nil
	}
	return false, err
}

// The status annotation is a single-use intent journal. A replacement Pod
// cannot continue a possibly accepted request after a timeout or eviction.
func (w *cleanupWorker) advance(ctx context.Context, target cleanupScope, from, to string) error {
	now, job, err := w.site(ctx)
	if err != nil {
		return errConfig
	}
	if now != target || job.Annotations[cleanupStage] != from {
		return errConfig
	}
	patch, _ := json.Marshal([]map[string]any{
		{"op": "test", "path": "/metadata/uid", "value": w.job.UID},
		{"op": "test", "path": "/metadata/resourceVersion", "value": job.ResourceVersion},
		{"op": "test", "path": "/metadata/annotations/clawmanager.io~1cleanup-stage", "value": from},
		{"op": "replace", "path": "/metadata/annotations/clawmanager.io~1cleanup-stage", "value": to},
	})
	updated, err := w.jobs.Patch(ctx, w.job.Name, types.JSONPatchType, patch, meta.PatchOptions{})
	if err != nil || updated.UID != w.job.UID || updated.Annotations[cleanupStage] != to {
		return errConfig
	}
	return nil
}

func (w *cleanupWorker) remove(ctx context.Context, ref retiredClaim) error {
	claim, err := w.volume(ctx, &ref)
	if err != nil {
		return errConfig
	}
	// Never issue a second DELETE on a transport failure. Only observe.
	err = w.core.PersistentVolumeClaims(w.namespace).Delete(ctx, ref.name, meta.DeleteOptions{Preconditions: &meta.Preconditions{UID: &claim.UID, ResourceVersion: &claim.ResourceVersion}})
	if err != nil {
		return errConfig
	}
	return wait.PollUntilContextTimeout(ctx, 2*time.Second, 3*time.Minute, true, func(ctx context.Context) (bool, error) { return w.gone(ctx, ref) })
}

type cleanupSteps interface {
	advance(context.Context, cleanupScope, string, string) error
	volume(context.Context, *retiredClaim) (*core.PersistentVolumeClaim, error)
	remove(context.Context, retiredClaim) error
	gone(context.Context, retiredClaim) (bool, error)
}

type cleanupDatabase interface {
	verify(context.Context, cleanupScope) error
	drop(context.Context, cleanupScope) error
}
type retiredDatabase struct{ conn *sql.Conn }

func (db retiredDatabase) verify(ctx context.Context, t cleanupScope) error {
	tx, err := db.conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return errConfig
	}
	defer tx.Rollback()
	var name, server string
	var proof []byte
	if tx.QueryRowContext(ctx, "SELECT DATABASE(), @@server_uuid, proof FROM trial_runtime_admission WHERE id=1").Scan(&name, &server, &proof) != nil ||
		name != t.database || server != t.server || len(proof) != 32 || runtimeResultID(proof, t.activation) != t.registration.Run {
		return errRuntimeAdmission
	}
	return domain.CheckReprepareIdle(ctx, tx)
}

func (db retiredDatabase) drop(ctx context.Context, t cleanupScope) error {
	// Same physical connection as the last identity check. Never reconnect,
	// select another database or suppress a missing schema error.
	if !preparationDatabaseName.MatchString(t.database) || !strings.HasPrefix(t.database, "cm_drill_trial_") {
		return errConfig
	}
	if _, err := db.conn.ExecContext(ctx, "DROP DATABASE "+t.database); err != nil {
		return errConfig
	}
	var gone bool
	if db.conn.QueryRowContext(ctx, "SELECT DATABASE() IS NULL AND NOT EXISTS(SELECT 1 FROM information_schema.schemata WHERE schema_name=?)", t.database).Scan(&gone) != nil || !gone {
		return errConfig
	}
	return nil
}

func executeCleanup(ctx context.Context, w cleanupSteps, t cleanupScope, db cleanupDatabase) error {
	if t.claims[0].pv == t.claims[1].pv || t.claims[0].uid == t.claims[1].uid || t.claims[0].name == t.claims[1].name {
		return errConfig
	}
	// Leave the database and its admission proof intact until both volumes
	// have actually been reclaimed, including the Longhorn backing objects.
	from := "waiting"
	for step, to := range []string{"removing-workspace", "removing-skills", "dropping-database"} {
		if ctx.Err() != nil || db.verify(ctx, t) != nil {
			return errors.New("archive database identity or idle check failed")
		}
		for i, c := range t.claims {
			if i < step {
				if gone, err := w.gone(ctx, c); err != nil || !gone {
					return errors.New("volume removal not confirmed")
				}
			} else if _, err := w.volume(ctx, &c); err != nil {
				return errors.New("archived volume changed or in use")
			}
		}
		if w.advance(ctx, t, from, to) != nil {
			return errors.New("cleanup already started or binding changed")
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if step < len(t.claims) {
			if w.remove(ctx, t.claims[step]) != nil {
				return fmt.Errorf("%s unconfirmed; inspect resources", to)
			}
		} else if db.verify(ctx, t) != nil || db.drop(ctx, t) != nil {
			return errors.New("archive database removal unconfirmed; inspect resources")
		}
		from = to
	}
	if w.advance(ctx, t, from, "complete") != nil {
		return errors.New("cleanup completed but final status unconfirmed")
	}
	return nil
}
