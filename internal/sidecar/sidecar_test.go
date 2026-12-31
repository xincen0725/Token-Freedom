package sidecar

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/keypool"
)

func keypoolReservation(lane int) keypool.Reservation {
	return keypool.Reservation{Lane: lane}
}

// fakeTransport is the in-process upstream.
type fakeTransport struct {
	handler func(method, url string, headers map[string]string, body []byte) (*Response, error)
	seen    []string // authorization values in call order
}

func (f *fakeTransport) Do(method, url string, headers map[string]string, body []byte) (*Response, error) {
	f.seen = append(f.seen, headers["authorization"])
	return f.handler(method, url, headers, body)
}

type connectError struct{ message string }

func (e *connectError) Error() string { return e.message }

const sseTwoChunks = "data: {\"choices\":[{\"delta\":{\"content\":\"he\"},\"finish_reason\":null}]}\n\n" +
	"data: {\"choices\":[{\"delta\":{\"content\":\"llo\"},\"finish_reason\":null}]}\n\n" +
	"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":2}}\n\n" +
	"data: [DONE]\n\n"

func testConfig() Config {
	return Config{
		ID:       "test-intl",
		Platform: "test",
		BaseURL:  "http://127.0.0.1:9999/v1",
		MaxRPM:   30,
		Origin:   "config",
	}
}

func testRequest() contracts.CanonicalRequest {
	return contracts.CanonicalRequest{
		Model:    "m1",
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strP("hi")}},
	}
}

func strP(text string) *string { return &text }

func boolP(value bool) *bool { return &value }

func floatP(value float64) *float64 { return &value }

// -- ToOpenAIBody: the frozen encoder ---------------------------------------

func TestOpenAIBodyMapsToolsAndParams(t *testing.T) {
	request := testRequest()
	request.Tools = []contracts.ToolDefinition{{
		Function: contracts.FunctionDefinition{Name: "lookup", Description: "d", Parameters: map[string]any{"type": "object"}},
	}}
	request.MaxTokens = 64
	request.Temperature = floatP(0.5)
	request.TopP = floatP(0.9)
	request.Stop = []string{"END"}
	body := ToOpenAIBody(request, nil)
	if body["model"] != "m1" || body["stream"] != true {
		t.Fatalf("base fields wrong: %+v", body)
	}
	if streamOptions, ok := body["stream_options"].(map[string]any); !ok || streamOptions["include_usage"] != true {
		t.Fatalf("stream_options wrong: %+v", body["stream_options"])
	}
	specs := body["tools"].([]map[string]any)
	if specs[0]["function"].(map[string]any)["name"] != "lookup" {
		t.Fatalf("tools wrong: %+v", specs)
	}
	if body["max_tokens"] != 64 || body["temperature"] != 0.5 || body["top_p"] != 0.9 {
		t.Fatalf("params wrong: %+v", body)
	}
	stop, ok := body["stop"].([]string)
	if !ok || len(stop) != 1 || stop[0] != "END" {
		t.Fatalf("stop wrong: %+v", body["stop"])
	}
}

func TestOpenAIBodyMapsToolHistory(t *testing.T) {
	content := "ok"
	request := testRequest()
	request.Messages = []contracts.Message{
		{Role: contracts.RoleUser, Content: strP("hi")},
		{Role: contracts.RoleAssistant, ToolCalls: []contracts.ToolCall{{
			ID:       "call_1",
			Type:     "function",
			Function: contracts.FunctionCall{Name: "lookup", Arguments: `{"q":1}`},
		}}},
		{Role: contracts.RoleTool, Content: &content, ToolCallID: "call_1"},
	}
	body := ToOpenAIBody(request, nil)
	rows := body["messages"].([]map[string]any)
	calls := rows[1]["tool_calls"].([]any)
	firstCall := calls[0].(map[string]any)
	if firstCall["id"] != "call_1" {
		t.Fatalf("tool call id wrong: %+v", calls)
	}
	if rows[2]["tool_call_id"] != "call_1" {
		t.Fatalf("tool_call_id wrong: %+v", rows[2])
	}
}

