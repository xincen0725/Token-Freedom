package httpd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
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

// loopCaptureTransport records the upstream request body and answers one
// fixed SSE turn.
type loopCaptureTransport struct {
	mu   sync.Mutex
	body []byte
}

func (c *loopCaptureTransport) Do(method, url string, headers map[string]string, body []byte) (*sidecar.Response, error) {
	c.mu.Lock()
	c.body = append([]byte(nil), body...)
	c.mu.Unlock()
	return &sidecar.Response{
		StatusCode: 200,
		Headers:    map[string]string{"Content-Type": "text/event-stream"},
		Body: []byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":null}]}\n\n" +
			"data: [DONE]\n\n"),
	}, nil
}

func (c *loopCaptureTransport) captured() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return string(c.body)
}

func (c *loopCaptureTransport) reset() {
	c.mu.Lock()
	c.body = nil
	c.mu.Unlock()
}

func loopGuardServer(t *testing.T) (*Server, *loopCaptureTransport, *runtimesettings.Settings) {
	t.Helper()
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	config := providers.ProviderConfig{
		ID: "p1", Platform: "p1", Realm: "intl",
		BaseURL: "http://127.0.0.1:9000/v1", Models: []string{"glm-*"},
		Enabled: true, MaxRPM: 30, TimeoutSeconds: 120, HealthPath: "/health",
	}
	config.Normalise()
	registry := service.NewRegistry([]providers.ProviderConfig{config}, settings, "")
	transport := &loopCaptureTransport{}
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

func loopingChatBody(t *testing.T) []byte {
	t.Helper()
	messages := []any{map[string]any{"role": "user", "content": "审查这个项目"}}
	for index := 0; index < 3; index++ {
		callID := "c" + string(rune('0'+index))
		messages = append(messages,
			map[string]any{
				"role": "assistant", "content": nil,
				"tool_calls": []any{map[string]any{
					"id": callID, "type": "function",
					"function": map[string]any{"name": "read", "arguments": `{"file_path":"a.ts"}`},
				}},
			},
			map[string]any{"role": "tool", "tool_call_id": callID, "content": "alpha"},
		)
	}
	raw, err := json.Marshal(map[string]any{"model": "glm-5.3", "stream": true, "messages": messages})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func loopingMessagesBody(t *testing.T) []byte {
	t.Helper()
	messages := []any{map[string]any{"role": "user", "content": "审查这个项目"}}
	for index := 0; index < 3; index++ {
		callID := "c" + string(rune('0'+index))
		messages = append(messages,
			map[string]any{
				"role": "assistant",
				"content": []any{map[string]any{
					"type": "tool_use", "id": callID, "name": "read",
					"input": map[string]any{"file_path": "a.ts"},
				}},
			},
			map[string]any{
				"role": "user",
				"content": []any{map[string]any{
					"type": "tool_result", "tool_use_id": callID, "content": "alpha",
				}},
			},
		)
	}
	raw, err := json.Marshal(map[string]any{
		"model": "glm-5.3", "max_tokens": 64, "stream": true, "messages": messages,
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func upstreamLastMessageContent(t *testing.T, body string) string {
	t.Helper()
	var payload struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("decode upstream body: %v (%s)", err, body)
	}
	if len(payload.Messages) == 0 {
		t.Fatalf("upstream body has no messages: %s", body)
	}
	last := payload.Messages[len(payload.Messages)-1]
	content, _ := last["content"].(string)
	return content
}

func TestLoopGuardNudgeReachesUpstreamOnChatRoute(t *testing.T) {
	srv, transport, settings := loopGuardServer(t)
	rec := postChat(t, srv, loopingChatBody(t))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	last := upstreamLastMessageContent(t, transport.captured())
	if !strings.Contains(last, "[gateway loop guard]") || !strings.HasPrefix(last, "alpha") {
		t.Fatalf("upstream last message = %q, want nudge appended to alpha", last)
	}

	// Switching the guard off leaves the upstream body alone.
	settings.UpdateFrom(map[string]any{"loop_guard_repeat": 0})
	transport.reset()
	rec = postChat(t, srv, loopingChatBody(t))
	if rec.Code != http.StatusOK {
		t.Fatalf("second status = %d, body %s", rec.Code, rec.Body.String())
	}
	if got := upstreamLastMessageContent(t, transport.captured()); got != "alpha" {
		t.Fatalf("upstream last message with guard off = %q, want alpha", got)
	}
}

func TestLoopGuardNudgeReachesUpstreamOnMessagesRoute(t *testing.T) {
	srv, transport, settings := loopGuardServer(t)
	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(string(loopingMessagesBody(t))))
	req.RemoteAddr = "127.0.0.1:9999"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	captured := transport.captured()
	if !strings.Contains(captured, "[gateway loop guard]") {
		t.Fatalf("upstream body missing nudge: %s", captured)
	}

	settings.UpdateFrom(map[string]any{"loop_guard_repeat": 0})
	transport.reset()
	req = httptest.NewRequest("POST", "/v1/messages", strings.NewReader(string(loopingMessagesBody(t))))
	req.RemoteAddr = "127.0.0.1:9999"
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("second status = %d, body %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(transport.captured(), "[gateway loop guard]") {
		t.Fatalf("guard off but nudge still sent: %s", transport.captured())
	}
}
