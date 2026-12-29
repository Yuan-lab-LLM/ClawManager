package repository

import (
	"clawreef/internal/models"
	"regexp"
	"testing"
)

func TestBuiltinRiskRuleTechnicalContext(t *testing.T) {
	cases := map[string]struct {
		technical string
		sensitive []string
	}{
		"invoice_tax_keywords":    {"continue writing in a private workspace", []string{"VAT 128", "TIN123", "invoice", "纳税识别号"}},
		"legal_document_keywords": {"standard calendar commands", []string{"sign an NDA", "NDAs", "保密协议"}},
		"org_roster_keywords":     {"current working directory", []string{"employee directory", "company directory", "directory of staff", "通讯录"}},
		"resume_cv_keywords":      {"resume execution of a paused session", []string{"candidate resume", "my resume", "resume.pdf", "我的简历", "employment history"}},
		"contract_quote_keywords": {"quote a word in double quotes", []string{"vendor quote", "price quote", "contract", "报价单", "quotation"}},
	}
	for _, rule := range builtInRiskRules() {
		check, ok := cases[rule.RuleID]
		if !ok {
			continue
		}
		delete(cases, rule.RuleID)
		r := regexp.MustCompile(rule.Pattern)
		if !regexp.MustCompile(previousRiskPatterns[rule.RuleID]).MatchString(check.technical) || r.MatchString(check.technical) {
			t.Errorf("false positive for %q", check.technical)
		}
		if !rule.IsEnabled || rule.Action != models.RiskActionRouteSecureModel {
			t.Error(rule.RuleID)
		}
		for _, s := range check.sensitive {
			if !r.MatchString(check.technical + "\n" + s) {
				t.Errorf("lost detection for %q", s)
			}
		}
	}
	if len(cases) != 0 {
		t.Fatal("built-in rules missing", cases)
	}
}
