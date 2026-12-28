package classify_test

import (
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/classify"
)

// TestAPIErrorForEventMatchesTheLegacyTable pins every row of legacy
// _EVENT_CODES plus the fallback: an in-stream ERROR frame raised before any
// output maps to a real HTTP envelope; unknown codes keep the original code
// and become 502 upstream_error. None of these errors carries a decision.
func TestAPIErrorForEventMatchesTheLegacyTable(t *testing.T) {
	cases := []struct {
		code   string
		status int
		typ    string
	}{
		{"auth_expired", 401, "authentication_error"},
		{"quota_exhausted", 402, "quota_error"},
		{"risk_control", 403, "permission_error"},
		{"permission_denied", 403, "permission_error"},
		{"model_not_entitled", 403, "permission_error"},
		{"rate_limited", 429, "rate_limit_error"},
		{"request_rate_limited", 429, "rate_limit_error"},
		{"model_daily_limit", 429, "rate_limit_error"},
		{"too_many_sessions", 429, "rate_limit_error"},
		{"plan_not_activated", 403, "permission_error"},
		{"model_error", 502, "upstream_error"},
		{"model_unavailable", 400, "invalid_request_error"},
		{"invalid_request", 400, "invalid_request_error"},
		{"content_filtered", 400, "invalid_request_error"},
		{"protocol_error", 502, "upstream_error"},
		{"upstream_timeout", 504, "upstream_error"},
		{"upstream_disconnected", 502, "upstream_error"},
		{"function_degraded", 503, "upstream_error"},
		// Off-table codes (adapter vocabulary, not event vocabulary):
		// fallback 502 upstream_error with the code preserved verbatim.
		{"pool_busy", 502, "upstream_error"},
		{"forbidden", 502, "upstream_error"},
		{"invalid_api_key", 502, "upstream_error"},
		{"no_capacity", 502, "upstream_error"},
		{"endpoint_removed", 502, "upstream_error"},
		{"empty_stream", 502, "upstream_error"},
		{"model_substituted", 502, "upstream_error"},
		{"waf_blocked", 502, "upstream_error"},
		{"keys_cooling", 502, "upstream_error"},
		{"upstream_5xx", 502, "upstream_error"},
		{"unknown", 502, "upstream_error"},
	}
	for _, tc := range cases {
		got := classify.APIErrorForEvent(tc.code, "msg")
		if got.Status != tc.status || got.Code != tc.code || got.Type != tc.typ || got.Message != "msg" {
			t.Errorf("%s: got %d %s %s %q, want %d %s %s", tc.code, got.Status, got.Code, got.Type, got.Message, tc.status, tc.code, tc.typ)
		}
		if got.Decision != nil || len(got.Headers) != 0 || got.Retryable {
			t.Errorf("%s: must carry no verdict, headers or retry flag: %+v", tc.code, got)
		}
		if got.Error() != "msg" || got.HTTPStatus() != tc.status {
			t.Errorf("%s: Error()/HTTPStatus() = %q/%d", tc.code, got.Error(), got.HTTPStatus())
		}
	}
	empty := classify.APIErrorForEvent("", "m")
	if empty.Status != 502 || empty.Code != "upstream_error" || empty.Type != "upstream_error" {
		t.Fatalf("empty code fallback: %+v", empty)
	}
}

func TestDecisionForCodeKnowsSeatNotAssigned(t *testing.T) {
	decision := classify.DecisionForCode("seat_not_assigned")
	if decision == nil {
		t.Fatal("seat_not_assigned: no decision")
	}
	if decision.ErrorClass != classify.ClassClientError || decision.ContractError != true || decision.Retryable {
		t.Fatalf("seat_not_assigned: %+v", decision)
	}
}

