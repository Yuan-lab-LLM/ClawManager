package systembackuptrial

import (
	"strings"
	"testing"

	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestRestorePreflightDoesNotTreatProImageNameAsCompatibilityProof(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	lite := "registry.example/agentsruntime/hermes-lite@" + digest
	for _, tc := range []struct{ image, code, state string }{
		{lite, "pro_lite_image", "attention"},
		{"mirror.example/hermes@" + digest, "pro_lite_image", "attention"},
		{"registry.example/hermes:" + strings.Repeat("x", 5), "pro_image_unverified", "verify"},
		{"", "pro_image_unverified", "verify"},
	} {
		if got := checkRestoreProImage(tc.image, lite); got != (restoreStartCheck{tc.code, tc.state}) {
			t.Errorf("image %q: got %+v", tc.image, got)
		}
	}
}

func TestRestorePreflightDistinguishesPausedPoolFromAvailablePool(t *testing.T) {
	replicas := int32(0)
	d := &apps.Deployment{
		ObjectMeta: meta.ObjectMeta{Generation: 2},
		Spec: apps.DeploymentSpec{Replicas: &replicas, Template: core.PodTemplateSpec{
			Spec: core.PodSpec{Containers: []core.Container{{Name: "runtime", Image: "registry.example/hermes-lite"}}},
		}},
	}
	if got := restorePoolState(d).check; got.Code != "pool_stopped" {
		t.Fatalf("paused pool: %+v", got)
	}
	replicas = 1
	d.Status.AvailableReplicas = 1
	d.Status.ObservedGeneration = 1
	if got := restorePoolState(d).check; got.Code != "pool_not_ready" {
		t.Fatalf("old status: %+v", got)
	}
	d.Status.ObservedGeneration = 2
	if got := restorePoolState(d).check; got.Code != "pool_available" {
		t.Fatalf("available pool: %+v", got)
	}
}