func TestOpenAIBodyOrphanToolRowDropped(t *testing.T) {
	content := "a.txt"
	request := testRequest()
	request.Messages = []contracts.Message{
		{Role: contracts.RoleUser, Content: strP("ls")},
		{Role: contracts.RoleTool, ToolCallID: "c9", Content: &content},
		{Role: contracts.RoleUser, Content: strP("continue")},
	}
	body := ToOpenAIBody(request, nil)
	roles := []string{}
	for _, row := range body["messages"].([]map[string]any) {
		roles = append(roles, row["role"].(string))
	}
	if strings.Join(roles, ",") != "user,user" {
		t.Fatalf("roles = %v", roles)
	}
}

func TestOpenAIBodyCompletePairLeftAlone(t *testing.T) {
	content := "a.txt"
	request := testRequest()
	request.Messages = []contracts.Message{
		{Role: contracts.RoleUser, Content: strP("ls")},
		{Role: contracts.RoleAssistant, ToolCalls: []contracts.ToolCall{{
			ID:       "c1",
			Type:     "function",
			Function: contracts.FunctionCall{Name: "bash", Arguments: "{}"},
		}}},
		{Role: contracts.RoleTool, ToolCallID: "c1", Content: &content},
	}
	body := ToOpenAIBody(request, nil)
	roles := []string{}
	for _, row := range body["messages"].([]map[string]any) {
		roles = append(roles, row["role"].(string))
	}
	if strings.Join(roles, ",") != "user,assistant,tool" {
		t.Fatalf("roles = %v", roles)
	}
}

// -- reasoning level spelling -----------------------------------------------

func declared() *ModelSpec {
	return &ModelSpec{
		ID: "m1",
		ReasoningPairs: [][2]string{
			{"low", "low"}, {"medium", "medium"}, {"high", "high"},
			{"max", "xhigh"}, {"off", ""},
		},
	}
}

func TestADeclaredLevelIsSpelledTheEndpointsWay(t *testing.T) {
	request := testRequest()
	request.Thinking = contracts.ThinkingMax
	body := ToOpenAIBody(request, declared())
	if body["reasoning_effort"] != "xhigh" {
		t.Fatalf("reasoning_effort = %v", body["reasoning_effort"])
	}
}

func TestOffIsExpressedByOmittingTheParameter(t *testing.T) {
	request := testRequest()
	request.Thinking = contracts.ThinkingOff
	body := ToOpenAIBody(request, declared())
	if _, found := body["reasoning_effort"]; found {
		t.Fatalf("off must omit the parameter: %+v", body)
	}
	// An empty level (never named) is omission too.
	request.Thinking = ""
	body = ToOpenAIBody(request, declared())
	if _, found := body["reasoning_effort"]; found {
		t.Fatalf("unnamed level must omit the parameter")
	}
}

func TestAUndeclaredLevelSendsNothing(t *testing.T) {
	request := testRequest()
	request.Thinking = contracts.ThinkingMinimal
	body := ToOpenAIBody(request, declared())
	if _, found := body["reasoning_effort"]; found {
		t.Fatalf("undeclared level must send nothing: %+v", body)
	}
}

func TestNoDeclarationSendsTheCanonicalName(t *testing.T) {
	request := testRequest()
	request.Thinking = contracts.ThinkingHigh
	body := ToOpenAIBody(request, nil)
	if body["reasoning_effort"] != "high" {
		t.Fatalf("reasoning_effort = %v", body["reasoning_effort"])
	}
}

func TestTheOtherDroppedFieldsArePassedThrough(t *testing.T) {
	request := testRequest()
	request.ResponseFormat = map[string]any{"type": "json_object"}
	request.ParallelToolCalls = boolP(false)
	request.ToolChoice = "auto"
	body := ToOpenAIBody(request, nil)
	if body["response_format"].(map[string]any)["type"] != "json_object" {
		t.Fatalf("response_format dropped")
	}
	if body["parallel_tool_calls"] != false {
		t.Fatalf("parallel_tool_calls dropped")
	}
	if body["tool_choice"] != "auto" {
		t.Fatalf("tool_choice dropped")
	}
}

// -- stream ---------------------------------------------------------------

