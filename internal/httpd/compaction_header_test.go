package httpd

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/compactionreport"
	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/service"
	"github.com/xincen0725/token-freedom/internal/sidecar"
)

// compactingTransport answers a non-streaming summariser call with a handoff
// note and a streaming chat call with a fixed SSE turn.
type compactingTransport struct {
	calls int
}

func (c *compactingTransport) Do(method, url string, headers map[string]string, body []byte) (*sidecar.Response, error) {
	c.calls++
	var decoded map[string]any
	_ = json.Unmarshal(body, &decoded)
	if stream, _ := decoded["stream"].(bool); !stream {
		return &sidecar.Response{
			StatusCode: 200,
			Headers:    map[string]string{},
			Body:       []byte(`{"choices":[{"message":{"content":"## 目标\n修好"}}]}`),
		}, nil
	}
	return &sidecar.Response{
		StatusCode: 200,
		Headers:    map[string]string{"Content-Type": "text/event-stream"},
		Body: []byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n" +
			"data: [DONE]\n\n"),
	}, nil
}

func compactionServer(t *testing.T, enabled bool, transport *compactingTransport) *Server {
	t.Helper()
	config := providers.ProviderConfig{
		ID: "p1", Platform: "p1", Realm: "intl",
		BaseURL: "http://127.0.0.1:9000/v1",
		Models:  []string{"glm-*"}, Enabled: true, MaxRPM: 30,
		TimeoutSeconds: 120, HealthPath: "/health",
	}
	config.Normalise()
	registry := service.NewRegistry([]providers.ProviderConfig{config}, nil, "")
	registry.Start()
	client := sidecar.New(sidecar.Config{
		ID: "p1", Platform: "p1", BaseURL: "http://127.0.0.1:9000/v1",
		TimeoutSeconds: 5 * time.Second, Models: []string{"glm-*"}, MaxRPM: 30,
	}, []string{"k1"}, transport, nil, "")
	client.HTTP = transport
	client.SettingsSource = func() sidecar.RuntimeSettings {
		return sidecar.RuntimeSettings{
			CompressEnabled: enabled,
			CompressMode:    "summary",
			CompressTrigger: 70,
			ToolsNameCase:   "client",
		}
	}
	registry.Clients["p1"] = client
	return &Server{
		Config: Config{
			ModelsDir:     filepath.Join(t.TempDir(), "catalog"),
			ProvidersFile: "unused.toml",
			Backend:       "go",
		},
		Registry: registry,
	}
}

func bigChatBody() []byte {
	messages := []any{}
	long := strings.Repeat("x", 40_000)
	for index := 0; index < 15; index++ {
		messages = append(messages, map[string]any{"role": "user", "content": long})
	}
	messages = append(messages, map[string]any{"role": "user", "content": "last"})
	raw, _ := json.Marshal(map[string]any{
		"model": "glm-5.3", "messages": messages, "stream": true,
	})
	return raw
}

func TestTheCompactedHeaderReachesTheStreamingResponse(t *testing.T) {
	compactionreport.Reset()
	transport := &compactingTransport{}
	srv := compactionServer(t, true, transport)
	body := bigChatBody()
	req := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(body))
	req.RemoteAddr = "127.0.0.1:9999"
	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
	}
	value := recorder.Header().Get(compactionreport.HeaderName)
	if !strings.HasPrefix(value, "summary 16->9 msgs ") {
		t.Fatalf("X-Apihub-Compacted = %q", value)
	}
	if transport.calls != 2 {
		t.Fatalf("upstream calls = %d, want 2", transport.calls)
	}
	payload := recorder.Body.String()
	if !strings.Contains(payload, `"content":"ok"`) || !strings.Contains(payload, "data: [DONE]") {
		t.Fatalf("stream broken: %s", payload)
	}
}

func TestNoCompactedHeaderWhenNothingWasRewritten(t *testing.T) {
	compactionreport.Reset()
	transport := &compactingTransport{}
	srv := compactionServer(t, true, transport)
	small := []byte(`{"model":"glm-5.3","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	req := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(small))
	req.RemoteAddr = "127.0.0.1:9999"
	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	if _, present := recorder.Header()[compactionreport.HeaderName]; present {
		t.Fatalf("header present on a verbatim forward: %q", recorder.Header().Get(compactionreport.HeaderName))
	}
	if transport.calls != 1 {
		t.Fatalf("upstream calls = %d, want 1", transport.calls)
	}
}

func TestNoCompactedHeaderWhenTheSwitchIsOff(t *testing.T) {
	compactionreport.Reset()
	transport := &compactingTransport{}
	srv := compactionServer(t, false, transport)
	req := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(bigChatBody()))
	req.RemoteAddr = "127.0.0.1:9999"
	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	if _, present := recorder.Header()[compactionreport.HeaderName]; present {
		t.Fatal("header present with the switch off")
	}
	if transport.calls != 1 {
		t.Fatalf("upstream calls = %d, want 1", transport.calls)
	}
}