func TestCodeArtsWordFenceHTML403IsAClientErrorNotRiskControl(t *testing.T) {
	decision := classify.Decide(403, []byte("<html><body>Request blocked by CloudWAF</body></html>"), "codearts", nil)
	if decision.ErrorClass != classify.ClassClientError || decision.HTTPStatus != 400 ||
		decision.Code != "waf_blocked" || decision.ErrorType != "invalid_request_error" {
		t.Fatalf("codearts html 403: %+v", decision)
	}
	if decision.Retryable || !decision.ContractError || decision.Action != classify.ActionNone || decision.CooldownSeconds != nil {
		t.Fatalf("codearts html 403 must be a contract error with no cooldown: %+v", decision)
	}
	other := classify.Decide(403, []byte("<html>blocked</html>"), "zcode", nil)
	if other.ErrorClass != classify.ClassRiskControl || other.HTTPStatus != 403 || other.Code != "risk_control" ||
		other.Action != classify.ActionCooldown || other.CooldownSeconds == nil || *other.CooldownSeconds != 600 {
		t.Fatalf("non-codearts html 403 should stay risk_control: %+v", other)
	}
	// A JSON body with the same status is untouched by the HTML branch.
	json403 := classify.Decide(403, []byte(`{"error_code":"XX.999","error_msg":"no access"}`), "codearts", nil)
	if json403.Code == "waf_blocked" || json403.HTTPStatus != 403 {
		t.Fatalf("json 403 changed: %+v", json403)
	}
}

func TestGrokPermissionDeniedWithModerationTextIsContentFiltered(t *testing.T) {
	cases := []struct {
		body     string
		wantCode string
		wantHTTP int
		wantCls  classify.ErrorClass
	}{
		{`{"code":"permission-denied","error":"I'm sorry, I can't help with that request."}`, "content_filtered", 400, classify.ClassClientError},
		{`{"code":"permission-denied","error":"content policy violation"}`, "content_filtered", 400, classify.ClassClientError},
		{`{"code":"permission-denied","error":"I can\u2019t help with that request"}`, "content_filtered", 400, classify.ClassClientError},
		{`{"code":"permission-denied","error":"blocked by content moderation"}`, "content_filtered", 400, classify.ClassClientError},
		{`{"code":"permission_denied","error":"content policy"}`, "content_filtered", 400, classify.ClassClientError},
		{`{"code":"permission-denied","error":"Access denied"}`, "permission_denied", 403, classify.ClassClientError},
		{`{"code":"permission_denied","error":"bad token"}`, "auth_expired", 401, classify.ClassAuthExpired},
	}
	for _, tc := range cases {
		got := classify.Decide(403, tc.body, "grok", nil)
		if got.Code != tc.wantCode || got.HTTPStatus != tc.wantHTTP || got.ErrorClass != tc.wantCls {
			t.Errorf("%s -> %s/%d/%s, want %s/%d/%s", tc.body, got.Code, got.HTTPStatus, got.ErrorClass, tc.wantCode, tc.wantHTTP, tc.wantCls)
		}
		if tc.wantCode == "content_filtered" {
			if got.ErrorType != "invalid_request_error" || got.Retryable || !got.ContractError || got.Action != classify.ActionNone || got.CooldownSeconds != nil {
				t.Errorf("%s: content_filtered envelope wrong: %+v", tc.body, got)
			}
		}
	}
	// The same body on another platform is not grok moderation.
	if other := classify.Decide(403, cases[0].body, "zcode", nil); other.Code == "content_filtered" {
		t.Fatalf("non-grok platform got content_filtered: %+v", other)
	}
}

func TestExtractMessageReadsAStringErrorField(t *testing.T) {
	cases := map[string]string{
		`{"error":"plain error string"}`:                        "plain error string",
		`{"error":{"message":"nested message"}}`:                "nested message",
		`{"message":"top","error":{"message":"nested"}}`:        "top",
		`{"detail":"detail one","error":"error string"}`:        "detail one",
		`{"msg":"  spaced  "}`:                                  "spaced",
		`{"error":"x","data":{"message":"data message"}}`:       "x",
		`{"data":{"msg":"data msg"}}`:                           "data msg",
		`{"error":123,"message":"fallback after bad type"}`:     "fallback after bad type",
		`{"error":"","message":"empty error skipped"}`:          "empty error skipped",
		`{"error":["a"],"detail":"list error is not a string"}`: "list error is not a string",
	}
	for body, want := range cases {
		if got := classify.ExtractMessage(body); got != want {
			t.Errorf("%s: got %q, want %q", body, got, want)
		}
	}
	if got := strings.ToLower(classify.ExtractMessage(`{"error":"Content POLICY"}`)); got != "content policy" {
		t.Errorf("case preserved: %q", got)
	}
}