func TestStreamTranslatesSSE(t *testing.T) {
	fake := &fakeTransport{handler: func(method, url string, headers map[string]string, body []byte) (*Response, error) {
		if url != "http://127.0.0.1:9999/v1/chat/completions" {
			t.Fatalf("url = %s", url)
		}
		if headers["authorization"] != "Bearer sk-test" {
			t.Fatalf("authorization = %q", headers["authorization"])
		}
		if headers["content-type"] != "application/json" {
			t.Fatalf("content-type = %q", headers["content-type"])
		}
		return &Response{
			StatusCode: 200,
			Headers:    map[string]string{"content-type": "text/event-stream"},
			Body:       []byte(sseTwoChunks),
		}, nil
	}}
	client := New(testConfig(), []string{"sk-test"}, fake, nil, "")

	var eventsList []contracts.CanonicalEvent
	err := client.Stream(testRequest(), func(event contracts.CanonicalEvent) error {
		eventsList = append(eventsList, event)
		return nil
	})
	if err != nil {
		t.Fatalf("stream error: %v", err)
	}
	texts := []string{}
	for _, event := range eventsList {
		if event.Type == contracts.EventTypeTextDelta && event.Delta != nil {
			texts = append(texts, *event.Delta)
		}
	}
	if strings.Join(texts, ",") != "he,llo" {
		t.Fatalf("texts = %v", texts)
	}
	var sawUsage bool
	for _, event := range eventsList {
		if event.Type == contracts.EventTypeUsage && event.Usage != nil && event.Usage.InputTokens == 5 && event.Usage.OutputTokens == 2 {
			sawUsage = true
		}
	}
	if !sawUsage {
		t.Fatalf("usage missing: %+v", eventsList)
	}
	done := eventsList[len(eventsList)-1]
	if done.Type != contracts.EventTypeDone || done.FinishReason != "stop" {
		t.Fatalf("done wrong: %+v", done)
	}
}

func TestStreamMaps401(t *testing.T) {
	fake := &fakeTransport{handler: func(method, url string, headers map[string]string, body []byte) (*Response, error) {
		return &Response{StatusCode: 401, Headers: map[string]string{}, Body: []byte(`{"error":{"message":"bad key"}}`)}, nil
	}}
	client := New(testConfig(), nil, fake, nil, "")
	err := client.Stream(testRequest(), func(event contracts.CanonicalEvent) error { return nil })
	if err == nil || err.Code != "auth_expired" || err.Status != 401 {
		t.Fatalf("401 mapping wrong: %+v", err)
	}
}

func TestStreamMaps429(t *testing.T) {
	fake := &fakeTransport{handler: func(method, url string, headers map[string]string, body []byte) (*Response, error) {
		return &Response{StatusCode: 429, Headers: map[string]string{}, Body: []byte("slow down")}, nil
	}}
	client := New(testConfig(), nil, fake, nil, "")
	err := client.Stream(testRequest(), func(event contracts.CanonicalEvent) error { return nil })
	if err == nil || err.Code != "rate_limited" || err.Status != 429 {
		t.Fatalf("429 mapping wrong: %+v", err)
	}
}

func TestStreamErrorPayloadBecomesErrorEvent(t *testing.T) {
	fake := &fakeTransport{handler: func(method, url string, headers map[string]string, body []byte) (*Response, error) {
		return &Response{StatusCode: 200, Headers: map[string]string{}, Body: []byte("data: {\"error\":{\"message\":\"quota exhausted\"}}\n\n")}, nil
	}}
	client := New(testConfig(), nil, fake, nil, "")
	var eventsList []contracts.CanonicalEvent
	err := client.Stream(testRequest(), func(event contracts.CanonicalEvent) error {
		eventsList = append(eventsList, event)
		return nil
	})
	if err != nil {
		t.Fatalf("stream error: %v", err)
	}
	last := eventsList[len(eventsList)-1]
	if last.Type != contracts.EventTypeError || last.Error == nil || last.Error.Message != "quota exhausted" {
		t.Fatalf("error event wrong: %+v", last)
	}
	if last.Error.Code != "upstream_error" {
		t.Fatalf("error code = %q", last.Error.Code)
	}
}

