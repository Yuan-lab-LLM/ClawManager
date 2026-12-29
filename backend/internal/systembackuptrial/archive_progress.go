package systembackuptrial

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	batch "k8s.io/api/batch/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
)

const resumeStageKey = "clawmanager.io/resume-stage"
const resumedJobEnv = "SYSTEM_BACKUP_TRIAL_RESUMED_JOB_UID"

// These are the last observed steps, not proof that a check succeeded.
// Never relay raw Kubernetes messages, connection strings or worker errors.
func observedStage(job *batch.Job) string {
	stage := job.Annotations[resumeStageKey]
	switch stage {
	case "binding", "volumes", "admission", "database", "empty_database", "empty_volumes", "skills", "package", "workspace", "teams", "simulation", "pause", "handoff", "startup":
		return stage
	}
	return ""
}

func (r rotation) stage(ctx context.Context, stage string) {
	if r.report != nil {
		r.report(ctx, stage)
	}
}

// Updating the worker's own Job cannot change the Deployment resource
// version used as the handoff guard. Telemetry failures never stop recovery.
func stageReporter(jobs environmentJobs, name, uid string) func(context.Context, string) {
	return func(ctx context.Context, stage string) {
		ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		defer cancel()
		data, _ := json.Marshal([]map[string]string{
			{"op": "test", "path": "/metadata/uid", "value": uid},
			{"op": "add", "path": "/metadata/annotations/clawmanager.io~1resume-stage", "value": stage},
		})
		_, _ = jobs.Patch(ctx, name, types.JSONPatchType, data, meta.PatchOptions{})
	}
}

func (s *Service) resumeReporter(namespace string) func(context.Context, string) {
	name, uid := s.env("JOB_NAME"), s.env("JOB_UID")
	if len(validation.IsDNS1123Label(name)) != 0 || !trialJobUID.MatchString(uid) {
		return nil
	}
	jobs, err := s.resumeJobs(namespace)
	if err != nil {
		return nil
	}
	return stageReporter(jobs, name, uid)
}

// Only registered by the admitted runtime. The old management token is no
// longer valid here. Confirm this exact handoff without disclosing site data.
func (s *Service) archiveReady(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	uid := s.env(resumedJobEnv)
	if !trialJobUID.MatchString(uid) || !ciphertextDigest.MatchString(s.runtimeResultID) ||
		subtle.ConstantTimeCompare([]byte(uid), []byte(c.GetHeader("X-Trial-Resume-Job"))) != 1 ||
		subtle.ConstantTimeCompare([]byte(s.runtimeResultID), []byte(c.GetHeader("X-Trial-Resume-Run"))) != 1 {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	c.Header("X-Trial-Resume-Job", uid)
	c.Status(http.StatusNoContent)
}
