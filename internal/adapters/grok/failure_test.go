package grok_test

import (
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/grok"
	"github.com/xincen0725/token-freedom/internal/core/classify"
)

// TestFailureEnvelopesMatchLegacyGrokOracle pins _failure: raw text goes to
// the shared classifier (so HTML pages and JSON permission-denied bodies
// classify correctly), moderation refusals get the dedicated explanation,
// and a 429 always carries the fallback Retry-After of 20 seconds.
func TestFailureEnvelopesMatchLegacyGrokOracle(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		text       string
		wantStatus int
		wantCode   string
		wantType   string
		wantMsg    string // exact when non-empty; otherwise substring
		wantHeader string
		wantAction classify.Action
		wantRetry  bool
		wantClass  classify.ErrorClass
	}{
		{
			name: "429 carries fallback Retry-After 20", status: 429, text: `{"error":"rate limited"}`,
			wantStatus: 429, wantCode: "rate_limited", wantType: "rate_limit_error",
			wantMsg: `grok HTTP 429: {"error":"rate limited"}`, wantHeader: "20",
			wantAction: classify.ActionCooldown, wantRetry: true, wantClass: classify.ClassRateLimit,
		},
		{
			name: "403 moderation refusal becomes 400 content_filtered", status: 403,
			text:       `{"code":"permission-denied","error":"I'm sorry, I can't help with that request."}`,
			wantStatus: 400, wantCode: "content_filtered", wantType: "invalid_request_error",
			wantMsg: "grok 内容审核拒绝（非密钥/账号失效）：上游安全策略拦截了本轮输入内容，" +
				"换账号或重试同样会被拒绝。请调整或删减上下文中的敏感内容。上游说明：I'm sorry, I can't help with that request.",
			wantAction: classify.ActionNone, wantRetry: false, wantClass: classify.ClassClientError,
		},
		{
			name: "underscored permission_denied without moderation wording is auth expired", status: 403,
			text:       `{"code":"permission_denied","error":"bad token"}`,
			wantStatus: 401, wantCode: "auth_expired", wantType: "authentication_error",
			wantMsg:    `grok HTTP 403: {"code":"permission_denied","error":"bad token"}`,
			wantAction: classify.ActionDisableAccount, wantRetry: false, wantClass: classify.ClassAuthExpired,
		},
		{
			name: "HTML error page on another status is upstream failure", status: 500, text: "<html>oops</html>",
			wantStatus: 502, wantCode: "upstream_error", wantType: "upstream_error",
			wantMsg:    "grok HTTP 500: <html>oops</html>",
			wantAction: classify.ActionCooldown, wantRetry: true, wantClass: classify.ClassUpstream5XX,
		},
		{
			name: "401 invalid key is auth expired", status: 401, text: `{"error":"invalid api key"}`,
			wantStatus: 401, wantCode: "auth_expired", wantType: "authentication_error",
			wantMsg:    `grok HTTP 401: {"error":"invalid api key"}`,
			wantAction: classify.ActionDisableAccount, wantRetry: true, wantClass: classify.ClassAuthExpired,
		},
		{
			name: "403 permission-denied without moderation wording stays 403 client error", status: 403,
			text:       `{"code":"permission-denied","error":"Access denied"}`,
			wantStatus: 403, wantCode: "permission_denied", wantType: "permission_error",
			wantMsg:    `grok HTTP 403: {"code":"permission-denied","error":"Access denied"}`,
			wantAction: classify.ActionNone, wantRetry: false, wantClass: classify.ClassClientError,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := grok.Failure(tc.status, tc.text)
			if got.Status != tc.wantStatus || got.Code != tc.wantCode || got.Type != tc.wantType {
				t.Fatalf("envelope %d/%s/%s, want %d/%s/%s", got.Status, got.Code, got.Type, tc.wantStatus, tc.wantCode, tc.wantType)
			}
			if got.Message != tc.wantMsg {
				t.Fatalf("message:\n got %q\nwant %q", got.Message, tc.wantMsg)
			}
			if tc.wantHeader != "" {
				if got.Headers["Retry-After"] != tc.wantHeader {
					t.Errorf("Retry-After = %q, want %q", got.Headers["Retry-After"], tc.wantHeader)
				}
				if strings.TrimSpace(got.Headers["Retry-After"]) == "" {
					t.Errorf("Retry-After missing for %d", tc.status)
				}
			} else if len(got.Headers) != 0 {
				t.Errorf("unexpected headers %v", got.Headers)
			}
			if got.Decision == nil {
				t.Fatal("grok _failure attaches its classified decision")
			}
			if got.Decision.Code != tc.wantCode || got.Decision.Action != tc.wantAction || got.Decision.Retryable != tc.wantRetry {
				t.Errorf("decision %s/%s/%v, want %s/%s/%v", got.Decision.Code, got.Decision.Action, got.Decision.Retryable, tc.wantCode, tc.wantAction, tc.wantRetry)
			}
			if got.Decision.ErrorClass != tc.wantClass {
				t.Errorf("class %s, want %s", got.Decision.ErrorClass, tc.wantClass)
			}
			if got.Retryable != tc.wantRetry {
				t.Errorf("adapter retryable %v, want %v", got.Retryable, tc.wantRetry)
			}
		})
	}
}

func TestAuthFailureUsesRawTextAndModerationIsNotAuthFailure(t *testing.T) {
	if !grok.AuthFailure(403, `{"code":"permission_denied","error":"bad token"}`) {
		t.Error("permission_denied should read as a dead credential")
	}
	if grok.AuthFailure(403, `{"code":"permission-denied","error":"I'm sorry, I can't help with that request."}`) {
		t.Error("a moderation refusal must not disable the account")
	}
	if grok.AuthFailure(403, `{"code":"permission-denied","error":"Access denied"}`) {
		t.Error("plain permission-denied is a client error, not auth expired")
	}
	if !grok.AuthFailure(401, `{"error":"invalid api key"}`) {
		t.Error("401 invalid key should read as auth expired")
	}
}
