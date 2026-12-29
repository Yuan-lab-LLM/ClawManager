package systembackuptrial

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

func TestGatewayReusePlanBoundToOneRestore(t *testing.T) {
	const backup = "0123456789abcdef0123456789abcdef"
	const old = "cm_drill_trial_old"
	const next = "cm_drill_trial_next"
	good := gatewayReusePlan{backup, old, next, []int{1, 3, 7}}
	if !good.valid(backup, next) {
		t.Fatal("valid plan rejected")
	}
	for _, bad := range []gatewayReusePlan{
		{"", old, next, nil}, {backup, old, old, nil}, {backup, next, old, nil}, {backup, "other", next, nil}, {backup, old, next, []int{0}}, {backup, old, next, []int{1, 1}},
	} {
		if bad.valid(backup, next) {
			t.Fatal("accepted mismatched plan")
		}
	}
}

func TestResetPreviousProvider(t *testing.T) {
	const endpoint = "http://gateway.test.svc.cluster.local:9001/api/v1/gateway/llm"
	const entry = `"clawmanager": {"apiKey":"old","api":"openai-completions","auth":"api-key","models":[],"baseUrl":"` + endpoint + `"}`
	const personal = `"local":{"apiKey":"old","count":9007199254740993}`
	const prefix = `{"gateway":{"auth":{"token":"old"}},"models":{"providers":{`
	const suffix = `},"mode":"merge"}}`
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte("old")))
	for _, c := range []struct{ before, after string }{
		{entry, ""}, {entry + ", " + personal, " " + personal}, {personal + ", " + entry, personal},
		{personal + "," + entry + `, "custom":{}`, personal + `, "custom":{}`},
	} {
		got, err := resetPreviousProvider([]byte(prefix+c.before+suffix), endpoint, digest)
		if err != nil || string(got) != prefix+c.after+suffix {
			t.Fatalf("unexpected provider rewrite %v %s", err, got)
		}
		if again, err := resetPreviousProvider(got, endpoint, digest); err != nil || again != nil {
			t.Fatal("not idempotent")
		}
	}
	for _, bad := range []string{
		entry + "," + entry, strings.Replace(entry, "old", "mine", 1), strings.Replace(entry, endpoint, "https://my.example", 1),
		strings.Replace(entry, "api-key", "custom", 1), strings.Replace(entry, "openai-completions", "custom", 1),
		strings.Replace(entry, "[]", "null", 1), strings.Replace(entry, "{", `{"extra":true,`, 1),
		strings.Replace(entry, "{", `{"apiKey":"old",`, 1),
	} {
		if got, _ := resetPreviousProvider([]byte(prefix+bad+suffix), endpoint, digest); got != nil {
			t.Error("changed ambiguous configuration")
		}
	}
}
