package service

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/grok"
	"github.com/xincen0725/token-freedom/internal/core/providers"
)

func grokProviderConfig(id, base, model string) providers.ProviderConfig {
	config := providers.ProviderConfig{
		ID: id, Platform: "grok", Realm: "intl", Kind: "grok-native", BaseURL: base,
		Models: []string{model}, Enabled: true, MaxRPM: 30, TimeoutSeconds: 5, HealthPath: "/health",
	}
	config.Normalise()
	return config
}

func pointGrokAt(t *testing.T, server *httptest.Server) {
	t.Helper()
	previous := grok.BaseURL
	grok.BaseURL = server.URL
	t.Cleanup(func() { grok.BaseURL = previous })
}

func grokSSEBody(text string) string {
	return "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"" + text + "\"}\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n"
}

func writeGrokState(t *testing.T, rows map[string]any) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "grok", "state.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(mustJSON(t, rows)), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestGrokRoute401RenewsReplaysAndPersistsTheRotation drives the whole
// gateway path for grok: a file-backed login whose access token was refused
// upstream. The turn spends one free same-token replay, then one refresh,
// replays with the fresh bearer and serves the text; the rotated pair lands
// in state.json for the next process.
func TestGrokRoute401RenewsReplaysAndPersistsTheRotation(t *testing.T) {
	upstream := &nativeScripted{replies: []nativeReply{
		{status: 401, body: `{"error":"invalid api key"}`},
		{status: 401, body: `{"error":"invalid api key"}`},
		{status: 200, body: grokSSEBody("grok-renewed-ok")},
	}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	pointGrokAt(t, server)
	statePath := writeGrokState(t, map[string]any{"accounts": map[string]any{
		"acct-grok-1": map[string]any{"access_token": "at-old", "refresh_token": "rt-old", "enabled": true, "expires_at": float64(time.Now().Add(2 * time.Hour).Unix())},
	}})
	t.Setenv("TF_GROK_STATE", statePath)
	t.Setenv("TF_GROK_BUNDLE", "")
	exchanges := 0
	var mu sync.Mutex
	previous := GrokRenewExchanger["grok-route-test"]
	GrokRenewExchanger["grok-route-test"] = grokExchangerFunc(func(form map[string]string) (*grok.ExchangeResult, error) {
		mu.Lock()
		exchanges++
		mu.Unlock()
		if form["grant_type"] != "refresh_token" || form["refresh_token"] != "rt-old" {
			t.Errorf("refresh form: %v", form)
		}
		return &grok.ExchangeResult{StatusCode: 200, Payload: map[string]any{"access_token": "fresh-at", "refresh_token": "rt-new", "expires_in": 3600}}, nil
	})
	t.Cleanup(func() { GrokRenewExchanger["grok-route-test"] = previous })
	registry := NewRegistry([]providers.ProviderConfig{grokProviderConfig("grok-route-test", server.URL, "grok-4.7")}, nil, t.TempDir())
	registry.RetrySleep = func(float64) {}
	t.Cleanup(ResetNativeRenewalPools)

	status, err, frames := forwardNative(t, registry, "grok-4.7", "grok-4.7")
	if err != nil {
		t.Fatalf("route after renewal: %v (status %d frames %q)", err, status, frames)
	}
	if !strings.Contains(frames, "grok-renewed-ok") {
		t.Fatalf("frames: %q", frames)
	}
	if upstream.count() != 3 {
		t.Fatalf("upstream calls = %d, want 3 (401, free replay, fresh replay)", upstream.count())
	}
	if auth := upstream.lastReq.Header.Get("Authorization"); auth != "Bearer fresh-at" {
		t.Fatalf("replay bearer = %q, want Bearer fresh-at", auth)
	}
	if exchanges != 1 {
		t.Fatalf("exchanges = %d, want 1", exchanges)
	}
	persisted := grok.NewPool(statePath).Accounts()
	if len(persisted) != 1 || persisted[0].AccessToken != "fresh-at" || persisted[0].RefreshToken != "rt-new" || persisted[0].RefreshRevoked {
		t.Fatalf("persisted row: %+v", persisted)
	}
	if rows := grok.NewPool(statePath).Accounts(); rows[0].ExpiresAt <= float64(time.Now().Unix()) {
		t.Fatalf("persisted expiry not refreshed: %v", rows[0].ExpiresAt)
	}
}

// TestGrokRouteDeadRefreshTokenSurfacesAuthExpiredWithoutRouteRetry pins
// the final envelope when the refresh token is dead: after the free replay
// and the failed refresh the turn stops with 401 auth_expired, the router
// does not retry it, and the revocation verdict is persisted so a new
// process does not probe the dead token again.
func TestGrokRouteDeadRefreshTokenSurfacesAuthExpiredWithoutRouteRetry(t *testing.T) {
	upstream := &nativeScripted{replies: []nativeReply{{status: 401, body: `{"error":"invalid api key"}`}}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	pointGrokAt(t, server)
	statePath := writeGrokState(t, map[string]any{"accounts": map[string]any{
		"acct-grok-dead": map[string]any{"access_token": "at-old", "refresh_token": "rt-dead", "enabled": true, "expires_at": float64(time.Now().Add(2 * time.Hour).Unix())},
	}})
	t.Setenv("TF_GROK_STATE", statePath)
	t.Setenv("TF_GROK_BUNDLE", "")
	exchanges := 0
	previous := GrokRenewExchanger["grok-dead-test"]
	GrokRenewExchanger["grok-dead-test"] = grokExchangerFunc(func(form map[string]string) (*grok.ExchangeResult, error) {
		exchanges++
		return &grok.ExchangeResult{StatusCode: 400, Body: []byte(`{"error":"invalid_grant","error_description":"refresh token revoked"}`)}, nil
	})
	t.Cleanup(func() { GrokRenewExchanger["grok-dead-test"] = previous })
	registry := NewRegistry([]providers.ProviderConfig{grokProviderConfig("grok-dead-test", server.URL, "grok-4.7")}, nil, t.TempDir())
	registry.RetrySleep = func(float64) {}
	t.Cleanup(ResetNativeRenewalPools)
	status, err, frames := forwardNative(t, registry, "grok-4.7", "grok-4.7")
	if err == nil || frames != "" {
		t.Fatalf("expected pre-stream failure; status=%d frames=%q err=%v", status, frames, err)
	}
	presented := PresentError(err)
	if presented.Status != 401 || presented.Code != "auth_expired" || presented.Type != "authentication_error" {
		t.Fatalf("presented %d/%s/%s (%s)", presented.Status, presented.Code, presented.Type, presented.Message)
	}
	wantMessage := `grok HTTP 401: {"error":"invalid_grant","error_description":"refresh token revoked"}`
	if presented.Message != wantMessage {
		t.Fatalf("message:\n got %q\nwant %q", presented.Message, wantMessage)
	}
	if upstream.count() != 2 {
		t.Fatalf("upstream calls = %d, want 2 (401 + one free replay, no third request after failed refresh)", upstream.count())
	}
	if exchanges != 1 {
		t.Fatalf("exchanges = %d, want 1", exchanges)
	}
	rows := grok.NewPool(statePath).Accounts()
	if len(rows) != 1 || !rows[0].RefreshRevoked || rows[0].RefreshRevokedAt == 0 || rows[0].RefreshError == "" || rows[0].RefreshToken != "rt-dead" {
		t.Fatalf("verdict not persisted: %+v", rows)
	}
	// A second route with a fresh Registry inside the cool-off does not
	// exchange again and does not resurrect the dead login.
	ResetNativeRenewalPools()
	registry2 := NewRegistry([]providers.ProviderConfig{grokProviderConfig("grok-dead-test", server.URL, "grok-4.7")}, nil, t.TempDir())
	registry2.RetrySleep = func(float64) {}
	_, err2, _ := forwardNative(t, registry2, "grok-4.7", "grok-4.7")
	if err2 == nil {
		t.Fatal("dead login must not serve")
	}
	if exchanges != 1 {
		t.Fatalf("fresh registry spent another exchange: %d", exchanges)
	}
}

// TestGrokRoutePreTurnExpiredTokenRenewsBeforeTheOnlyRequest pins the
// pre-turn renewal branch end to end: an account inside the 300 s early
// margin is refreshed before the first upstream call, which carries the
// fresh bearer.
func TestGrokRoutePreTurnExpiredTokenRenewsBeforeTheOnlyRequest(t *testing.T) {
	upstream := &nativeScripted{replies: []nativeReply{{status: 200, body: grokSSEBody("pre-turn-ok")}}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	pointGrokAt(t, server)
	statePath := writeGrokState(t, map[string]any{"accounts": map[string]any{
		"acct-grok-soon": map[string]any{"access_token": "at-dying", "refresh_token": "rt-old", "enabled": true, "expires_at": float64(time.Now().Add(120 * time.Second).Unix())},
	}})
	t.Setenv("TF_GROK_STATE", statePath)
	t.Setenv("TF_GROK_BUNDLE", "")
	exchanges := 0
	previous := GrokRenewExchanger["grok-soon-test"]
	GrokRenewExchanger["grok-soon-test"] = grokExchangerFunc(func(form map[string]string) (*grok.ExchangeResult, error) {
		exchanges++
		return &grok.ExchangeResult{StatusCode: 200, Payload: map[string]any{"access_token": "at-prenew", "refresh_token": "rt-prenew", "expires_in": 3600}}, nil
	})
	t.Cleanup(func() { GrokRenewExchanger["grok-soon-test"] = previous })
	registry := NewRegistry([]providers.ProviderConfig{grokProviderConfig("grok-soon-test", server.URL, "grok-4.7")}, nil, t.TempDir())
	registry.RetrySleep = func(float64) {}
	t.Cleanup(ResetNativeRenewalPools)
	_, err, frames := forwardNative(t, registry, "grok-4.7", "grok-4.7")
	if err != nil || !strings.Contains(frames, "pre-turn-ok") {
		t.Fatalf("err=%v frames=%q", err, frames)
	}
	if exchanges != 1 || upstream.count() != 1 {
		t.Fatalf("exchanges=%d calls=%d, want 1 and 1", exchanges, upstream.count())
	}
	if auth := upstream.lastReq.Header.Get("Authorization"); auth != "Bearer at-prenew" {
		t.Fatalf("bearer: %q", auth)
	}
}

// TestGrokRouteBundleOnlyNeverRenews pins that the TF_GROK_BUNDLE smoke
// credential (no state file) has no renewal path: a 401 is answered by the
// adapter's own single free same-token replay (legacy stream's `for attempt
// in range(2)` runs with or without a refresh token), no refresh is ever
// attempted, and the second 401 surfaces as the classified auth_expired with
// the raw upstream text.
func TestGrokRouteBundleOnlyNeverRenews(t *testing.T) {
	upstream := &nativeScripted{replies: []nativeReply{{status: 401, body: `{"error":"invalid api key"}`}}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	pointGrokAt(t, server)
	t.Setenv("TF_GROK_BUNDLE", `{"access_token":"bundle-token","agent_id":"agent-smoke"}`)
	t.Setenv("TF_GROK_STATE", "")
	t.Setenv("APIHUB_DATA_DIR", t.TempDir())
	previous := GrokRenewExchanger["grok-bundle-test"]
	GrokRenewExchanger["grok-bundle-test"] = grokExchangerFunc(func(form map[string]string) (*grok.ExchangeResult, error) {
		t.Error("bundle-only credential must never reach the token endpoint")
		return nil, errors.New("unexpected exchange")
	})
	t.Cleanup(func() { GrokRenewExchanger["grok-bundle-test"] = previous })
	registry := NewRegistry([]providers.ProviderConfig{grokProviderConfig("grok-bundle-test", server.URL, "grok-4.7")}, nil, t.TempDir())
	registry.RetrySleep = func(float64) {}
	t.Cleanup(ResetNativeRenewalPools)
	_, err, _ := forwardNative(t, registry, "grok-4.7", "grok-4.7")
	if err == nil {
		t.Fatal("401 must surface")
	}
	if presented := PresentError(err); presented.Status != 401 || presented.Code != "auth_expired" {
		t.Fatalf("presented %d/%s (%s)", presented.Status, presented.Code, presented.Message)
	}
	if upstream.count() != 2 {
		t.Fatalf("calls = %d, want 2 (legacy free same-token replay, then surfaced)", upstream.count())
	}
	if auth := upstream.lastReq.Header.Get("Authorization"); auth != "Bearer bundle-token" {
		t.Fatalf("bundle bearer: %q", auth)
	}
}

func TestGrokRoutePreTurnRefreshTransportErrorStillTriesTheOldToken(t *testing.T) {
	upstream := &nativeScripted{replies: []nativeReply{{status: 200, body: grokSSEBody("old-still-works")}}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	pointGrokAt(t, server)
	statePath := writeGrokState(t, map[string]any{"accounts": map[string]any{
		"acct-grok-pty": map[string]any{"access_token": "at-old", "refresh_token": "rt-old", "enabled": true, "expires_at": float64(time.Now().Add(-60 * time.Second).Unix())},
	}})
	t.Setenv("TF_GROK_STATE", statePath)
	t.Setenv("TF_GROK_BUNDLE", "")
	exchanges := 0
	previous := GrokRenewExchanger["grok-pty-test"]
	GrokRenewExchanger["grok-pty-test"] = grokExchangerFunc(func(form map[string]string) (*grok.ExchangeResult, error) {
		exchanges++
		return nil, errors.New("token host unreachable")
	})
	t.Cleanup(func() { GrokRenewExchanger["grok-pty-test"] = previous })
	registry := NewRegistry([]providers.ProviderConfig{grokProviderConfig("grok-pty-test", server.URL, "grok-4.7")}, nil, t.TempDir())
	registry.RetrySleep = func(float64) {}
	t.Cleanup(ResetNativeRenewalPools)
	_, err, frames := forwardNative(t, registry, "grok-4.7", "grok-4.7")
	if err != nil || !strings.Contains(frames, "old-still-works") {
		t.Fatalf("err=%v frames=%q", err, frames)
	}
	if exchanges != 1 {
		t.Fatalf("exchanges = %d, want 1 attempt", exchanges)
	}
	if auth := upstream.lastReq.Header.Get("Authorization"); auth != "Bearer at-old" {
		t.Fatalf("bearer: %q", auth)
	}
	rows := grok.NewPool(statePath).Accounts()
	if rows[0].RefreshRevoked {
		t.Fatalf("transport error must not persist a verdict: %+v", rows[0])
	}
}
