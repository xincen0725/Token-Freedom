package service

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/compactionreport"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
)

// forwardMessages drives one Anthropic-shaped canonical request through the
// registry with the Messages protocol and the given stream flag.
func forwardMessages(t *testing.T, registry *Registry, model string, stream bool) (int, error, string) {
	t.Helper()
	request := retryRequest(model)
	request.Stream = stream
	var frames strings.Builder
	status, err := registry.ForwardWithOptions(request, model, func(frame string) error {
		frames.WriteString(frame)
		return nil
	}, &compactionreport.State{}, ProtocolMessages, stream)
	return status, err, frames.String()
}

func sseFrameNames(frames string) []string {
	names := []string{}
	for _, line := range strings.Split(frames, "\n") {
		if strings.HasPrefix(line, "event: ") {
			names = append(names, strings.TrimPrefix(line, "event: "))
		}
	}
	return names
}

func decodeSSEJSON(t *testing.T, frames string, index int) map[string]any {
	t.Helper()
	seen := 0
	for _, line := range strings.Split(frames, "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		if seen == index {
			var out map[string]any
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &out); err != nil {
				t.Fatalf("frame %d data is not JSON: %v (%q)", index, err, line)
			}
			return out
		}
		seen++
	}
	t.Fatalf("no data line at index %d in %q", index, frames)
	return nil
}

