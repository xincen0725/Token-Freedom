package service

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/commitguard"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
	"github.com/xincen0725/token-freedom/internal/sidecar"
)

// commitScriptedTransport answers each upstream call with the next canned SSE body
// and records every request body it saw.
type commitScriptedTransport struct {
	mu        sync.Mutex
	bodies    []string
	responses []string
}

func (s *commitScriptedTransport) Do(method, url string, headers map[string]string, body []byte) (*sidecar.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bodies = append(s.bodies, string(body))
	index := len(s.bodies) - 1
	if index >= len(s.responses) {
		index = len(s.responses) - 1
	}
	return &sidecar.Response{
		StatusCode: 200,
		Headers:    map[string]string{"Content-Type": "text/event-stream"},
		Body:       []byte(s.responses[index]),
	}, nil
}

func (s *commitScriptedTransport) requestCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.bodies)
}

func (s *commitScriptedTransport) bodyAt(index int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bodies[index]
}

func chatSSE(text string) string {
	return fmt.Sprintf("data: {\"choices\":[{\"delta\":{\"content\":%q},\"finish_reason\":null}]}\n\n"+
		"data: [DONE]\n\n", text)
}

func toolCallSSE(text string) string {
	return fmt.Sprintf("data: {\"choices\":[{\"delta\":{\"content\":%q},\"finish_reason\":null}]}\n\n"+
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"shell\",\"arguments\":\"{}\"}}]},\"finish_reason\":null}]}\n\n"+
		"data: [DONE]\n\n", text)
}

func commitGuardServer(t *testing.T, settings *runtimesettings.Settings, responses ...string) (*Registry, *commitScriptedTransport) {
	t.Helper()
	config := providers.ProviderConfig{
		ID: "p1", Platform: "p1", Realm: "intl",
		BaseURL: "http://127.0.0.1:9000/v1", Models: []string{"glm-*"},
		Enabled: true, MaxRPM: 30, TimeoutSeconds: 120, HealthPath: "/health",
	}
	config.Normalise()
	registry := NewRegistry([]providers.ProviderConfig{config}, settings, "")
	transport := &commitScriptedTransport{responses: responses}
	client := sidecar.New(sidecar.Config{
		ID: "p1", Platform: "p1", BaseURL: "http://127.0.0.1:9000/v1",
		TimeoutSeconds: 5 * time.Second, Models: []string{"glm-*"}, MaxRPM: 30,
	}, []string{"k1"}, transport, nil, "")
	client.HTTP = transport
	registry.Clients["p1"] = client
	return registry, transport
}

func commitGuardRequest(t *testing.T) contracts.CanonicalRequest {
	t.Helper()
	parsed, err := ParseChat(map[string]any{
		"model":  "glm-5.3",
		"stream": true,
		"messages": []any{
			map[string]any{"role": "user", "content": "修复这个 bug 并跑测试"},
		},
	}, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

// outgoingMessages decodes the "messages" array of one captured OpenAI body.
func outgoingMessages(t *testing.T, body string) []map[string]any {
	t.Helper()
	var payload struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("decode upstream body: %v (%s)", err, body)
	}
	return payload.Messages
}

func TestCommitGuardReissuesUncommittedTurn(t *testing.T) {
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	registry, transport := commitGuardServer(t, settings,
		chatSSE("好的，我继续完成测试。"), chatSSE("已发出工具调用。"))
	parsed := commitGuardRequest(t)
	var out strings.Builder
	if _, err := registry.Forward(parsed, "glm-5.3", func(frame string) error {
		out.WriteString(frame)
		return nil
	}); err != nil {
		t.Fatalf("forward err: %v", err)
	}
	if transport.requestCount() != 2 {
		t.Fatalf("upstream calls = %d, want 2", transport.requestCount())
	}
	messages := outgoingMessages(t, transport.bodyAt(1))
	if len(messages) != 3 {
		t.Fatalf("continuation messages = %d, want 3: %v", len(messages), messages)
	}
	if messages[1]["role"] != "assistant" || messages[1]["content"] != "好的，我继续完成测试。" {
		t.Fatalf("empty turn row = %v", messages[1])
	}
	if messages[2]["role"] != "user" {
		t.Fatalf("nudge role = %v", messages[2]["role"])
	}
	if content, _ := messages[2]["content"].(string); !strings.Contains(content, commitguard.Nudge) {
		t.Fatalf("nudge missing: %v", messages[2]["content"])
	}
	if !strings.Contains(out.String(), "已发出工具调用。") {
		t.Fatalf("continuation output missing: %s", out.String())
	}
}

func TestCommitGuardToolCallTurnIsNeverReissued(t *testing.T) {
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	registry, transport := commitGuardServer(t, settings, toolCallSSE("开始执行。"))
	parsed := commitGuardRequest(t)
	if _, err := registry.Forward(parsed, "glm-5.3", func(string) error { return nil }); err != nil {
		t.Fatalf("forward err: %v", err)
	}
	if transport.requestCount() != 1 {
		t.Fatalf("tool-call turn was reissued: %d calls", transport.requestCount())
	}
}

func TestCommitGuardZeroDisablesContinuation(t *testing.T) {
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	settings.UpdateFrom(map[string]any{"commit_guard_continuations": 0})
	registry, transport := commitGuardServer(t, settings, chatSSE("现在去做。"))
	parsed := commitGuardRequest(t)
	if _, err := registry.Forward(parsed, "glm-5.3", func(string) error { return nil }); err != nil {
		t.Fatalf("forward err: %v", err)
	}
	if transport.requestCount() != 1 {
		t.Fatalf("guard off but reissued: %d calls", transport.requestCount())
	}
}

func TestCommitGuardNilSettingsStillDefaultsToOneReissue(t *testing.T) {
	registry, transport := commitGuardServer(t, nil, chatSSE("现在去做。"), chatSSE("已执行。"))
	parsed := commitGuardRequest(t)
	if _, err := registry.Forward(parsed, "glm-5.3", func(string) error { return nil }); err != nil {
		t.Fatalf("forward err: %v", err)
	}
	if transport.requestCount() != 2 {
		t.Fatalf("nil settings upstream calls = %d, want 2 (legacy default)", transport.requestCount())
	}
}

func TestCommitGuardPlainAnswerIsNeverReissued(t *testing.T) {
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	registry, transport := commitGuardServer(t, settings, chatSSE("答案是 4。"))
	parsed := commitGuardRequest(t)
	if _, err := registry.Forward(parsed, "glm-5.3", func(string) error { return nil }); err != nil {
		t.Fatalf("forward err: %v", err)
	}
	if transport.requestCount() != 1 {
		t.Fatalf("plain answer was reissued: %d calls", transport.requestCount())
	}
}
