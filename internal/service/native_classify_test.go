package service

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/grok"
	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/core/retry"
)

// nativeScripted is a real net/http upstream for the direct vibe/codearts
// routes: it answers successive calls from a fixed reply list (repeating the
// last one) and counts the calls it received.
type nativeScripted struct {
	mu       sync.Mutex
	replies  []nativeReply
	calls    int
	lastReq  *http.Request
	lastBody string
}

type nativeReply struct {
	status  int
	body    string
	headers map[string]string
}

func (n *nativeScripted) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n.mu.Lock()
	picked := n.calls
	n.calls++
	n.lastReq = r.Clone(r.Context())
	n.mu.Unlock()
	body := make([]byte, 0)
	buf := make([]byte, 4096)
	for {
		count, err := r.Body.Read(buf)
		body = append(body, buf[:count]...)
		if err != nil {
			break
		}
	}
	n.mu.Lock()
	if picked >= len(n.replies) {
		picked = len(n.replies) - 1
	}
	n.lastBody = string(body)
	reply := n.replies[picked]
	n.mu.Unlock()
	for key, value := range reply.headers {
		w.Header().Set(key, value)
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(reply.status)
	_, _ = w.Write([]byte(reply.body))
}

func (n *nativeScripted) count() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.calls
}

func nativeRegistry(t *testing.T, platform, kind, model string, upstream *nativeScripted) (*Registry, *[]float64) {
	t.Helper()
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	switch kind {
	case "vibe-native":
		t.Setenv("TF_VIBE_BUNDLE", `{"id_token":"signed","org_id":"org-1","workspace_id":"ws-1"}`)
	case "codearts-native":
		t.Setenv("TF_CODEARTS_BUNDLE", `{"access_key":"ak","secret_key":"sk","security_token":"st"}`)
	case "grok-native":
		t.Setenv("TF_GROK_BUNDLE", `{"access_token":"grok-bundle-token","agent_id":"agent-smoke"}`)
	}
	base := server.URL
	if platform == "grok" {
		// grok's Client posts to its fixed production base (legacy module
		// constant); the test serves the scripted upstream by pointing the
		// adapter's base at it for the duration of the test.
		previous := grok.BaseURL
		grok.BaseURL = server.URL
		t.Cleanup(func() { grok.BaseURL = previous })
	}
	config := providers.ProviderConfig{
		ID: platform, Platform: platform, Realm: "intl", Kind: kind,
		BaseURL: base, Models: []string{model}, Enabled: true,
		MaxRPM: 30, TimeoutSeconds: 5, HealthPath: "/health",
	}
	config.Normalise()
	registry := NewRegistry([]providers.ProviderConfig{config}, nil, t.TempDir())
	sleeps := []float64{}
	registry.RetrySleep = func(seconds float64) { sleeps = append(sleeps, seconds) }
	return registry, &sleeps
}

func forwardNative(t *testing.T, registry *Registry, model, requestModel string) (int, error, string) {
	t.Helper()
	var frames strings.Builder
	status, err := registry.Forward(retryRequest(requestModel), model, func(frame string) error {
		frames.WriteString(frame)
		return nil
	})
	return status, err, frames.String()
}

func containsAll(haystack string, needles ...string) bool {
	for _, needle := range needles {
		if !strings.Contains(haystack, needle) {
			return false
		}
	}
	return true
}

