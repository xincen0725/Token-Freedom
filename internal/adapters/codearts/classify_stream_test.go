package codearts_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/codearts"
	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// TestClassifyErrorEnvelopeMatchesLegacy pins the chat-edge classifier
// against the legacy classify_error oracle: the gateway's own envelope
// (status/code/type/headers/message), not the upstream HTTP status.
func TestClassifyErrorEnvelopeMatchesLegacy(t *testing.T) {
	many := strings.Repeat("中", 300)
	cases := []struct {
		name       string
		status     int
		payload    any
		wantKind   string
		wantStatus int
		wantCode   string
		wantType   string
		wantMsg    string
		wantRetry  string // Retry-After header expected
	}{
		{
			name: "TM.00001041 pool busy on HTTP 403 -> 429", status: 403,
			payload:  map[string]any{"error_code": "TM.00001041", "error_msg": "concurrency full"},
			wantKind: "pool_busy", wantStatus: 429, wantCode: "pool_busy", wantType: "rate_limit_error",
			wantMsg: "CodeArts 并发会话已满（每账号 3 个）：concurrency full", wantRetry: "5",
		},
		{
			name: "TM.00001041 even under HTTP 400", status: 400,
			payload:  map[string]any{"error_code": "TM.00001041", "error_msg": "zero"},
			wantKind: "pool_busy", wantStatus: 429, wantCode: "pool_busy", wantType: "rate_limit_error",
			wantMsg: "CodeArts 并发会话已满（每账号 3 个）：zero", wantRetry: "5",
		},
		{
			name: "TM.00001041 truncates message at 120 characters", status: 200,
			payload:  map[string]any{"error_code": "TM.00001041", "error_msg": strings.Repeat("x", 200)},
			wantKind: "pool_busy", wantStatus: 429, wantCode: "pool_busy", wantType: "rate_limit_error",
			wantMsg: "CodeArts 并发会话已满（每账号 3 个）：" + strings.Repeat("x", 120), wantRetry: "5",
		},
		{
			name: "TM.00001005 forbidden", status: 403,
			payload:  map[string]any{"error_code": "TM.00001005", "error_msg": "not purchased"},
			wantKind: "forbidden", wantStatus: 403, wantCode: "forbidden", wantType: "permission_error",
			wantMsg: "CodeArts 账号无权访问该功能（未购买套餐）：not purchased",
		},
		{
			name: "credential code APIG.0301 -> 401 invalid_api_key", status: 401,
			payload:  map[string]any{"error_code": "APIG.0301", "error_msg": "token invalid"},
			wantKind: "unauthorized", wantStatus: 401, wantCode: "invalid_api_key", wantType: "authentication_error",
			wantMsg: "CodeArts 登录态已失效，请重新登录 CodeArts Agent。（APIG.0301：token invalid）",
		},
		{
			name: "credential code STS5.1806 even on HTTP 200", status: 200,
			payload:  map[string]any{"error_code": "STS5.1806", "error_msg": "spent"},
			wantKind: "unauthorized", wantStatus: 401, wantCode: "invalid_api_key", wantType: "authentication_error",
			wantMsg: "CodeArts 登录态已失效，请重新登录 CodeArts Agent。（STS5.1806：spent）",
		},
		{
			name: "APIG.0101 endpoint removed", status: 400,
			payload:  map[string]any{"error_code": "APIG.0101", "error_msg": "api not exist"},
			wantKind: "invalid_request", wantStatus: 400, wantCode: "endpoint_removed", wantType: "invalid_request_error",
			wantMsg: "CodeArts 端点未发布（上游已下线该 API）：api not exist",
		},
		{
			name: "client code ModelArts.81011.403 keeps generic invalid_request code", status: 403,
			payload:  map[string]any{"error_code": "InferHub.ModelArts.81011.403", "error_msg": "bad model"},
			wantKind: "invalid_request", wantStatus: 400, wantCode: "invalid_request", wantType: "invalid_request_error",
			wantMsg: "CodeArts 拒绝该请求：InferHub.ModelArts.81011.403: bad model",
		},
		{
			name: "client code InferHub.4004.200 under HTTP 200", status: 200,
			payload:  map[string]any{"error_code": "InferHub.4004.200", "error_msg": "biz"},
			wantKind: "invalid_request", wantStatus: 400, wantCode: "invalid_request", wantType: "invalid_request_error",
			wantMsg: "CodeArts 拒绝该请求：InferHub.4004.200: biz",
		},
		{
			name: "effective 429 from the code tail", status: 429,
			payload:  map[string]any{"error_code": "X.429", "error_msg": "slow down"},
			wantKind: "rate_limited", wantStatus: 429, wantCode: "rate_limited", wantType: "rate_limit_error",
			wantMsg: "CodeArts 限流：X.429: slow down",
		},
		{
			name: "effective 500 -> 502 upstream_error", status: 500,
			payload:  map[string]any{"error_code": "X.500", "error_msg": "boom"},
			wantKind: "upstream", wantStatus: 502, wantCode: "upstream_error", wantType: "upstream_error",
			wantMsg: "CodeArts 上游故障：X.500: boom",
		},
		{
			name: "effective 503 from HTTP 502", status: 502,
			payload:  map[string]any{"error_code": "X.503", "error_msg": "unavail"},
			wantKind: "upstream", wantStatus: 502, wantCode: "upstream_error", wantType: "upstream_error",
			wantMsg: "CodeArts 上游故障：X.503: unavail",
		},
		{
			name: "unknown code with effective 400 rejected", status: 400,
			payload:  map[string]any{"error_code": "XX.999", "error_msg": "weird"},
			wantKind: "invalid_request", wantStatus: 400, wantCode: "invalid_request", wantType: "invalid_request_error",
			wantMsg: "CodeArts 上游拒绝：XX.999: weird",
		},
		{
			name: "unknown code with HTTP 403 rejected", status: 403,
			payload:  map[string]any{"error_code": "XX.999", "error_msg": "forbidden biz"},
			wantKind: "invalid_request", wantStatus: 400, wantCode: "invalid_request", wantType: "invalid_request_error",
			wantMsg: "CodeArts 上游拒绝：XX.999: forbidden biz",
		},
		{
			name: "200 with message only -> effective 200 default upstream", status: 200,
			payload:  map[string]any{"message": "weird"},
			wantKind: "upstream", wantStatus: 502, wantCode: "upstream_error", wantType: "upstream_error",
			wantMsg: "CodeArts 上游返回异常：weird",
		},
		{
			name: "200 empty map -> HTTP 200 placeholder", status: 200,
			payload:  map[string]any{},
			wantKind: "upstream", wantStatus: 502, wantCode: "upstream_error", wantType: "upstream_error",
			wantMsg: "CodeArts 上游返回异常：HTTP 200",
		},
		{
			name: "200 empty string -> HTTP 200 placeholder", status: 200,
			payload:  "",
			wantKind: "upstream", wantStatus: 502, wantCode: "upstream_error", wantType: "upstream_error",
			wantMsg: "CodeArts 上游返回异常：HTTP 200",
		},
		{
			name: "HTTP 500 HTML is upstream failure", status: 500,
			payload:  "<html>bad gateway</html>",
			wantKind: "upstream", wantStatus: 502, wantCode: "upstream_error", wantType: "upstream_error",
			wantMsg: "CodeArts 上游故障：<html>bad gateway</html>",
		},
		{
			name: "HTTP 403 HTML is invalid_request (not waf_blocked)", status: 403,
			payload:  "<html>blocked</html>",
			wantKind: "invalid_request", wantStatus: 400, wantCode: "invalid_request", wantType: "invalid_request_error",
			wantMsg: "CodeArts 上游拒绝：<html>blocked</html>",
		},
		{
			name: "numeric error_code stringified", status: 500,
			payload:  map[string]any{"error_code": float64(123), "error_msg": "num"},
			wantKind: "upstream", wantStatus: 502, wantCode: "upstream_error", wantType: "upstream_error",
			wantMsg: "CodeArts 上游故障：123: num",
		},
		{
			name: "bool error_code stringified as True", status: 500,
			payload:  map[string]any{"error_code": true, "error_msg": "bool"},
			wantKind: "upstream", wantStatus: 502, wantCode: "upstream_error", wantType: "upstream_error",
			wantMsg: "CodeArts 上游故障：True: bool",
		},
		{
			name: "empty error_code falls back to code and message", status: 500,
			payload:  map[string]any{"error_code": "", "code": "TM.00001041", "message": "m"},
			wantKind: "pool_busy", wantStatus: 429, wantCode: "pool_busy", wantType: "rate_limit_error",
			wantMsg: "CodeArts 并发会话已满（每账号 3 个）：m", wantRetry: "5",
		},
		{
			name: "falsy zero error_msg falls back to message", status: 500,
			payload:  map[string]any{"error_msg": float64(0), "message": "fb"},
			wantKind: "upstream", wantStatus: 502, wantCode: "upstream_error", wantType: "upstream_error",
			wantMsg: "CodeArts 上游故障：fb",
		},
		{
			name: "forbidden message truncates by characters not bytes", status: 400,
			payload:  map[string]any{"error_code": "TM.00001005", "error_msg": many},
			wantKind: "forbidden", wantStatus: 403, wantCode: "forbidden", wantType: "permission_error",
			wantMsg: "CodeArts 账号无权访问该功能（未购买套餐）：" + strings.Repeat("中", 160),
		},
		{
			name: "client code message truncates by characters", status: 400,
			payload:  map[string]any{"error_code": "InferHub.ModelArts.81011.403", "error_msg": strings.Repeat("y", 400)},
			wantKind: "invalid_request", wantStatus: 400, wantCode: "invalid_request", wantType: "invalid_request_error",
			// text = "InferHub.ModelArts.81011.403: " (30 chars) + 400 y's,
			// then [:300] keeps 270 y's.
			wantMsg: "CodeArts 拒绝该请求：InferHub.ModelArts.81011.403: " + strings.Repeat("y", 270),
		},
		{
			name: "code with no numeric tail becomes a 400 branch", status: 200,
			payload:  map[string]any{"error_code": "X.abc", "error_msg": "no digits"},
			wantKind: "invalid_request", wantStatus: 400, wantCode: "invalid_request", wantType: "invalid_request_error",
			wantMsg: "CodeArts 上游拒绝：X.abc: no digits",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := codearts.ClassifyError(tc.status, tc.payload)
			if got.Kind != tc.wantKind || got.StatusCode != tc.wantStatus || got.Code != tc.wantCode || got.ErrorType != tc.wantType {
				t.Fatalf("got %s/%d/%s/%s, want %s/%d/%s/%s", got.Kind, got.StatusCode, got.Code, got.ErrorType, tc.wantKind, tc.wantStatus, tc.wantCode, tc.wantType)
			}
			if got.Message != tc.wantMsg {
				t.Fatalf("message:\n got %q\nwant %q", got.Message, tc.wantMsg)
			}
			if tc.wantRetry != "" {
				if got.Headers["Retry-After"] != tc.wantRetry || got.RetryAfter != 5.0 {
					t.Errorf("Retry-After header=%v RetryAfter=%v", got.Headers, got.RetryAfter)
				}
			} else if len(got.Headers) != 0 || got.RetryAfter != 0 {
				t.Errorf("unexpected retry headers %v / %v", got.Headers, got.RetryAfter)
			}
		})
	}
}

