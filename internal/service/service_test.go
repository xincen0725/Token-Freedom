package service

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/core/scheduler"
	"github.com/xincen0725/token-freedom/internal/sidecar"
)

type fakeTransport struct {
	body []byte
}

func (f *fakeTransport) Do(method, url string, headers map[string]string, body []byte) (*sidecar.Response, error) {
	return &sidecar.Response{
		StatusCode: 200,
		Headers:    map[string]string{"content-type": "text/event-stream"},
		Body: []byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":null}]}\n\n" +
			"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
			"data: [DONE]\n\n"),
	}, nil
}

func testRegistry(t *testing.T) *Registry {
	t.Helper()
	config := []providers.ProviderConfig{
		manuallyBuilt("p1", "glm-*", "http://127.0.0.1:9000/v1", []string{"k1"}),
	}
	registry := NewRegistry(config, nil, "")
	registry.Start()
	// Swap the client transport for the fake: build a client manually so
	// the registry uses an in-process upstream.
	pool := registry.Clients["p1"].Pool
	registry.Clients["p1"] = &sidecar.Client{
		Config: sidecar.Config{
			ID: "p1", Platform: "p1", BaseURL: "http://127.0.0.1:9000/v1",
			TimeoutSeconds: 5 * time.Second, Models: []string{"glm-*"},
		},
		Pool:    pool,
		HTTP:    &fakeTransport{},
		NowUnix: func() float64 { return float64(time.Now().Unix()) },
	}
	return registry
}

func manuallyBuilt(id, models, baseURL string, keys []string) providers.ProviderConfig {
	config := providers.ProviderConfig{
		ID: id, Platform: id, Realm: "intl", BaseURL: baseURL,
		Models: []string{models}, Enabled: true, MaxRPM: 30,
		TimeoutSeconds: 120, HealthPath: "/health", APIKeys: keys,
	}
	config.Normalise()
	return config
}

func TestResolveFindsMatchingEnabledProvider(t *testing.T) {
	registry := testRegistry(t)
	provider, client := registry.Resolve("glm-5.3")
	if provider == nil || provider.ID != "p1" || client == nil {
		t.Fatalf("resolve = %+v %v", provider, client)
	}
	if _, no := registry.Resolve("ext-1"); no != nil {
		t.Fatal("unmatched model resolved")
	}
}

func TestForwardStreamsChatFramesAndCloses(t *testing.T) {
	registry := testRegistry(t)
	parsed, err := ParseChat(map[string]any{
		"model":    "glm-5.3",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"stream":   true,
	}, map[string]string{})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	var frames []string
	status, err := registry.Forward(parsed, "glm-5.3", func(frame string) error {
		frames = append([]string{frame}, frames...)
		return nil
	})
	if status != 0 || err != nil {
		t.Fatalf("forward status=%d err=%v", status, err)
	}
	all := ""
	for index := len(frames) - 1; index >= 0; index-- {
		all += frames[index]
	}
	if !strings.Contains(all, "chat.completion.chunk") || !strings.Contains(all, "data: [DONE]") {
		t.Fatalf("stream incomplete: %s", all)
	}
	if !strings.Contains(all, `"content":"hi"`) {
		t.Fatalf("upstream delta lost: %s", all)
	}
}

func TestForwardNoRoute(t *testing.T) {
	registry := testRegistry(t)
	parsed, err := ParseChat(map[string]any{
		"model":    "nope-1",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"stream":   true,
	}, map[string]string{})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	status, err := registry.Forward(parsed, "nope-1", func(string) error { return nil })
	var refusal *RefusalError
	if !errors.As(err, &refusal) || refusal.Code != "model_not_served" {
		t.Fatalf("err = %v, want a model_not_served refusal", err)
	}
	if status != 400 {
		t.Fatalf("status = %d, want 400 model_not_served", status)
	}
	if !strings.Contains(refusal.Message, "nope-1") {
		t.Fatalf("refusal message lost the model name: %q", refusal.Message)
	}
}

func TestParseChatRejectsMalformed(t *testing.T) {
	if _, err := ParseChat(map[string]any{"model": "m"}, map[string]string{}); err == nil {
		t.Fatal("missing messages must fail the parse")
	}
	// A valid minimal request still parses.
	if _, err := ParseChat(map[string]any{
		"model":    "m",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}, map[string]string{}); err != nil {
		t.Fatalf("valid parse refused: %v", err)
	}
}

var _ = contracts.CanonicalRequest{}

func TestNewRegistryShipsTheProviderCooldownGate(t *testing.T) {
	registry := NewRegistry(nil, nil, "")
	if registry.Cooldowns == nil {
		t.Fatal("registry has no cooldown gate")
	}
	if got := registry.CoolingSnapshot(); len(got) != 0 {
		t.Fatalf("fresh gate snapshot = %v", got)
	}
	seconds := 60.0
	registry.Cooldowns.Mark("p1", scheduler.FailureDecision{Action: "cooldown", Code: "rate_limited", CooldownSeconds: &seconds}, nil, "")
	if got := registry.CoolingSnapshot(); got["p1"] == "" {
		t.Fatalf("armed cooldown missing from snapshot: %v", got)
	}
}

func TestProviderIDsListsEveryConfiguredProvider(t *testing.T) {
	registry := NewRegistry([]providers.ProviderConfig{
		{ID: "p1", Platform: "p1", Enabled: true},
		{ID: "p2", Platform: "p2", Enabled: false},
	}, nil, "")
	ids := registry.ProviderIDs()
	if len(ids) != 2 || ids[0] != "p1" || ids[1] != "p2" {
		t.Fatalf("provider ids = %v", ids)
	}
}
