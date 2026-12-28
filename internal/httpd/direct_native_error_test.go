package httpd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/service"
)

// upstreamReply is one scripted answer from a real local HTTP upstream.
type upstreamReply struct {
	status  int
	body    string
	headers map[string]string
}

// scriptedNativeUpstream is a real net/http server standing in for the vibe
// or codearts upstream; the adapter's own HTTP transport talks to it.
type scriptedNativeUpstream struct {
	mu      sync.Mutex
	replies []upstreamReply
	calls   int
}

func (s *scriptedNativeUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	index := s.calls
	s.calls++
	if index >= len(s.replies) {
		index = len(s.replies) - 1
	}
	reply := s.replies[index]
	s.mu.Unlock()
	for key, value := range reply.headers {
		w.Header().Set(key, value)
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(reply.status)
	_, _ = w.Write([]byte(reply.body))
}

func (s *scriptedNativeUpstream) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// nativeServer builds an httpd Server whose only provider is a direct
// (native) adapter aimed at a local scripted upstream, with the route-level
// retry sleeps replaced so tests do not wait.
func nativeServer(t *testing.T, platform, kind, model string, upstream *scriptedNativeUpstream) *Server {
	t.Helper()
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	switch kind {
	case "vibe-native":
		t.Setenv("TF_VIBE_BUNDLE", `{"id_token":"signed","org_id":"org-1","workspace_id":"ws-1"}`)
	case "codearts-native":
		t.Setenv("TF_CODEARTS_BUNDLE", `{"access_key":"ak","secret_key":"sk","security_token":"st"}`)
	}
	config := providers.ProviderConfig{
		ID: platform, Platform: platform, Realm: "intl", Kind: kind,
		BaseURL: server.URL, Models: []string{model}, Enabled: true,
		MaxRPM: 30, TimeoutSeconds: 5, HealthPath: "/health",
	}
	config.Normalise()
	registry := service.NewRegistry([]providers.ProviderConfig{config}, nil, t.TempDir())
	registry.RetrySleep = func(float64) {}
	return &Server{
		Config: Config{
			ModelsDir:     filepath.Join(t.TempDir(), "catalog"),
			ProvidersFile: "unused.toml",
			Backend:       "go",
		},
		Registry: registry,
	}
}

func decodeErrorEnvelope(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var envelope map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("response is not a JSON error document: %v (%s)", err, rec.Body.String())
	}
	return envelope
}

