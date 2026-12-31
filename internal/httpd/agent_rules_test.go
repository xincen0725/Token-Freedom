package httpd

import (
	"encoding/json"
	"net/http"
	"testing"
)

func agentChatBody(t *testing.T) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"model":    "glm-5.3",
		"stream":   true,
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestAgentRulesReachUpstreamOnChatRoute(t *testing.T) {
	srv, transport, settings := commitHTTPGuardServer(t, commitTextSSE("done"))
	settings.UpdateFrom(map[string]any{"agent_rules_enabled": true, "agent_rules_platforms": "p1"})

	rec := postChat(t, srv, agentChatBody(t))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	requests := transport.requests()
	if len(requests) != 1 {
		t.Fatalf("upstream calls = %d, want 1", len(requests))
	}
	var payload struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal([]byte(requests[0]), &payload); err != nil {
		t.Fatalf("decode upstream body: %v", err)
	}
	if len(payload.Messages) != 2 {
		t.Fatalf("messages = %d, want system+user", len(payload.Messages))
	}
	if payload.Messages[0]["role"] != "system" {
		t.Fatalf("first role = %v, want system", payload.Messages[0]["role"])
	}
	content, _ := payload.Messages[0]["content"].(string)
	if len(content) < len("# Using tools") || content[:len("# Using tools")] != "# Using tools" {
		t.Fatalf("system content does not start with rules: %q", content)
	}
}

func TestAgentRulesScopeMismatchAndSwitchOffLeaveRequestAlone(t *testing.T) {
	srv, transport, settings := commitHTTPGuardServer(t, commitTextSSE("done"))
	settings.UpdateFrom(map[string]any{"agent_rules_enabled": true, "agent_rules_platforms": "orca"})

	rec := postChat(t, srv, agentChatBody(t))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	if body := transport.requests()[0]; containsText(body, `"role":"system"`) {
		t.Fatalf("rules injected for unlisted platform: %s", body)
	}

	settings.UpdateFrom(map[string]any{"agent_rules_enabled": false, "agent_rules_platforms": "p1"})
	transport.bodies = nil
	rec = postChat(t, srv, agentChatBody(t))
	if rec.Code != http.StatusOK {
		t.Fatalf("second status = %d, body %s", rec.Code, rec.Body.String())
	}
	if body := transport.requests()[0]; containsText(body, `"role":"system"`) {
		t.Fatalf("rules injected while switch off: %s", body)
	}
}

func containsText(haystack, needle string) bool {
	for index := 0; index+len(needle) <= len(haystack); index++ {
		if haystack[index:index+len(needle)] == needle {
			return true
		}
	}
	return false
}
