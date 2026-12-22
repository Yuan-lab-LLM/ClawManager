package systembackuptrial

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestRuntimeActivationPatchesOnlyRegisteredApplication(t *testing.T) {
	registration := &trialRuntimeDeployment{Deployment: "manager", UID: "11111111-2222-3333-4444-555555555555", Container: "app"}
	target := trialPlacement{
		Image:     "registry.example.test/cm@sha256:" + strings.Repeat("1", 64),
		Namespace: "cm-drill-test", ServiceAccount: "manager", RuntimeSecret: "runtime",
		WorkspaceClaim: "workspace", ArtifactClaim: "archive", InstanceStorageClass: "longhorn", RuntimeActivation: registration,
	}
	profile := trialEnvironment{Side: "target", Target: target}
	deployment := &apps.Deployment{
		ObjectMeta: meta.ObjectMeta{Name: registration.Deployment, Namespace: target.Namespace, UID: registration.UID, ResourceVersion: "17"},
		Spec: apps.DeploymentSpec{Template: core.PodTemplateSpec{Spec: core.PodSpec{
			ServiceAccountName: target.ServiceAccount,
			Volumes: []core.Volume{{Name: "workspace", VolumeSource: core.VolumeSource{
				PersistentVolumeClaim: &core.PersistentVolumeClaimVolumeSource{ClaimName: target.WorkspaceClaim},
			}}},
			Containers: []core.Container{
				{Name: "worker"},
				{Name: "app", Image: target.Image,
					Env:          []core.EnvVar{{Name: "DB_NAME", Value: "admin"}, {Name: "EXISTING", Value: "preserved"}},
					VolumeMounts: []core.VolumeMount{{Name: "workspace", MountPath: "/workspaces"}}},
			},
		}}},
	}
	proof, digest, backup := strings.Repeat("1", 64), strings.Repeat("2", 64), strings.Repeat("3", 32)
	request := runtimeActivationRequest{Proof: proof, CiphertextSHA256: digest}
	raw, err := runtimeDeploymentPatch(profile, deployment, "cm_drill_trial_fixture", backup, request)
	if err != nil {
		t.Fatal(err)
	}
	var patches []struct {
		Op, Path string
		Value    json.RawMessage
	}
	if err := json.Unmarshal(raw, &patches); err != nil {
		t.Fatal(err)
	}
	if len(patches) != 5 || patches[0].Op != "test" || patches[0].Path != "/metadata/uid" ||
		patches[1].Op != "test" || patches[1].Path != "/metadata/resourceVersion" ||
		patches[3].Path != "/spec/template/spec/containers/1/volumeMounts/-" || patches[4].Path != "/spec/template/spec/containers/1/env" {
		t.Fatalf("unexpected patch: %s", raw)
	}
	var env []core.EnvVar
	if err := json.Unmarshal(patches[4].Value, &env); err != nil {
		t.Fatal(err)
	}
	vars := make(map[string]string, len(env))
	for _, entry := range env {
		vars[entry.Name] = entry.Value
	}
	if vars["DB_NAME"] != "cm_drill_trial_fixture" || vars["EXISTING"] != "preserved" ||
		vars["RUNTIME_ENABLED"] != "false" || vars["RUNTIME_SCHEDULER_ENABLED"] != "false" ||
		vars[runtimeActivationHash] != activationHash(proof) || vars["RUNTIME_WORKSPACE_ROOT"] != "/workspaces" ||
		vars["SYSTEM_BACKUP_TRIAL_RUNTIME_BACKUP_ID"] != backup || vars["SYSTEM_BACKUP_TRIAL_"+runtimeActivationDigest] != digest {
		t.Fatal("isolated startup variables did not match the admitted request")
	}
	registration.EnableRuntimePools = true
	raw, err = runtimeDeploymentPatch(profile, deployment, "cm_drill_trial_fixture", backup, request)
	if err != nil || !strings.Contains(string(raw), `"name":"RUNTIME_ENABLED","value":"true"`) ||
		!strings.Contains(string(raw), `"name":"RUNTIME_SCHEDULER_ENABLED","value":"true"`) {
		t.Fatalf("registered isolated pools were not enabled: %s, %v", raw, err)
	}
	t.Run("reuse the registered DSN mount", func(t *testing.T) {
		existing := deployment.DeepCopy()
		pod := &existing.Spec.Template.Spec
		mode := int32(0o440)
		pod.Volumes = append(pod.Volumes, core.Volume{Name: "trial-runtime-dsn", VolumeSource: core.VolumeSource{
			Secret: &core.SecretVolumeSource{SecretName: target.RuntimeSecret, DefaultMode: &mode, Items: []core.KeyToPath{{Key: "dsn", Path: "dsn"}}},
		}})
		mounts := &pod.Containers[1].VolumeMounts
		*mounts = append(*mounts, core.VolumeMount{Name: "trial-runtime-dsn", MountPath: runtimeDSNMount, ReadOnly: true})
		raw, err := runtimeDeploymentPatch(profile, existing, "cm_drill_trial_fixture", backup, request)
		if err != nil {
			t.Fatal(err)
		}
		var changes []struct{ Path string }
		if err := json.Unmarshal(raw, &changes); err != nil || len(changes) != 3 ||
			changes[2].Path != "/spec/template/spec/containers/1/env" {
			t.Fatalf("DSN volume or mount was unnecessarily added: %s, %v", raw, err)
		}
		(*mounts)[1].ReadOnly = false
		if _, err := runtimeDeploymentPatch(profile, existing, "cm_drill_trial_fixture", backup, request); err == nil {
			t.Fatal("accepted a writable DSN mount")
		}
		(*mounts)[1].ReadOnly = true
		pod.Volumes[1].Secret.SecretName = "unregistered"
		if _, err := runtimeDeploymentPatch(profile, existing, "cm_drill_trial_fixture", backup, request); err == nil {
			t.Fatal("accepted an unregistered Secret")
		}
	})
	deployment.UID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	if _, err := runtimeDeploymentPatch(profile, deployment, "cm_drill_trial_fixture", backup, request); err == nil {
		t.Fatal("a replacement Deployment was accepted")
	}
}

func TestRuntimeActivationProofIsBoundToTheBrowserChallenge(t *testing.T) {
	proof := strings.Repeat("1", 64)
	backup, namespace := strings.Repeat("2", 32), "cm-drill-test"
	router := gin.New()
	RegisterRuntimeActivationProof(router.Group("/api/v1"), backup, namespace, activationHash(proof))
	for _, test := range []struct {
		token  string
		status int
	}{{"", http.StatusNotFound}, {strings.Repeat("3", 64), http.StatusNotFound}, {proof, http.StatusOK}} {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/trial-runtime/activation", nil)
		request.Header.Set("X-Trial-Activation-Proof", test.token)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != test.status || (test.status == http.StatusOK &&
			(!strings.Contains(response.Body.String(), backup) || !strings.Contains(response.Body.String(), namespace))) {
			t.Fatalf("unexpected response: %d %s", response.Code, response.Body.String())
		}
	}
}
