package httpd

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
	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/service"
)

const grokPoolWall = `{"code":"subscription:free-usage-exhausted","error":"You've used all the included free usage for model grok-4.7 for now. Usage resets over a rolling 24-hour window"}`

func grokPoolSSE(text string) string {
	return "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"" + text + "\"}\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n"
}

// grokHTTPUpstream answers by login (x-userid), each login consuming its own
// scripted replies in order.
type grokHTTPUpstream struct {
	mu     sync.Mutex
	script map[string][]upstreamReply
	used   map[string]int
	calls  int
	auth   []string
}

func (g *grokHTTPUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	g.calls++
	g.auth = append(g.auth, r.Header.Get("Authorization"))
	user := r.Header.Get("x-userid")
	answers := g.script[user]
	reply := upstreamReply{status: 200, body: grokPoolSSE("hi")}
	if len(answers) > 0 {
		index := g.used[user]
		if index >= len(answers) {
			index = len(answers) - 1
		}
		g.used[user] = index + 1
		reply = answers[index]
	}
	g.mu.Unlock()
	for key, value := range reply.headers {
		w.Header().Set(key, value)
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(reply.status)
	_, _ = w.Write([]byte(reply.body))
}

// grokPoolServer builds a real httpd Server whose only provider is a
// grok-native pool over two file-backed logins (uid-1, uid-2) pointing at a
// local scripted upstream. quotaTTL is the provider's quota_ttl_seconds.
func grokPoolServer(t *testing.T, script map[string][]upstreamReply, quotaTTL float64) (*Server, *grokHTTPUpstream, string) {
	t.Helper()
	soon := float64(time.Now().Add(2 * time.Hour).Unix())
	return grokPoolServerRows(t, map[string]any{
		"uid-1": map[string]any{"access_token": "at-1", "refresh_token": "rt-1", "user_id": "uid-1", "enabled": true, "expires_at": soon},
		"uid-2": map[string]any{"access_token": "at-2", "refresh_token": "rt-2", "user_id": "uid-2", "enabled": true, "expires_at": soon},
	}, script, quotaTTL)
}

func grokPoolServerRows(t *testing.T, rows map[string]any, script map[string][]upstreamReply, quotaTTL float64) (*Server, *grokHTTPUpstream, string) {
	t.Helper()
	upstream := &grokHTTPUpstream{script: script, used: map[string]int{}, auth: []string{}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	previous := grok.BaseURL
	grok.BaseURL = server.URL
	t.Cleanup(func() { grok.BaseURL = previous })
	stateDir := t.TempDir()
	stateFile := filepath.Join(t.TempDir(), "grok", "state.json")
	raw, err := json.Marshal(map[string]any{"accounts": rows})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(stateFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stateFile, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TF_GROK_STATE", stateFile)
	t.Setenv("TF_GROK_BUNDLE", "")
	config := providers.ProviderConfig{
		ID: "grok-http", Platform: "grok", Realm: "intl", Kind: "grok-native",
		BaseURL: server.URL, Models: []string{"grok-4.7"}, Enabled: true,
		MaxRPM: 30, TimeoutSeconds: 5, HealthPath: "/health", QuotaTTLSeconds: quotaTTL,
	}
	config.Normalise()
	registry := service.NewRegistry([]providers.ProviderConfig{config}, nil, stateDir)
	registry.RetrySleep = func(float64) {}
	t.Cleanup(service.ResetNativeRenewalPools)
	previousWait := service.GrokPoolWait
	service.GrokPoolWait = func(float64) {}
	t.Cleanup(func() { service.GrokPoolWait = previousWait })
	srv := &Server{
		Config: Config{
			ModelsDir:     filepath.Join(t.TempDir(), "catalog"),
			ProvidersFile: "unused.toml",
			Backend:       "go",
		},
		Registry: registry,
	}
	return srv, upstream, stateFile
}

func postGrokChat(t *testing.T, srv *Server) *httptest.ResponseRecorder {
	t.Helper()
	return postChat(t, srv, []byte(`{"model":"grok-4.7","messages":[{"role":"user","content":"hi"}],"stream":true}`))
}

func (g *grokHTTPUpstream) snapshot() (int, []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls, append([]string{}, g.auth...)
}

// TestGrokHTTPPoolWallRotatesInsideTheTurnAndAnswersSSE drives the real HTTP
// handler: the first seat answers the free-usage wall, the same request is
// then served by the sibling as a normal 200 SSE stream, and the walled row
// is parked in the state file.
func TestGrokHTTPPoolWallRotatesInsideTheTurnAndAnswersSSE(t *testing.T) {
	srv, upstream, stateFile := grokPoolServer(t, map[string][]upstreamReply{
		"uid-1": {{status: 429, body: grokPoolWall}},
		"uid-2": {{status: 200, body: grokPoolSSE("served-by-sibling")}},
	}, 0)
	rec := postGrokChat(t, srv)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content-type = %q", ct)
	}
	if !strings.Contains(rec.Body.String(), "served-by-sibling") {
		t.Fatalf("body = %s", rec.Body.String())
	}
	calls, auth := upstream.snapshot()
	if calls != 2 || len(auth) != 2 || auth[0] != "Bearer at-1" || auth[1] != "Bearer at-2" {
		t.Fatalf("upstream calls=%d bearers=%v", calls, auth)
	}
	rows := grok.NewPool(stateFile).Accounts()
	byUID := map[string]grok.Account{}
	for _, row := range rows {
		byUID[row.UID] = row
	}
	if byUID["uid-1"].QuotaPausedUntil <= float64(time.Now().Unix()) {
		t.Fatalf("uid-1 not parked on disk: %+v", byUID["uid-1"])
	}
	if byUID["uid-2"].QuotaPausedUntil != 0 {
		t.Fatalf("uid-2 must stay clean: %+v", byUID["uid-2"])
	}
}

// TestGrokHTTPPoolLastWallAnswers402QuotaError pins the final envelope when
// every login hits the wall in the same turn: HTTP 402, code quota_exhausted,
// type quota_error, the classifying message, no Retry-After, no SSE body.
func TestGrokHTTPPoolLastWallAnswers402QuotaError(t *testing.T) {
	srv, upstream, stateFile := grokPoolServer(t, map[string][]upstreamReply{
		"uid-1": {{status: 429, body: grokPoolWall}},
		"uid-2": {{status: 429, body: grokPoolWall}},
	}, 0)
	rec := postGrokChat(t, srv)
	if rec.Code != http.StatusPaymentRequired {
		t.Fatalf("status = %d, want 402; body=%s", rec.Code, rec.Body.String())
	}
	if strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("a pre-stream wall must not be an SSE body: %q", rec.Header().Get("Content-Type"))
	}
	if _, present := rec.Header()["Retry-After"]; present {
		t.Fatalf("the last wall carries no Retry-After header: %v", rec.Header())
	}
	envelope := decodeErrorEnvelope(t, rec)
	errObj, _ := envelope["error"].(map[string]any)
	if errObj == nil {
		t.Fatalf("envelope: %s", rec.Body.String())
	}
	if errObj["code"] != "quota_exhausted" || errObj["type"] != "quota_error" {
		t.Fatalf("error object: %v", errObj)
	}
	message, _ := errObj["message"].(string)
	if !strings.HasPrefix(message, `grok HTTP 429: {"code":"subscription:free-usage-exhausted"`) {
		t.Fatalf("message: %q", message)
	}
	if calls, _ := upstream.snapshot(); calls != 2 {
		t.Fatalf("upstream calls = %d, want 2 (no route retry on a budget wall)", calls)
	}
	for _, row := range grok.NewPool(stateFile).Accounts() {
		if row.QuotaPausedUntil <= float64(time.Now().Unix()) {
			t.Fatalf("%s not parked: %+v", row.UID, row)
		}
	}
}

// TestGrokHTTPPoolAllPausedAnswers429WithRetryAfter pins the pool-level
// refusal for a later turn while every ready login is parked: HTTP 429,
// code quota_exhausted, type rate_limit_error, Retry-After = whole seconds
// until the earliest reopen, no upstream call.
func TestGrokHTTPPoolAllPausedAnswers429WithRetryAfter(t *testing.T) {
	srv, upstream, _ := grokPoolServer(t, map[string][]upstreamReply{}, 0)
	// First drive both logins into the wall with one request...
	upstream.script = map[string][]upstreamReply{
		"uid-1": {{status: 429, body: grokPoolWall}},
		"uid-2": {{status: 429, body: grokPoolWall}},
	}
	first := postGrokChat(t, srv)
	if first.Code != http.StatusPaymentRequired {
		t.Fatalf("first status = %d body=%s", first.Code, first.Body.String())
	}
	before, _ := upstream.snapshot()
	// ...then the next request finds the whole pool walled.
	rec := postGrokChat(t, srv)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429; body=%s", rec.Code, rec.Body.String())
	}
	if strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("a pool refusal must be a JSON error, got %q", rec.Header().Get("Content-Type"))
	}
	if _, present := rec.Header()["Retry-After"]; !present {
		t.Fatalf("Retry-After missing: %v", rec.Header())
	}
	envelope := decodeErrorEnvelope(t, rec)
	errObj, _ := envelope["error"].(map[string]any)
	if errObj == nil || errObj["code"] != "quota_exhausted" || errObj["type"] != "rate_limit_error" {
		t.Fatalf("error object: %v", errObj)
	}
	message, _ := errObj["message"].(string)
	if !strings.Contains(message, "every grok account's free usage is exhausted") || !strings.Contains(message, "reopens around") {
		t.Fatalf("message: %q", message)
	}
	if after, _ := upstream.snapshot(); after != before {
		t.Fatalf("a walled pool must not call upstream again: before=%d after=%d", before, after)
	}
}

