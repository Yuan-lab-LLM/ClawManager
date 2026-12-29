package systembackuptrial

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	domain "clawreef/internal/systembackuptrial/records"

	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestResetTrialDeploymentRequiresInactiveRegisteredWorkspace(t *testing.T) {
	target := trialPlacement{
		Namespace: "cm-drill-target", Image: "manager", ServiceAccount: "manager", WorkspaceClaim: "workspace",
		RuntimeActivation: &trialRuntimeDeployment{Deployment: "manager", UID: "registered", Container: "manager"},
	}
	const database = "cm_drill_trial_target"
	replicas := int32(1)
	deployment := &apps.Deployment{
		ObjectMeta: meta.ObjectMeta{Name: "manager", Namespace: target.Namespace, UID: "registered", Generation: 1},
		Spec: apps.DeploymentSpec{Replicas: &replicas, Template: core.PodTemplateSpec{Spec: core.PodSpec{
			ServiceAccountName: target.ServiceAccount,
			Volumes: []core.Volume{{Name: "workspace", VolumeSource: core.VolumeSource{
				PersistentVolumeClaim: &core.PersistentVolumeClaimVolumeSource{ClaimName: target.WorkspaceClaim},
			}}},
			Containers: []core.Container{{Name: "manager", Image: target.Image,
				VolumeMounts: []core.VolumeMount{{Name: "workspace", MountPath: "/workspace"}}}},
		}}},
		Status: apps.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, ObservedGeneration: 1},
	}
	if err := checkTrialResetDeployment(target, deployment, "/workspace", database); err != nil {
		t.Fatalf("prepared deployment: %v", err)
	}
	if err := checkTrialResetDeployment(target, deployment, "/import", database); !errors.Is(err, domain.ErrIsolation) {
		t.Fatalf("unregistered mount: %v", err)
	}
	activating := deployment.DeepCopy()
	activating.Spec.Template.Spec.Containers[0].Env = []core.EnvVar{{Name: runtimeActivationHash, Value: "queued"}}
	if err := checkTrialResetDeployment(target, activating, "/workspace", database); !errors.Is(err, domain.ErrTrialResetActive) {
		t.Fatalf("activating deployment: %v", err)
	}
	rolling := deployment.DeepCopy()
	rolling.Status.Replicas = 2
	if err := checkTrialResetDeployment(target, rolling, "/workspace", database); !errors.Is(err, domain.ErrIsolation) {
		t.Fatalf("multiple pods: %v", err)
	}
}

func TestRemoveTrialWorkspaceLeavesSiblingDataAndAllowsRetry(t *testing.T) {
	dir := t.TempDir()
	const selected = "hermes/user-3/instance-4"
	const sibling = "hermes/user-3/instance-5"
	for _, workspace := range []string{selected, sibling} {
		if err := os.MkdirAll(filepath.Join(dir, workspace, "home"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for attempt := 0; attempt < 2; attempt++ {
		if err := removeTrialWorkspace(root, selected); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := root.Stat(selected); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("selected workspace remains: %v", err)
	}
	if _, err := root.Stat(sibling); err != nil {
		t.Fatalf("unselected workspace was affected: %v", err)
	}
}

func TestTrialResetPendingSurvivesAnInterruptedCleanup(t *testing.T) {
	dir := t.TempDir()
	const first = "hermes/user-3/instance-4"
	const second = "hermes/user-3/instance-5"
	for _, workspace := range []string{first, second} {
		if err := os.MkdirAll(filepath.Join(dir, workspace), 0700); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkTrialResetComplete(root); err != nil {
		t.Fatal(err)
	}
	if err := markTrialResetPending(root); err != nil {
		t.Fatal(err)
	}
	if err := removeTrialWorkspace(root, first); err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}

	root, err = os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := checkTrialResetComplete(root); !errors.Is(err, errTrialResetPending) {
		t.Fatalf("partially cleared workspace was accepted: %v", err)
	}
	if err := markTrialResetPending(root); err != nil {
		t.Fatal(err)
	}
	for _, workspace := range []string{first, second} {
		if err := removeTrialWorkspace(root, workspace); err != nil {
			t.Fatal(err)
		}
		if _, err := root.Lstat(workspace); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("workspace %s remains: %v", workspace, err)
		}
	}
	if err := root.Remove(trialResetMarker); err != nil {
		t.Fatal(err)
	}
	if err := checkTrialResetComplete(root); err != nil {
		t.Fatal(err)
	}
}