func TestAShortRetryAfterIsWaitedOutInsteadOfRefused(t *testing.T) {
	var authCalls []string
	fake := &fakeTransport{handler: func(method, url string, headers map[string]string, body []byte) (*Response, error) {
		authCalls = append(authCalls, headers["authorization"])
		if len(authCalls) == 1 {
			return &Response{
				StatusCode: 429,
				Headers:    map[string]string{"retry-after": "0.01"},
				Body:       []byte(`{"error":{"message":"model at capacity"}}`),
			}, nil
		}
		return &Response{
			StatusCode: 200,
			Headers:    map[string]string{"content-type": "text/event-stream"},
			Body:       []byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"),
		}, nil
	}}
	client := New(testConfig(), []string{"sk-first", "sk-second"}, fake, nil, "")
	client.Sleep = func(time.Duration) {}

	var eventsList []contracts.CanonicalEvent
	err := client.Stream(testRequest(), func(event contracts.CanonicalEvent) error {
		eventsList = append(eventsList, event)
		return nil
	})
	if err != nil {
		t.Fatalf("stream refused: %v", err)
	}
	if len(eventsList) == 0 || eventsList[len(eventsList)-1].Type != contracts.EventTypeDone {
		t.Fatalf("not served: %+v", eventsList)
	}
	if len(authCalls) != 2 {
		t.Fatalf("calls = %d, want 2 (same key retried)", len(authCalls))
	}
}

func TestA429WithoutRetryAfterStillRotates(t *testing.T) {
	var authCalls []string
	fake := &fakeTransport{handler: func(method, url string, headers map[string]string, body []byte) (*Response, error) {
		authCalls = append(authCalls, headers["authorization"])
		if len(authCalls) == 1 {
			return &Response{StatusCode: 429, Headers: map[string]string{}, Body: []byte(`{"error":{"message":"budget spent"}}`)}, nil
		}
		return &Response{
			StatusCode: 200,
			Headers:    map[string]string{"content-type": "text/event-stream"},
			Body:       []byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"),
		}, nil
	}}
	client := New(testConfig(), []string{"sk-a", "sk-b"}, fake, nil, "")
	var eventsList []contracts.CanonicalEvent
	err := client.Stream(testRequest(), func(event contracts.CanonicalEvent) error {
		eventsList = append(eventsList, event)
		return nil
	})
	if err != nil {
		t.Fatalf("stream refused: %v", err)
	}
	if len(eventsList) == 0 || eventsList[len(eventsList)-1].Type != contracts.EventTypeDone {
		t.Fatalf("not served")
	}
	if strings.Join(authCalls, ",") != "Bearer sk-a,Bearer sk-b" {
		t.Fatalf("seen = %v", authCalls)
	}
}

func TestALongRetryAfterDoesNotStallTheCaller(t *testing.T) {
	fake := &fakeTransport{handler: func(method, url string, headers map[string]string, body []byte) (*Response, error) {
		return &Response{
			StatusCode: 429,
			Headers:    map[string]string{"retry-after": "600"},
			Body:       []byte(`{"error":{"message":"daily budget exhausted"}}`),
		}, nil
	}}
	client := New(testConfig(), []string{"sk-only"}, fake, nil, "")
	err := client.Stream(testRequest(), func(event contracts.CanonicalEvent) error { return nil })
	if err == nil {
		t.Fatal("expected a refusal")
	}
	if err.Code != "rate_limited" {
		t.Fatalf("code = %q", err.Code)
	}
	if !strings.Contains(err.Message, "daily budget exhausted") {
		t.Fatalf("upstream words missing: %q", err.Message)
	}
}

func TestARefusalByAnAlreadyColdPoolNamesTheUpstreamReason(t *testing.T) {
	fake := &fakeTransport{handler: func(method, url string, headers map[string]string, body []byte) (*Response, error) {
		return &Response{
			StatusCode: 429,
			Headers:    map[string]string{"retry-after": "600"},
			Body: []byte(
				`{"detail":{"error":{"message":"Model is at capacity. Please retry in 600 seconds.","type":"rate_limit_error"}}}`),
		}, nil
	}}
	client := New(testConfig(), []string{"sk-1", "sk-2"}, fake, nil, "")
	// First request parks both lanes and raises on its own.
	first := client.Stream(testRequest(), func(event contracts.CanonicalEvent) error { return nil })
	if first == nil {
		t.Fatal("first request should raise")
	}
	// Second request: the pool refuses up front with the recorded reason.
	second := client.Stream(testRequest(), func(event contracts.CanonicalEvent) error { return nil })
	if second == nil {
		t.Fatal("second request should be refused")
	}
	if second.Code != "keys_cooling" || second.Status != 429 || second.Type != "rate_limit_error" {
		t.Fatalf("refusal envelope wrong: %+v", second)
	}
	if !strings.Contains(second.Message, "冷却") || !strings.Contains(second.Message, "at capacity") {
		t.Fatalf("reason missing: %q", second.Message)
	}
}