func TestSameModelIgnoresCaseAndDatedSuffixOnly(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"GLM-5.2", "glm-5.2", true},
		{"deepseek-v4-flash", "deepseek-v4-flash-1017", true},
		{"deepseek-v4.1-flash-1017", "deepseek-v4.1-flash-20250929", true},
		{"GLM-5.2", "deepseek-v4.1-flash-1017", false},
		{"glm-5.2", "glm-5.3", false},
		{"", "x", false},
		{"-1017", "-2024", false},
	}
	for _, tc := range cases {
		if got := codearts.SameModel(tc.a, tc.b); got != tc.want {
			t.Errorf("SameModel(%q,%q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func streamRequest(model string) contracts.CanonicalRequest {
	return contracts.CanonicalRequest{
		Model:    model,
		Stream:   true,
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strPc("hi")}},
	}
}

func streamClient(body string) *codearts.Client {
	return &codearts.Client{
		Account:   codearts.Account{AccessKey: "a", SecretKey: "s"},
		Transport: &fakeTransport{reply: &zcode.Response{StatusCode: 200, Body: []byte(body)}},
	}
}

func TestCheckedStreamRejectsAnEmptyTurnAsEmptyStream(t *testing.T) {
	for _, body := range []string{"data: [DONE]\n\n", "", "data: {\"choices\":[]}\n\n", "data: [DONE]\n\n"} {
		client := streamClient(body)
		var emitted []contracts.CanonicalEvent
		err := client.Stream(streamRequest("GLM-5.2"), func(event contracts.CanonicalEvent) error {
			emitted = append(emitted, event)
			return nil
		})
		if err == nil || err.Status != 502 || err.Code != "empty_stream" || err.Type != "upstream_error" || err.Decision != nil {
			t.Fatalf("body %q: got %+v, want typed 502 empty_stream without decision", body, err)
		}
		wantMsg := "codearts: 模型 'GLM-5.2' 返回了 HTTP 200 但没有任何内容帧（未知模型 id 或大小写不符时上游就这样，不报 404）"
		if err.Message != wantMsg {
			t.Fatalf("body %q: message %q", body, err.Message)
		}
		if len(emitted) != 0 {
			t.Fatalf("body %q: empty stream must not emit events first: %+v", body, emitted)
		}
	}
}

