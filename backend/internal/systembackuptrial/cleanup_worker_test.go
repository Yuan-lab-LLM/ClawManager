package systembackuptrial

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"

	"encoding/json"
	"errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	"slices"
	"strings"
	"testing"

	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

type cleanupFake struct {
	stage, fail string
	log         []string
	removed     map[string]bool
	dropped     bool
}

func (f *cleanupFake) advance(_ context.Context, _ cleanupScope, from, to string) error {
	if f.stage != from || f.fail == to {
		return errConfig
	}
	f.log = append(f.log, to)
	f.stage = to
	return nil
}
func (f *cleanupFake) volume(_ context.Context, c *retiredClaim) (*core.PersistentVolumeClaim, error) {
	if f.fail == "busy-"+c.name || f.removed[c.name] {
		return nil, errConfig
	}
	return &core.PersistentVolumeClaim{}, nil
}
func (f *cleanupFake) gone(_ context.Context, c retiredClaim) (bool, error) {
	return f.removed[c.name] && f.fail != "remains-"+c.name, nil
}
func (f *cleanupFake) remove(_ context.Context, c retiredClaim) error {
	f.log = append(f.log, c.name)
	f.removed[c.name] = true
	if f.fail == "lost-"+c.name {
		return errors.New("lost response")
	}
	return nil
}
func (f *cleanupFake) verify(_ context.Context, _ cleanupScope) error {
	if f.fail == "proof" || f.fail == "restarted" && len(f.removed) > 0 || f.fail == "final" && f.stage == "dropping-database" {
		return errConfig
	}
	return nil
}
func (f *cleanupFake) drop(_ context.Context, _ cleanupScope) error {
	f.log = append(f.log, "database")
	f.dropped = true
	if f.fail == "lost-drop" {
		return errors.New("timeout")
	}
	return nil
}

func TestCleanupListed(t *testing.T) {
	_, p, _ := trialEnvironmentFixture(t)
	const uid = "12345678-2222-3333-4444-111111111111"
	p.Target.RuntimeActivation = &trialRuntimeDeployment{UID: uid}
	target := archiveSnapshot{Revision: "old", Run: strings.Repeat("a", 64), Backup: strings.Repeat("b", 32), Digest: strings.Repeat("c", 64), Archived: 10}
	newer := target
	newer.Revision, newer.Run, newer.Archived = "newer", strings.Repeat("d", 64), 20
	reg := cleanupRegistration{Backup: target.Backup, Run: target.Run, Digest: target.Digest, Archived: target.Archived}
	inventory := func(items ...archiveSnapshot) string {
		raw, _ := json.Marshal(archiveInventory{p.Target.Namespace, uid, p.Target.ArtifactClaim, 50, items})
		return string(raw)
	}
	listed := func(index, extra string) bool { return cleanupListed(p, reg, "old", newer.Run, index, extra) }
	if !listed(inventory(target, newer), "") || listed(inventory(target), "") || listed(inventory(newer), "") {
		t.Fatal("wrong coverage")
	}
	stale := target
	stale.Archived, stale.Pending = 25, true
	if listed(inventory(target, newer), inventory(stale)) {
		t.Fatal("superseded archive authorized")
	}
	stale = target
	stale.Digest = strings.Repeat("e", 64)
	if listed(inventory(stale, newer), "") {
		t.Fatal("changed package authorized")
	}
}

func TestSingleUseCleanup(t *testing.T) {
	target := cleanupScope{claims: [2]retiredClaim{{"work", "one", "pv1", "pvid1"}, {"skills", "two", "pv2", "pvid2"}}}
	for _, tc := range []struct {
		name    string
		removed int
		db      bool
	}{
		{"proof", 0, false}, {"busy-skills", 0, false}, {"removing-workspace", 0, false},
		{"lost-work", 1, false}, {"remains-work", 1, false}, {"restarted", 1, false}, {"removing-skills", 1, false},
		{"lost-skills", 2, false}, {"remains-skills", 2, false}, {"dropping-database", 2, false},
		{"final", 2, false}, {"lost-drop", 2, true}, {"complete", 2, true}, {"success", 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &cleanupFake{stage: "waiting", fail: tc.name, removed: map[string]bool{}}
			err := executeCleanup(t.Context(), f, target, f)
			if (err == nil) != (tc.name == "success") || len(f.removed) != tc.removed || f.dropped != tc.db {
				t.Fatalf("err=%v, events=%v", err, f.log)
			}
			if err == nil && !slices.Equal(f.log, []string{"removing-workspace", "work", "removing-skills", "skills", "dropping-database", "database", "complete"}) {
				t.Fatal(f.log)
			}
			if f.stage != "waiting" {
				// Even if same-named volumes have appeared, a restarted pod cannot
				// turn a prior intent into a second deletion.
				f.fail = ""
				f.removed = map[string]bool{}
				before := len(f.log)
				if executeCleanup(t.Context(), f, target, f) == nil || len(f.log) != before {
					t.Fatal("replayed cleanup", f.log)
				}
			}
		})
	}
}

