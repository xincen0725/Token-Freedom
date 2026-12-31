package httpd

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func memoryPromptChatBody(t *testing.T) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"model":  "glm-5.3",
		"stream": true,
		"messages": []any{
			map[string]any{"role": "system", "content": "You are X."},
			map[string]any{"role": "user", "content": "hi"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestMemoryPromptReachesUpstreamOnChatRoute(t *testing.T) {
	srv, transport, settings := commitHTTPGuardServer(t, commitTextSSE("done"))
	settings.UpdateFrom(map[string]any{"memory_prompt_enabled": true})

	rec := postChat(t, srv, memoryPromptChatBody(t))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal([]byte(transport.requests()[0]), &payload); err != nil {
		t.Fatalf("decode upstream body: %v", err)
	}
	if len(payload.Messages) != 2 || payload.Messages[0]["role"] != "system" {
		t.Fatalf("messages = %+v", payload.Messages)
	}
	content, _ := payload.Messages[0]["content"].(string)
	if !strings.Contains(content, "## 记忆维护") || !strings.Contains(content, "AGENTS.md") {
		t.Fatalf("neutral memory block missing: %q", content)
	}
	if strings.Contains(content, ".workbuddy/memory") {
		t.Fatalf("external route was given a concrete directory: %q", content)
	}
	if !strings.HasPrefix(content, "You are X.\n\n## 记忆维护") {
		t.Fatalf("system prefix = %q", content[:40])
	}

	settings.UpdateFrom(map[string]any{"memory_prompt_enabled": false})
	transport.bodies = nil
	rec = postChat(t, srv, memoryPromptChatBody(t))
	if rec.Code != http.StatusOK {
		t.Fatalf("second status = %d, body %s", rec.Code, rec.Body.String())
	}
	if body := transport.requests()[0]; strings.Contains(body, "记忆维护") {
		t.Fatalf("memory block leaked with switch off: %s", body)
	}
}
