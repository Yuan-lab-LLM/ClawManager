package systembackuptrial

import (
	"bytes"
	staging "clawreef/internal/systembackuptrial/envelope"
	"encoding/json"
	"io"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeferredRecoveryWithoutSource(t *testing.T) {
	s, p, path := trialEnvironmentFixture(t)
	p.Job = nil
	target := p.Target
	p.Side = "source"
	p.Target = trialPlacement{}
	p.DeferredTarget = true
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	keyFile := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyFile, []byte(strings.Repeat("cd", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	old := s.env
	s.env = func(k string) string {
		switch k {
		case "SYSTEM_BACKUP_TRIAL_READ_DIR":
			return root.Name()
		case "SYSTEM_BACKUP_TRIAL_KEY_FILE":
			return keyFile
		}
		return old(k)
	}
	write := func(v trialEnvironment, want bool) {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.environmentProfile(); (err == nil) != want {
			t.Fatalf("unexpected %s profile acceptance %v", v.Side, err)
		}
	}
	invalid := p
	invalid.DeferredTarget = false
	write(invalid, false)
	invalid = p
	invalid.Side = "target"
	write(invalid, false)
	invalid = p
	invalid.Target = target
	write(invalid, false)
	live := p
	live.Source.WorkspaceClaim = "manual"
	live.Source.LiteSiteSnapshotUID = "55555555-aaaa-4bbb-9999-222222222222"
	live.Source.ScheduleWorkspaceClaim = "live"
	live.Source.ScheduleWorkspaceUID = "65555555-aaaa-4bbb-9999-222222222222"
	live.Source.SkillHubBackup = true
	write(live, true)
	scheduler, _ := scheduleService(t)
	s.db = scheduler.db
	if _, _, ok := s.scheduleSource(); !ok {
		t.Fatal("missing schedule source")
	}
	p = live
	target.SkillHubClaim = "recovered-skills"
	target.WorkspaceStorageClass = target.InstanceStorageClass
	target.RuntimeSecret = "runtime"
	target.RuntimeActivation = &trialRuntimeDeployment{Deployment: "cm", Container: "api", UID: "77777777-aaaa-4bbb-9999-222222222222"}
	key, err := s.key()
	if err != nil {
		t.Fatal(err)
	}
	id := newID()
	receipt, err := staging.SealFile(t.Context(), root, binding(id).Path, taskKey(key, id), binding(id), func(w io.Writer) error { _, e := io.WriteString(w, "offline bytes"); return e })
	if err != nil {
		t.Fatal(err)
	}
	lb := liteBinding(id)
	part, err := staging.SealFile(t.Context(), root, lb.Path, taskKey(key, lb.EnvelopeID), lb, func(w io.Writer) error { _, err := io.WriteString(w, "latest workspace"); return err })
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(artifact{Receipt: receipt, Lite: &part})
	if err := root.WriteFile(id+".receipt", raw, 0600); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	offline := New(func(k string) string {
		if k == "SYSTEM_BACKUP_TRIAL_KEY_FILE" {
			return ""
		}
		return s.env(k)
	})
	if err := offline.ExportDeferred(t.Context(), id, &archive); err != nil {
		t.Fatal(err)
	}
	if err := offline.ExportDeferred(t.Context(), "../"+id, io.Discard); err == nil {
		t.Fatal("invalid ID")
	}
	if err := root.Remove(part.Name); err != nil {
		t.Fatal(err)
	}
	if err := offline.ExportDeferred(t.Context(), id, io.Discard); err == nil {
		t.Fatal("missing Lite files accepted")
	}
	p.Side = "target"
	p.Target = target
	write(p, true)
	dest, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()
	send := func(env trialEnvironment) int {
		req := httptest.NewRequest(http.MethodPost, "/delivery", bytes.NewReader(archive.Bytes()))
		req.Header.Set("Content-Type", transferMediaType)
		rec := httptest.NewRecorder()
		artifactImporter(dest, env).ServeHTTP(rec, req)
		return rec.Code
	}
	wrong := p
	wrong.Source.Namespace = "other"
	if send(wrong) == 200 {
		t.Fatal("wrong source accepted")
	}
	bound := p
	bound.DeferredTarget = false
	if send(bound) == 200 || newDeliveryHandoff(bound, id, receipt.SHA256).valid(p) {
		t.Fatal("mixed formats")
	}
	if send(p) != 200 {
		t.Fatal("failed deferred import")
	}
	var got bytes.Buffer
	read := func() error {
		k, err := s.key()
		if err != nil {
			return err
		}
		got.Reset()
		return (storage{reader: dest}).open(t.Context(), receipt, taskKey(k, id), binding(id), &got, 1024)
	}
	if err := read(); err != nil || got.String() != "offline bytes" {
		t.Fatal("failed decrypt", err)
	}
	got.Reset()
	recovered, err := s.key()
	if err != nil {
		t.Fatal(err)
	}
	if err := (storage{reader: dest}).open(t.Context(), part, taskKey(recovered, lb.EnvelopeID), lb, &got, 1024); err != nil || got.String() != "latest workspace" {
		t.Fatal("lost Lite data", err)
	}
	for _, v := range []trialEnvironment{wrong, bound} {
		write(v, true)
		if read() == nil {
			t.Fatal("cross-source or cross-mode decryption")
		}
	}
	bad := p
	bad.Target.Namespace = p.Source.Namespace
	write(bad, false)
	bad = p
	bad.Target.RestoreWriteSecret = p.Target.RestoreReadSecret
	write(bad, false)
}

func TestDeferredTargetRequiresEscrowedKeyEvenOnSameCluster(t *testing.T) {
	_, p, _ := trialEnvironmentFixture(t)
	p.DeferredTarget = true
	secret := &core.Secret{ObjectMeta: meta.ObjectMeta{Name: p.Target.KeySecret, Namespace: p.Target.Namespace, UID: "fixture", Annotations: map[string]string{trialMaterialOwner: p.Target.Namespace}}, Type: core.SecretTypeOpaque}
	for _, present := range []bool{false, true} {
		if present {
			secret.Data = map[string][]byte{"key": []byte(strings.Repeat("cd", 32))}
		}
		fakeClient := fake.NewSimpleClientset(secret)
		_, err := ensureTrialKey(t.Context(), p, fakeClient.CoreV1())
		if (err == nil) != present {
			t.Fatal("escrow check", err)
		}
		for _, a := range fakeClient.Actions() {
			if a.GetNamespace() != p.Target.Namespace {
				t.Fatal("access to lost source")
			}
		}
	}
}
