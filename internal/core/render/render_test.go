package render_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/render"
)

func text(delta string) contracts.CanonicalEvent {
	return contracts.CanonicalEvent{Type: contracts.EventTypeTextDelta, Delta: strp(delta)}
}

func reasoning(delta string) contracts.CanonicalEvent {
	return contracts.CanonicalEvent{Type: contracts.EventTypeReasoningDelta, Delta: strp(delta)}
}

func strp(s string) *string { return &s }

func toolDelta(index int, id, name, args string) contracts.CanonicalEvent {
	var idp, namep *string
	if id != "" {
		idp = &id
	}
	if name != "" {
		namep = &name
	}
	return contracts.CanonicalEvent{
		Type: contracts.EventTypeToolCallDelta,
		ToolCall: &contracts.ToolCallDelta{
			Index:          index,
			ID:             idp,
			Name:           namep,
			ArgumentsDelta: args,
		},
	}
}

func done(reason string) contracts.CanonicalEvent {
	return contracts.CanonicalEvent{Type: contracts.EventTypeDone, FinishReason: reason}
}

func usageEvent() contracts.CanonicalEvent {
	return contracts.CanonicalEvent{
		Type:  contracts.EventTypeUsage,
		Usage: &contracts.Usage{InputTokens: 3, OutputTokens: 5, Source: "upstream"},
	}
}

func errorEvent(code, message string) contracts.CanonicalEvent {
	return contracts.CanonicalEvent{
		Type:  contracts.EventTypeError,
		Error: &contracts.EventError{Code: code, Message: message},
	}
}

func joinFrames(frames []string) string { return strings.Join(frames, "") }

func mustJSON(t *testing.T, s string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		t.Fatalf("invalid JSON frame: %v in %q", err, s)
	}
	return out
}

func chunkPayloads(t *testing.T, frames []string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, f := range frames {
		line := strings.TrimSuffix(strings.TrimPrefix(f, "data: "), "\n\n")
		if !strings.HasPrefix(f, "data: ") || strings.HasPrefix(line, "[DONE]") ||
			strings.HasPrefix(f, "event: ") {
			continue
		}
		out = append(out, mustJSON(t, line))
	}
	return out
}

func hasEventFrame(t *testing.T, frames []string, event string) bool {
	t.Helper()
	for _, f := range frames {
		if strings.HasPrefix(f, "event: "+event+"\n") {
			return true
		}
	}
	return false
}

func TestCollectTextAndUsage(t *testing.T) {
	result, err := render.Collect([]contracts.CanonicalEvent{
		text("mock:hi"),
		usageEvent(),
		done("stop"),
	})
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if result.Text != "mock:hi" {
		t.Errorf("text = %q", result.Text)
	}
	if result.Usage.Source != "upstream" {
		t.Errorf("usage source = %q", result.Usage.Source)
	}
	if result.FinishReason != "stop" {
		t.Errorf("finish_reason = %q", result.FinishReason)
	}
	if len(result.ToolCalls) != 0 {
		t.Errorf("tool_calls = %+v", result.ToolCalls)
	}
}

func TestChatStreamShape(t *testing.T) {
	frames := render.RenderChatStream([]contracts.CanonicalEvent{
		text("mock:hi"),
		done("stop"),
	}, "mock-model")
	out := joinFrames(frames)
	if !strings.Contains(out, "chat.completion.chunk") {
		t.Error("missing chunk object")
	}
	if !strings.Contains(out, "\"content\":\"mock:hi\"") {
		t.Error("missing content delta")
	}
	if !strings.Contains(out, "[DONE]") {
		t.Error("missing [DONE]")
	}
}

func TestMessagesStreamShape(t *testing.T) {
	frames := render.RenderMessagesStream([]contracts.CanonicalEvent{
		text("mock:hi"),
		done("end_turn"),
	}, "mock-model")
	if !hasEventFrame(t, frames, "message_start") {
		t.Error("missing message_start")
	}
	if !hasEventFrame(t, frames, "content_block_delta") {
		t.Error("missing content_block_delta")
	}
	if !hasEventFrame(t, frames, "message_stop") {
		t.Error("missing message_stop")
	}
}

func TestResponsesStreamShape(t *testing.T) {
	frames := render.RenderResponsesStream([]contracts.CanonicalEvent{
		text("mock:hi"),
		done("stop"),
	}, "mock-model")
	if !hasEventFrame(t, frames, "response.created") {
		t.Error("missing response.created")
	}
	if !hasEventFrame(t, frames, "response.output_text.delta") {
		t.Error("missing response.output_text.delta")
	}
	if !hasEventFrame(t, frames, "response.completed") {
		t.Error("missing response.completed")
	}
}