func TestCheckedStreamRejectsSilentModelSubstitutionBeforeAnyYield(t *testing.T) {
	body := "data: {\"model\":\"deepseek-v4.1-flash-1017\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n" +
		"data: [DONE]\n\n"
	var emitted []contracts.CanonicalEvent
	err := streamClient(body).Stream(streamRequest("GLM-5.2"), func(event contracts.CanonicalEvent) error {
		emitted = append(emitted, event)
		return nil
	})
	if err == nil || err.Code != "model_substituted" || err.Status != 502 || err.Decision != nil {
		t.Fatalf("got %+v", err)
	}
	want := "codearts: 请求 'GLM-5.2' 但上游实际用 'deepseek-v4.1-flash-1017' 服务（静默模型替换）。该条目可能未上架或未定价，换一个 model_id 原串重试"
	if err.Message != want {
		t.Fatalf("message:\n got %q\nwant %q", err.Message, want)
	}
	if len(emitted) != 0 {
		t.Fatalf("mismatched first frame must not be yielded: %+v", emitted)
	}
}

func TestCheckedStreamReportsSubstitutionAfterAnUnattributedFirstFrame(t *testing.T) {
	// A first content frame without a model field is delivered (saw_content);
	// the next frame reports another model and raises before it is yielded.
	body := "data: {\"choices\":[{\"delta\":{\"content\":\"first\"}}]}\n\n" +
		"data: {\"model\":\"other-model\",\"choices\":[{\"delta\":{\"content\":\"second\"}}]}\n\n"
	var emitted []contracts.CanonicalEvent
	err := streamClient(body).Stream(streamRequest("GLM-5.2"), func(event contracts.CanonicalEvent) error {
		emitted = append(emitted, event)
		return nil
	})
	if err == nil || err.Code != "model_substituted" {
		t.Fatalf("got %+v", err)
	}
	if len(emitted) != 1 || emitted[0].Type != contracts.EventTypeTextDelta || emitted[0].UpstreamModel != "" {
		t.Fatalf("emitted = %+v, want only the unattributed first text frame", emitted)
	}
}

