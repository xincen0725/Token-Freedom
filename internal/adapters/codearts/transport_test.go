package codearts_test

import (
	"encoding/json"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/codearts"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// requestFixture mirrors the legacy _request fixture.
func requestFixture(text string) contracts.CanonicalRequest {
	return contracts.CanonicalRequest{
		Model:  "GLM-5.2",
		Stream: true,
		Messages: []contracts.Message{
			{Role: contracts.RoleUser, Content: strPc(text)},
		},
	}
}

func strPc(text string) *string { return &text }

// Legacy test_stream_is_always_true, ported.
func TestStreamIsAlwaysTrue(t *testing.T) {
	body := codearts.BuildBody(requestFixture("hi"), "GLM-5.2", nil, nil)
	if body["stream"] != true {
		t.Errorf("stream: %v", body["stream"])
	}
}

// Legacy test_the_body_is_plain_openai, ported.
func TestTheBodyIsPlainOpenAI(t *testing.T) {
	body := codearts.BuildBody(requestFixture("hello"), "GLM-5.2", nil, nil)
	if body["model"] != "GLM-5.2" {
		t.Errorf("model: %v", body["model"])
	}
	raw, _ := json.Marshal(body)
	if string(raw) == "" || !messagesEqual(body["messages"], []map[string]any{
		{"role": "user", "content": "hello"},
	}) {
		t.Errorf("messages: %v", body["messages"])
	}
	if containsLower(string(raw), "encrypt") {
		t.Error("encrypt must not appear on a plain body")
	}
}

func messagesEqual(got any, want []map[string]any) bool {
	gotMaps, ok := got.([]map[string]any)
	if !ok || len(gotMaps) != len(want) {
		return false
	}
	for index := range want {
		for key, value := range want[index] {
			if gotMaps[index][key] != value {
				return false
			}
		}
	}
	return true
}

func containsLower(haystack, needle string) bool {
	for index := 0; index+len(needle) <= len(haystack); index++ {
		matches := true
		for offset := 0; offset < len(needle); offset++ {
			left := haystack[index+offset]
			if left >= 'A' && left <= 'Z' {
				left = left + ('a' - 'A')
			}
			if left != needle[offset] {
				matches = false
				break
			}
		}
		if matches {
			return true
		}
	}
	return false
}

// Legacy test_thinking_maps_onto_the_measured_effort_ladder, ported —
// thinking levels cast through the string enum as the legacy passes
// plain strings.
func TestThinkingMapsOntoTheMeasuredEffortLadder(t *testing.T) {
	cases := map[string]string{
		"off": "", "minimal": "low", "low": "low",
		"medium": "high", "high": "high", "xhigh": "max", "max": "max",
	}
	for input, want := range cases {
		if got := codearts.ReasoningEffort(contracts.ThinkingLevel(input)); got != want {
			t.Errorf("reasoning_effort(%q) = %q, want %q", input, got, want)
		}
	}
}

// Legacy test_off_omits_the_parameter_because_none_is_not_a_legal_value,
// ported.
func TestOffOmitsTheParameterBecauseNoneIsNotALegalValue(t *testing.T) {
	request := contracts.CanonicalRequest{
		Model:    "GLM-5.2",
		Stream:   true,
		Thinking: contracts.ThinkingOff,
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strPc("hi")}},
	}
	body := codearts.BuildBody(request, "GLM-5.2", codearts.EffortLadder{"high", "max"}, nil)
	if _, ok := body["reasoning_effort"]; ok {
		t.Error("off must omit reasoning_effort")
	}
}