// -- health ----------------------------------------------------------------

func TestHealthOKAndDown(t *testing.T) {
	okFake := &fakeTransport{handler: func(method, url string, headers map[string]string, body []byte) (*Response, error) {
		return &Response{StatusCode: 200, Headers: map[string]string{}, Body: []byte(`{"ok": true}`)}, nil
	}}
	okClient := New(testConfig(), nil, okFake, nil, "")
	ok := okClient.Health()
	if !ok.OK || ok.StatusCode != 200 {
		t.Fatalf("ok health wrong: %+v", ok)
	}

	downFake := &fakeTransport{handler: func(method, url string, headers map[string]string, body []byte) (*Response, error) {
		return nil, &connectError{message: "refused"}
	}}
	downClient := New(testConfig(), nil, downFake, nil, "")
	down := downClient.Health()
	if down.OK || !strings.Contains(down.Error, "connectError") {
		t.Fatalf("down health wrong: %+v", down)
	}
}

func TestAnExternalRouteIsNeverProbed(t *testing.T) {
	fake := &fakeTransport{handler: func(method, url string, headers map[string]string, body []byte) (*Response, error) {
		t.Fatalf("external route must not be probed: %s", url)
		return nil, nil
	}}
	cfg := testConfig()
	cfg.Origin = "runtime"
	cfg.ID = "agnes"
	client := New(cfg, nil, fake, nil, "")
	health := client.Health()
	if !health.OK || health.ProviderID != "agnes" || health.StatusCode != 0 || health.Error != "" {
		t.Fatalf("external health wrong: %+v", health)
	}
}

func TestAConfigRouteIsStillProbed(t *testing.T) {
	fake := &fakeTransport{handler: func(method, url string, headers map[string]string, body []byte) (*Response, error) {
		return &Response{StatusCode: 404, Headers: map[string]string{}, Body: []byte("no such route")}, nil
	}}
	client := New(testConfig(), nil, fake, nil, "")
	health := client.Health()
	if health.OK || health.StatusCode != 404 || health.Error != "no such route" {
		t.Fatalf("config 404 health wrong: %+v", health)
	}
}

// -- switches --------------------------------------------------------------

func switchSettings(caseMode string, compress bool) *RuntimeSettings {
	return &RuntimeSettings{
		CompressEnabled: compress,
		CompressMode:    "truncate",
		CompressTrigger: 70,
		ToolsNameCase:   caseMode,
	}
}

func TestTheToolNameSwitchIsWiredIntoTheWire(t *testing.T) {
	var captured map[string]any
	fake := &fakeTransport{handler: func(method, url string, headers map[string]string, body []byte) (*Response, error) {
		_ = json.Unmarshal(body, &captured)
		return &Response{
			StatusCode: 200,
			Headers:    map[string]string{"content-type": "text/event-stream"},
			Body:       []byte("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1}}\n\ndata: [DONE]\n\n"),
		}, nil
	}}
	request := testRequest()
	request.Tools = []contracts.ToolDefinition{
		{Type: "function", Function: contracts.FunctionDefinition{Name: "Bash", Parameters: map[string]any{"type": "object"}}},
		{Type: "function", Function: contracts.FunctionDefinition{Name: "Read", Parameters: map[string]any{"type": "object"}}},
	}
	client := New(testConfig(), []string{"sk-test"}, fake, switchSettings("lower", false), "")
	if err := client.Stream(request, func(event contracts.CanonicalEvent) error { return nil }); err != nil {
		t.Fatalf("stream error: %v", err)
	}
	tools := captured["tools"].([]any)
	if tools[0].(map[string]any)["function"].(map[string]any)["name"] != "bash" ||
		tools[1].(map[string]any)["function"].(map[string]any)["name"] != "read" {
		t.Fatalf("tool names not lowered: %+v", tools)
	}
}

