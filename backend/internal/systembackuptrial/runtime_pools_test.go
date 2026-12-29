package systembackuptrial

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"clawreef/internal/config"
	"clawreef/internal/models"
	"clawreef/internal/repository"
	domain "clawreef/internal/systembackuptrial/records"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	kt "k8s.io/client-go/testing"
)

func TestRestoredPoolTypes(t *testing.T) {
	row := func(kind, mode, profile string) domain.Row {
		return domain.Row{"type": domain.Text(kind), "instance_mode": domain.Text(mode), "runtime_security_profile": domain.Text(profile)}
	}
	snapshot := domain.Snapshot{Tables: []domain.Table{{Name: "instances", Rows: []domain.Row{
		row("openclaw", "lite", ""), row("hermes", "lite", ""), row("hermes", "lite", ""),
		row("deepseek-harness", "pro", ""), row("opencode", "lite", "nfs-rootless-v1"),
	}}}}
	got, err := restoredPoolTypes(snapshot)
	if err != nil || !slices.Equal(got, []string{"hermes", "openclaw"}) {
		t.Fatalf("%v: %v", got, err)
	}
	snapshot.Tables[0].Rows = append(snapshot.Tables[0].Rows, row("unknown", "lite", ""))
	if got, err = restoredPoolTypes(snapshot); got != nil || !errors.Is(err, repository.ErrRuntimeOperationScopeUnknown) {
		t.Fatal("unknown scope accepted")
	}
}

type poolFixture struct {
	target trialPlacement
	plan   restoredPoolPlan
	cfg    config.RuntimePoolConfig
	hash   string
	cm     *apps.Deployment
	claim  *core.PersistentVolumeClaim
	svc    *core.Service
}

func newPoolFixture() *poolFixture {
	const ns = "cm-drill-restore"
	const uid = "11111111-2222-4333-8444-555555555555"
	const hostname = "kubernetes.io/hostname"
	digest := strings.Repeat("a", 64)
	one := int32(1)
	class := "longhorn"
	f := &poolFixture{
		target: trialPlacement{Namespace: ns, WorkspaceClaim: "workspace", WorkspaceStorageClass: class, Image: "registry/cm@sha256:" + digest, ServiceAccount: "cm-sa", RuntimeSecret: "runtime-dsn", RuntimeActivation: &trialRuntimeDeployment{Deployment: "cm", Container: "cm", UID: uid, EnableRuntimePools: true}},
		plan:   restoredPoolPlan{Service: "cm-backend", Secret: "agent", WorkspaceUID: "22222222-2222-4333-8444-555555555555", Volume: "workspace-pv", ProxyCIDRs: "10.42.0.0/16", Images: map[string]string{"hermes": "registry/hermes-lite@sha256:" + digest, "openclaw": "registry/openclaw-lite@sha256:" + digest}},
		cfg:    config.RuntimePoolConfig{Namespace: ns, WorkspacePVCClaimName: "workspace", WorkspaceRoot: "/workspaces", WorkspaceNFSPath: "/", SchedulerEnabled: true, AgentControlToken: strings.Repeat("x", 32), AgentReportToken: strings.Repeat("y", 32)},
		hash:   digest,
	}
	token := func(name string) core.EnvVar {
		return core.EnvVar{Name: name, ValueFrom: &core.EnvVarSource{SecretKeyRef: &core.SecretKeySelector{LocalObjectReference: core.LocalObjectReference{Name: "agent"}, Key: strings.ToLower(strings.ReplaceAll(name, "_", "-"))}}}
	}
	env := activationEnvironment([]core.EnvVar{token("RUNTIME_AGENT_CONTROL_TOKEN"), token("RUNTIME_AGENT_REPORT_TOKEN")}, f.target, ns, f.cfg.WorkspaceRoot, "db", "backup", "task", digest, digest)
	f.cm = &apps.Deployment{ObjectMeta: meta.ObjectMeta{Namespace: ns, Name: "cm", UID: uid}}
	f.cm.Spec.Replicas = &one
	f.cm.Spec.Template.Labels = map[string]string{"app": "cm"}
	f.cm.Spec.Template.Spec = core.PodSpec{NodeSelector: map[string]string{hostname: "node1"}, ServiceAccountName: "cm-sa",
		Containers: []core.Container{{Name: "cm", Image: f.target.Image, Env: env, VolumeMounts: []core.VolumeMount{{Name: "ws", MountPath: f.cfg.WorkspaceRoot}}}},
		Volumes:    []core.Volume{{Name: "ws", VolumeSource: core.VolumeSource{PersistentVolumeClaim: &core.PersistentVolumeClaimVolumeSource{ClaimName: "workspace"}}}}}
	gid := int64(65532)
	policy := core.FSGroupChangeOnRootMismatch
	f.cm.Spec.Template.Spec.SecurityContext = &core.PodSecurityContext{FSGroup: &gid, FSGroupChangePolicy: &policy}
	f.claim = &core.PersistentVolumeClaim{ObjectMeta: meta.ObjectMeta{Namespace: ns, Name: "workspace", UID: "22222222-2222-4333-8444-555555555555"},
		Spec: core.PersistentVolumeClaimSpec{VolumeName: f.plan.Volume, StorageClassName: &class, AccessModes: []core.PersistentVolumeAccessMode{core.ReadWriteOnce}}, Status: core.PersistentVolumeClaimStatus{Phase: core.ClaimBound}}
	f.svc = &core.Service{ObjectMeta: meta.ObjectMeta{Namespace: ns, Name: f.plan.Service}, Spec: core.ServiceSpec{Selector: map[string]string{"app": "cm"}, Ports: []core.ServicePort{{Port: 9001, Protocol: core.ProtocolTCP}}}}
	return f
}