func TestChatStreamToolCall(t *testing.T) {
	frames := render.RenderChatStream([]contracts.CanonicalEvent{
		toolDelta(0, "call1", "lookup", `{"q":"x"}`),
		done("tool_calls"),
	}, "mock-model")
	out := joinFrames(frames)
	if !strings.Contains(out, "\"tool_calls\"") {
		t.Error("missing tool_calls delta")
	}
	if !strings.Contains(out, "\"name\":\"lookup\"") {
		t.Error("missing name")
	}
	if !strings.Contains(out, "\"finish_reason\":\"tool_calls\"") {
		t.Error("missing finish_reason tool_calls")
	}
}

func TestMessagesStreamToolCall(t *testing.T) {
	frames := render.RenderMessagesStream([]contracts.CanonicalEvent{
		toolDelta(0, "call1", "lookup", `{"q":"x"}`),
		done("tool_use"),
	}, "mock-model")
	out := joinFrames(frames)
	if !strings.Contains(out, "\"type\":\"tool_use\"") {
		t.Error("missing tool_use block")
	}
	if !strings.Contains(out, "input_json_delta") {
		t.Error("missing input_json_delta")
	}
	if !strings.Contains(out, "\"stop_reason\":\"tool_use\"") {
		t.Error("missing stop_reason tool_use")
	}
}

func TestResponsesStreamToolCall(t *testing.T) {
	frames := render.RenderResponsesStream([]contracts.CanonicalEvent{
		toolDelta(0, "call1", "lookup", `{"q":"x"}`),
		done("stop"),
	}, "mock-model")
	out := joinFrames(frames)
	if !strings.Contains(out, "\"type\":\"function_call\"") {
		t.Error("missing function_call item")
	}
	if !strings.Contains(out, "response.function_call_arguments.delta") {
		t.Error("missing arguments delta")
	}
	if !hasEventFrame(t, frames, "response.completed") {
		t.Error("missing response.completed")
	}
}

func TestNonStreamRenderers(t *testing.T) {
	result := mustCollect(t, []contracts.CanonicalEvent{text("mock:hi"), usageEvent(), done("stop")})
	chat := render.ChatCompletionResponse("m", result)
	choices := chat["choices"].([]any)
	message := choices[0].(map[string]any)["message"].(map[string]any)
	if message["content"] != "mock:hi" {
		t.Errorf("chat content = %v", message["content"])
	}
	usage := chat["usage"].(map[string]any)
	if usage["total_tokens"].(int) < 1 {
		t.Errorf("total_tokens = %v", usage["total_tokens"])
	}
}

func mustCollect(t *testing.T, events []contracts.CanonicalEvent) render.CollectedResult {
	t.Helper()
	result, err := render.Collect(events)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	return result
}

func TestNonStreamToolCalls(t *testing.T) {
	result := mustCollect(t, []contracts.CanonicalEvent{
		toolDelta(0, "", "lookup", `{"q":"hi"}`),
		done("tool_calls"),
	})
	if !result.HasToolCalls() {
		t.Fatal("expected tool calls")
	}
	if result.ToolCalls[0].Name != "lookup" {
		t.Errorf("name = %q", result.ToolCalls[0].Name)
	}
	if result.ToolCalls[0].Arguments != `{"q":"hi"}` {
		t.Errorf("arguments = %q", result.ToolCalls[0].Arguments)
	}

	chat := render.ChatCompletionResponse("m", result)
	choices := chat["choices"].([]any)
	choice := choices[0].(map[string]any)
	if choice["finish_reason"] != "tool_calls" {
		t.Errorf("chat finish_reason = %v", choice["finish_reason"])
	}
	message := choice["message"].(map[string]any)
	// A tool-calling turn has no prose; "" carries the same meaning without
	// handing the renderer a bare "null" token.
	if message["content"] != "" {
		t.Errorf("chat content = %v, want empty string", message["content"])
	}
	calls := message["tool_calls"].([]any)
	if calls[0].(map[string]any)["function"].(map[string]any)["name"] != "lookup" {
		t.Errorf("chat call name = %v", calls[0])
	}

	anthropic := render.MessagesResponse("m", result)
	if anthropic["stop_reason"] != "tool_use" {
		t.Errorf("anthropic stop_reason = %v", anthropic["stop_reason"])
	}
	content := anthropic["content"].([]any)
	if content[0].(map[string]any)["input"].(map[string]any)["q"] != "hi" {
		t.Errorf("anthropic input = %v", content[0])
	}

	responses := render.ResponsesResponse("m", result)
	output := responses["output"].([]any)
	if output[0].(map[string]any)["type"] != "function_call" {
		t.Errorf("responses output type = %v", output[0])
	}
	if output[0].(map[string]any)["name"] != "lookup" {
		t.Errorf("responses output name = %v", output[0])
	}
}

