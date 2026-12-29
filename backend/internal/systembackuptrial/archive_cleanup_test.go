package systembackuptrial

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"clawreef/internal/utils"
	"github.com/gin-gonic/gin"
	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func exerciseCleanup(t *testing.T, s *Service, router *gin.Engine, p trialEnvironment, a archiveSnapshot, secret string, root *os.Root, filename string) {
	t.Helper()
	before := s.env
	defer func() { s.env = before; s.environmentJobs = nil }()
	reg := cleanupRegistration{Revision: p.Revision, Run: a.Run, Backup: a.Backup, Digest: a.Digest, Archived: a.Archived, Job: trialJob{"cleanup", "11111111-2222-4333-8444-111111111111"}}
	registered := false
	s.env = func(k string) string {
		if k == "SYSTEM_BACKUP_TRIAL_RESTORE_ISOLATED" {
			return "true"
		}
		if k == "SYSTEM_BACKUP_TRIAL_ARCHIVE_CLEANUP" && registered {
			raw, _ := json.Marshal(reg)
			return string(raw)
		}
		return before(k)
	}
	suspended, limit, deadline := true, int32(0), int64(60)
	job := &batch.Job{ObjectMeta: meta.ObjectMeta{Name: reg.Job.Name, UID: reg.Job.UID, ResourceVersion: "99", Namespace: p.Target.Namespace}}
	job.Spec.Suspend = &suspended
	job.Spec.BackoffLimit = &limit
	job.Spec.ActiveDeadlineSeconds = &deadline
	job.Spec.Template.Annotations = map[string]string{trialEnvironmentRevision: p.Revision, "clawmanager.io/trial-operation": "cleanup-archive", "clawmanager.io/trial-backup": a.Backup, "clawmanager.io/trial-deployment-uid": string(p.Target.RuntimeActivation.UID), "clawmanager.io/trial-restore-run": a.Run, "clawmanager.io/trial-digest": a.Digest, "clawmanager.io/trial-archived-ms": "1"}
	job.Spec.Template.Spec = core.PodSpec{RestartPolicy: core.RestartPolicyNever, Containers: []core.Container{{Image: p.Target.Image, Env: []core.EnvVar{{Name: "SYSTEM_BACKUP_TRIAL_CONFIRM_CLEANUP_RUN", Value: a.Run}}}}}
	fake := &archiveJobs{t: t, job: job}
	s.environmentJobs = func(string) (environmentJobs, error) { return fake, nil }
	request := func(user int, body gin.H, want int) []byte {
		t.Helper()
		method, path := "GET", "/api/v1/admin/system-backup/trial/archives"
		if body != nil {
			method = "POST"
			path += "/" + a.Run + "/cleanup"
		}
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		token, _ := utils.GenerateToken(utils.TokenClaims{UserID: user, TokenType: "access"}, secret, time.Minute)
		req.Header.Set("Authorization", "Bearer "+token)
		out := httptest.NewRecorder()
		router.ServeHTTP(out, req)
		if out.Code != want {
			t.Fatalf("want %d got %d %s", want, out.Code, out.Body.String())
		}
		return out.Body.Bytes()
	}
	review := func(state string) string {
		t.Helper()
		var out struct {
			Items  []cleanupReview `json:"items"`
			Status cleanupStatus   `json:"cleanup"`
		}
		if json.Unmarshal(request(1, nil, 200), &out) != nil || out.Status.State != state || len(out.Items) != 2 || out.Items[0].Hold != "latest" || out.Items[0].Token != "" || out.Items[1].Run != a.Run {
			t.Fatal(out)
		}
		return out.Items[1].Token
	}
	input := gin.H{"confirm_deletion": true, "job_uid": reg.Job.UID, "token": review("unregistered")}
	request(1, input, 404)
	registered = true
	request(2, input, 403)
	request(1, input, 409)
	input["token"] = review("ready")
	input["confirm_deletion"] = false
	request(1, input, 400)
	input["confirm_deletion"] = true
	input["claim"] = "foreign"
	request(1, input, 400)
	delete(input, "claim")
	s.resumeMu.RLock()
	request(1, input, 409)
	s.resumeMu.RUnlock()
	job.UID = "11111111-2222-4333-8444-999999999999"
	request(1, input, 409)
	job.UID = reg.Job.UID
	job.Spec.Template.Spec.Containers[0].Env[0].Value = strings.Repeat("f", 64)
	request(1, input, 409)
	job.Spec.Template.Spec.Containers[0].Env[0].Value = a.Run
	indexFile := s.value("ARCHIVE_INDEX_FILE")
	originalIndex, err := os.ReadFile(indexFile)
	if err != nil {
		t.Fatal(err)
	}
	var changed archiveInventory
	if err = json.Unmarshal(originalIndex, &changed); err != nil {
		t.Fatal(err)
	}
	changed.Captured++
	changed.Items[0].DatabaseBytes++
	modified, err := json.Marshal(changed)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(indexFile, modified, 0600); err != nil {
		t.Fatal(err)
	}
	request(1, input, 409)
	if err = os.WriteFile(indexFile, originalIndex, 0600); err != nil {
		t.Fatal(err)
	}
	job.Spec.Template.Annotations["clawmanager.io/trial-archived-ms"] = "2"
	request(1, input, 409)
	job.Spec.Template.Annotations["clawmanager.io/trial-archived-ms"] = "1"
	reg.Archived = 2
	request(1, input, 409)
	reg.Archived = 1
	s.checking = true
	request(1, input, 409)
	s.checking = false
	raw, err := root.ReadFile(filename)
	if err != nil || len(raw) == 0 {
		t.Fatal(err)
	}
	raw[0] ^= 1
	if err = root.WriteFile(filename, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(request(1, input, 409)), "archive_copy_changed") {
		t.Fatal("did not read back original")
	}
	raw[0] ^= 1
	if err = root.WriteFile(filename, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if fake.patches != 0 {
		t.Fatal(fake.patches)
	}
	request(1, input, 202) // Patch succeeds but the response is lost.
	if review("running") != "" || s.cleanupIdle(t.Context(), p) {
		t.Fatal("running cleanup is not exclusive")
	}
	request(1, input, 409)
	job.Status.Conditions = []batch.JobCondition{{Type: batch.JobFailed, Status: core.ConditionTrue}}
	if review("failed") != "" || s.cleanupIdle(t.Context(), p) {
		t.Fatal("unsafe retry after failure")
	}
	job.Status.Conditions[0].Type = batch.JobComplete
	if review("complete") != "" || !s.cleanupIdle(t.Context(), p) {
		t.Fatal("cleanup status")
	}
	request(1, input, 409)
	if fake.patches != 1 {
		t.Fatal(fake.patches)
	}
}