// TestDirectVibePreStreamFailuresBecomeRealHTTPErrors drives the real HTTP
// handler over a real local upstream for the vibe-native route. The legacy
// route pins the final client-visible outcome: api_error_for_event over the
// adapter's classified code and message, never the adapter's own status or
// Retry-After header, and never an SSE body.
func TestDirectVibePreStreamFailuresBecomeRealHTTPErrors(t *testing.T) {
	cases := []struct {
		name           string
		reply          upstreamReply
		wantStatus     int
		wantCode       string
		wantType       string
		wantMessage    string
		wantCalls      int
		wantCooling    bool
		wantContentErr bool
	}{
		{
			name:       "402 budget wall reaches the client as 502 no_capacity",
			reply:      upstreamReply{status: 402, body: `{"code":"model_billing_denied","message":"api_budget is 0"}`},
			wantStatus: 502, wantCode: "no_capacity", wantType: "upstream_error",
			wantMessage: "vibe 402 额度墙（model_billing_denied）：该组织/工作区的 api_budget 为 0，换号或换工作区，改模型无用：api_budget is 0",
			wantCalls:   1, wantCooling: false,
		},
		{
			name:       "401 invalid key reaches the client as 502 invalid_api_key",
			reply:      upstreamReply{status: 401, body: `{"message":"Invalid API Key"}`},
			wantStatus: 502, wantCode: "invalid_api_key", wantType: "upstream_error",
			wantMessage: "vibe 401：若凭据是新刷的，先查 x-external-organization-id / x-external-workspace-id 是否缺失（上游文案会误报成 Invalid API Key）：Invalid API Key",
			wantCalls:   1, wantCooling: false,
		},
		{
			name:       "429 reaches the client as 429 rate_limit_error without an upstream Retry-After",
			reply:      upstreamReply{status: 429, headers: map[string]string{"Retry-After": "17"}, body: `{"message":"slow"}`},
			wantStatus: 429, wantCode: "rate_limited", wantType: "rate_limit_error",
			wantMessage: "vibe 429 限流（completion_rate_limited）：slow",
			wantCalls:   1, wantCooling: true,
		},
		{
			name:       "500 is retried once, then reaches the client as 502 upstream_error",
			reply:      upstreamReply{status: 500, body: `{"message":"boom"}`},
			wantStatus: 502, wantCode: "upstream_error", wantType: "upstream_error",
			wantMessage: "vibe 500：boom",
			wantCalls:   2, wantCooling: true,
		},
		{
			name:       "503 is retried once, then reaches the client as 502 upstream_error",
			reply:      upstreamReply{status: 503, body: `{"message":"overloaded"}`},
			wantStatus: 502, wantCode: "upstream_error", wantType: "upstream_error",
			wantMessage: "vibe 503：overloaded",
			wantCalls:   2, wantCooling: true,
		},
		{
			name:       "404 model name error reaches the client as 400 invalid_request_error",
			reply:      upstreamReply{status: 404, body: `{"message":"no such model"}`},
			wantStatus: 400, wantCode: "invalid_request", wantType: "invalid_request_error",
			wantMessage: "vibe 404 模型名错（invalid_model）：no such model",
			wantCalls:   1, wantCooling: false,
		},
		{
			name:       "403 tier_not_allowed reaches the client as 502 forbidden",
			reply:      upstreamReply{status: 403, body: `{"code":"1910","message":"tier_not_allowed"}`},
			wantStatus: 502, wantCode: "forbidden", wantType: "upstream_error",
			wantMessage: "vibe 403 模型超套餐（tier_not_allowed）：这个号不能调该模型，换模型而不是换号：tier_not_allowed",
			wantCalls:   1, wantCooling: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &scriptedNativeUpstream{replies: []upstreamReply{tc.reply}}
			srv := nativeServer(t, "vibe", "vibe-native", "glm-vibe", upstream)
			rec := postChat(t, srv, []byte(`{"model":"glm-vibe","messages":[{"role":"user","content":"hi"}],"stream":true}`))
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
				t.Fatalf("Content-Type = %q, want JSON error, not an SSE stream", ct)
			}
			if rec.Header().Get("Retry-After") != "" {
				t.Fatalf("upstream Retry-After leaked to the client: %q", rec.Header().Get("Retry-After"))
			}
			body := rec.Body.String()
			if strings.Contains(body, "data:") || strings.Contains(body, "chat.completion.chunk") {
				t.Fatalf("no SSE frames may be written for a pre-stream failure: %s", body)
			}
			envelope, _ := decodeErrorEnvelope(t, rec)["error"].(map[string]any)
			if envelope == nil {
				t.Fatalf("missing error object: %s", body)
			}
			if envelope["code"] != tc.wantCode || envelope["type"] != tc.wantType || envelope["message"] != tc.wantMessage {
				t.Fatalf("envelope = %#v, want code=%s type=%s message=%q", envelope, tc.wantCode, tc.wantType, tc.wantMessage)
			}
			if _, hasParam := envelope["param"]; !hasParam || envelope["param"] != nil {
				t.Fatalf("param must be present and null: %#v", envelope)
			}
			if upstream.count() != tc.wantCalls {
				t.Fatalf("upstream calls = %d, want %d", upstream.count(), tc.wantCalls)
			}
			cooling := srv.Registry.CoolingSnapshot()["vibe"] != ""
			if cooling != tc.wantCooling {
				t.Fatalf("cooling = %v (%v), want %v", cooling, srv.Registry.CoolingSnapshot(), tc.wantCooling)
			}
			// A second request while cooling is refused by the gate without
			// reaching the upstream again: a rate_limited cooling is
			// saturation -> 429 provider_cooling; an upstream_error cooling is
			// a broken provider -> 503 no_capacity.
			if tc.wantCooling {
				before := upstream.count()
				wantGateStatus, wantGateCode := http.StatusServiceUnavailable, "no_capacity"
				if tc.wantStatus == http.StatusTooManyRequests {
					wantGateStatus, wantGateCode = http.StatusTooManyRequests, "provider_cooling"
				}
				again := postChat(t, srv, []byte(`{"model":"glm-vibe","messages":[{"role":"user","content":"hi"}],"stream":true}`))
				if again.Code != wantGateStatus || !strings.Contains(again.Body.String(), wantGateCode) {
					t.Fatalf("cooled follow-up = %d %s, want %d %s", again.Code, again.Body.String(), wantGateStatus, wantGateCode)
				}
				// Only a saturation cooling states Retry-After; a broken
				// provider's no_capacity refusal carries none.
				if wantGateStatus == http.StatusTooManyRequests && again.Header().Get("Retry-After") == "" {
					t.Fatalf("a rate-limit cooling refusal must state Retry-After")
				}
				if wantGateStatus == http.StatusServiceUnavailable && again.Header().Get("Retry-After") != "" {
					t.Fatalf("a no_capacity refusal must not state Retry-After: %q", again.Header().Get("Retry-After"))
				}
				if upstream.count() != before {
					t.Fatalf("cooled provider was still called upstream")
				}
			}
		})
	}
}