func TestCleanupRequiresDisposableLonghornPV(t *testing.T) {
	claim := &core.PersistentVolumeClaim{ObjectMeta: meta.ObjectMeta{Namespace: "dst", Name: "work", UID: "claim-uid"}}
	pv := &core.PersistentVolume{ObjectMeta: meta.ObjectMeta{Name: "pv1", UID: types.UID("pv-uid")}}
	pv.Status.Phase = core.VolumeBound
	pv.Spec.ClaimRef = &core.ObjectReference{Namespace: "dst", Name: "work", UID: claim.UID}
	pv.Spec.CSI = &core.CSIPersistentVolumeSource{Driver: "driver.longhorn.io", VolumeHandle: "pv1"}
	pv.Spec.PersistentVolumeReclaimPolicy = core.PersistentVolumeReclaimDelete
	if !disposablePV(pv, claim) {
		t.Fatal("valid PV refused")
	}
	for _, change := range []func(*core.PersistentVolume){
		func(x *core.PersistentVolume) {
			x.Spec.PersistentVolumeReclaimPolicy = core.PersistentVolumeReclaimRetain
		},
		func(x *core.PersistentVolume) { x.Spec.ClaimRef.UID = "replacement" },
		func(x *core.PersistentVolume) { x.Spec.ClaimRef.Namespace = "other" },
		func(x *core.PersistentVolume) { x.Spec.CSI.VolumeHandle = "another" },
		func(x *core.PersistentVolume) { x.Spec.CSI.Driver = "other" },
		func(x *core.PersistentVolume) { x.Spec.CSI = nil },
		func(x *core.PersistentVolume) { x.Status.Phase = core.VolumeReleased },
	} {
		clone := pv.DeepCopy()
		change(clone)
		if disposablePV(clone, claim) {
			t.Fatalf("unsafe PV passed: %+v", clone.Spec)
		}
	}
}

// Exercise the actual typed PVC delete and all three NotFound checks. The
// server is local and will reject any request for a non-fixture resource.
func TestCleanupVolumeAPI(t *testing.T) {
	for _, scenario := range []string{"ok", "retain", "replacement", "mounted", "attached", "forbidden", "lost"} {
		t.Run(scenario, func(t *testing.T) {
			ref := retiredClaim{"work", "one", "pv-one", "uid-one"}
			var deletes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				reply := func(code int, v any) { w.WriteHeader(code); _ = json.NewEncoder(w).Encode(v) }
				const claimPath = "/api/v1/namespaces/dst/persistentvolumeclaims/work"
				if r.Method == "DELETE" {
					var opts meta.DeleteOptions
					if r.URL.Path != claimPath || json.NewDecoder(r.Body).Decode(&opts) != nil || opts.Preconditions == nil || opts.Preconditions.UID == nil ||
						*opts.Preconditions.UID != "one" || opts.Preconditions.ResourceVersion == nil || *opts.Preconditions.ResourceVersion != "42" {
						t.Error("unsafe delete")
						w.WriteHeader(400)
						return
					}
					deletes.Add(1)
					if scenario == "lost" {
						w.WriteHeader(504)
						return
					}
					reply(200, meta.Status{Status: "Success"})
					return
				}
				if r.Method != "GET" {
					t.Errorf("unexpected %s", r.Method)
					w.WriteHeader(400)
					return
				}
				if deletes.Load() != 0 {
					if scenario == "forbidden" && r.URL.Path == "/api/v1/persistentvolumes/pv-one" {
						w.WriteHeader(403)
						return
					}
					reply(404, meta.Status{Status: "Failure", Reason: meta.StatusReasonNotFound, Code: 404})
					return
				}
				switch r.URL.Path {
				case claimPath:
					c := core.PersistentVolumeClaim{ObjectMeta: meta.ObjectMeta{Name: "work", Namespace: "dst", UID: "one", ResourceVersion: "42"}}
					c.Status.Phase = core.ClaimBound
					c.Spec.VolumeName = "pv-one"
					if scenario == "replacement" {
						c.UID = "other"
					}
					reply(200, c)
				case "/api/v1/persistentvolumes/pv-one":
					v := core.PersistentVolume{ObjectMeta: meta.ObjectMeta{Name: "pv-one", UID: "uid-one"}}
					v.Spec.ClaimRef = &core.ObjectReference{Name: "work", UID: "one", Namespace: "dst"}
					v.Spec.PersistentVolumeReclaimPolicy = core.PersistentVolumeReclaimDelete
					if scenario == "retain" {
						v.Spec.PersistentVolumeReclaimPolicy = core.PersistentVolumeReclaimRetain
					}
					v.Spec.CSI = &core.CSIPersistentVolumeSource{Driver: "driver.longhorn.io", VolumeHandle: "pv-one"}
					v.Status.Phase = core.VolumeBound
					reply(200, v)
				case "/apis/longhorn.io/v1beta2/namespaces/longhorn-system/volumes/pv-one":
					state := "detached"
					if scenario == "attached" {
						state = "attached"
					}
					reply(200, map[string]any{"apiVersion": "longhorn.io/v1beta2", "kind": "Volume", "status": map[string]string{"state": state}})
				case "/api/v1/namespaces/dst/pods":
					var pods core.PodList
					if scenario == "mounted" {
						var pod core.Pod
						pod.Spec.Volumes = []core.Volume{{VolumeSource: core.VolumeSource{PersistentVolumeClaim: &core.PersistentVolumeClaimVolumeSource{ClaimName: "work"}}}}
						pods.Items = []core.Pod{pod}
					}
					reply(200, pods)
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					w.WriteHeader(400)
				}
			}))
			defer server.Close()
			cfg := &rest.Config{Host: server.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
			w := cleanupWorker{namespace: "dst", core: coreclient.NewForConfigOrDie(cfg), volumes: dynamic.NewForConfigOrDie(cfg).Resource(schema.GroupVersionResource{Group: "longhorn.io", Version: "v1beta2", Resource: "volumes"}).Namespace("longhorn-system")}
			err := w.remove(t.Context(), ref)
			var want int32
			if scenario == "ok" || scenario == "lost" || scenario == "forbidden" {
				want = 1
			}
			if (err == nil) != (scenario == "ok") || deletes.Load() != want {
				t.Fatalf("result %v, deletes %d", err, deletes.Load())
			}
		})
	}
}