func (f *poolFixture) create(client *fake.Clientset, kind string, blocked error) string {
	return f.plan.createMissing(context.Background(), client, f.target, f.cfg, f.hash, kind, func(_ context.Context, rt string) error {
		if rt != kind {
			panic("incorrect runtime scope")
		}
		return blocked
	})
}

func TestCreateOnlyRestoredPool(t *testing.T) {
	f := newPoolFixture()
	client := fake.NewSimpleClientset(f.cm, f.claim, f.svc)
	if got := f.create(client, "openclaw", errors.New("active upgrade")); got != "runtime_admission_blocked" {
		t.Fatal(got)
	}
	if got := f.create(client, "hermes", nil); got != "created" {
		t.Fatal(got)
	}
	if got := f.create(client, "hermes", nil); got != "existing_pool_preserved" {
		t.Fatal(got)
	}
	d, err := client.AppsV1().Deployments(f.target.Namespace).Get(context.Background(), "hermes-runtime", meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pod := d.Spec.Template.Spec
	if *pod.SecurityContext.FSGroup != 65532 || *pod.SecurityContext.FSGroupChangePolicy != core.FSGroupChangeOnRootMismatch || *d.Spec.Replicas != 1 || pod.Containers[0].Image != f.plan.Images["hermes"] || pod.NodeSelector[core.LabelHostname] != "node1" ||
		pod.Volumes[0].PersistentVolumeClaim.ClaimName != "workspace" || pod.Containers[0].VolumeMounts[0].MountPath != "/workspaces" || *pod.AutomountServiceAccountToken {
		t.Fatal("wrong pod placement")
	}
	raw, _ := json.Marshal(d)
	if strings.Contains(string(raw), f.cfg.AgentControlToken) || strings.Contains(string(raw), f.cfg.AgentReportToken) {
		t.Fatal("plaintext credentials")
	}
	refs := 0
	uidRefs := 0
	for _, v := range pod.Containers[0].Env {
		if v.Name == "POD_UID" {
			uidRefs++
			if v.Value != "" || v.ValueFrom == nil || v.ValueFrom.FieldRef == nil || v.ValueFrom.FieldRef.FieldPath != "metadata.uid" {
				t.Fatal("Runtime must report the live Pod UID")
			}
		}
		if strings.HasSuffix(v.Name, "_TOKEN") {
			refs++
			if v.ValueFrom.SecretKeyRef.Name != "agent" || !slices.Contains([]string{"runtime-agent-control-token", "runtime-agent-report-token"}, v.ValueFrom.SecretKeyRef.Key) {
				t.Fatal("bad token reference")
			}
		}
		if v.Name == "CLAWMANAGER_BACKEND_URL" && v.Value != "http://cm-backend.cm-drill-restore.svc.cluster.local:9001" {
			t.Fatal("wrong callback")
		}
	}
	if refs != 4 || uidRefs != 1 {
		t.Fatal(refs, uidRefs)
	}
	writes := 0
	for _, a := range client.Actions() {
		if a.GetVerb() == "create" {
			writes++
		} else if a.GetVerb() != "list" && a.GetVerb() != "get" {
			t.Fatal(a.GetVerb())
		}
	}
	if writes != 1 {
		t.Fatalf("writes %d", writes)
	}
}

func TestRestoredPoolFences(t *testing.T) {
	for name, change := range map[string]func(*poolFixture){
		"recursive chown": func(f *poolFixture) { f.cm.Spec.Template.Spec.SecurityContext.FSGroupChangePolicy = nil },
		"disabled":        func(f *poolFixture) { f.target.RuntimeActivation.EnableRuntimePools = false },
		"wrong namespace": func(f *poolFixture) { f.cfg.Namespace = "main" },
		"slots":           func(f *poolFixture) { f.cfg.ContainerSlots = 4 },
		"mutable image":   func(f *poolFixture) { f.plan.Images["hermes"] = "repo:latest" },
		"missing secret":  func(f *poolFixture) { f.cfg.AgentControlToken = "" },
		"wrong secret":    func(f *poolFixture) { f.plan.Secret = "other" },
		"cm replaced":     func(f *poolFixture) { f.cm.UID = "other" },
		"new activation":  func(f *poolFixture) { f.hash = strings.Repeat("b", 64) },
		"unbound":         func(f *poolFixture) { f.claim.Status.Phase = core.ClaimPending },
		"recreated claim": func(f *poolFixture) { f.claim.UID = "other" },
		"rebound":         func(f *poolFixture) { f.claim.Spec.VolumeName = "other" },
		"subpath":         func(f *poolFixture) { f.cm.Spec.Template.Spec.Containers[0].VolumeMounts[0].SubPath = "other" },
		"unpinned RWO":    func(f *poolFixture) { f.cm.Spec.Template.Spec.NodeSelector = nil },
		"wrong service":   func(f *poolFixture) { f.svc.Spec.Selector["app"] = "elsewhere" },
		"wrong proxy":     func(f *poolFixture) { f.plan.ProxyCIDRs = "0.0.0.0/0" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newPoolFixture()
			change(f)
			client := fake.NewSimpleClientset(f.cm, f.claim, f.svc)
			if got := f.create(client, "hermes", nil); got == "created" {
				t.Fatal(got)
			}
			for _, a := range client.Actions() {
				if a.GetVerb() != "get" && a.GetVerb() != "list" {
					t.Fatal(a.GetVerb())
				}
			}
		})
	}
}

