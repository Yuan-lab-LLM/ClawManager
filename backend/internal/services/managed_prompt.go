package services

import (
	"regexp"

	"clawreef/internal/repository"
)

type managedPrompt struct {
	agent  string
	prefix string
}

// Match complete fragments of the runtime's own instructions. Never remove
// words globally: every match of the rule must be covered by a known fragment.
var runtimeWording = map[string]map[string]*regexp.Regexp{
	"hermes": {
		"internal_hostname_pattern":  regexp.MustCompile(`\btest-driven-development\b`),
		"crm_ticket_keywords":        regexp.MustCompile(`meeting notes into cited decisions, owners, tickets\b`),
		"financial_metrics_keywords": regexp.MustCompile(`hard character budget, so when it fills, replace or consolidate stale entries\b`),
	},
	"opencode": {
		"cookie_session_like": regexp.MustCompile(`\bomit sessionID to (?:rename|move) the current session\b|\b(?:sessionID\??:\s*string\b|sessionID\s+\(string\)|sessionID\s*\[string\])|"sessionID"\s*:\s*\{\s*"type"\s*:\s*"string"`),
	},
	"openclaw": {
		"cookie_session_like":        regexp.MustCompile(`returned sessionKey, sessionId, and messageId for neighboring context|returned sessionKey, messageId, and sessionId for a bounded sanitized excerpt|sessionId selects its transcript and requires messageId`),
		"financial_metrics_keywords": regexp.MustCompile(`Set a positive token_budget only when a budget is explicitly requested|token usage, and optional budget|session with a separate 4,000-character budget\.\s+## Directives\s+Replace the example`),
		"contract_quote_keywords":    regexp.MustCompile(`Omit target for Workshop proposals|never write Workshop proposal or Workshop-owned skill files directly|Draft-only reviews continue to stage proposals|unsolicited improvements stay pending proposals when supported|autonomous mode may disable repair, stage a proposal, or apply it\.`),
	},
}

func (p managedPrompt) onlyBoilerplate(text string, item compiledRiskRule) bool {
	rule := item.rule
	wording := runtimeWording[p.agent][rule.RuleID]
	if wording == nil {
		return false
	}
	def, ok := repository.DefaultRiskRule(rule.RuleID)
	if !ok || def.Pattern != rule.Pattern || def.Action != rule.Action || def.IsEnabled != rule.IsEnabled ||
		def.Severity != rule.Severity || def.DisplayName != rule.DisplayName || def.SortOrder != rule.SortOrder ||
		def.Description == nil || rule.Description == nil || *def.Description != *rule.Description {
		return false
	}
	// Bound work on large requests. Unrecognized or excessive matches retain
	// the original risk action, even within the first system message.
	const limit = 32
	spans := wording.FindAllStringIndex(p.prefix, limit)
	if len(spans) == 0 {
		return false
	}
	hits := item.pattern.FindAllStringIndex(text, limit+1)
	if len(hits) > limit {
		return false
	}
	for _, hit := range hits {
		for len(spans) > 0 && spans[0][1] <= hit[0] {
			spans = spans[1:]
		}
		if len(spans) == 0 || hit[0] < spans[0][0] || hit[1] > spans[0][1] {
			return false
		}
	}
	return true
}
