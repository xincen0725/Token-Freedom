// Package sidecar_test: one real-forwarding e2e — a live net/http upstream
// (httptest) serving the OpenAI SSE contract, the production HTTPTransport
// reaching it, and the translation chain emitting canonical events.
package sidecar_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/sidecar"
)

func e2eStrP(text string) *string { return &text }

func TestRealForwardFullLink(t *testing.T) {
	var sawAuth, sawBody string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %s", r.URL.Path)
		}
		sawAuth = r.Header.Get("Authorization")
		chunk := make([]byte, 4096)
		n, _ := r.Body.Read(chunk)
		sawBody = string(chunk[:n])
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-RateLimit-Remaining-Requests", "9")
		w.Header().Set("X-RateLimit-Limit-Requests", "10")
		w.Header().Set("X-RateLimit-Reset-Requests", "60")
		_, _ = w.Write([]byte(
			"data: {\"choices\":[{\"delta\":{\"content\":\"真\"},\"finish_reason\":null}]}\n\n" +
				"data: {\"choices\":[{\"delta\":{\"content\":\"转发\"},\"finish_reason\":null}]}\n\n" +
				"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":4}}\n\n" +
				"data: [DONE]\n\n",
		))
	}))
	defer upstream.Close()

	base := upstream.URL + "/v1"
	cfg := sidecar.Config{
		ID: "e2e-intl", Platform: "e2e", BaseURL: base,
		TimeoutSeconds: 5 * time.Second, MaxRPM: 30, Origin: "config",
	}
	transport := &sidecar.HTTPTransport{Timeout: 5 * time.Second}
	client := sidecar.New(cfg, []string{"sk-real-key"}, transport, nil, "")

	request := contracts.CanonicalRequest{
		Model:    "m1",
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: e2eStrP("ping")}},
	}
	var texts []string
	var usage *contracts.Usage
	var done contracts.CanonicalEvent
	err := client.Stream(request, func(event contracts.CanonicalEvent) error {
		switch event.Type {
		case contracts.EventTypeTextDelta:
			if event.Delta != nil {
				texts = append(texts, *event.Delta)
			}
		case contracts.EventTypeUsage:
			usage = event.Usage
		case contracts.EventTypeDone:
			done = event
		}
		return nil
	})
	if err != nil {
		t.Fatalf("stream failed: %v", err)
	}
	if strings.Join(texts, "") != "真转发" {
		t.Fatalf("texts = %q", texts)
	}
	if usage == nil || usage.InputTokens != 7 || usage.OutputTokens != 4 {
		t.Fatalf("usage = %+v", usage)
	}
	if done.Type != contracts.EventTypeDone || done.FinishReason != "stop" {
		t.Fatalf("done = %+v", done)
	}
	if sawAuth != "Bearer sk-real-key" {
		t.Fatalf("auth = %q", sawAuth)
	}
	if !strings.Contains(sawBody, `"model":"m1"`) || !strings.Contains(sawBody, `"stream":true`) {
		t.Fatalf("body = %s", sawBody)
	}
}