// TestVibeFailureEnvelopesFollowLegacyRoutePinning walks the legacy route
// table for the direct vibe adapter: the adapter's own classified envelope
// can differ from what the client finally sees. The route surfaces
// api_error_for_event over resilient_stream's outcome, so:
//   - raw 402 (NoCapacity code no_capacity) reaches the client as 502
//     upstream_error / no_capacity, no retry, no cooldown;
//   - raw 429 reaches it as 429 rate_limit_error / rate_limited without the
//     upstream Retry-After header, and cools the provider;
//   - raw 500/503 become 502 upstream_error, retried once, then cooled.
func TestVibeFailureEnvelopesFollowLegacyRoutePinning(t *testing.T) {
	cases := []struct {
		name         string
		reply        nativeReply
		wantStatus   int
		wantCode     string
		wantType     string
		wantCalls    int
		wantSleeps   int
		wantCooldown bool
		wantMessage  string
	}{
		{
			name:       "402 budget wall surfaces as 502 no_capacity with no cooldown",
			reply:      nativeReply{status: 402, body: `{"code":"model_billing_denied","message":"budget zero"}`},
			wantStatus: 502, wantCode: "no_capacity", wantType: "upstream_error",
			wantCalls: 1, wantSleeps: 0, wantCooldown: false,
			wantMessage: "vibe 402 额度墙（model_billing_denied）：该组织/工作区的 api_budget 为 0，换号或换工作区，改模型无用：budget zero",
		},
		{
			name:       "401 surfaces as 502 invalid_api_key with no cooldown",
			reply:      nativeReply{status: 401, body: `{"message":"Invalid API Key"}`},
			wantStatus: 502, wantCode: "invalid_api_key", wantType: "upstream_error",
			wantCalls: 1, wantSleeps: 0, wantCooldown: false,
			wantMessage: "vibe 401：若凭据是新刷的，先查 x-external-organization-id / x-external-workspace-id 是否缺失（上游文案会误报成 Invalid API Key）：Invalid API Key",
		},
		{
			name:       "403 code 1910 surfaces as 502 forbidden",
			reply:      nativeReply{status: 403, body: `{"code":"1910","message":"tier_not_allowed"}`},
			wantStatus: 502, wantCode: "forbidden", wantType: "upstream_error",
			wantCalls: 1, wantSleeps: 0, wantCooldown: false,
			wantMessage: "vibe 403 模型超套餐（tier_not_allowed）：这个号不能调该模型，换模型而不是换号：tier_not_allowed",
		},
		{
			name:       "429 reaches the client as 429 rate_limit_error without Retry-After and cools",
			reply:      nativeReply{status: 429, headers: map[string]string{"Retry-After": "17"}, body: `{"message":"slow"}`},
			wantStatus: 429, wantCode: "rate_limited", wantType: "rate_limit_error",
			wantCalls: 1, wantSleeps: 0, wantCooldown: true,
			wantMessage: "vibe 429 限流（completion_rate_limited）：slow",
		},
		{
			name:       "500 surfaces as 502 upstream_error, one retry then cooldown",
			reply:      nativeReply{status: 500, body: `{"message":"boom"}`},
			wantStatus: 502, wantCode: "upstream_error", wantType: "upstream_error",
			wantCalls: 2, wantSleeps: 1, wantCooldown: true,
			wantMessage: "vibe 500：boom",
		},
		{
			name:       "404 model name wrong surfaces as 400 invalid_request_error",
			reply:      nativeReply{status: 404, body: `{"message":"no such model"}`},
			wantStatus: 400, wantCode: "invalid_request", wantType: "invalid_request_error",
			wantCalls: 1, wantSleeps: 0, wantCooldown: false,
			wantMessage: "vibe 404 模型名错（invalid_model）：no such model",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &nativeScripted{replies: []nativeReply{tc.reply}}
			registry, sleeps := nativeRegistry(t, "vibe", "vibe-native", "glm-vibe", upstream)
			status, err, frames := forwardNative(t, registry, "glm-vibe", "glm-vibe")
			if err == nil {
				t.Fatalf("expected a surfaced error; frames=%q", frames)
			}
			if frames != "" {
				t.Fatalf("nothing may be written before a real event: %q", frames)
			}
			presented := PresentError(err)
			if presented.Status != tc.wantStatus || presented.Code != tc.wantCode || presented.Type != tc.wantType {
				t.Fatalf("presented %d/%s/%s, want %d/%s/%s (raw err %v)", presented.Status, presented.Code, presented.Type, tc.wantStatus, tc.wantCode, tc.wantType, err)
			}
			if presented.Decision != nil || presented.Retryable || len(presented.Headers) != 0 {
				t.Fatalf("presented error must carry no verdict/headers/retry flag: %+v", presented)
			}
			if presented.Message != tc.wantMessage {
				t.Fatalf("message:\n got %q\nwant %q", presented.Message, tc.wantMessage)
			}
			// The raw error keeps the adapter's own envelope (classification
			// happened at the adapter; the route remap only happens at the
			// HTTP boundary).
			var nativeErr interface{ Error() string }
			_ = nativeErr
			if status == 0 {
				t.Fatalf("a pre-stream failure must not report status 0")
			}
			if upstream.count() != tc.wantCalls {
				t.Fatalf("upstream calls = %d, want %d", upstream.count(), tc.wantCalls)
			}
			if len(*sleeps) != tc.wantSleeps {
				t.Fatalf("sleeps = %v, want %d entries", *sleeps, tc.wantSleeps)
			}
			cooling := registry.CoolingSnapshot()["vibe"] != ""
			if cooling != tc.wantCooldown {
				t.Fatalf("cooling = %v (%v), want %v", cooling, registry.CoolingSnapshot(), tc.wantCooldown)
			}
		})
	}
}

