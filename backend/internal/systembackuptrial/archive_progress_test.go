package systembackuptrial

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	batch "k8s.io/api/batch/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

type progressJobs struct {
	environmentJobs
	patch []byte
}

func (j *progressJobs) Patch(ctx context.Context, name string, kind types.PatchType, data []byte, opts meta.PatchOptions, sub ...string) (*batch.Job, error) {
	if name == "check-once" && kind == types.JSONPatchType {
		j.patch = data
	}
	return nil, context.DeadlineExceeded
}

func TestResumeProgressIsBoundAndRedacted(t *testing.T) {
	j := &progressJobs{}
	stageReporter(j, "check-once", "bound-uid")(t.Context(), "teams")
	var ops []map[string]string
	if json.Unmarshal(j.patch, &ops) != nil || len(ops) != 2 || ops[0]["op"] != "test" || ops[0]["value"] != "bound-uid" || ops[0]["path"] != "/metadata/uid" || ops[1]["path"] != "/metadata/annotations/clawmanager.io~1resume-stage" || ops[1]["value"] != "teams" {
		t.Fatal(string(j.patch))
	}
	job := &batch.Job{}
	job.Annotations = map[string]string{resumeStageKey: "teams"}
	if observedStage(job) != "teams" {
		t.Fatal("missing stage")
	}
	job.Annotations[resumeStageKey] = "worker log with private details"
	if observedStage(job) != "" {
		t.Fatal("unexpected metadata exposed")
	}
}

func TestArchiveReadyMatchesExactHandoff(t *testing.T) {
	const uid = "11111111-2222-4333-8444-555555555555"
	run := strings.Repeat("a", 64)
	s := New(func(k string) string {
		if k == resumedJobEnv {
			return uid
		}
		return ""
	})
	s.runtimeResultID = run
	router := gin.New()
	router.GET("/ready", s.archiveReady)
	for _, tc := range []struct {
		job, run string
		code     int
	}{{uid, run, 204}, {"", run, 404}, {uid, strings.Repeat("b", 64), 404}, {"21111111-2222-4333-8444-555555555555", run, 404}} {
		req := httptest.NewRequest("GET", "/ready", nil)
		req.Header.Set("X-Trial-Resume-Job", tc.job)
		req.Header.Set("X-Trial-Resume-Run", tc.run)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code == 204 && rec.Header().Get("X-Trial-Resume-Job") != uid {
			t.Fatal("missing confirmation")
		}
		if rec.Code != tc.code || rec.Body.Len() != 0 || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(rec.Code, rec.Body.String())
		}
	}
}
