package service

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/grok"
	"github.com/xincen0725/token-freedom/internal/core/egress"
	"github.com/xincen0725/token-freedom/internal/core/providers"
)

// grokExitProxy is a minimal forward proxy that records every tunnelled
// target and answers each one with a fixed response. It is a plain HTTP
// proxy endpoint: Go's net/http sends an absolute-URI request for an http
// target through it.
type grokExitProxy struct {
	mu      sync.Mutex
	targets []string
	body    string
	server  *httptest.Server
}

func newGrokExitProxy(t *testing.T, body string) *grokExitProxy {
	t.Helper()
	proxy := &grokExitProxy{body: body}
	proxy.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxy.mu.Lock()
		proxy.targets = append(proxy.targets, r.Method+" "+r.URL.String())
		proxy.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		_, _ = w.Write([]byte(proxy.body))
	}))
	t.Cleanup(proxy.server.Close)
	return proxy
}

func (p *grokExitProxy) seen() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string{}, p.targets...)
}

func grokExitState(t *testing.T, rows map[string]any) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "grok", "state.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"accounts": rows})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func liveGrokRow(uid, access, refresh, proxy string) map[string]any {
	row := map[string]any{
		"access_token": access, "refresh_token": refresh, "user_id": uid, "enabled": true,
		"expires_at": float64(time.Now().Add(2 * time.Hour).Unix()),
	}
	if proxy != "" {
		row["proxy"] = proxy
	}
	return row
}

// withGrokEgress installs an exit pool for one test and restores the global.
func withGrokEgress(t *testing.T, pool *egress.Pool) {
	t.Helper()
	previous := GrokEgress
	GrokEgress = pool
	t.Cleanup(func() { GrokEgress = previous })
}

func grokExitPoolFor(t *testing.T, specs ...egress.EgressSpec) *egress.Pool {
	t.Helper()
	pool := egress.NewPool()
	for _, spec := range specs {
		if err := pool.AddSpec(spec); err != nil {
			t.Fatalf("add %s: %v", spec.ID, err)
		}
	}
	return pool
}

func TestGrokRouteChatLeavesThroughAccountProxyAndDeadEndpointFailsAsTransport(t *testing.T) {
	proxy := newGrokExitProxy(t, grokSSEBody("via-account-proxy"))
	statePath := grokExitState(t, map[string]any{
		"uid-proxy": liveGrokRow("uid-proxy", "at-1", "rt-1", proxy.server.URL),
	})
	t.Setenv("TF_GROK_STATE", statePath)
	t.Setenv("TF_GROK_BUNDLE", "")
	registry := grokPoolRegistry(t, "grok-exit-chat", "http://127.0.0.1:1")
	previousBase := grok.BaseURL
	grok.BaseURL = "http://127.0.0.1:1/v1"
	t.Cleanup(func() { grok.BaseURL = previousBase })
	status, err, frames := forwardNative(t, registry, "grok-4.7", "grok-4.7")
	if err != nil {
		t.Fatalf("turn: status=%d err=%v frames=%q", status, err, frames)
	}
	if !strings.Contains(frames, "via-account-proxy") {
		t.Fatalf("frames: %q", frames)
	}
	seen := proxy.seen()
	if len(seen) != 1 || seen[0] != "POST http://127.0.0.1:1/v1/responses" {
		t.Fatalf("proxy saw: %v", seen)
	}
}

func TestGrokRouteRenewalUsesSiblingExitWhenOwnProxyIsAbsent(t *testing.T) {
	proxy := newGrokExitProxy(t, `{"access_token":"fresh-at","refresh_token":"rt-new","expires_in":3600}`)
	statePath := grokExitState(t, map[string]any{
		"uid-exit":   liveGrokRow("uid-exit", "at-exit", "rt-exit", proxy.server.URL),
		"uid-nobind": liveGrokRow("uid-nobind", "at-nobind", "rt-nobind", ""),
	})
	t.Setenv("TF_GROK_STATE", statePath)
	t.Setenv("TF_GROK_BUNDLE", "")
	registry := grokPoolRegistry(t, "grok-exit-renew", "http://127.0.0.1:1")
	pointTokenURL(t, "http://127.0.0.1:1/oauth2/token")
	dispatcher := registry.grokDispatcher(&registry.Config[0])
	if dispatcher == nil {
		t.Fatal("dispatcher missing")
	}
	var target *grok.Account
	for _, account := range dispatcher.Accounts() {
		if account.UID == "uid-nobind" {
			target = account
		}
	}
	if target == nil {
		t.Fatal("row uid-nobind missing")
	}
	// The renewal of the proxy-less row inherits the sibling's exit.
	if exit := dispatcher.ExitFor(target); exit.Proxy != proxy.server.URL {
		t.Fatalf("ExitFor = %+v", exit)
	}
	exchanger := dispatcher.ExchangerFor(target)
	if exchanger == nil {
		t.Fatal("no production exchanger wired")
	}
	result, exchangeErr := exchanger.Exchange(map[string]string{"grant_type": "refresh_token", "refresh_token": "rt-nobind"})
	if exchangeErr != nil {
		t.Fatalf("exchange through sibling exit: %v", exchangeErr)
	}
	if result.StatusCode != 200 || result.Payload["access_token"] != "fresh-at" {
		t.Fatalf("result: %+v", result)
	}
	seen := proxy.seen()
	if len(seen) != 1 || seen[0] != "POST http://127.0.0.1:1/oauth2/token" {
		t.Fatalf("token exchange did not leave through the sibling exit: %v", seen)
	}
}

