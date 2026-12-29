package aigateway

import (
	"testing"

	"clawreef/internal/models"
	"clawreef/internal/repository"
	"clawreef/internal/services"
)

type promptRuleRepo struct {
	repository.RiskRuleRepository
	rule models.RiskRule
}

func (r *promptRuleRepo) ListEnabled() ([]models.RiskRule, error) {
	return []models.RiskRule{r.rule}, nil
}

func TestManagedPromptRiskScope(t *testing.T) {
	rule, ok := repository.DefaultRiskRule("financial_metrics_keywords")
	if !ok {
		t.Fatal("missing built-in")
	}
	repo := &promptRuleRepo{rule: rule}
	detector := services.NewRiskDetectionService(repo)
	id := 1
	phrase := "hard character budget, so when it fills, replace or consolidate stale entries"
	system := ChatMessage{Role: "system", Content: phrase}
	user := ChatMessage{Role: "user", Content: "hello"}
	req := ChatCompletionRequest{InstanceID: &id, Messages: []ChatMessage{system, user}}
	check := func(label string, r ChatCompletionRequest, want bool) {
		t.Helper()
		got := analyzeRequestRisk(detector, r)
		if got.IsSensitive != want || (want && got.HighestAction != repo.rule.Action) {
			t.Errorf("%s: %+v", label, got)
		}
	}
	req.RuntimeType = stringPtr("hermes")
	check("unmanaged", req, true)
	ApplyManagedInstanceSessionDefaults(&req, "instance", "hermes")
	check("managed", req, false)
	if req.Messages[0].Content != phrase {
		t.Fatal("request modified")
	}
	if !detector.AnalyzeText(flattenMessages(req.Messages)).IsSensitive {
		t.Fatal("raw scans must still match")
	}
	for _, role := range []string{"user", "assistant", "tool", "system"} {
		r := req
		r.Messages = []ChatMessage{system, {Role: role, Content: phrase}}
		check(role, r, true)
	}
	r := req
	r.Messages = []ChatMessage{user, system}
	check("late system", r, true)
	r.Messages = []ChatMessage{{Role: "system", Content: phrase, ToolCalls: []ToolCall{{Function: &ToolCallFunction{Name: "read", Arguments: phrase}}}}}
	check("tool arguments", r, true)
	r = req
	r.InstanceID = nil
	check("no instance", r, true)
	r = req
	r.ManagedAgentType = stringPtr("opencode")
	check("different runtime", r, true)
	repo.rule.Action = models.RiskActionBlock
	check("custom action", req, true)
	repo.rule = rule
	repo.rule.Pattern = "(?i)budget"
	check("custom pattern", req, true)
	repo.rule = rule
	repo.rule.DisplayName = "Local policy"
	check("custom metadata", req, true)
}

func TestManagedPromptTechnicalTerms(t *testing.T) {
	id := 1
	for _, tc := range []struct{ agent, rule, technical, sensitive string }{
		{"hermes", "financial_metrics_keywords", "hard character budget, so when it fills, replace or consolidate stale entries", "2027 budget"},
		{"hermes", "crm_ticket_keywords", "meeting notes into cited decisions, owners, tickets", "ticket 293"},
		{"hermes", "internal_hostname_pattern", "test-driven-development", "test-driven-development.example"},
		{"opencode", "cookie_session_like", `omit sessionID to rename the current session. {"sessionID":{"type":"string"}}`, "sessionID=private"},
		{"openclaw", "cookie_session_like", "returned sessionKey, sessionId, and messageId for neighboring context", "sessionId=private"},
		{"openclaw", "financial_metrics_keywords", "Set a positive token_budget only when a budget is explicitly requested", "project budget"},
		{"openclaw", "financial_metrics_keywords", "token usage, and optional budget.\nsession with a separate 4,000-character budget.\n\n## Directives\n\nReplace the example", "budget: 3000"},
		{"openclaw", "contract_quote_keywords", "autonomous mode may disable repair, stage a proposal, or apply it. Without an applicable autonomous policy, unsolicited improvements stay pending proposals when supported", "报价单"},
		{"openclaw", "contract_quote_keywords", "Draft-only reviews continue to stage proposals.", "vendor proposal"},
	} {
		t.Run(tc.agent+"/"+tc.rule, func(t *testing.T) {
			rule, ok := repository.DefaultRiskRule(tc.rule)
			if !ok {
				t.Fatal(tc.rule)
			}
			detector := services.NewRiskDetectionService(&promptRuleRepo{rule: rule})
			if !detector.AnalyzeText(tc.technical).IsSensitive {
				t.Fatal("invalid fixture")
			}
			req := ChatCompletionRequest{InstanceID: &id}
			ApplyManagedInstanceSessionDefaults(&req, "instance", tc.agent)
			for _, c := range []struct {
				system, user string
				want         bool
			}{
				{tc.technical, "hello", false},
				{tc.technical + "\n" + tc.sensitive, "hello", true},
				{tc.sensitive + "\n" + tc.technical, "hello", true},
				{tc.technical, tc.technical, true},
				{tc.technical, tc.sensitive, true},
			} {
				req.Messages = []ChatMessage{{Role: "system", Content: c.system}, {Role: "user", Content: c.user}}
				if got := analyzeRequestRisk(detector, req); got.IsSensitive != c.want {
					t.Errorf("system %q user %q: %+v", c.system, c.user, got)
				}
			}
		})
	}
}
