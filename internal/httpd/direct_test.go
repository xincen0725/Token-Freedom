package httpd

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/service"
	"github.com/xincen0725/token-freedom/internal/sidecar"
)

// fakeSidecarTransport answers every chat POST with a fixed SSE turn, the
// direct-engine twin of the passthrough stub.
type fakeSidecarTransport struct{}

func (f *fakeSidecarTransport) Do(method, url string, headers map[string]string, body []byte) (*sidecar.Response, error) {
	return &sidecar.Response{
		StatusCode: 200,
		Headers:    map[string]string{"Content-Type": "text/event-stream"},
		Body: []byte("data: {\"choices\":[{\"delta\":{\"content\":\"direct\"},\"finish_reason\":null}]}\n\n" +
			"data: [DONE]\n\n"),
	}, nil
}

func directServer(t *testing.T) *Server {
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
	}, []string{"k1"}, &fakeSidecarTransport{}, nil, "")
	client.HTTP = &fakeSidecarTransport{}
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

func TestDirectEngineStreamsUpstreamTurn(t *testing.T) {
	srv := directServer(t)
	body := []byte(`{"model":"glm-5.3","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	req := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(body))
	req.RemoteAddr = "127.0.0.1:9999"
	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
	}
	if contentType := recorder.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "text/event-stream") {
		t.Fatalf("content-type = %q", contentType)
	}
	payload := recorder.Body.String()
	if !strings.Contains(payload, `"content":"direct"`) {
		t.Fatalf("upstream delta lost: %s", payload)
	}
	if !strings.Contains(payload, "data: [DONE]") {
		t.Fatalf("terminator lost: %s", payload)
	}
	if !strings.Contains(payload, "chat.completion.chunk") {
		t.Fatalf("announcement chunk lost: %s", payload)
	}
}

func TestDirectEngineRefusesUnroutableModel(t *testing.T) {
	srv := directServer(t)
	body := []byte(`{"model":"missing-1","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	req := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(body))
	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, req)

	// Resolution happens before the stream commits: the legacy
	// _resolve_runtime refusal is a real 400 model_not_served envelope.
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", recorder.Code)
	}
	payload := recorder.Body.String()
	if !strings.Contains(payload, "model_not_served") || !strings.Contains(payload, "missing-1") {
		t.Fatalf("refusal envelope missing: %s", payload)
	}
}

func TestDirectEngineBadJSONIs400(t *testing.T) {
	srv := directServer(t)
	req := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader([]byte("{nope")))
	recorder := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", recorder.Code)
	}
}