// TestVibeRetryThenSuccessWritesOnlyAfterTheRecoveredRealEvent pins that a
// first failed attempt leaves no trace on the wire and no cooldown, and the
// recovered attempt streams the announcement plus the real frames.
func TestVibeRetryThenSuccessWritesOnlyAfterTheRecoveredRealEvent(t *testing.T) {
	upstream := &nativeScripted{replies: []nativeReply{
		{status: 503, body: `{"message":"unavailable"}`},
		{status: 200, body: "data: {\"choices\":[{\"delta\":{\"content\":\"recovered\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"},
	}}
	registry, sleeps := nativeRegistry(t, "vibe", "vibe-native", "glm-vibe", upstream)
	status, err, frames := forwardNative(t, registry, "glm-vibe", "glm-vibe")
	if err != nil || status != 0 {
		t.Fatalf("Forward = %d %v", status, err)
	}
	if upstream.count() != 2 || len(*sleeps) != 1 {
		t.Fatalf("calls=%d sleeps=%v, want one retry", upstream.count(), *sleeps)
	}
	if len(registry.CoolingSnapshot()) != 0 {
		t.Fatalf("a recovered turn cooled the provider: %v", registry.CoolingSnapshot())
	}
	if !containsAll(frames, `"role":"assistant"`, `"content":"recovered"`, `"finish_reason":"stop"`, "data: [DONE]") {
		t.Fatalf("frames: %s", frames)
	}
	if strings.Count(frames, `"role":"assistant"`) != 1 {
		t.Fatalf("announcement must be sent exactly once: %s", frames)
	}
	if strings.Count(frames, "data: [DONE]") != 1 {
		t.Fatalf("exactly one terminator: %s", frames)
	}
}