func TestTheClientDefaultPassesToolNamesThrough(t *testing.T) {
	var captured map[string]any
	fake := &fakeTransport{handler: func(method, url string, headers map[string]string, body []byte) (*Response, error) {
		_ = json.Unmarshal(body, &captured)
		return &Response{StatusCode: 200, Headers: map[string]string{}, Body: []byte("data: [DONE]\n\n")}, nil
	}}
	request := testRequest()
	request.Tools = []contracts.ToolDefinition{
		{Function: contracts.FunctionDefinition{Name: "Bash", Parameters: map[string]any{"type": "object"}}},
	}
	client := New(testConfig(), []string{"k"}, fake, switchSettings("client", false), "")
	if err := client.Stream(request, func(event contracts.CanonicalEvent) error { return nil }); err != nil {
		t.Fatalf("stream error: %v", err)
	}
	tools := captured["tools"].([]any)
	if tools[0].(map[string]any)["function"].(map[string]any)["name"] != "Bash" {
		t.Fatalf("tool name touched: %+v", tools)
	}
}

func TestApplySwitchesIsANoOpWithoutSettings(t *testing.T) {
	client := New(testConfig(), []string{"k"}, nil, nil, "")
	request := testRequest()
	body := ToOpenAIBody(request, nil)
	out := client.ApplySwitches(body, nil, &request, nil)
	if len(out) != len(body) {
		t.Fatalf("body changed shape")
	}
}

func TestTheCompressionSwitchShortensWithoutDropping(t *testing.T) {
	fake := &fakeTransport{handler: func(method, url string, headers map[string]string, body []byte) (*Response, error) {
		return &Response{StatusCode: 200, Headers: map[string]string{}, Body: []byte("data: [DONE]\n\n")}, nil
	}}
	request := testRequest()
	long := strings.Repeat("x", 40000)
	for range 30 {
		request.Messages = append(request.Messages, contracts.Message{Role: contracts.RoleUser, Content: &long})
	}
	request.Messages = append(request.Messages, contracts.Message{Role: contracts.RoleUser, Content: strP("last")})
	client := New(testConfig(), []string{"k"}, fake, switchSettings("client", true), "")
	body := ToOpenAIBody(request, nil)
	out := client.ApplySwitches(body, nil, &request, nil)
	rows := out["messages"].([]map[string]any)
	// testRequest alone carries the "hi" message, plus 30 long + "last" = 31.
	if len(rows) != 32 {
		t.Fatalf("messages dropped: %d", len(rows))
	}
	before := 0
	after := 0
	for _, row := range rows {
		if content, ok := row["content"].(string); ok {
			after += len(content)
		}
	}
	for _, message := range request.Messages {
		if message.Content != nil {
			before += len(*message.Content)
		}
	}
	if after >= before {
		t.Fatalf("compression gained: before=%d after=%d", before, after)
	}
}

// -- pre-header timeout ----------------------------------------------------

func TestAPreHeaderTimeoutGivesTheSlotBackAndSettlesOnce(t *testing.T) {
	fake := &fakeTransport{handler: func(method, url string, headers map[string]string, body []byte) (*Response, error) {
		return nil, &connectError{message: "stalled"}
	}}
	client := New(testConfig(), []string{"a", "b"}, fake, nil, "")
	err := client.Stream(testRequest(), func(event contracts.CanonicalEvent) error { return nil })
	if err == nil {
		t.Fatal("expected a failure")
	}
	if err.Code != "upstream_timeout" {
		t.Fatalf("code = %q", err.Code)
	}
	snapshot := client.Pool.(*PoolAdapter).Pool.Snapshot()
	keys := snapshot["keys"].([]map[string]any)
	for _, key := range keys {
		if key["in_window"].(int) != 0 {
			t.Fatalf("slot not released: %+v", keys)
		}
	}
	if snapshot["failures_in_window"].(int) != 1 {
		t.Fatalf("failures = %v, want 1", snapshot["failures_in_window"])
	}
	// Both keys were tried: keys "a" then "b", each earning one transport call.
	if len(fake.seen) != 2 || fake.seen[0] != "Bearer a" || fake.seen[1] != "Bearer b" {
		t.Fatalf("seen = %v", fake.seen)
	}
}

