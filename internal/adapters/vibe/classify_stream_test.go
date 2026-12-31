package vibe_test

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/vibe"
	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// TestClassifyErrorEnvelopeMatchesLegacy pins the classified gateway
// envelopes for every status branch against the legacy oracle output.
func TestClassifyErrorEnvelopeMatchesLegacy(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		payload    any
		headers    map[string]string
		wantKind   string
		wantStatus int
		wantCode   string
		wantType   string
		wantMsg    string
		wantHeader string // Retry-After, when expected
	}{
		{
			name: "401 invalid api key", status: 401, payload: map[string]any{"message": "Invalid API Key"},
			wantKind: "unauthorized", wantStatus: 401, wantCode: "invalid_api_key", wantType: "authentication_error",
			wantMsg: "vibe 401：若凭据是新刷的，先查 x-external-organization-id / x-external-workspace-id 是否缺失（上游文案会误报成 Invalid API Key）：Invalid API Key",
		},
		{
			name: "401 nested error message", status: 401, payload: map[string]any{"error": map[string]any{"message": "nested key"}},
			wantKind: "unauthorized", wantStatus: 401, wantCode: "invalid_api_key", wantType: "authentication_error",
			wantMsg: "vibe 401：若凭据是新刷的，先查 x-external-organization-id / x-external-workspace-id 是否缺失（上游文案会误报成 Invalid API Key）：nested key",
		},
		{
			name: "402 budget wall is 503 no_capacity", status: 402, payload: map[string]any{"code": "model_billing_denied", "message": "budget 0"},
			wantKind: "no_capacity", wantStatus: 503, wantCode: "no_capacity", wantType: "server_error",
			wantMsg: "vibe 402 额度墙（model_billing_denied）：该组织/工作区的 api_budget 为 0，换号或换工作区，改模型无用：budget 0",
		},
		{
			name: "402 empty body falls back to json detail and default label", status: 402, payload: map[string]any{},
			wantKind: "no_capacity", wantStatus: 503, wantCode: "no_capacity", wantType: "server_error",
			wantMsg: "vibe 402 额度墙（model_billing_denied）：该组织/工作区的 api_budget 为 0，换号或换工作区，改模型无用：{}",
		},
		{
			name: "402 code from nested error object", status: 402, payload: map[string]any{"error": map[string]any{"code": "custom_code"}, "message": "x"},
			wantKind: "no_capacity", wantStatus: 503, wantCode: "no_capacity", wantType: "server_error",
			wantMsg: "vibe 402 额度墙（custom_code）：该组织/工作区的 api_budget 为 0，换号或换工作区，改模型无用：x",
		},
		{
			name: "403 entitlement wall maps to 401 invalid_api_key", status: 403, payload: map[string]any{"message": "forbidden thing"},
			wantKind: "unauthorized", wantStatus: 401, wantCode: "invalid_api_key", wantType: "authentication_error",
			wantMsg: "vibe 403 权益墙（model_unauthorized）：forbidden thing",
		},
		{
			name: "403 code 1910 tier_not_allowed is forbidden", status: 403, payload: map[string]any{"code": "1910", "message": "tier_not_allowed"},
			wantKind: "forbidden", wantStatus: 403, wantCode: "forbidden", wantType: "permission_error",
			wantMsg: "vibe 403 模型超套餐（tier_not_allowed）：这个号不能调该模型，换模型而不是换号：tier_not_allowed",
		},
		{
			name: "403 nested code 1910 is forbidden", status: 403, payload: map[string]any{"error": map[string]any{"code": "1910"}, "message": "tier"},
			wantKind: "forbidden", wantStatus: 403, wantCode: "forbidden", wantType: "permission_error",
			wantMsg: "vibe 403 模型超套餐（tier_not_allowed）：这个号不能调该模型，换模型而不是换号：tier",
		},
		{
			name: "404 model name wrong", status: 404, payload: map[string]any{"message": "no such model"},
			wantKind: "invalid_request", wantStatus: 400, wantCode: "invalid_request", wantType: "invalid_request_error",
			wantMsg: "vibe 404 模型名错（invalid_model）：no such model",
		},
		{
			name: "422 context too large", status: 422, payload: map[string]any{"message": "too long"},
			wantKind: "invalid_request", wantStatus: 400, wantCode: "invalid_request", wantType: "invalid_request_error",
			wantMsg: "vibe 422 上下文过大（completion_context_too_large）：压缩上下文，不要换号：too long",
		},
		{
			name: "429 stated integer wait in canonical case header", status: 429, payload: map[string]any{"message": "slow"},
			headers:  map[string]string{"Retry-After": "45"},
			wantKind: "rate_limited", wantStatus: 429, wantCode: "rate_limited", wantType: "rate_limit_error",
			wantMsg: "vibe 429 限流（completion_rate_limited）：slow", wantHeader: "45",
		},
		{
			name: "429 fractional lowercase header kept as %g", status: 429, payload: map[string]any{"message": "slow"},
			headers:  map[string]string{"retry-after": "0.4"},
			wantKind: "rate_limited", wantStatus: 429, wantCode: "rate_limited", wantType: "rate_limit_error",
			wantMsg: "vibe 429 限流（completion_rate_limited）：slow", wantHeader: "0.4",
		},
		{
			name: "429 missing header floors at 1", status: 429, payload: map[string]any{"message": "slow"},
			wantKind: "rate_limited", wantStatus: 429, wantCode: "rate_limited", wantType: "rate_limit_error",
			wantMsg: "vibe 429 限流（completion_rate_limited）：slow", wantHeader: "1",
		},
		{
			name: "500 becomes 502 upstream_error", status: 500, payload: map[string]any{"message": "boom"},
			wantKind: "upstream", wantStatus: 502, wantCode: "upstream_error", wantType: "upstream_error",
			wantMsg: "vibe 500：boom",
		},
		{
			name: "400 is a non-retryable invalid_request", status: 400, payload: map[string]any{"message": "中文消息"},
			wantKind: "invalid_request", wantStatus: 400, wantCode: "invalid_request", wantType: "invalid_request_error",
			wantMsg: "vibe 400 请求参数无效（采样/字段不被上游接受）：中文消息",
		},
		{
			name: "non-dict payload is treated as empty body", status: 503, payload: "plain string",
			wantKind: "upstream", wantStatus: 502, wantCode: "upstream_error", wantType: "upstream_error",
			wantMsg: "vibe 503：{}",
		},
		{
			name: "truthy integer message stringified", status: 404, payload: map[string]any{"message": 123},
			wantKind: "invalid_request", wantStatus: 400, wantCode: "invalid_request", wantType: "invalid_request_error",
			wantMsg: "vibe 404 模型名错（invalid_model）：123",
		},
		{
			name: "truthy bool message wins over nested dict", status: 404, payload: map[string]any{"message": true, "error": map[string]any{"message": "inner"}},
			wantKind: "invalid_request", wantStatus: 400, wantCode: "invalid_request", wantType: "invalid_request_error",
			wantMsg: "vibe 404 模型名错（invalid_model）：True",
		},
		{
			name: "falsy false message falls to nested", status: 404, payload: map[string]any{"message": false, "error": map[string]any{"message": "inner"}},
			wantKind: "invalid_request", wantStatus: 400, wantCode: "invalid_request", wantType: "invalid_request_error",
			wantMsg: "vibe 404 模型名错（invalid_model）：inner",
		},
		{
			name: "empty message with dict error and no nested message is None", status: 404, payload: map[string]any{"message": "", "error": map[string]any{}},
			wantKind: "invalid_request", wantStatus: 400, wantCode: "invalid_request", wantType: "invalid_request_error",
			wantMsg: "vibe 404 模型名错（invalid_model）：None",
		},
		{
			name: "falsy numeric message with no error dict falls back to json dumps", status: 404, payload: map[string]any{"message": 0},
			wantKind: "invalid_request", wantStatus: 400, wantCode: "invalid_request", wantType: "invalid_request_error",
			wantMsg: `vibe 404 模型名错（invalid_model）：{"message": 0}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := vibe.ClassifyError(tc.status, tc.payload, tc.headers)
			if got.Kind != tc.wantKind || got.StatusCode != tc.wantStatus || got.Code != tc.wantCode || got.ErrorType != tc.wantType {
				t.Fatalf("got %s/%d/%s/%s, want %s/%d/%s/%s", got.Kind, got.StatusCode, got.Code, got.ErrorType, tc.wantKind, tc.wantStatus, tc.wantCode, tc.wantType)
			}
			if got.Message != tc.wantMsg {
				t.Fatalf("message:\n got %q\nwant %q", got.Message, tc.wantMsg)
			}
			if tc.wantHeader != "" && got.Headers["Retry-After"] != tc.wantHeader {
				t.Errorf("Retry-After = %q, want %q", got.Headers["Retry-After"], tc.wantHeader)
			}
			if tc.wantHeader == "" && len(got.Headers) != 0 {
				t.Errorf("unexpected headers %v", got.Headers)
			}
		})
	}
}

func TestJSONDumpsDetailUsesPythonSpacingAndKeepsUnicode(t *testing.T) {
	// message false with no dict-valued error -> the detail is JSON dumps
	// of the body with ", " / ": " separators and raw non-ASCII. Python
	// keeps insertion order; Go maps marshal alphabetically, which only
	// shows when the upstream keys are not already sorted.
	got := vibe.ClassifyError(404, map[string]any{
		"message": false, "note": "中文",
	}, nil)
	want := `vibe 404 模型名错（invalid_model）：{"message": false, "note": "中文"}`
	if got.Message != want {
		t.Fatalf("got %q\nwant %q", got.Message, want)
	}
}

func TestVibeStreamHTTPErrorUsesClassifiedEnvelopeWithoutDecision(t *testing.T) {
	fake := &fakeTransport{reply: &zcode.Response{
		StatusCode: 429,
		Headers:    map[string]string{"Retry-After": "17"},
		Body:       []byte(`{"code":"completion_rate_limited","message":"slow down"}`),
	}}
	client := &vibe.Client{BaseURL: "http://127.0.0.1:1/v1", Account: vibe.Account{IDToken: "tok", Enabled: true}, Transport: fake}
	request := contracts.CanonicalRequest{Model: "m", Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strPv("hi")}}}
	err := client.Stream(request, func(contracts.CanonicalEvent) error { return nil })
	if err == nil {
		t.Fatal("expected typed error")
	}
	if fake.lastURL != "http://127.0.0.1:1/v1/chat/completions" {
		t.Fatalf("BaseURL override not honoured: %s", fake.lastURL)
	}
	if err.Status != 429 || err.Code != "rate_limited" || err.Type != "rate_limit_error" {
		t.Fatalf("envelope %d/%s/%s", err.Status, err.Code, err.Type)
	}
	if err.Headers["Retry-After"] != "17" {
		t.Fatalf("Retry-After header: %v", err.Headers)
	}
	if err.Decision != nil {
		t.Fatalf("classified edge errors carry no decision: %+v", err.Decision)
	}
	if err.Retryable || !strings.Contains(err.Message, "vibe 429 限流（completion_rate_limited）：slow down") {
		t.Fatalf("message/retryable wrong: %v %q", err.Retryable, err.Message)
	}
}

func TestVibeStream402Becomes503NoCapacity(t *testing.T) {
	fake := &fakeTransport{reply: &zcode.Response{StatusCode: 402, Body: []byte(`{"message":"budget is zero"}`)}}
	client := &vibe.Client{Account: vibe.Account{IDToken: "tok", Enabled: true}, Transport: fake}
	request := contracts.CanonicalRequest{Model: "m", Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strPv("hi")}}}
	err := client.Stream(request, func(contracts.CanonicalEvent) error { return nil })
	if err == nil || err.Status != 503 || err.Code != "no_capacity" || err.Type != "server_error" || err.Decision != nil {
		t.Fatalf("got %+v", err)
	}
}

func TestVibeStreamTransportErrorIsRetryableUpstreamErrorWithoutDecision(t *testing.T) {
	fake := &fakeTransport{} // no reply -> os.ErrInvalid transport error
	client := &vibe.Client{Account: vibe.Account{IDToken: "tok", Enabled: true}, Transport: fake}
	request := contracts.CanonicalRequest{Model: "m", Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strPv("hi")}}}
	err := client.Stream(request, func(contracts.CanonicalEvent) error { return nil })
	if err == nil || err.Status != 502 || err.Code != "upstream_error" || err.Type != "upstream_error" {
		t.Fatalf("got %+v", err)
	}
	if err.Retryable || err.Decision != nil || err.Cause == nil || !errors.Is(err.Cause, os.ErrInvalid) {
		t.Fatalf("transport error shape: retryable=%v decision=%v cause=%v", err.Retryable, err.Decision, err.Cause)
	}
	if !strings.HasPrefix(err.Message, "vibe transport: ") || !strings.Contains(err.Message, "invalid argument") {
		t.Fatalf("transport message: %q", err.Message)
	}
}