func TestCheckedStreamAcceptsCaseAndSuffixAndAFinalUsageAfterFinish(t *testing.T) {
	body := "data: {\"model\":\"glm-5.2\",\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: {\"model\":\"glm-5.2\",\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2}}\n\n" +
		"data: [DONE]\n\n"
	var emitted []contracts.CanonicalEvent
	if err := streamClient(body).Stream(streamRequest("GLM-5.2"), func(event contracts.CanonicalEvent) error {
		emitted = append(emitted, event)
		return nil
	}); err != nil {
		t.Fatalf("stream: %v", err)
	}
	kinds := []contracts.EventType{}
	for _, event := range emitted {
		kinds = append(kinds, event.Type)
	}
	want := []contracts.EventType{contracts.EventTypeTextDelta, contracts.EventTypeUsage, contracts.EventTypeDone}
	if len(kinds) != len(want) {
		t.Fatalf("kinds = %v, want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("kinds = %v, want %v", kinds, want)
		}
	}
	if emitted[0].UpstreamModel != "glm-5.2" || emitted[1].UpstreamModel != "glm-5.2" {
		t.Fatalf("reported model lost: %+v", emitted)
	}
	if emitted[2].FinishReason != "stop" {
		t.Fatalf("finish = %q", emitted[2].FinishReason)
	}
}

