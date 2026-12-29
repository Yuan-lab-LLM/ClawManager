package systembackuptrial

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"clawreef/internal/utils"
	"github.com/gin-gonic/gin"
	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

type resumeTestJobs map[string]*archiveJobs

func (j resumeTestJobs) Get(ctx context.Context, name string, o meta.GetOptions) (*batch.Job, error) {
	return j[name].Get(ctx, name, o)
}
func (j resumeTestJobs) Patch(ctx context.Context, name string, typ types.PatchType, body []byte, o meta.PatchOptions, parts ...string) (*batch.Job, error) {
	return j[name].Patch(ctx, name, typ, body, o, parts...)
}

func exerciseResume(t *testing.T, s *Service, router *gin.Engine, p trialEnvironment, a archiveSnapshot, secret string) {
	before := s.env
	old := s.instanceProfile
	defer func() { s.env = before; s.instanceProfile = old; s.environmentJobs = nil }()
	p.Source.LiteSiteSnapshotUID = "11111111-2222-4333-8444-555555555555"
	s.instanceProfile = &p
	reg := resumeRegistration{Revision: p.Revision, Run: a.Run, Backup: a.Backup, Digest: a.Digest, Check: trialJob{"check", "11111111-2222-4333-8444-111111111111"}, Apply: trialJob{"apply", "11111111-2222-4333-8444-222222222222"}}
	raw, _ := json.Marshal(reg)
	s.env = func(k string) string {
		switch k {
		case "SYSTEM_BACKUP_TRIAL_ARCHIVE_RESUME":
			return string(raw)
		case "SYSTEM_BACKUP_TRIAL_RESTORE_ISOLATED":
			return "true"
		}
		return before(k)
	}
	jobs := resumeTestJobs{}
	for _, j := range []trialJob{reg.Check, reg.Apply} {
		op := "resume-" + j.Name
		suspended, limit := true, int32(0)
		job := &batch.Job{ObjectMeta: meta.ObjectMeta{Name: j.Name, UID: j.UID, Namespace: p.Target.Namespace, ResourceVersion: "99"}}
		job.Spec.Suspend = &suspended
		job.Spec.BackoffLimit = &limit
		job.Spec.Template.Annotations = map[string]string{trialEnvironmentRevision: p.Revision, "clawmanager.io/trial-operation": op, "clawmanager.io/trial-backup": a.Backup, "clawmanager.io/trial-restore-run": a.Run, "clawmanager.io/trial-digest": a.Digest, "clawmanager.io/trial-deployment-uid": string(p.Target.RuntimeActivation.UID)}
		job.Spec.Template.Spec = core.PodSpec{RestartPolicy: core.RestartPolicyNever, Containers: []core.Container{{Env: []core.EnvVar{{Name: "ROTATION_MODE", Value: op}, {Name: "SYSTEM_BACKUP_TRIAL_ARCHIVE_RUN", Value: a.Run}, {Name: "SYSTEM_BACKUP_TRIAL_CONFIRM_ARCHIVE_RUN", Value: a.Run}}}}}
		jobs[j.Name] = &archiveJobs{t: t, job: job}
	}
	s.environmentJobs = func(string) (environmentJobs, error) { return jobs, nil }
	input := resumeConfirmation{Check: string(reg.Check.UID), Apply: string(reg.Apply.UID)}
	call := func(user int, action string, want int, state string) {
		t.Helper()
		token, _ := utils.GenerateToken(utils.TokenClaims{UserID: user, TokenType: "access"}, secret, time.Minute)
		data, _ := json.Marshal(input)
		path := "/api/v1/admin/system-backup/trial/"
		method := "POST"
		if action == "status" {
			method = "GET"
			action = "resume"
		}
		if action != "artifacts/import" {
			path += "archives/" + a.Run + "/"
		}
		req := httptest.NewRequest(method, path+action, strings.NewReader(string(data)))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want || state != "" && !strings.Contains(rec.Body.String(), `"state":"`+state+`"`) {
			t.Fatalf("%s %d %s", action, rec.Code, rec.Body.String())
		}
	}
	call(2, "check", 403, "")
	call(1, "status", 200, "pending")
	call(1, "resume", 400, "")
	input.Confirm = true
	call(1, "resume", 409, "")
	input.Confirm = false
	jobs["apply"].job.UID = "wrong"
	call(1, "check", 503, "")
	jobs["apply"].job.UID = reg.Apply.UID
	s.checking = true
	call(1, "check", 409, "")
	s.checking = false
	call(1, "check", 202, "checking")
	call(1, "artifacts/import", 409, "")
	call(1, "check", 409, "")
	check := jobs["check"].job
	check.Status.Conditions = []batch.JobCondition{{Type: batch.JobFailed, Status: core.ConditionTrue}}
	call(1, "status", 200, "check_failed")
	input.Confirm = true
	call(1, "resume", 409, "")
	check.Status.Conditions[0].Type = batch.JobComplete
	call(1, "status", 200, "ready")
	input.Apply = "stale"
	call(1, "resume", 400, "")
	input.Apply = string(reg.Apply.UID)
	call(1, "resume", 202, "switching")
	call(1, "resume", 409, "")
	call(1, "artifacts/import", 409, "")
	if jobs["apply"].patches != 1 || jobs["check"].patches != 1 {
		t.Fatal("duplicate submission")
	}
}