func TestCollectRaisesUpstreamError(t *testing.T) {
	_, err := render.Collect([]contracts.CanonicalEvent{
		errorEvent("upstream_5xx", "boom"),
	})
	if err == nil {
		t.Fatal("expected error")
	}
	ue, ok := err.(*render.UpstreamError)
	if !ok {
		t.Fatalf("error type = %T: %v", err, err)
	}
	if ue.Code != "upstream_5xx" {
		t.Errorf("code = %q", ue.Code)
	}
}

func TestErrorEventsRenderPerProtocol(t *testing.T) {
	chat := joinFrames(render.RenderChatStream([]contracts.CanonicalEvent{
		errorEvent("upstream_5xx", "boom"),
	}, "m"))
	if !strings.Contains(chat, "\"error\"") || !strings.Contains(chat, "[DONE]") {
		t.Errorf("chat error frames = %q", chat)
	}

	anthropic := joinFrames(render.RenderMessagesStream([]contracts.CanonicalEvent{
		errorEvent("upstream_5xx", "boom"),
	}, "m"))
	if !hasEventFrame(t, render.RenderMessagesStream([]contracts.CanonicalEvent{
		errorEvent("upstream_5xx", "boom"),
	}, "m"), "error") {
		t.Errorf("anthropic error frame missing: %q", anthropic)
	}

	responses := joinFrames(render.RenderResponsesStream([]contracts.CanonicalEvent{
		errorEvent("upstream_5xx", "boom"),
	}, "m"))
	if !strings.Contains(responses, "response.failed") {
		t.Errorf("responses error frame = %q", responses)
	}
}

func TestACallTheUpstreamNeverNamedStillGetsAnID(t *testing.T) {
	result := mustCollect(t, []contracts.CanonicalEvent{
		toolDelta(0, "", "", "{}"),
		done("tool_calls"),
	})
	call := result.ToolCalls[0]
	if !strings.HasPrefix(call.ID, "call_") {
		t.Errorf("id = %q", call.ID)
	}
	if len(call.ID) != 29 { // "call_" + 24 hex chars
		t.Errorf("id length = %d: %q", len(call.ID), call.ID)
	}
	if call.Name != "tool_0" {
		t.Errorf("name = %q", call.Name)
	}
}

func TestTwoCallsInOneResponseGetDifferentIDs(t *testing.T) {
	result := mustCollect(t, []contracts.CanonicalEvent{
		toolDelta(0, "", "", "{}"),
		toolDelta(1, "", "", "{}"),
		done("tool_calls"),
	})
	if len(result.ToolCalls) != 2 {
		t.Fatalf("calls = %d", len(result.ToolCalls))
	}
	if result.ToolCalls[0].ID == result.ToolCalls[1].ID {
		t.Errorf("ids collide: %q", result.ToolCalls[0].ID)
	}
}

func TestTheSameIndexInTwoResponsesGetsDifferentIDs(t *testing.T) {
	first := mustCollect(t, []contracts.CanonicalEvent{toolDelta(0, "", "", "{}"), done("tool_calls")})
	second := mustCollect(t, []contracts.CanonicalEvent{toolDelta(0, "", "", "{}"), done("tool_calls")})
	if first.ToolCalls[0].ID == second.ToolCalls[0].ID {
		t.Errorf("ids collide across responses: %q", first.ToolCalls[0].ID)
	}
}

func TestACallTheUpstreamNamedIsLeftAlone(t *testing.T) {
	result := mustCollect(t, []contracts.CanonicalEvent{
		toolDelta(0, "call_real", "get_weather", "{}"),
		done("tool_calls"),
	})
	call := result.ToolCalls[0]
	if call.ID != "call_real" || call.Name != "get_weather" {
		t.Errorf("call = %+v", call)
	}
}