// Legacy test_a_tier_the_model_never_declared_is_clamped_not_sent,
// ported — the helper assertions match legacy clamp_effort 1:1.
func TestATierTheModelNeverDeclaredIsClamped(t *testing.T) {
	// GLM-5.2 declares ["high", "max"] only — no low rung at all.
	if got := codearts.ClampEffort("low", codearts.EffortLadder{"high", "max"}); got != "high" {
		t.Errorf("low on [high max] -> %q, want high", got)
	}
	if got := codearts.ClampEffort("high", codearts.EffortLadder{"high", "max"}); got != "high" {
		t.Errorf("high on [high max] -> %q, want high", got)
	}
	if got := codearts.ClampEffort("max", codearts.EffortLadder{"high", "max"}); got != "max" {
		t.Errorf("max on [high max] -> %q, want max", got)
	}
	// glm-5.3 has a low rung, so the same request stays put.
	if got := codearts.ClampEffort("low", codearts.EffortLadder{"low", "high", "max"}); got != "low" {
		t.Errorf("low on [low high max] -> %q, want low", got)
	}
	// A model with no ladder at all sends nothing rather than a guess.
	if got := codearts.ClampEffort("high", nil); got != "" {
		t.Errorf("high on no ladder -> %q, want empty", got)
	}
	if got := codearts.ClampEffort("", codearts.EffortLadder{"low", "high"}); got != "" {
		t.Errorf("none on [low high] -> %q, want empty", got)
	}
}

// TestBuildBodyPassesTheTierThroughWithoutALadder pins the docstring
// rule: with NO declared ladder the tier is sent through and the
// upstream decides (omitting it would silently downgrade the caller);
// with a declared ladder the clamping applies.
func TestBuildBodyPassesTheTierThroughWithoutALadder(t *testing.T) {
	request := contracts.CanonicalRequest{
		Model:    "GLM-5.2",
		Stream:   true,
		Thinking: contracts.ThinkingHigh,
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strPc("hi")}},
	}
	body := codearts.BuildBody(request, "GLM-5.2", nil, nil)
	if body["reasoning_effort"] != "high" {
		t.Errorf("no ladder must pass the tier through: %v", body["reasoning_effort"])
	}
	clamped := codearts.BuildBody(request, "GLM-5.2", codearts.EffortLadder{"high", "max"}, nil)
	if clamped["reasoning_effort"] != "high" {
		t.Errorf("high on its own ladder: %v", clamped["reasoning_effort"])
	}
	request.Thinking = contracts.ThinkingLow
	raised := codearts.BuildBody(request, "GLM-5.2", codearts.EffortLadder{"high", "max"}, nil)
	if raised["reasoning_effort"] != "high" {
		t.Errorf("low clamped to the floor: %v", raised["reasoning_effort"])
	}
}

// TestIdentityHeadersCarryTheMandatoryFields is the business-header set
// (Agent-Type missing answers TM.00001001; session seats keyed by
// user-session-id).
func TestIdentityHeadersCarryTheMandatoryFields(t *testing.T) {
	headers := codearts.IdentityHeaders("", "ses_1", "msg_1")
	if headers["Agent-Type"] != "PromptCenter" {
		t.Errorf("Agent-Type: %s", headers["Agent-Type"])
	}
	if headers["user-session-id"] != "ses_1" || headers["x-ot-session-id"] != "ses_1" {
		t.Errorf("session ids: %v", headers)
	}
	if headers["user-msg-id"] != "msg_1" {
		t.Errorf("user-msg-id: %s", headers["user-msg-id"])
	}
	if headers["User-Agent"] != "codearts/26.11.300" {
		t.Errorf("ua: %s", headers["User-Agent"])
	}
}

// TestSessionIDForIsStablePerCredential ports session_id_for's
// concurrency rationale: same access key, same session.
func TestSessionIDForIsStablePerCredential(t *testing.T) {
	account := codearts.Account{AccessKey: "ak-1"}
	first := codearts.SessionIDFor(account)
	second := codearts.SessionIDFor(account)
	if first != second || first == "" {
		t.Errorf("session not stable: %q vs %q", first, second)
	}
	other := codearts.SessionIDFor(codearts.Account{AccessKey: "ak-2"})
	if first == other {
		t.Errorf("different keys must not share a session")
	}
}