// TestGrokHTTPPoolNothingReadyAnswers503NoCapacity pins the empty-pool
// refusal: HTTP 503, code no_capacity, type server_error, no Retry-After.
func TestGrokHTTPPoolNothingReadyAnswers503NoCapacity(t *testing.T) {
	srv, upstream, _ := grokPoolServerRows(t, map[string]any{
		"off":   map[string]any{"access_token": "at-off", "enabled": false},
		"empty": map[string]any{"enabled": true},
	}, map[string][]upstreamReply{}, 0)
	rec := postGrokChat(t, srv)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body=%s", rec.Code, rec.Body.String())
	}
	if _, present := rec.Header()["Retry-After"]; present {
		t.Fatalf("a 503 no_capacity must not carry Retry-After: %v", rec.Header())
	}
	envelope := decodeErrorEnvelope(t, rec)
	errObj, _ := envelope["error"].(map[string]any)
	if errObj == nil || errObj["code"] != "no_capacity" || errObj["type"] != "server_error" {
		t.Fatalf("error object: %v", errObj)
	}
	if errObj["message"] != "no grok account available" {
		t.Fatalf("message: %v", errObj["message"])
	}
	if calls, _ := upstream.snapshot(); calls != 0 {
		t.Fatalf("upstream calls = %d, want 0", calls)
	}
}

// With quota_ttl_seconds the parked login's guard record is written to
// <state dir>/guards.json, so the wall outlives the 30 min probe horizon.
func TestGrokHTTPPoolGuardTTLWritesGuardsJSON(t *testing.T) {
	srv, upstream, _ := grokPoolServer(t, map[string][]upstreamReply{
		"uid-1": {{status: 429, body: grokPoolWall}},
		"uid-2": {{status: 200, body: grokPoolSSE("ttl-ok")}},
	}, 86400)
	rec := postGrokChat(t, srv)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "ttl-ok") {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	guardsRaw, err := os.ReadFile(filepath.Join(srv.Registry.StateDir, "guards.json"))
	if err != nil {
		t.Fatalf("guards.json not written into the registry state dir: %v", err)
	}
	raw := string(guardsRaw)
	for _, needle := range []string{`"grok:intl:uid-1"`, `"remaining": 0`, `"unit": "usd"`} {
		if !strings.Contains(raw, needle) {
			t.Fatalf("guards.json missing %q:\n%s", needle, raw)
		}
	}
	if calls, _ := upstream.snapshot(); calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
}