func chunkIDs(t *testing.T, frames []string) []string {
	t.Helper()
	var ids []string
	for _, payload := range chunkPayloads(t, frames) {
		for _, choiceRaw := range anySlice(payload["choices"]) {
			choice, _ := choiceRaw.(map[string]any)
			delta, _ := choice["delta"].(map[string]any)
			for _, callRaw := range anySlice(delta["tool_calls"]) {
				call, _ := callRaw.(map[string]any)
				if id, ok := call["id"].(string); ok {
					ids = append(ids, id)
				}
			}
		}
	}
	return ids
}

func anySlice(v any) []any {
	if v == nil {
		return nil
	}
	out, _ := v.([]any)
	return out
}

func TestAStreamedIDIsIssuedOnceNotPerDelta(t *testing.T) {
	frames := render.RenderChatStream([]contracts.CanonicalEvent{
		toolDelta(0, "", "", ""),
		toolDelta(0, "", "", `{"city":`),
		toolDelta(0, "", "", `"bj"}`),
		done("tool_calls"),
	}, "m")
	ids := chunkIDs(t, frames)
	if len(ids) != 1 {
		t.Errorf("ids = %v", ids)
	}
}

func TestAStreamedIDFromTheUpstreamIsNotReplaced(t *testing.T) {
	frames := render.RenderChatStream([]contracts.CanonicalEvent{
		toolDelta(0, "call_real", "fn", "{}"),
		done("tool_calls"),
	}, "m")
	ids := chunkIDs(t, frames)
	if len(ids) != 1 || ids[0] != "call_real" {
		t.Errorf("ids = %v", ids)
	}
}

func TestAStreamedCallWithNoNameIsNamedBeforeTheTerminator(t *testing.T) {
	frames := render.RenderChatStream([]contracts.CanonicalEvent{
		toolDelta(0, "", "", `{"a":1}`),
		done("tool_calls"),
	}, "m")
	names := []string{}
	finishSeen := false
	for _, payload := range chunkPayloads(t, frames) {
		for _, choiceRaw := range anySlice(payload["choices"]) {
			choice, _ := choiceRaw.(map[string]any)
			delta, _ := choice["delta"].(map[string]any)
			for _, callRaw := range anySlice(delta["tool_calls"]) {
				fn, _ := callRaw.(map[string]any)["function"].(map[string]any)
				if name, ok := fn["name"].(string); ok && name != "" {
					if finishSeen {
						t.Error("name arrived after the terminator")
					}
					names = append(names, name)
				}
			}
			if choice["finish_reason"] != nil {
				finishSeen = true
			}
		}
	}
	if len(names) == 0 {
		t.Error("no synthetic name emitted")
	}
}

func TestAPromisedToolCallThatNeverArrivesBecomesStop(t *testing.T) {
	frames := render.RenderChatStream([]contracts.CanonicalEvent{
		text("hello"),
		done("tool_calls"),
	}, "minimax/MiniMax-M3.1-Flash")
	out := joinFrames(frames)
	if !strings.Contains(out, "\"finish_reason\":\"stop\"") {
		t.Errorf("missing stop: %q", out)
	}
	// tool_calls must not appear after the finish_reason frame
	afterFinish := out[strings.LastIndex(out, "\"finish_reason\":"):]
	if strings.Contains(afterFinish, "tool_calls") {
		t.Errorf("tool_calls leaked after finish: %q", afterFinish)
	}
}

func TestARealToolCallStillReportsToolCalls(t *testing.T) {
	frames := render.RenderChatStream([]contracts.CanonicalEvent{
		toolDelta(0, "call-1", "Bash", `{"command":"ls"}`),
		done("tool_calls"),
	}, "m")
	out := joinFrames(frames)
	if !strings.Contains(out, "\"finish_reason\":\"tool_calls\"") {
		t.Errorf("missing tool_calls: %q", out)
	}
}

func TestNormalizeFinishReason(t *testing.T) {
	cases := map[string]string{
		"model_length":   "length",
		"end_turn":       "stop",
		"tool_use":       "tool_calls",
		"max_tokens":     "length",
		"stop":           "stop",
		"length":         "length",
		"tool_calls":     "tool_calls",
		"content_filter": "content_filter",
		"":               "stop",
	}
	for in, want := range cases {
		if got := render.NormalizeFinishReason(in); got != want {
			t.Errorf("NormalizeFinishReason(%q) = %q, want %q", in, got, want)
		}
	}
}