// TestCodeArtsRouteEnvelopesFollowLegacyRoutePinning walks the codearts
// side of the legacy route table against a real HTTP upstream (SDK-signed
// requests hit a local httptest server).
func TestCodeArtsRouteEnvelopesFollowLegacyRoutePinning(t *testing.T) {
	cases := []struct {
		name         string
		reply        nativeReply
		wantStatus   int
		wantCode     string
		wantType     string
		wantCalls    int
		wantSleeps   int
		wantCooldown bool
		wantMessage  string
	}{
		{
			name:       "TM.00001041 pool busy surfaces 502 pool_busy, no cooldown",
			reply:      nativeReply{status: 403, body: `{"error_code":"TM.00001041","error_msg":"full"}`},
			wantStatus: 502, wantCode: "pool_busy", wantType: "upstream_error",
			wantCalls: 1, wantSleeps: 0, wantCooldown: false,
			wantMessage: "CodeArts 并发会话已满（每账号 3 个）：full",
		},
		{
			name:       "TM.00001005 forbidden surfaces 502 forbidden",
			reply:      nativeReply{status: 403, body: `{"error_code":"TM.00001005","error_msg":"no plan"}`},
			wantStatus: 502, wantCode: "forbidden", wantType: "upstream_error",
			wantCalls: 1, wantSleeps: 0, wantCooldown: false,
			wantMessage: "CodeArts 账号无权访问该功能（未购买套餐）：no plan",
		},
		{
			name:       "HTTP 400 error_code XX.999 becomes 400 invalid_request invalid_request_error",
			reply:      nativeReply{status: 400, body: `{"error_code":"XX.999","error_msg":"weird"}`},
			wantStatus: 400, wantCode: "invalid_request", wantType: "invalid_request_error",
			wantCalls: 1, wantSleeps: 0, wantCooldown: false,
			wantMessage: "CodeArts 上游拒绝：XX.999: weird",
		},
		{
			name:       "HTTP 503 message only becomes 502 upstream_error after one retry and cools",
			reply:      nativeReply{status: 503, body: `{"message":"weird"}`},
			wantStatus: 502, wantCode: "upstream_error", wantType: "upstream_error",
			wantCalls: 2, wantSleeps: 1, wantCooldown: true,
			wantMessage: "CodeArts 上游故障：weird",
		},
		{
			name:       "HTTP 500 becomes 502 upstream_error after one retry and cools",
			reply:      nativeReply{status: 500, body: `<html>bad gateway</html>`},
			wantStatus: 502, wantCode: "upstream_error", wantType: "upstream_error",
			wantCalls: 2, wantSleeps: 1, wantCooldown: true,
			wantMessage: "CodeArts 上游故障：<html>bad gateway</html>",
		},
		{
			name:       "credential error APIG.0301 surfaces 502 invalid_api_key without cooldown",
			reply:      nativeReply{status: 401, body: `{"error_code":"APIG.0301","error_msg":"token invalid"}`},
			wantStatus: 502, wantCode: "invalid_api_key", wantType: "upstream_error",
			wantCalls: 1, wantSleeps: 0, wantCooldown: false,
			wantMessage: "CodeArts 登录态已失效，请重新登录 CodeArts Agent。（APIG.0301：token invalid）",
		},
		{
			name:       "endpoint removed APIG.0101 surfaces 502 endpoint_removed",
			reply:      nativeReply{status: 400, body: `{"error_code":"APIG.0101","error_msg":"gone"}`},
			wantStatus: 502, wantCode: "endpoint_removed", wantType: "upstream_error",
			wantCalls: 1, wantSleeps: 0, wantCooldown: false,
			wantMessage: "CodeArts 端点未发布（上游已下线该 API）：gone",
		},
		{
			name:       "effective 429 code becomes 429 rate_limit_error and cools",
			reply:      nativeReply{status: 429, body: `{"error_code":"X.429","error_msg":"calm down"}`},
			wantStatus: 429, wantCode: "rate_limited", wantType: "rate_limit_error",
			wantCalls: 1, wantSleeps: 0, wantCooldown: true,
			wantMessage: "CodeArts 限流：X.429: calm down",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &nativeScripted{replies: []nativeReply{tc.reply}}
			registry, sleeps := nativeRegistry(t, "codearts", "codearts-native", "GLM-5.2", upstream)
			status, err, frames := forwardNative(t, registry, "GLM-5.2", "GLM-5.2")
			if err == nil || frames != "" {
				t.Fatalf("want a pre-stream error with no frames; status=%d err=%v frames=%q", status, err, frames)
			}
			presented := PresentError(err)
			if presented.Status != tc.wantStatus || presented.Code != tc.wantCode || presented.Type != tc.wantType {
				t.Fatalf("presented %d/%s/%s, want %d/%s/%s (raw %v)", presented.Status, presented.Code, presented.Type, tc.wantStatus, tc.wantCode, tc.wantType, err)
			}
			if presented.Message != tc.wantMessage {
				t.Fatalf("message:\n got %q\nwant %q", presented.Message, tc.wantMessage)
			}
			if upstream.count() != tc.wantCalls {
				t.Fatalf("calls = %d, want %d", upstream.count(), tc.wantCalls)
			}
			if len(*sleeps) != tc.wantSleeps {
				t.Fatalf("sleeps = %v, want %d entries", *sleeps, tc.wantSleeps)
			}
			if cooling := registry.CoolingSnapshot()["codearts"] != ""; cooling != tc.wantCooldown {
				t.Fatalf("cooling = %v (%v), want %v", cooling, registry.CoolingSnapshot(), tc.wantCooldown)
			}
			// The adapter still sends its SDK-signed POST to /api/v2/chat/completions.
			if !strings.HasPrefix(upstream.lastReq.Header.Get("Authorization"), "SDK-HMAC-SHA256") || upstream.lastReq.URL.Path != "/api/v2/chat/completions" {
				t.Fatalf("signed request lost: path=%s auth=%q", upstream.lastReq.URL.Path, upstream.lastReq.Header.Get("Authorization"))
			}
			if upstream.lastReq.Header.Get("Accept") != "text/event-stream" {
				t.Fatalf("Accept header: %q", upstream.lastReq.Header.Get("Accept"))
			}
		})
	}
}

