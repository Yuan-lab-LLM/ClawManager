package systembackuptrial

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	domain "clawreef/internal/systembackuptrial/records"
	"clawreef/internal/utils"
	"github.com/gin-gonic/gin"
	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

type archiveJobs struct {
	t       *testing.T
	job     *batch.Job
	patches int
}

func (j *archiveJobs) Get(_ context.Context, name string, _ meta.GetOptions) (*batch.Job, error) {
	if name != j.job.Name {
		j.t.Fatal("wrong Job")
	}
	return j.job.DeepCopy(), nil
}
func (j *archiveJobs) Patch(_ context.Context, name string, typ types.PatchType, body []byte, _ meta.PatchOptions, _ ...string) (*batch.Job, error) {
	j.patches++
	want := fmt.Sprintf(`[{"op":"test","path":"/metadata/uid","value":"%s"},{"op":"test","path":"/metadata/resourceVersion","value":"99"},{"op":"test","path":"/spec/suspend","value":true},{"op":"replace","path":"/spec/suspend","value":false}]`, j.job.UID)
	if name != j.job.Name || typ != types.JSONPatchType || string(body) != want {
		j.t.Fatalf("unexpected patch %s", body)
	}
	*j.job.Spec.Suspend = false
	return nil, errors.New("response lost")
}

func TestReprepareAdmittedLite(t *testing.T) {
	const secret = "trial-reprepare-test-only"
	t.Setenv("JWT_SECRET", secret)
	s, p, _ := trialEnvironmentFixture(t)
	run, backup := strings.Repeat("a", 64), strings.Repeat("b", 32)
	const uid = "44444444-2222-4333-8444-555555555555"
	p.Target.RuntimeActivation = &trialRuntimeDeployment{Deployment: "manager", UID: "55555555-2222-4333-8444-555555555555", Container: "cm"}
	p.Source.LiteSiteSnapshotUID = "33333333-2222-4333-8444-555555555555"
	s.instanceProfile = &p
	s.runtimeResultID = run
	s.runtimeCounts = map[string]int{"users": 5, "instances": 4, "other_table": 8}
	if result := s.reprepare(context.Background(), backup, nil, nil); len(result.Counts) != 2 || result.Counts["users"] != 5 || result.Counts["instances"] != 4 {
		t.Fatal("unexpected admitted snapshot counts", result.Counts)
	}
	env := map[string]string{"RESTORE_ISOLATED": "true", "RUNTIME_BACKUP_ID": backup}
	s.env = func(name string) string { return env[strings.TrimPrefix(name, "SYSTEM_BACKUP_TRIAL_")] }
	suspended, limit := true, int32(0)
	job := &batch.Job{ObjectMeta: meta.ObjectMeta{Name: "rotate-once", UID: uid, Namespace: p.Target.Namespace, ResourceVersion: "99"},
		Spec: batch.JobSpec{Suspend: &suspended, BackoffLimit: &limit, Template: core.PodTemplateSpec{
			ObjectMeta: meta.ObjectMeta{Annotations: map[string]string{
				trialEnvironmentRevision: p.Revision, "clawmanager.io/trial-operation": "archive-and-reprepare",
				"clawmanager.io/trial-restore-run": run, "clawmanager.io/trial-backup": backup,
				"clawmanager.io/trial-deployment-uid": string(p.Target.RuntimeActivation.UID),
			}},
			Spec: core.PodSpec{RestartPolicy: core.RestartPolicyNever},
		}}}
	jobs := &archiveJobs{t: t, job: job}
	s.environmentJobs = func(ns string) (environmentJobs, error) {
		if ns != p.Target.Namespace {
			t.Fatal(ns)
		}
		return jobs, nil
	}
	var idleErr error
	idle := func(context.Context) error { return idleErr }
	router := gin.New()
	s.registerReprepare(trialAdminGroup(router.Group("/api/v1"), trialTestUsers{}), backup, idle)
	request := func(user int, body string, want int, state string) {
		t.Helper()
		method, path := "POST", "/environment/reprepare"
		if body == "" {
			method, path = "GET", "/readiness"
		}
		req := httptest.NewRequest(method, "/api/v1/admin/system-backup/trial"+path, strings.NewReader(body))
		if user > 0 {
			token, err := utils.GenerateToken(utils.TokenClaims{UserID: user, TokenType: "access"}, secret, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want || state != "" && !strings.Contains(rec.Body.String(), `"state":"`+state+`"`) {
			t.Fatalf("want %d %s; got %d %s", want, state, rec.Code, rec.Body.String())
		}
	}
	body := fmt.Sprintf(`{"restore_run_id":"%s","job_uid":"%s","archive_current":true}`, run, uid)
	for id, want := range map[int]int{0: 401, 2: 403, 3: 403} {
		request(id, "", want, "")
		request(id, body, want, "")
	}
	request(1, "", 200, "unregistered")
	request(1, body, 409, "")
	env["REPREPARE_JOB_UID"] = uid
	env["REPREPARE_JOB_NAME"] = job.Name
	request(1, strings.Replace(body, "true", "false", 1), 400, "")
	request(1, body+"{}", 400, "")
	request(1, strings.Replace(body, run, strings.Repeat("c", 64), 1), 409, "")
	request(1, strings.Replace(body, uid, string(p.Job.UID), 1), 409, "")
	request(1, strings.Replace(body, "}", `,"job_name":"other"}`, 1), 400, "")
	request(1, "", 200, "ready")
	idleErr = domain.ErrLiteSiteNotStopped
	request(1, body, 409, "busy")
	idleErr = errRuntimeAdmission
	request(1, body, 409, "unavailable")
	idleErr = nil
	for _, change := range []func(*batch.Job){
		func(j *batch.Job) { j.UID = "00000000-2222-4333-8444-555555555555" },
		func(j *batch.Job) { j.Namespace = p.Source.Namespace },
		func(j *batch.Job) { j.Status.Active = 1 },
		func(j *batch.Job) { *j.Spec.BackoffLimit = 1 },
		func(j *batch.Job) { j.Spec.Template.Annotations[trialEnvironmentRevision] = "other" },
		func(j *batch.Job) { j.Spec.Template.Annotations["clawmanager.io/trial-restore-run"] = "stale" },
		func(j *batch.Job) { j.Spec.Template.Annotations["clawmanager.io/trial-operation"] = "reset" },
		func(j *batch.Job) { j.Spec.Template.Annotations["clawmanager.io/trial-deployment-uid"] = "changed" },
	} {
		jobs.job = job.DeepCopy()
		change(jobs.job)
		request(1, body, 409, "unavailable")
	}
	jobs.job = job
	p.Side = "source"
	request(1, body, 409, "unavailable")
	p.Side = "target"
	if jobs.patches != 0 {
		t.Fatal("started an unverified job")
	}
	request(1, body, 202, "running")
	request(1, body, 202, "running")
	job.Status.Conditions = []batch.JobCondition{{Type: batch.JobFailed, Status: core.ConditionTrue}}
	request(1, body, 409, "failed")
	job.Status.Conditions[0].Type = batch.JobComplete
	request(1, "", 200, "handoff")
	if jobs.patches != 1 {
		t.Fatalf("%d patches", jobs.patches)
	}
}