// TestDirectCodeArtsPreStreamFailuresBecomeRealHTTPErrors is the same wire
// check for codearts-native.
func TestDirectCodeArtsPreStreamFailuresBecomeRealHTTPErrors(t *testing.T) {
	cases := []struct {
		name        string
		reply       upstreamReply
		wantStatus  int
		wantCode    string
		wantType    string
		wantMessage string
		wantCalls   int
		wantCooling bool
	}{
		{
			name:       "pool busy reaches the client as 502 pool_busy without cooling",
			reply:      upstreamReply{status: 403, body: `{"error_code":"TM.00001041","error_msg":"concurrency full"}`},
			wantStatus: 502, wantCode: "pool_busy", wantType: "upstream_error",
			wantMessage: "CodeArts 并发会话已满（每账号 3 个）：concurrency full",
			wantCalls:   1, wantCooling: false,
		},
		{
			name:       "forbidden reaches the client as 502 forbidden",
			reply:      upstreamReply{status: 403, body: `{"error_code":"TM.00001005","error_msg":"not purchased"}`},
			wantStatus: 502, wantCode: "forbidden", wantType: "upstream_error",
			wantMessage: "CodeArts 账号无权访问该功能（未购买套餐）：not purchased",
			wantCalls:   1, wantCooling: false,
		},
		{
			name:       "HTTP 503 is retried then reaches the client as 502 upstream_error",
			reply:      upstreamReply{status: 503, body: `{"error_code":"X.503","error_msg":"unavailable"}`},
			wantStatus: 502, wantCode: "upstream_error", wantType: "upstream_error",
			wantMessage: "CodeArts 上游故障：X.503: unavailable",
			wantCalls:   2, wantCooling: true,
		},
		{
			name:       "HTTP 400 unknown code reaches the client as 400 invalid_request_error",
			reply:      upstreamReply{status: 400, body: `{"error_code":"XX.999","error_msg":"weird"}`},
			wantStatus: 400, wantCode: "invalid_request", wantType: "invalid_request_error",
			wantMessage: "CodeArts 上游拒绝：XX.999: weird",
			wantCalls:   1, wantCooling: false,
		},
		{
			name:       "empty 200 turn reaches the client as 502 empty_stream",
			reply:      upstreamReply{status: 200, body: "data: [DONE]\n\n"},
			wantStatus: 502, wantCode: "empty_stream", wantType: "upstream_error",
			wantMessage: "codearts: 模型 'GLM-5.2' 返回了 HTTP 200 但没有任何内容帧（未知模型 id 或大小写不符时上游就这样，不报 404）",
			wantCalls:   1, wantCooling: false,
		},
		{
			name:       "silent model substitution reaches the client as 502 model_substituted",
			reply:      upstreamReply{status: 200, body: "data: {\"model\":\"deepseek-v4.1-flash-1017\",\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"},
			wantStatus: 502, wantCode: "model_substituted", wantType: "upstream_error",
			wantMessage: "codearts: 请求 'GLM-5.2' 但上游实际用 'deepseek-v4.1-flash-1017' 服务（静默模型替换）。该条目可能未上架或未定价，换一个 model_id 原串重试",
			wantCalls:   1, wantCooling: false,
		},
		{
			name:       "first-frame ERROR event reaches the client as a real HTTP error with raw code and message",
			reply:      upstreamReply{status: 200, body: "data: {\"error_code\":\"rate_limited\",\"error_msg\":\"slow\"}\n\n"},
			wantStatus: 429, wantCode: "rate_limited", wantType: "rate_limit_error",
			wantMessage: "slow",
			wantCalls:   1, wantCooling: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &scriptedNativeUpstream{replies: []upstreamReply{tc.reply}}
			srv := nativeServer(t, "codearts", "codearts-native", "GLM-5.2", upstream)
			rec := postChat(t, srv, []byte(`{"model":"GLM-5.2","messages":[{"role":"user","content":"hi"}],"stream":true}`))
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
				t.Fatalf("Content-Type = %q, want JSON error", ct)
			}
			if rec.Header().Get("Retry-After") != "" {
				t.Fatalf("Retry-After leaked: %q", rec.Header().Get("Retry-After"))
			}
			if strings.Contains(rec.Body.String(), "data:") {
				t.Fatalf("no SSE frames for a pre-stream failure: %s", rec.Body.String())
			}
			envelope, _ := decodeErrorEnvelope(t, rec)["error"].(map[string]any)
			if envelope == nil || envelope["code"] != tc.wantCode || envelope["type"] != tc.wantType || envelope["message"] != tc.wantMessage {
				t.Fatalf("envelope = %#v, want code=%s type=%s message=%q", envelope, tc.wantCode, tc.wantType, tc.wantMessage)
			}
			if upstream.count() != tc.wantCalls {
				t.Fatalf("upstream calls = %d, want %d", upstream.count(), tc.wantCalls)
			}
			if cooling := srv.Registry.CoolingSnapshot()["codearts"] != ""; cooling != tc.wantCooling {
				t.Fatalf("cooling = %v (%v), want %v", cooling, srv.Registry.CoolingSnapshot(), tc.wantCooling)
			}
		})
	}
}