// pointTokenURL redirects the production OAuth exchanger for one test.
func pointTokenURL(t *testing.T, target string) {
	t.Helper()
	previous := grok.OIDCTokenURL
	grok.OIDCTokenURL = target
	t.Cleanup(func() { grok.OIDCTokenURL = previous })
}

func TestGrokRouteRenewalUsesProviderSlotAndFirstSlotFallback(t *testing.T) {
	proxy := newGrokExitProxy(t, `{"access_token":"fresh-slot","refresh_token":"rt-2","expires_in":3600}`)
	statePath := grokExitState(t, map[string]any{
		"uid-solo": liveGrokRow("uid-solo", "at-solo", "rt-solo", ""),
	})
	t.Setenv("TF_GROK_STATE", statePath)
	t.Setenv("TF_GROK_BUNDLE", "")
	pool := grokExitPoolFor(t,
		egressSpecForTest(t, "off", "http://127.0.0.1:1", egress.WithEnabled(false)),
		egressSpecForTest(t, "hk", proxy.server.URL, nil),
	)
	withGrokEgress(t, pool)
	pointTokenURL(t, "http://127.0.0.1:1/oauth2/token")
	registry := grokPoolRegistry(t, "grok-exit-provider", "http://127.0.0.1:1")
	config := registry.Config[0]
	config.EgressID = "dead-slot-name"
	registry.Config[0] = config
	dispatcher := registry.grokDispatcher(&registry.Config[0])
	if dispatcher == nil {
		t.Fatal("dispatcher missing")
	}
	rows := dispatcher.Accounts()
	if len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
	// Dead provider slot degrades to the first live slot, never to direct.
	if exit := dispatcher.ExitFor(rows[0]); exit.Proxy != proxy.server.URL {
		t.Fatalf("ExitFor with dead provider slot = %+v", exit)
	}
	result, err := dispatcher.ExchangerFor(rows[0]).Exchange(map[string]string{"grant_type": "refresh_token", "refresh_token": "rt-solo"})
	if err != nil || result.StatusCode != 200 {
		t.Fatalf("exchange: %v %+v", err, result)
	}
	if seen := proxy.seen(); len(seen) != 1 {
		t.Fatalf("provider exit not used: %v", seen)
	}
}

func egressSpecForTest(t *testing.T, id, proxy string, opt egress.SpecOption) egress.EgressSpec {
	t.Helper()
	opts := []egress.SpecOption{}
	if opt != nil {
		opts = append(opts, opt)
	}
	spec, err := egress.NewSpec(id, proxy, "", opts...)
	if err != nil {
		t.Fatalf("spec %s: %v", id, err)
	}
	return spec
}

func TestGrokBundleChatLeavesThroughProviderProxy(t *testing.T) {
	proxy := newGrokExitProxy(t, grokSSEBody("bundle-via-provider"))
	t.Setenv("TF_GROK_BUNDLE", `{"access_token":"bundle-token","agent_id":"agent-1"}`)
	t.Setenv("TF_GROK_STATE", "")
	t.Setenv("APIHUB_DATA_DIR", t.TempDir())
	registry := NewRegistry([]providers.ProviderConfig{grokProviderConfig("grok-exit-bundle", "http://127.0.0.1:1", "grok-4.7")}, nil, t.TempDir())
	registry.RetrySleep = func(float64) {}
	registry.Config[0].Proxy = proxy.server.URL
	t.Cleanup(ResetNativeRenewalPools)
	previousBase := grok.BaseURL
	grok.BaseURL = "http://127.0.0.1:1/v1"
	t.Cleanup(func() { grok.BaseURL = previousBase })
	status, err, frames := forwardNative(t, registry, "grok-4.7", "grok-4.7")
	if err != nil {
		t.Fatalf("turn: status=%d err=%v frames=%q", status, err, frames)
	}
	if !strings.Contains(frames, "bundle-via-provider") {
		t.Fatalf("frames: %q", frames)
	}
	if seen := proxy.seen(); len(seen) != 1 || seen[0] != "POST http://127.0.0.1:1/v1/responses" {
		t.Fatalf("proxy saw: %v", seen)
	}
}