func TestAnInStreamErrorFrameCountsAsContentAndDoesNotRaiseEmptyStream(t *testing.T) {
	body := "data: {\"error_code\":\"TM.00001041\",\"error_msg\":\"full\"}\n\n"
	var emitted []contracts.CanonicalEvent
	if err := streamClient(body).Stream(streamRequest("GLM-5.2"), func(event contracts.CanonicalEvent) error {
		emitted = append(emitted, event)
		return nil
	}); err != nil {
		t.Fatalf("an ERROR frame is content, not an empty stream: %+v", err)
	}
	if len(emitted) != 2 || emitted[0].Type != contracts.EventTypeError || emitted[1].Type != contracts.EventTypeDone || emitted[1].FinishReason != "error" {
		t.Fatalf("emitted = %+v", emitted)
	}
	if emitted[0].Error.Code != "TM.00001041" || emitted[0].Error.Message != "full" || !emitted[0].Error.Retryable {
		t.Fatalf("error frame: %+v", emitted[0].Error)
	}
	if emitted[0].UpstreamModel != "" {
		t.Fatalf("error frame must not report a model: %+v", emitted[0])
	}
}

func TestEventsFromSSEAddsUpstreamModelOnlyWhereLegacyDoes(t *testing.T) {
	block := "data: {\"model\":\"m-1\",\"choices\":[{\"delta\":{\"reasoning_content\":\"think\"}}]}\n\n" +
		"data: [DONE]\n\n"
	events := codearts.EventsFromSSE(block)
	if len(events) != 2 || events[0].Type != contracts.EventTypeReasoningDelta || events[0].UpstreamModel != "m-1" {
		t.Fatalf("events: %+v", events)
	}
	tool := codearts.EventsFromSSE("data: {\"model\":\"m-1\",\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"f\",\"arguments\":\"{}\"}}]}}]}\n\n")
	if len(tool) != 1 || tool[0].Type != contracts.EventTypeToolCallDelta || tool[0].UpstreamModel != "" {
		t.Fatalf("tool call events carry no upstream_model in legacy: %+v", tool)
	}
	standalone := codearts.EventsFromSSE("data: {\"model\":\"m-1\",\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":2}}\n\n")
	if len(standalone) != 1 || standalone[0].Type != contracts.EventTypeUsage || standalone[0].UpstreamModel != "" {
		t.Fatalf("standalone usage carries no upstream_model in legacy: %+v", standalone)
	}
}