// TestDirectRouteMidStreamRaisedAndFrameErrorsStay200SSE pins the mid-stream
// contract on the real wire: once bytes went out the status stays 200 SSE and
// the error becomes an in-band error frame followed by exactly one [DONE].
func TestDirectRouteMidStreamRaisedAndFrameErrorsStay200SSE(t *testing.T) {
	t.Run("codearts text then in-stream ERROR frame", func(t *testing.T) {
		upstream := &scriptedNativeUpstream{replies: []upstreamReply{{
			status: 200,
			body: "data: {\"model\":\"GLM-5.2\",\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n" +
				"data: {\"error_code\":\"X.429\",\"error_msg\":\"slow\"}\n\n",
		}}}
		srv := nativeServer(t, "codearts", "codearts-native", "GLM-5.2", upstream)
		rec := postChat(t, srv, []byte(`{"model":"GLM-5.2","messages":[{"role":"user","content":"hi"}],"stream":true}`))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 SSE (body %s)", rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
			t.Fatalf("Content-Type = %q", ct)
		}
		body := rec.Body.String()
		if !strings.Contains(body, `"content":"partial"`) {
			t.Fatalf("text lost: %s", body)
		}
		if !strings.Contains(body, `"error":{"code":"X.429","message":"slow","retryable":true}`) {
			t.Fatalf("in-band error frame missing/wrong: %s", body)
		}
		if strings.Count(body, "data: [DONE]") != 1 || !strings.HasSuffix(body, "data: [DONE]\n\n") {
			t.Fatalf("exactly one trailing [DONE]: %s", body)
		}
		if strings.Count(body, `"role":"assistant"`) != 1 {
			t.Fatalf("announcement count wrong: %s", body)
		}
		if upstream.count() != 1 {
			t.Fatalf("in-stream error frame must not be replayed: calls=%d", upstream.count())
		}
		if len(srv.Registry.CoolingSnapshot()) != 0 {
			t.Fatalf("in-stream error frames never cool: %v", srv.Registry.CoolingSnapshot())
		}
	})
	t.Run("codearts text then a raised mid-stream model_substituted error", func(t *testing.T) {
		// First content frame carries no model and is delivered; the second
		// frame reports another model. _checked_events raises before yielding
		// that frame, so the adapter returns a typed error after output was
		// already flushed: the route keeps HTTP 200 and renders the in-band
		// error frame (exc.code + str(exc), retryable from the attached
		// verdict only -> false). model_substituted rebuilds no decision, so
		// nothing cools.
		upstream := &scriptedNativeUpstream{replies: []upstreamReply{{
			status: 200,
			body: "data: {\"choices\":[{\"delta\":{\"content\":\"first\"}}]}\n\n" +
				"data: {\"model\":\"other-model\",\"choices\":[{\"delta\":{\"content\":\"second\"}}]}\n\n",
		}}}
		srv := nativeServer(t, "codearts", "codearts-native", "GLM-5.2", upstream)
		rec := postChat(t, srv, []byte(`{"model":"GLM-5.2","messages":[{"role":"user","content":"hi"}],"stream":true}`))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 SSE (body %s)", rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if !strings.Contains(body, `"content":"first"`) {
			t.Fatalf("first delivered frame lost: %s", body)
		}
		if strings.Contains(body, `"content":"second"`) {
			t.Fatalf("mismatched frame must not be delivered: %s", body)
		}
		wantMessage := "codearts: 请求 'GLM-5.2' 但上游实际用 'other-model' 服务（静默模型替换）。该条目可能未上架或未定价，换一个 model_id 原串重试"
		if !strings.Contains(body, `"error":{"code":"model_substituted","message":"`+wantMessage+`","retryable":false}`) {
			t.Fatalf("in-band error frame missing/wrong: %s", body)
		}
		if strings.Count(body, "data: [DONE]") != 1 || !strings.HasSuffix(body, "data: [DONE]\n\n") {
			t.Fatalf("exactly one trailing [DONE]: %s", body)
		}
		if upstream.count() != 1 {
			t.Fatalf("an emitted stream is never replayed: calls=%d", upstream.count())
		}
		if len(srv.Registry.CoolingSnapshot()) != 0 {
			t.Fatalf("model_substituted carries no decision and must not cool: %v", srv.Registry.CoolingSnapshot())
		}
	})
}

