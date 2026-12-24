// Package service — P8 workbuddy-native dispatch tests: the kind is
// recognised, the pool loads the account store, the turn goes through the
// injected transport and the writer emits chat.completion frames.
package service

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/core/render"
)

// fakeChatTransport answers one chat turn with the SSE body.
type fakeChatTransport struct {
	calls int
	body  []byte
	last  string
}

func (f *fakeChatTransport) Do(method, url string, headers map[string]string, body []byte) (*workbuddy.ChatResponse, error) {
	f.calls++
	f.last = string(body)
	return &workbuddy.ChatResponse{StatusCode: 200, Body: f.body}, nil
}

func workbuddyProvider(id string) providers.ProviderConfig {
	provider := providers.ProviderConfig{
		ID: id, Platform: "workbuddy", Realm: "intl", Kind: "workbuddy-native",
		BaseURL: "https://www.workbuddy.ai", Enabled: true,
		Models: []string{"*"}, MaxRPM: 30, TimeoutSeconds: 120,
	}
	provider.Normalise()
	return provider
}

// writeWorkbuddyStore seeds an account store directory with one plaintext
// account file and returns the directory.
func writeWorkbuddyStore(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "data", "workbuddy", "accounts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	account := map[string]any{
		"uid": "acct-1", "domain": "www.workbuddy.ai", "realm": "intl",
		"accessToken": "tok", "expiresAt": 0, "enabled": true,
	}
	raw, _ := json.Marshal(account)
	if err := os.WriteFile(filepath.Join(dir, "acct-1.json"), raw, 0o644); err != nil {
		t.Fatalf("write account: %v", err)
	}
	t.Setenv("TF_WORKBUDDY_ACCOUNTS", dir)
	t.Setenv("APIHUB_WORKBUDDY_ACCOUNTS", "")
	return dir
}

func TestWorkbuddyNativeKindResolvesWithoutASidecarClient(t *testing.T) {
	provider := workbuddyProvider("wb-intl")
	registry := NewRegistry([]providers.ProviderConfig{provider}, nil, "")
	got, client := registry.Resolve("deepseek-v4.1-flash")
	if got == nil || got.Kind != "workbuddy-native" {
		t.Fatalf("resolve = %+v", got)
	}
	if client != nil {
		t.Fatal("a native kind must not fabricate a sidecar client")
	}
}

func TestForwardWorkbuddyStreamsThroughThePool(t *testing.T) {
	writeWorkbuddyStore(t)
	ResetWorkbuddyPools()
	transport := &fakeChatTransport{body: []byte("data: {\"choices\":[{\"delta\":{\"content\":\"wb\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n")}
	WorkbuddyChatTransport["wb-intl"] = transport
	t.Cleanup(func() { delete(WorkbuddyChatTransport, "wb-intl"); ResetWorkbuddyPools() })

	provider := workbuddyProvider("wb-intl")
	registry := NewRegistry([]providers.ProviderConfig{provider}, nil, t.TempDir())
	parsed, err := ParseChat(map[string]any{
		"model":    "deepseek-v4.1-flash",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"stream":   true,
	}, map[string]string{})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	var frames strings.Builder
	status, upstreamErr := registry.Forward(parsed, "deepseek-v4.1-flash", func(frame string) error {
		frames.WriteString(frame)
		return nil
	})
	if upstreamErr != nil || status != 0 {
		t.Fatalf("Forward = %d %v", status, upstreamErr)
	}
	if transport.calls != 1 {
		t.Fatalf("transport calls = %d, want 1", transport.calls)
	}
	if !strings.Contains(transport.last, `"model":"deepseek-v4.1-flash"`) {
		t.Fatalf("body model missing: %s", transport.last)
	}
	if !strings.Contains(transport.last, `"stream_options":{"include_usage":true}`) {
		t.Fatalf("stream_options missing: %s", transport.last)
	}
	out := frames.String()
	if !strings.Contains(out, `"content":"wb"`) {
		t.Fatalf("text delta lost: %s", out)
	}
	if !strings.Contains(out, "data: [DONE]") {
		t.Fatalf("terminator lost: %s", out)
	}
	if !strings.Contains(out, "chat.completion.chunk") {
		t.Fatalf("announcement chunk lost: %s", out)
	}
}

func TestForwardWorkbuddyNoAccountIs503(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "data", "workbuddy", "accounts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	t.Setenv("TF_WORKBUDDY_ACCOUNTS", dir)
	t.Setenv("APIHUB_WORKBUDDY_ACCOUNTS", "")
	ResetWorkbuddyPools()
	provider := workbuddyProvider("wb-empty")
	registry := NewRegistry([]providers.ProviderConfig{provider}, nil, "")
	parsed := contracts.CanonicalRequest{
		Model:    "deepseek-v4.1-flash",
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strPtrS("hi")}},
		Stream:   true,
	}
	status, upstreamErr := registry.Forward(parsed, "deepseek-v4.1-flash", func(string) error { return nil })
	if upstreamErr == nil || status != 503 {
		t.Fatalf("empty pool = %d %v, want 503 no capacity", status, upstreamErr)
	}
}

func TestForwardWorkbuddyFailureStatusComesFromTheDecision(t *testing.T) {
	writeWorkbuddyStore(t)
	ResetWorkbuddyPools()
	transport := &fakeChatTransport{body: nil}
	WorkbuddyChatTransport["wb-fail"] = &failingChatTransport{}
	t.Cleanup(func() { delete(WorkbuddyChatTransport, "wb-fail"); ResetWorkbuddyPools() })
	_ = transport
	provider := workbuddyProvider("wb-fail")
	registry := NewRegistry([]providers.ProviderConfig{provider}, nil, "")
	parsed := contracts.CanonicalRequest{
		Model:    "deepseek-v4.1-flash",
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strPtrS("hi")}},
		Stream:   true,
	}
	status, upstreamErr := registry.Forward(parsed, "deepseek-v4.1-flash", func(string) error { return nil })
	if upstreamErr == nil || status != 403 {
		t.Fatalf("ban status = %d %v, want 403", status, upstreamErr)
	}
}

// failingChatTransport answers 403 / 11140 (a ban): the classifier turns it
// into a disable+ban verdict, the pool has no other account and the turn
// surfaces the decision's HTTP status.
type failingChatTransport struct{}

func (f *failingChatTransport) Do(method, url string, headers map[string]string, body []byte) (*workbuddy.ChatResponse, error) {
	return &workbuddy.ChatResponse{StatusCode: 403, Body: []byte(`{"code":11140,"message":"banned"}`)}, nil
}

func strPtrS(text string) *string { return &text }

var _ = render.NewChatStreamWriter