func TestRestoredPoolLegacyIdentity(t *testing.T) {
	f := newPoolFixture()
	ctx := context.Background()
	ns := f.target.Namespace
	initial := fake.NewSimpleClientset(f.cm, f.claim, f.svc)
	if got := f.create(initial, "hermes", nil); got != "created" {
		t.Fatal(got)
	}
	d, err := initial.AppsV1().Deployments(ns).Get(ctx, "hermes-runtime", meta.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	d.UID = "deployment"
	rs := &apps.ReplicaSet{ObjectMeta: meta.ObjectMeta{Name: "rs", Namespace: ns, UID: "rs", OwnerReferences: []meta.OwnerReference{*meta.NewControllerRef(d, apps.SchemeGroupVersion.WithKind("Deployment"))}}}
	pod := &core.Pod{ObjectMeta: meta.ObjectMeta{Name: "hermes-pod", Namespace: ns, UID: "pod", CreationTimestamp: meta.Now(), Labels: d.Spec.Template.Labels, OwnerReferences: []meta.OwnerReference{*meta.NewControllerRef(rs, apps.SchemeGroupVersion.WithKind("ReplicaSet"))}},
		Spec: d.Spec.Template.Spec, Status: core.PodStatus{Phase: core.PodRunning, PodIP: "10.42.0.4"}}
	pod.Spec.NodeName = "node1"
	endpoint := "http://10.42.0.4:19090"
	row := models.RuntimePod{Namespace: ns, PodName: pod.Name, DeploymentName: d.Name, RuntimeType: "hermes", ImageRef: f.plan.Images["hermes"], AgentEndpoint: &endpoint, PodIP: &pod.Status.PodIP, NodeName: &pod.Spec.NodeName, CreatedAt: pod.CreationTimestamp.Time}
	verify := func(live *core.Pod, claim *core.PersistentVolumeClaim, owner *apps.ReplicaSet) (string, error) {
		return f.plan.verifiedPodUID(ctx, fake.NewSimpleClientset(f.cm, claim, d, owner, live), f.target, f.cfg, f.hash, &row)
	}
	if uid, err := verify(pod, f.claim, rs); err != nil || uid != "pod" {
		t.Fatal(uid, err)
	}
	for name, change := range map[string]func(*core.Pod, *core.PersistentVolumeClaim, *apps.ReplicaSet){
		"recreated": func(p *core.Pod, _ *core.PersistentVolumeClaim, _ *apps.ReplicaSet) {
			p.CreationTimestamp = meta.NewTime(row.CreatedAt.Add(time.Second))
		},
		"network": func(p *core.Pod, _ *core.PersistentVolumeClaim, _ *apps.ReplicaSet) { p.Status.PodIP = "10.42.0.5" },
		"mount": func(p *core.Pod, _ *core.PersistentVolumeClaim, _ *apps.ReplicaSet) {
			p.Spec.Containers[0].VolumeMounts[0].SubPath = "other"
		},
		"PVC":        func(_ *core.Pod, c *core.PersistentVolumeClaim, _ *apps.ReplicaSet) { c.UID = "other" },
		"PV":         func(_ *core.Pod, c *core.PersistentVolumeClaim, _ *apps.ReplicaSet) { c.Spec.VolumeName = "other" },
		"controller": func(_ *core.Pod, _ *core.PersistentVolumeClaim, r *apps.ReplicaSet) { r.UID = "other" },
		"image": func(p *core.Pod, _ *core.PersistentVolumeClaim, _ *apps.ReplicaSet) {
			p.Spec.Containers[0].Image = "other"
		},
	} {
		t.Run(name, func(t *testing.T) {
			live, claim, owner := pod.DeepCopy(), f.claim.DeepCopy(), rs.DeepCopy()
			change(live, claim, owner)
			if uid, err := verify(live, claim, owner); err == nil || uid != "" {
				t.Fatal("accepted changed identity")
			}
		})
	}
}

func TestRestoredPoolRace(t *testing.T) {
	f := newPoolFixture()
	client := fake.NewSimpleClientset(f.cm, f.claim, f.svc)
	client.PrependReactor("create", "deployments", func(kt.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewAlreadyExists(schema.GroupResource{Group: "apps", Resource: "deployments"}, "hermes-runtime")
	})
	if got := f.create(client, "hermes", nil); got != "existing_pool_preserved" {
		t.Fatal(got)
	}
	for _, a := range client.Actions() {
		if a.GetVerb() == "patch" || a.GetVerb() == "update" || a.GetVerb() == "delete" {
			t.Fatal(a.GetVerb())
		}
	}
}