// TestMessagesProtocolStreamsAnthropicSSEThroughTheRegistry: the route-level
// pipeline renders the Anthropic wire when asked: message_start first, the
// text delta as content_block_delta, then message_delta/message_stop, with
// no OpenAI chunk anywhere.
func TestMessagesProtocolStreamsAnthropicSSEThroughTheRegistry(t *testing.T) {
	upstream := &codeartsPoolScript{script: map[string][]nativeReply{
		"AKA": {{status: 200, body: codeartsPoolSSE("anthropic-hello")}},
	}, used: map[string]int{}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	writeCodeartsState(t, codeartsPoolAccount("acct-a", "AKA"))
	registry := codeartsPoolRegistry(t, "codearts-messages-stream", server.URL)

	status, err, frames := forwardMessages(t, registry, "GLM-5.2", true)
	if err != nil || status != 0 {
		t.Fatalf("status=%d err=%v frames=%q", status, err, frames)
	}
	names := sseFrameNames(frames)
	want := []string{"message_start", "content_block_start", "content_block_delta", "content_block_stop", "message_delta", "message_stop"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("frame names = %v, want %v\n%s", names, want, frames)
	}
	if strings.Contains(frames, "chat.completion") || strings.Contains(frames, "data: [DONE]") {
		t.Fatalf("OpenAI framing leaked into the Anthropic stream: %s", frames)
	}
	start := decodeSSEJSON(t, frames, 0)
	message := start["message"].(map[string]any)
	if message["model"] != "GLM-5.2" || message["role"] != "assistant" {
		t.Fatalf("message_start = %#v", start)
	}
	delta := decodeSSEJSON(t, frames, 2)
	body := delta["delta"].(map[string]any)
	if body["type"] != "text_delta" || body["text"] != "anthropic-hello" {
		t.Fatalf("text delta = %#v", delta)
	}
	if md := decodeSSEJSON(t, frames, 4); md["delta"].(map[string]any)["stop_reason"] != "stop" {
		t.Fatalf("message_delta = %#v", md)
	}
	if stop := decodeSSEJSON(t, frames, 5); stop["type"] != "message_stop" {
		t.Fatalf("message_stop = %#v", stop)
	}
	calls, _ := upstream.snapshot()
	if calls != 1 {
		t.Fatalf("upstream calls = %d, want 1", calls)
	}
}

// TestMessagesProtocolBuffersOneMessageDocument: stream=false collects the
// upstream turn into one JSON document with the Anthropic message shape:
// content blocks (thinking then text), stop_reason, usage with source; the
// out callback receives it exactly once and no SSE frame.
func TestMessagesProtocolBuffersOneMessageDocument(t *testing.T) {
	upstream := &codeartsPoolScript{script: map[string][]nativeReply{
		"AKA": {{status: 200, body: "data: {\"model\":\"GLM-5.2\",\"choices\":[{\"delta\":{\"reasoning_content\":\"ponder\",\"content\":\"answer\"},\"finish_reason\":null}]}\n\n" +
			"data: {\"model\":\"GLM-5.2\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":4,\"total_tokens\":15}}\n\n" +
			"data: [DONE]\n\n"}},
	}, used: map[string]int{}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	writeCodeartsState(t, codeartsPoolAccount("acct-a", "AKA"))
	registry := codeartsPoolRegistry(t, "codearts-messages-buffer", server.URL)

	request := retryRequest("GLM-5.2")
	request.Stream = false
	var writes []string
	status, err := registry.ForwardWithOptions(request, "GLM-5.2", func(chunk string) error {
		writes = append(writes, chunk)
		return nil
	}, &compactionreport.State{}, ProtocolMessages, false)
	if err != nil || status != 0 {
		t.Fatalf("status=%d err=%v", status, err)
	}
	if len(writes) != 1 {
		t.Fatalf("buffered turn must hand over one document, got %d writes: %q", len(writes), writes)
	}
	document := writes[0]
	if strings.Contains(document, "data:") || strings.Contains(document, "\n") {
		t.Fatalf("buffered document is not one JSON line: %q", document)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(document), &decoded); err != nil {
		t.Fatalf("document is not JSON: %v", err)
	}
	if decoded["type"] != "message" || decoded["role"] != "assistant" || decoded["model"] != "GLM-5.2" {
		t.Fatalf("document = %#v", decoded)
	}
	if id, _ := decoded["id"].(string); !strings.HasPrefix(id, "msg_") || len(id) != 4+32 {
		t.Fatalf("id = %v", decoded["id"])
	}
	if decoded["stop_reason"] != "stop" {
		t.Fatalf("stop_reason = %v", decoded["stop_reason"])
	}
	content := decoded["content"].([]any)
	if len(content) != 2 {
		t.Fatalf("content blocks = %#v", content)
	}
	if block := content[0].(map[string]any); block["type"] != "thinking" || block["thinking"] != "ponder" {
		t.Fatalf("thinking block = %#v", block)
	}
	if block := content[1].(map[string]any); block["type"] != "text" || block["text"] != "answer" {
		t.Fatalf("text block = %#v", block)
	}
	usage := decoded["usage"].(map[string]any)
	if usage["input_tokens"] != float64(11) || usage["output_tokens"] != float64(4) {
		t.Fatalf("usage = %#v", usage)
	}
	// Usage.source is omitted when the adapter left it empty (Go Usage is a
	// plain struct; only a non-empty source is rendered).
	if _, has := usage["source"]; has {
		t.Fatalf("codearts usage carries no source: %#v", usage)
	}
	if strings.Contains(document, `\u`) {
		t.Fatalf("document must not escape non-ASCII: %s", document)
	}
}

// TestMessagesProtocolBuffersTheChatWireToo: the same buffered path with
// ProtocolChat renders an OpenAI chat.completion document (object
// chat.completion, choices[0].message, finish_reason).
func TestMessagesProtocolBuffersTheChatWireToo(t *testing.T) {
	upstream := &codeartsPoolScript{script: map[string][]nativeReply{
		"AKA": {{status: 200, body: codeartsPoolSSE("chat-buffered")}},
	}, used: map[string]int{}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	writeCodeartsState(t, codeartsPoolAccount("acct-a", "AKA"))
	registry := codeartsPoolRegistry(t, "codearts-chat-buffer", server.URL)

	request := retryRequest("GLM-5.2")
	request.Stream = false
	var writes []string
	_, err := registry.ForwardWithOptions(request, "GLM-5.2", func(chunk string) error {
		writes = append(writes, chunk)
		return nil
	}, &compactionreport.State{}, ProtocolChat, false)
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if len(writes) != 1 {
		t.Fatalf("writes = %d, want 1", len(writes))
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(writes[0]), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["object"] != "chat.completion" {
		t.Fatalf("object = %v", decoded["object"])
	}
	choice := decoded["choices"].([]any)[0].(map[string]any)
	if choice["finish_reason"] != "stop" || choice["message"].(map[string]any)["content"] != "chat-buffered" {
		t.Fatalf("choice = %#v", choice)
	}
	if _, has := choice["message"].(map[string]any)["reasoning_content"]; has {
		t.Fatalf("no reasoning in this turn: %#v", choice["message"])
	}
}

// TestMessagesProtocolBufferedErrorFrameAnswersRealHTTPError: an ERROR event
// before anything was written is a real HTTP failure on both the streaming
// and the buffered Messages wire, presented through PresentError (legacy
// _prefetch_first / collect -> api_error_for_event), never a 200 document.
func TestMessagesProtocolBufferedErrorFrameAnswersRealHTTPError(t *testing.T) {
	for _, stream := range []bool{true, false} {
		name := "buffered"
		if stream {
			name = "streaming"
		}
		t.Run(name, func(t *testing.T) {
			upstream := &codeartsPoolScript{script: map[string][]nativeReply{
				"AKA": {{status: 200, body: "data: {\"error_code\":\"content_filtered\",\"error_msg\":\"blocked by moderation\"}\n\n"}},
			}, used: map[string]int{}}
			server := httptest.NewServer(upstream)
			t.Cleanup(server.Close)
			writeCodeartsState(t, codeartsPoolAccount("acct-a", "AKA"))
			registry := codeartsPoolRegistry(t, "codearts-messages-error", server.URL)

			status, err, frames := forwardMessages(t, registry, "GLM-5.2", stream)
			if err == nil {
				t.Fatalf("ERROR frame must surface as an error, got status=%d frames=%q", status, frames)
			}
			if frames != "" {
				t.Fatalf("no bytes may reach the client before the error: %q", frames)
			}
			presented := PresentError(err)
			if presented.Status != 400 || presented.Code != "content_filtered" || presented.Type != "invalid_request_error" {
				t.Fatalf("presented = %+v", presented)
			}
			if !strings.Contains(presented.Message, "blocked by moderation") {
				t.Fatalf("message = %q", presented.Message)
			}
		})
	}
}

// TestMessagesProtocolBufferedMidStreamErrorWinsOverPartialText: when the
// upstream emits text and then an ERROR frame, a buffered turn surfaces the
// error as a real HTTP failure (legacy collect raises on the ERROR event it
// meets, even after partial text), never a half document with 200.
func TestMessagesProtocolBufferedMidStreamErrorWinsOverPartialText(t *testing.T) {
	upstream := &codeartsPoolScript{script: map[string][]nativeReply{
		"AKA": {{status: 200, body: "data: {\"model\":\"GLM-5.2\",\"choices\":[{\"delta\":{\"content\":\"partial\"},\"finish_reason\":null}]}\n\n" +
			"data: {\"error_code\":\"X.500\",\"error_msg\":\"exploded mid-turn\"}\n\n"}},
	}, used: map[string]int{}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	writeCodeartsState(t, codeartsPoolAccount("acct-a", "AKA"))
	registry := codeartsPoolRegistry(t, "codearts-messages-mid-error", server.URL)

	status, err, frames := forwardMessages(t, registry, "GLM-5.2", false)
	if err == nil || frames != "" {
		t.Fatalf("mid-stream error on buffered turn: status=%d err=%v frames=%q", status, err, frames)
	}
	presented := PresentError(err)
	if presented.Status != 520 && presented.Status != 502 {
		t.Fatalf("presented status = %d (%+v)", presented.Status, presented)
	}
	if !strings.Contains(presented.Message, "exploded mid-turn") {
		t.Fatalf("presented message = %q", presented.Message)
	}
	// Streaming keeps the legacy shape: 200 SSE with text, then the error frame.
	status, err, frames = forwardMessages(t, registry, "GLM-5.2", true)
	if err != nil || status != 0 {
		t.Fatalf("streaming mid-stream error must be in-band: status=%d err=%v", status, err)
	}
	names := sseFrameNames(frames)
	if len(names) < 3 || names[len(names)-1] != "error" || names[0] != "message_start" {
		t.Fatalf("streaming error frame not at the tail: %v\n%s", names, frames)
	}
	if !strings.Contains(frames, "exploded mid-turn") || strings.Contains(frames, "message_stop") {
		t.Fatalf("in-band error frame wrong: %s", frames)
	}
}

// TestMessagesProtocolBufferedRaisedErrorBeforeOutput: an adapter error
// raised before any event reaches the caller untouched on both stream flags
// (status from the error, nothing written to out).
func TestMessagesProtocolBufferedRaisedErrorBeforeOutput(t *testing.T) {
	for _, stream := range []bool{true, false} {
		name := "buffered"
		if stream {
			name = "streaming"
		}
		t.Run(name, func(t *testing.T) {
			upstream := &codeartsPoolScript{script: map[string][]nativeReply{
				"AKA": {{status: 503, body: `{"error_code":"X.503","error_msg":"unavailable"}`}},
			}, used: map[string]int{}}
			server := httptest.NewServer(upstream)
			t.Cleanup(server.Close)
			writeCodeartsState(t, codeartsPoolAccount("acct-a", "AKA"))
			registry := codeartsPoolRegistry(t, "codearts-messages-raised", server.URL)
			status, err, frames := forwardMessages(t, registry, "GLM-5.2", stream)
			if err == nil {
				t.Fatalf("503 must surface as an error: status=%d frames=%q", status, frames)
			}
			if status != 502 {
				t.Fatalf("status = %d, want the adapter's 502 (err %v)", status, err)
			}
			if frames != "" {
				t.Fatalf("nothing may be written before the error: %q", frames)
			}
			presented := PresentError(err)
			if presented.Status != 502 || presented.Code != "upstream_error" || presented.Type != "upstream_error" {
				t.Fatalf("presented = %+v", presented)
			}
			calls, _ := upstream.snapshot()
			if calls != 2 {
				t.Fatalf("503 is retried once before giving up: calls=%d", calls)
			}
		})
	}
}

// TestStreamRequiredOnlyForNonStreamingRequests: the stream-only guard fires
// only when the runtime setting is on AND the request did not ask for
// streaming; it is a pure Registry check with no provider resolution.
func TestStreamRequiredOnlyForNonStreamingRequests(t *testing.T) {
	settings := runtimesettings.New(t.TempDir() + "/settings.json")
	registry := &Registry{Settings: settings}
	streaming := retryRequest("m")
	buffered := retryRequest("m")
	buffered.Stream = false
	if registry.StreamRequired(buffered) || registry.StreamRequired(streaming) {
		t.Fatal("default settings must not require streaming")
	}
	settings.UpdateFrom(map[string]any{"require_stream": true})
	if registry.StreamRequired(streaming) {
		t.Fatal("stream=true passes the guard")
	}
	if !registry.StreamRequired(buffered) {
		t.Fatal("stream=false must be refused once require_stream is on")
	}
	var nilRegistry *Registry
	if nilRegistry.StreamRequired(buffered) {
		t.Fatal("nil registry never requires streaming")
	}
	registry.Settings = nil
	if registry.StreamRequired(buffered) {
		t.Fatal("nil settings never require streaming")
	}
}

// TestParseMessagesMapsAnthropicBody pins the service wrapper: Anthropic
// body → canonical request with stream flag, system prompt lifted, metadata
// client tagged, session key read from the same headers the chat parser uses.
func TestParseMessagesMapsAnthropicBody(t *testing.T) {
	data := map[string]any{
		"model":      "glm-5.2",
		"max_tokens": float64(64),
		"system":     "be brief",
		"stream":     true,
		"messages": []any{
			map[string]any{"role": "user", "content": "hi"},
			map[string]any{"role": "assistant", "content": "hello"},
			map[string]any{"role": "user", "content": "again"},
		},
	}
	parsed, err := ParseMessages(data, map[string]string{"x-session-affinity": "aff-1"})
	if err != nil {
		t.Fatalf("ParseMessages: %v", err)
	}
	if parsed.Model != "glm-5.2" || !parsed.Stream || parsed.MaxTokens != 64 {
		t.Fatalf("parsed = %+v", parsed)
	}
	if len(parsed.Messages) != 4 || parsed.Messages[0].Role != contracts.RoleSystem || *parsed.Messages[0].Content != "be brief" {
		t.Fatalf("messages = %+v", parsed.Messages)
	}
	if parsed.Metadata.SessionID != "aff-1" {
		t.Fatalf("session id = %q, want the header affinity", parsed.Metadata.SessionID)
	}
	if parsed.Metadata.Client != "anthropic.messages" {
		t.Fatalf("client tag = %q", parsed.Metadata.Client)
	}
	// Invalid shapes come back as parser errors (→ route 400).
	if _, err := ParseMessages(map[string]any{"model": "m", "messages": "nope"}, nil); err == nil {
		t.Fatal("non-array messages must error")
	}
	if _, err := ParseMessages(map[string]any{"messages": []any{}}, nil); err == nil {
		t.Fatal("missing model must error")
	}
}
