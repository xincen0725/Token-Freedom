package httpd

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/core/scheduler"
)

func postChat(t *testing.T, srv *Server, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(body))
	req.RemoteAddr = "127.0.0.1:9999"
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestARateCoolingProviderAnswers429WithRetryAfter(t *testing.T) {
	srv := directServer(t)
	seconds := 90.0
	srv.Registry.Cooldowns.Mark("p1", scheduler.FailureDecision{
		ErrorClass: "rate_limit", Action: "cooldown", Code: "rate_limited",
		CooldownSeconds: &seconds,
	}, nil, "")
	srv.Registry.Cooldowns.NoteReason("p1", "rate_limited", nil)
	rec := postChat(t, srv, []byte(`{"model":"glm-5.3","messages":[{"role":"user","content":"hi"}],"stream":true}`))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "provider_cooling") {
		t.Fatalf("body = %s", body)
	}
	retryAfter := rec.Header().Get("Retry-After")
	if retryAfter == "" || retryAfter == "0" {
		t.Fatalf("Retry-After = %q, want a positive second count", retryAfter)
	}
}

func TestABrokenCoolingProviderAnswers503WithoutRetryAfter(t *testing.T) {
	srv := directServer(t)
	seconds := 60.0
	srv.Registry.Cooldowns.Mark("p1", scheduler.FailureDecision{
		ErrorClass: "upstream_5xx", Action: "cooldown", Code: "upstream_error",
		CooldownSeconds: &seconds,
	}, nil, "")
	srv.Registry.Cooldowns.NoteReason("p1", "upstream_error", nil)
	rec := postChat(t, srv, []byte(`{"model":"glm-5.3","messages":[{"role":"user","content":"hi"}],"stream":true}`))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "no_capacity") {
		t.Fatalf("body = %s", rec.Body.String())
	}
	if _, present := rec.Header()["Retry-After"]; present {
		t.Fatal("a 503 no_capacity must not carry Retry-After")
	}
}

func TestAnUnlistedModelAnswers400ModelNotServed(t *testing.T) {
	srv := directServer(t)
	rec := postChat(t, srv, []byte(`{"model":"nope-1","messages":[{"role":"user","content":"hi"}],"stream":true}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "model_not_served") {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestADisabledProviderModelAnswers503ProviderDisabled(t *testing.T) {
	srv := directServer(t)
	disabled := srv.Registry.Config[0]
	disabled.Enabled = false
	srv.Registry.Config = []providers.ProviderConfig{disabled}
	rec := postChat(t, srv, []byte(`{"model":"glm-5.3","messages":[{"role":"user","content":"hi"}],"stream":true}`))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "provider_disabled") {
		t.Fatalf("body = %s", rec.Body.String())
	}
}
