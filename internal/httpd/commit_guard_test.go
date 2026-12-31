package httpd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
	"github.com/xincen0725/token-freedom/internal/service"
	"github.com/xincen0725/token-freedom/internal/sidecar"
)

// commitCaptureTransport answers each upstream call with the next canned SSE
// body and records every request body.
type commitCaptureTransport struct {
	mu        sync.Mutex
	bodies    []string
	responses []string
}

func (c *commitCaptureTransport) Do(method, url string, headers map[string]string, body []byte) (*sidecar.Response, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.bodies = append(c.bodies, string(body))
	index := len(c.bodies) - 1
	if index >= len(c.responses) {
		index = len(c.responses) - 1
	}
	return &sidecar.Response{
		StatusCode: 200,
		Headers:    map[string]string{"Content-Type": "text/event-stream"},
		Body:       []byte(c.responses[index]),
	}, nil
}

func (c *commitCaptureTransport) requests() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, len(c.bodies))
	copy(out, c.bodies)
	return out
}

func commitTextSSE(text string) string {
	return fmt.Sprintf("data: {\"choices\":[{\"delta\":{\"content\":%q},\"finish_reason\":null}]}\n\ndata: [DONE]\n\n", text)
}

func commitHTTPGuardServer(t *testing.T, responses ...string) (*Server, *commitCaptureTransport, *runtimesettings.Settings) {
	t.Helper()
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	config := providers.ProviderConfig{
		ID: "p1", Platform: "p1", Realm: "intl",
		BaseURL: "http://127.0.0.1:9000/v1", Models: []string{"glm-*"},
		Enabled: true, MaxRPM: 30, TimeoutSeconds: 120, HealthPath: "/health",
	}
	config.Normalise()
	registry := service.NewRegistry([]providers.ProviderConfig{config}, settings, "")
	transport := &commitCaptureTransport{responses: responses}
	client := sidecar.New(sidecar.Config{
		ID: "p1", Platform: "p1", BaseURL: "http://127.0.0.1:9000/v1",
		TimeoutSeconds: 5 * time.Second, Models: []string{"glm-*"}, MaxRPM: 30,
	}, []string{"k1"}, transport, nil, "")
	client.HTTP = transport
	registry.Clients["p1"] = client
	srv := &Server{
		Config:   Config{ModelsDir: filepath.Join(t.TempDir(), "catalog"), ProvidersFile: "unused.toml", Backend: "go"},
		Settings: settings,
		Registry: registry,
	}
	return srv, transport, settings
}

func commitChatBody(t *testing.T) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"model":    "glm-5.3",
		"stream":   true,
		"messages": []any{map[string]any{"role": "user", "content": "修复这个 bug 并跑测试"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestCommitGuardContinuationStreamsThroughChatRoute(t *testing.T) {
	srv, transport, _ := commitHTTPGuardServer(t, commitTextSSE("好的，我继续完成测试。"), commitTextSSE("已发出工具调用。"))
	rec := postChat(t, srv, commitChatBody(t))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "好的，我继续完成测试。") || !strings.Contains(body, "已发出工具调用。") {
		t.Fatalf("stream lost a leg: %s", body)
	}
	if strings.Count(body, "data: [DONE]") != 1 {
		t.Fatalf("terminator count = %d, want 1\n%s", strings.Count(body, "data: [DONE]"), body)
	}
	requests := transport.requests()
	if len(requests) != 2 {
		t.Fatalf("upstream calls = %d, want 2", len(requests))
	}
	var payload struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal([]byte(requests[1]), &payload); err != nil {
		t.Fatalf("decode continuation body: %v (%s)", err, requests[1])
	}
	if len(payload.Messages) != 3 {
		t.Fatalf("continuation messages = %d, want 3", len(payload.Messages))
	}
	if payload.Messages[1]["role"] != "assistant" || payload.Messages[1]["content"] != "好的，我继续完成测试。" {
		t.Fatalf("empty turn row = %v", payload.Messages[1])
	}
	if role := payload.Messages[2]["role"]; role != "user" {
		t.Fatalf("nudge role = %v", role)
	}
	if nudge, _ := payload.Messages[2]["content"].(string); !strings.Contains(nudge, "请不要复述计划") {
		t.Fatalf("nudge missing: %v", payload.Messages[2]["content"])
	}
}

func TestCommitGuardDisabledOnChatRoute(t *testing.T) {
	srv, transport, settings := commitHTTPGuardServer(t, commitTextSSE("现在去做。"), commitTextSSE("已发出工具调用。"))
	settings.UpdateFrom(map[string]any{"commit_guard_continuations": 0})
	rec := postChat(t, srv, commitChatBody(t))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	if got := len(transport.requests()); got != 1 {
		t.Fatalf("guard off but upstream calls = %d, want 1", got)
	}
	if strings.Contains(rec.Body.String(), "已发出工具调用。") {
		t.Fatalf("continuation leaked with guard off: %s", rec.Body.String())
	}
}