func TestEventsFromSSEErrorRetryableIsDecidedByClassifierKind(t *testing.T) {
	cases := []struct {
		code      string
		retryable bool
	}{
		{"TM.00001041", true},
		{"X.429", true},
		{"TM.00001005", false},
		{"APIG.0101", false},
		{"InferHub.ModelArts.81011.403", false},
		{"X.500", false},
		{"XX.999", false},
	}
	for _, tc := range cases {
		block := "data: " + jsonLine(map[string]any{"error_code": tc.code, "error_msg": "m"}) + "\n\n"
		events := codearts.EventsFromSSE(block)
		if len(events) != 2 || events[0].Type != contracts.EventTypeError {
			t.Fatalf("%s: %+v", tc.code, events)
		}
		if events[0].Error.Code != tc.code || events[0].Error.Retryable != tc.retryable {
			t.Errorf("%s: retryable=%v want %v (code preserved %q)", tc.code, events[0].Error.Retryable, tc.retryable, events[0].Error.Code)
		}
		if events[1].Type != contracts.EventTypeDone || events[1].FinishReason != "error" {
			t.Errorf("%s: missing error terminator: %+v", tc.code, events[1])
		}
	}
}

func jsonLine(value any) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

func TestDriverHoldsEveryDoneAndEmitsExactlyOneAtClose(t *testing.T) {
	driver := codearts.NewDriver()
	first := driver.Feed("data: {\"choices\":[{\"delta\":{\"content\":\"a\"},\"finish_reason\":\"stop\"}]}\n\n")
	second := driver.Feed("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":2}}\n\n")
	third := driver.Feed("data: [DONE]\n\n")
	closed := driver.Close()
	if len(first) != 1 || first[0].Type != contracts.EventTypeTextDelta {
		t.Fatalf("first: %+v", first)
	}
	if len(second) != 1 || second[0].Type != contracts.EventTypeUsage {
		t.Fatalf("usage frame must still travel after the finish_reason chunk: %+v", second)
	}
	if len(third) != 0 {
		t.Fatalf("[DONE] must be held: %+v", third)
	}
	if len(closed) != 1 || closed[0].Type != contracts.EventTypeDone || closed[0].FinishReason != "stop" {
		t.Fatalf("close: %+v", closed)
	}
}

func TestDriverHeldFinishReasonAndSentinelQuirk(t *testing.T) {
	// finish_reason "length" in one block, then [DONE] in a later block:
	// legacy events_from_sse yields DONE("stop") for the sentinel, and
	// _events' `event.finish_reason or finish or "stop"` lets that non-empty
	// "stop" override the earlier "length". Oracle: length+[DONE] -> stop.
	driver := codearts.NewDriver()
	driver.Feed("data: {\"choices\":[{\"delta\":{\"content\":\"a\"},\"finish_reason\":\"length\"}]}\n\n")
	driver.Feed("data: [DONE]\n\n")
	closed := driver.Close()
	if len(closed) != 1 || closed[0].FinishReason != "stop" {
		t.Fatalf("length then [DONE]: %+v, want the sentinel's stop (legacy quirk)", closed)
	}
	// Without a sentinel the held finish_reason survives, even at EOF.
	driver = codearts.NewDriver()
	driver.Feed("data: {\"choices\":[{\"delta\":{\"content\":\"a\"},\"finish_reason\":\"length\"}]}\n\n")
	closed = driver.Close()
	if len(closed) != 1 || closed[0].FinishReason != "length" {
		t.Fatalf("length without sentinel: %+v", closed)
	}
}

func TestDriverLastFinishReasonWinsAndErrorFinishOverrides(t *testing.T) {
	driver := codearts.NewDriver()
	events := driver.Feed("data: {\"model\":\"x\",\"choices\":[{\"delta\":{\"content\":\"a\"},\"finish_reason\":\"stop\"}]}\n\ndata: {\"error_code\":\"X.500\",\"error_msg\":\"late\"}\n\n")
	events = append(events, driver.Close()...)
	kinds := []contracts.EventType{}
	for _, event := range events {
		kinds = append(kinds, event.Type)
	}
	if len(kinds) != 3 || kinds[0] != contracts.EventTypeTextDelta || kinds[1] != contracts.EventTypeError || kinds[2] != contracts.EventTypeDone {
		t.Fatalf("kinds: %v", kinds)
	}
	if events[2].FinishReason != "error" {
		t.Fatalf("error terminator must override held finish: %+v", events[2])
	}
}
