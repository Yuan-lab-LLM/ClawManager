//go:build linux

package systembackuptrial

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

func TestTrialGatewayConfigHermes(t *testing.T) {
	const old, now = "http://gateway.old/llm", "http://cm.new/llm"
	const doc = `model:
    api_key: ""
    base_url: 'http://gateway.old/llm' # keep this comment
    key_env: OPENAI_API_KEY
    provider: clawmanager
providers:
    clawmanager:
        api_key: ""
        api_key_env: OPENAI_API_KEY
        api_mode: chat_completions
        base_url: http://gateway.old/llm
        key_cmd: ""
        key_env: OPENAI_API_KEY
        transport: openai_chat
auxiliary:
    vision:
        provider: custom
        model: auto
        api_key: ""
        api_mode: chat_completions
        base_url: "http://gateway.old/llm"
unrelated: http://gateway.old/llm
`
	for _, tc := range []struct {
		raw   string
		count int
	}{
		{doc, 3},
		{strings.ReplaceAll(doc, "\n", "\r\n"), 3},
		{strings.Replace(doc, "model: auto", "model: personal", 1), 2},
		{strings.Split(doc, "auxiliary:")[0], 2},
	} {
		got, err := trialGatewayConfig([]byte(tc.raw), "hermes", old, now, "")
		if err != nil || string(got) != strings.Replace(tc.raw, old, now, tc.count) {
			t.Fatalf("incorrect Hermes rewrite: %v", err)
		}
		if again, err := trialGatewayConfig(got, "hermes", old, now, ""); err != nil || again != nil {
			t.Fatal("second rewrite")
		}
	}
	for _, bad := range []string{
		doc + "model: {}\n", doc + "---\nother: {}\n",
		strings.Replace(doc, "model:", "model: &shared", 1),
		strings.Replace(doc, "OPENAI_API_KEY", "USER_KEY", 1),
		strings.ReplaceAll(doc, "api_key: \"\"", "api_key: private"),
		strings.Replace(doc, "key_cmd: \"\"", "key_cmd: custom", 1),
		strings.Replace(doc, old, "http://custom.invalid", 1),
		strings.Replace(doc, "provider: clawmanager", "provider: personal", 1),
		strings.Replace(doc, "transport: openai_chat", "transport: custom", 1),
		strings.Replace(doc, "base_url:", "base_url: other\n    base_url:", 1),
	} {
		if got, _ := trialGatewayConfig([]byte(bad), "hermes", old, now, ""); got != nil {
			t.Fatal("changed ambiguous or user-provided settings")
		}
	}
}

func TestTrialGatewayConfig(t *testing.T) {
	const old = "http://old.invalid/api/v1/gateway/llm"
	const now = "http://new.invalid/api/v1/gateway/llm"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte("example")))
	for _, tc := range []struct{ kind, doc, key string }{
		{"openclaw", `{"models":{"providers":{"clawmanager":{"baseUrl":"` + old + `","apiKey":"example","api":"openai-completions"}}},"user":9007199254740993}`, "example"},
		{"opencode", `{"provider":{"clawmanager":{"npm":"@ai-sdk/openai-compatible","options":{"baseURL":"` + old + `","apiKey":"{env:CLAWMANAGER_LLM_API_KEY}"}}},"user":9007199254740993}`, "{env:CLAWMANAGER_LLM_API_KEY}"},
	} {
		got, err := trialGatewayConfig([]byte(tc.doc), tc.kind, old, now, digest)
		if err != nil || !bytes.Equal(got, []byte(strings.Replace(tc.doc, old, now, 1))) {
			t.Fatalf("%s endpoint rewrite: %v", tc.kind, err)
		}
		if again, err := trialGatewayConfig(got, tc.kind, old, now, digest); again != nil || err != nil {
			t.Fatalf("not idempotent: %v", err)
		}
		for _, bad := range []string{
			strings.Replace(tc.doc, tc.key, "unmanaged", 1),
			strings.Replace(tc.doc, old, "http://elsewhere.invalid", 1),
			strings.Replace(tc.doc, "clawmanager", "custom", 1),
			strings.Replace(tc.doc, `"user":`, `"user":0,"user":`, 1),
			strings.Replace(tc.doc, `"user":`, `"external":"`+old+`","user":`, 1),
		} {
			if changed, _ := trialGatewayConfig([]byte(bad), tc.kind, old, now, digest); changed != nil {
				t.Fatalf("changed unverified %s configuration", tc.kind)
			}
		}
	}
}