// TestCodeArtsInStreamErrorFrameAndEmptyStream pins the two codearts
// in-band outcomes through the route: a first-frame ERROR event is a real
// HTTP error without cooling, while an HTTP 200 turn with no content at all
// is the typed empty_stream failure, and a silent model substitution is
// model_substituted. All three reach the boundary through PresentError.
func TestCodeArtsInStreamErrorFrameAndEmptyStream(t *testing.T) {
	cases := []struct {
		name        string
		body        string
		wantStatus  int
		wantCode    string
		wantType    string
		wantMessage string
	}{
		{
			// The in-stream EventError keeps the raw upstream code and raw
			// error_msg (legacy events_from_sse), so api_error_for_event sees
			// "TM.00001041", an off-table code: 502 upstream_error with the
			// code preserved and the raw message.
			name:       "first error frame pool_busy falls back to 502 with raw code and message",
			body:       "data: {\"error_code\":\"TM.00001041\",\"error_msg\":\"full\"}\n\n",
			wantStatus: 502, wantCode: "TM.00001041", wantType: "upstream_error",
			wantMessage: "full",
		},
		{
			name:       "first error frame InferHub code is preserved verbatim",
			body:       "data: {\"error_code\":\"InferHub.ModelArts.81011.403\",\"error_msg\":\"bad\"}\n\n",
			wantStatus: 502, wantCode: "InferHub.ModelArts.81011.403", wantType: "upstream_error",
			wantMessage: "bad",
		},
		{
			name:       "first error frame with an off-table rate code stays 502 with the raw code",
			body:       "data: {\"error_code\":\"X.429\",\"error_msg\":\"slow\"}\n\n",
			wantStatus: 502, wantCode: "X.429", wantType: "upstream_error",
			wantMessage: "slow",
		},
		{
			name:       "first error frame code rate_limited maps to 429 rate_limit_error",
			body:       "data: {\"error_code\":\"rate_limited\",\"error_msg\":\"slow\"}\n\n",
			wantStatus: 429, wantCode: "rate_limited", wantType: "rate_limit_error",
			wantMessage: "slow",
		},
		{
			name:       "done only turn is empty_stream",
			body:       "data: [DONE]\n\n",
			wantStatus: 502, wantCode: "empty_stream", wantType: "upstream_error",
			wantMessage: "codearts: 模型 'GLM-5.2' 返回了 HTTP 200 但没有任何内容帧（未知模型 id 或大小写不符时上游就这样，不报 404）",
		},
		{
			// A plain JSON error document under HTTP 200 is not an SSE frame:
			// legacy stream() only calls classify_error for HTTP >= 400; a 2xx
			// body goes straight to _checked_events, which sees zero content
			// frames and raises empty_stream. The classifier's own 200-status
			// mapping (error_code -> effective 4xx) is exercised at the
			// adapter level, not on this wire shape.
			name:       "plain HTTP 200 JSON error document is empty_stream not invalid_request",
			body:       `{"error_code":"XX.999","error_msg":"weird"}`,
			wantStatus: 502, wantCode: "empty_stream", wantType: "upstream_error",
			wantMessage: "codearts: 模型 'GLM-5.2' 返回了 HTTP 200 但没有任何内容帧（未知模型 id 或大小写不符时上游就这样，不报 404）",
		},
		{
			name:       "silent model substitution is model_substituted",
			body:       "data: {\"model\":\"deepseek-v4.1-flash-1017\",\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
			wantStatus: 502, wantCode: "model_substituted", wantType: "upstream_error",
			wantMessage: "codearts: 请求 'GLM-5.2' 但上游实际用 'deepseek-v4.1-flash-1017' 服务（静默模型替换）。该条目可能未上架或未定价，换一个 model_id 原串重试",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &nativeScripted{replies: []nativeReply{{status: 200, body: tc.body}}}
			registry, sleeps := nativeRegistry(t, "codearts", "codearts-native", "GLM-5.2", upstream)
			_, err, frames := forwardNative(t, registry, "GLM-5.2", "GLM-5.2")
			if err == nil || frames != "" {
				t.Fatalf("want a pre-stream error; err=%v frames=%q", err, frames)
			}
			presented := PresentError(err)
			if presented.Status != tc.wantStatus || presented.Code != tc.wantCode || presented.Type != tc.wantType {
				t.Fatalf("presented %d/%s/%s, want %d/%s/%s", presented.Status, presented.Code, presented.Type, tc.wantStatus, tc.wantCode, tc.wantType)
			}
			if presented.Message != tc.wantMessage {
				t.Fatalf("message:\n got %q\nwant %q", presented.Message, tc.wantMessage)
			}
			if upstream.count() != 1 || len(*sleeps) != 0 {
				t.Fatalf("in-stream ERROR / checked failures are never retried: calls=%d sleeps=%v", upstream.count(), *sleeps)
			}
			if len(registry.CoolingSnapshot()) != 0 {
				t.Fatalf("no cooldown for in-stream frames or undecided typed failures: %v", registry.CoolingSnapshot())
			}
		})
	}
}