// TestDirectRouteRetriesBeforeOutputAndStreamsTheRecoveredTurn pins that a
// first 5xx attempt is invisible to the client: the response is a clean 200
// SSE from the second attempt with a single announcement.
func TestDirectRouteRetriesBeforeOutputAndStreamsTheRecoveredTurn(t *testing.T) {
	upstream := &scriptedNativeUpstream{replies: []upstreamReply{
		{status: 503, body: `{"message":"unavailable"}`},
		{status: 200, body: "data: {\"choices\":[{\"delta\":{\"content\":\"recovered\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"},
	}}
	srv := nativeServer(t, "vibe", "vibe-native", "glm-vibe", upstream)
	rec := postChat(t, srv, []byte(`{"model":"glm-vibe","messages":[{"role":"user","content":"hi"}],"stream":true}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, needle := range []string{`"role":"assistant"`, `"content":"recovered"`, `"finish_reason":"stop"`, "data: [DONE]"} {
		if !strings.Contains(body, needle) {
			t.Fatalf("recovered stream missing %q: %s", needle, body)
		}
	}
	if strings.Count(body, `"role":"assistant"`) != 1 || strings.Count(body, "data: [DONE]") != 1 {
		t.Fatalf("one announcement and one terminator: %s", body)
	}
	if upstream.count() != 2 {
		t.Fatalf("upstream calls = %d, want 2", upstream.count())
	}
	if len(srv.Registry.CoolingSnapshot()) != 0 {
		t.Fatalf("recovered turn cooled the provider: %v", srv.Registry.CoolingSnapshot())
	}
}

// TestDirectRouteEmptySuccessfulTurnIsAnnouncementFinalDone pins the
// zero-event 200 turn: announcement, final stop chunk, [DONE].
func TestDirectRouteEmptySuccessfulTurnIsAnnouncementFinalDone(t *testing.T) {
	upstream := &scriptedNativeUpstream{replies: []upstreamReply{{status: 200, body: "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"}}}
	srv := nativeServer(t, "vibe", "vibe-native", "glm-vibe", upstream)
	rec := postChat(t, srv, []byte(`{"model":"glm-vibe","messages":[{"role":"user","content":"hi"}],"stream":true}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, needle := range []string{`"role":"assistant"`, `"delta":{}`, `"finish_reason":"stop"`, "data: [DONE]"} {
		if !strings.Contains(body, needle) {
			t.Fatalf("empty turn missing %q: %s", needle, body)
		}
	}
}