// -- summariser ------------------------------------------------------------

func TestTheSummariserUsesAKeyThePoolStillGrants(t *testing.T) {
	fake := &fakeTransport{handler: func(method, url string, headers map[string]string, body []byte) (*Response, error) {
		return &Response{
			StatusCode: 200,
			Headers:    map[string]string{},
			Body:       []byte(`{"choices":[{"message":{"content":"handoff note"}}]}`),
		}, nil
	}}
	client := New(testConfig(), []string{"sk-dead", "sk-alive"}, fake, nil, "")
	adapter := client.Pool.(*PoolAdapter)
	adapter.Pool.Penalize(keypoolReservation(0), "quota", floatP(14.9*3600), "daily")
	note, err := client.Summarise([]map[string]any{{"role": "user", "content": "old history"}}, "m1")
	if err != nil {
		t.Fatalf("summarise refused: %v", err)
	}
	if note != "handoff note" {
		t.Fatalf("note = %q", note)
	}
	if strings.Join(fake.seen, ",") != "Bearer sk-alive" {
		t.Fatalf("seen = %v", fake.seen)
	}
}

func TestTheSummariserRefusesInsteadOfUsingACoolingKey(t *testing.T) {
	fake := &fakeTransport{handler: func(method, url string, headers map[string]string, body []byte) (*Response, error) {
		t.Fatal("no request may be sent while every key is cooling")
		return nil, nil
	}}
	client := New(testConfig(), []string{"sk-only"}, fake, nil, "")
	adapter := client.Pool.(*PoolAdapter)
	adapter.Pool.Penalize(keypoolReservation(0), "quota", floatP(3600), "daily")
	_, err := client.Summarise([]map[string]any{{"role": "user", "content": "old history"}}, "m1")
	if err == nil || !strings.Contains(err.Error(), "cooling") {
		t.Fatalf("error = %v", err)
	}
}

func TestSettingsSourceFlipsAreEffectiveNextRequest(t *testing.T) {
	fake := &fakeTransport{handler: func(method, url string, headers map[string]string, body []byte) (*Response, error) {
		return &Response{StatusCode: 200, Headers: map[string]string{}, Body: []byte("data: [DONE]\n\n")}, nil
	}}
	current := RuntimeSettings{ToolsNameCase: "client"}
	client := New(testConfig(), []string{"k"}, fake, nil, "")
	client.SettingsSource = func() RuntimeSettings { return current }

	request := testRequest()
	request.Tools = []contracts.ToolDefinition{
		{Function: contracts.FunctionDefinition{Name: "Bash", Parameters: map[string]any{"type": "object"}}},
	}

	// First: client casing, untouched.
	body := ToOpenAIBody(request, nil)
	if lowered := client.ApplySwitches(body, nil, &request, nil); Str(funcName(lowered, 0)) != "Bash" {
		t.Fatalf("client casing changed: %v", funcName(lowered, 0))
	}

	// Flip the console switch; the very next request reads it.
	current.ToolsNameCase = "lower"
	lowered := client.ApplySwitches(body, nil, &request, nil)
	if Str(funcName(lowered, 0)) != "bash" {
		t.Fatalf("flip not effective next request: %v", funcName(lowered, 0))
	}
}

func funcName(body map[string]any, index int) any {
	tools := body["tools"].([]map[string]any)
	if index >= len(tools) {
		return nil
	}
	function := Obj(tools[index]["function"])
	if function == nil {
		return nil
	}
	return function["name"]
}

func TestUpstreamErrorUnwraps(t *testing.T) {
	inner := errors.New("boom")
	wrapped := &UpstreamError{Status: 502, Code: "upstream_error", Cause: inner}
	if !errors.Is(wrapped, inner) {
		t.Fatalf("errors.Is failed")
	}
	if !strings.Contains(wrapped.Error(), "boom") {
		t.Fatalf("Error() = %q", wrapped.Error())
	}
}
