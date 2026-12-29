package handlers

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"clawreef/internal/config"

	"github.com/gin-gonic/gin"
)

func trialAgentPost(t *testing.T, handler gin.HandlerFunc, token, body string, want int) {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	c.Request.Header.Set(runtimeAgentTokenHeader, token)
	handler(c)
	if w.Code != want {
		t.Fatalf("got %d, want %d: %s", w.Code, want, w.Body.String())
	}
	if (want == http.StatusServiceUnavailable) != (w.Header().Get("Retry-After") != "") {
		t.Fatalf("unexpected retry header on %d", w.Code)
	}
}

func TestRuntimeAgentTrialRegistrationAfterActivation(t *testing.T) {
	cfg := config.RuntimePoolConfig{Namespace: "target", AgentReportToken: "secret"}
	control, restored := &runtimeAgentHandlerPodRepo{}, &runtimeAgentHandlerPodRepo{}
	waiting := NewRuntimeAgentHandler(cfg, control, nil, nil, nil, nil)
	waiting.ConfigureTrialPoolAdmission(false)
	active := NewRuntimeAgentHandler(cfg, restored, nil, nil, nil, nil)
	active.ConfigureTrialPoolAdmission(true)
	for _, handler := range []gin.HandlerFunc{waiting.Register, waiting.Heartbeat, waiting.ReportMetrics, waiting.ReportGateways, waiting.ReportSkills} {
		trialAgentPost(t, handler, "invalid", "{}", http.StatusUnauthorized)
		trialAgentPost(t, handler, "secret", "{}", http.StatusServiceUnavailable)
	}
	for i, kind := range []string{"hermes", "openclaw", "opencode", "deepseek-harness"} {
		body := fmt.Sprintf(`{"runtime_type":"%s","namespace":"target","pod_name":"%s-1","deployment_name":"pool","image_ref":"example"}`, kind, kind)
		trialAgentPost(t, waiting.Register, "secret", body, http.StatusServiceUnavailable)
		trialAgentPost(t, active.Register, "secret", body, http.StatusOK)
		id := int64(i + 1)
		if pod := restored.podsByID[id]; pod == nil || pod.RuntimeType != kind {
			t.Fatalf("missing restored registration for %s", kind)
		}
		heartbeat := fmt.Sprintf(`{"pod_id":%d,"namespace":"target","pod_name":"%s-1","state":"ready"}`, id, kind)
		trialAgentPost(t, active.Heartbeat, "secret", heartbeat, http.StatusOK)
		if restored.updatedPodID != id {
			t.Fatalf("heartbeat did not reach %s", kind)
		}
	}
	if len(control.podsByID) != 0 {
		t.Fatal("registration leaked into management database")
	}
}

func TestRuntimeAgentTrialStaleReports(t *testing.T) {
	repo := &runtimeAgentHandlerPodRepo{}
	h := NewRuntimeAgentHandler(config.RuntimePoolConfig{Namespace: "target", AgentReportToken: "secret"}, repo, nil, nil, nil, nil)
	h.ConfigureTrialPoolAdmission(true)
	reg := `{"runtime_type":"hermes","namespace":"target","pod_name":"current","pod_uid":"abc","deployment_name":"pool","image_ref":"example"}`
	trialAgentPost(t, h.Register, "secret", strings.Replace(reg, "target", "other", 1), http.StatusConflict)
	trialAgentPost(t, h.Register, "secret", reg, http.StatusOK)
	report := `{"pod_id":1,"namespace":"target","pod_name":"current","pod_uid":"abc","state":"ready","gateways":[]}`
	for _, handler := range []gin.HandlerFunc{h.Heartbeat, h.ReportMetrics, h.ReportGateways} {
		trialAgentPost(t, handler, "secret", strings.Replace(report, ":1,", ":2,", 1), http.StatusNotFound)
		for _, field := range []string{"target", "current", "abc"} {
			trialAgentPost(t, handler, "secret", strings.Replace(report, field, "previous", 1), http.StatusConflict)
		}
	}
	if !repo.lastHeartbeatAt.IsZero() || repo.updateMetricsCalls != 0 {
		t.Fatal("stale report changed pod liveness")
	}
	trialAgentPost(t, h.Heartbeat, "secret", report, http.StatusOK)
	trialAgentPost(t, h.ReportMetrics, "secret", strings.Replace(report, `"pod_id":1,`, "", 1), http.StatusOK)
}