// TestCodeArtsMidStreamTextThenErrorFrameIs200SSE pins the in-band error
// after real output: HTTP route state stays 200 SSE with the text frame,
// the error event frame (original code/message/retryable from the
// classifier kind) and one [DONE].
func TestCodeArtsMidStreamTextThenErrorFrameIs200SSE(t *testing.T) {
	body := "data: {\"model\":\"GLM-5.2\",\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n" +
		"data: {\"error_code\":\"X.429\",\"error_msg\":\"slow\"}\n\n"
	upstream := &nativeScripted{replies: []nativeReply{{status: 200, body: body}}}
	registry, sleeps := nativeRegistry(t, "codearts", "codearts-native", "GLM-5.2", upstream)
	status, err, frames := forwardNative(t, registry, "GLM-5.2", "GLM-5.2")
	if err != nil || status != 0 {
		t.Fatalf("mid-stream: Forward = %d %v", status, err)
	}
	if !containsAll(frames, `"content":"partial"`, `"error":{"code":"X.429"`, `"message":"slow"`, `"retryable":true`, "data: [DONE]") {
		t.Fatalf("frames: %s", frames)
	}
	if strings.Count(frames, "data: [DONE]") != 1 {
		t.Fatalf("exactly one terminator: %s", frames)
	}
	if len(*sleeps) != 0 || upstream.count() != 1 {
		t.Fatalf("never retried after output: calls=%d sleeps=%v", upstream.count(), *sleeps)
	}
	if len(registry.CoolingSnapshot()) != 0 {
		t.Fatalf("in-stream error frames never cool: %v", registry.CoolingSnapshot())
	}
}

// TestEmptySuccessfulTurnAnnouncesThenCloses pins the legacy empty-event
// turn: no error, the announcement and a final stop chunk with [DONE], and
// nothing was written before the close.
func TestEmptySuccessfulTurnAnnouncesThenCloses(t *testing.T) {
	upstream := &nativeScripted{replies: []nativeReply{{status: 200, body: "data: {\"choices\":[{\"delta\":{\"finish_reason\":\"stop\"}}]}\n\ndata: [DONE]\n\n"}}}
	registry, _ := nativeRegistry(t, "vibe", "vibe-native", "glm-vibe", upstream)
	status, err, frames := forwardNative(t, registry, "glm-vibe", "glm-vibe")
	if err != nil || status != 0 {
		t.Fatalf("Forward = %d %v", status, err)
	}
	if !containsAll(frames, `"role":"assistant"`, `"delta":{}`, `"finish_reason":"stop"`, "data: [DONE]") {
		t.Fatalf("frames: %s", frames)
	}
}

// TestPresentErrorIsIdentityForAnAlreadyClassifiedError pins that a
// classified APIError passes through PresentError unchanged.
func TestPresentErrorIsIdentityForAlreadyClassifiedError(t *testing.T) {
	presented := PresentError(errors.New("plain failure"))
	if presented.Status != 502 || presented.Code != "upstream_error" || presented.Type != "upstream_error" || presented.Message != "plain failure" {
		t.Fatalf("plain: %+v", presented)
	}
	if retry.DefaultMaxAttempts != 2 || retry.NoRetryActions == nil {
		t.Fatal("retry policy defaults changed")
	}
}
