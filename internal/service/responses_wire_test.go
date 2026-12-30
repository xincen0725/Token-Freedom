package service

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/compactionreport"
)

// forwardResponses drives one canonical request through the registry with
// the OpenAI Responses protocol and the given stream flag.
func forwardResponses(t *testing.T, registry *Registry, model string, stream bool) (int, error, string) {
	t.Helper()
	request := retryRequest(model)
	request.Stream = stream
	var frames strings.Builder
	status, err := registry.ForwardWithOptions(request, model, func(frame string) error {
		frames.WriteString(frame)
		return nil
	}, &compactionreport.State{}, ProtocolResponses, stream)
	return status, err, frames.String()
}

// TestResponsesProtocolStreamsResponsesSSEThroughTheRegistry: the third wire
// renders response.created … response.completed with the text delta, and
// carries none of the chat or Anthropic framing.
func TestResponsesProtocolStreamsResponsesSSEThroughTheRegistry(t *testing.T) {
	upstream := &codeartsPoolScript{script: map[string][]nativeReply{
		"AKA": {{status: 200, body: codeartsPoolSSE("responses-hello")}},
	}, used: map[string]int{}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	writeCodeartsState(t, codeartsPoolAccount("acct-a", "AKA"))
	registry := codeartsPoolRegistry(t, "codearts-responses-stream", server.URL)

	status, err, frames := forwardResponses(t, registry, "GLM-5.2", true)
	if err != nil || status != 0 {
		t.Fatalf("status=%d err=%v frames=%q", status, err, frames)
	}
	names := sseFrameNames(frames)
	want := []string{
		"response.created", "response.output_item.added", "response.content_part.added",
		"response.output_text.delta", "response.output_text.done", "response.content_part.done",
		"response.output_item.done", "response.completed",
	}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("frame names = %v, want %v\n%s", names, want, frames)
	}
	if strings.Contains(frames, "chat.completion") || strings.Contains(frames, "data: [DONE]") || strings.Contains(frames, "message_start") {
		t.Fatalf("foreign protocol framing leaked into the Responses stream: %s", frames)
	}
	created := decodeSSEJSON(t, frames, 0)
	response := created["response"].(map[string]any)
	if response["object"] != "response" || response["status"] != "in_progress" || response["model"] != "GLM-5.2" {
		t.Fatalf("response.created = %#v", created)
	}
	if id, _ := response["id"].(string); !strings.HasPrefix(id, "resp_") {
		t.Fatalf("response id = %v", response["id"])
	}
	delta := decodeSSEJSON(t, frames, 3)
	if delta["type"] != "response.output_text.delta" || delta["delta"] != "responses-hello" {
		t.Fatalf("text delta = %#v", delta)
	}
	completed := decodeSSEJSON(t, frames, len(names)-1)
	final := completed["response"].(map[string]any)
	if final["status"] != "completed" {
		t.Fatalf("completed = %#v", completed)
	}
	output := final["output"].([]any)
	if output[0].(map[string]any)["type"] != "message" {
		t.Fatalf("output = %#v", output)
	}
	calls, _ := upstream.snapshot()
	if calls != 1 {
		t.Fatalf("upstream calls = %d, want 1", calls)
	}
}

// TestResponsesProtocolBuffersOneResponseDocument: stream=false collects the
// turn into one response JSON document handed to out exactly once.
func TestResponsesProtocolBuffersOneResponseDocument(t *testing.T) {
	upstream := &codeartsPoolScript{script: map[string][]nativeReply{
		"AKA": {{status: 200, body: "data: {\"model\":\"GLM-5.2\",\"choices\":[{\"delta\":{\"content\":\"answer\"},\"finish_reason\":null}]}\n\n" +
			"data: {\"model\":\"GLM-5.2\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":4,\"total_tokens\":15}}\n\n" +
			"data: [DONE]\n\n"}},
	}, used: map[string]int{}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	writeCodeartsState(t, codeartsPoolAccount("acct-a", "AKA"))
	registry := codeartsPoolRegistry(t, "codearts-responses-buffer", server.URL)

	request := retryRequest("GLM-5.2")
	request.Stream = false
	var writes []string
	status, err := registry.ForwardWithOptions(request, "GLM-5.2", func(chunk string) error {
		writes = append(writes, chunk)
		return nil
	}, &compactionreport.State{}, ProtocolResponses, false)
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
	if decoded["object"] != "response" || decoded["status"] != "completed" || decoded["model"] != "GLM-5.2" {
		t.Fatalf("document = %#v", decoded)
	}
	if id, _ := decoded["id"].(string); !strings.HasPrefix(id, "resp_") || len(id) != 5+32 {
		t.Fatalf("id = %v", decoded["id"])
	}
	output := decoded["output"].([]any)
	if len(output) != 1 {
		t.Fatalf("output = %#v", output)
	}
	item := output[0].(map[string]any)
	content := item["content"].([]any)[0].(map[string]any)
	if item["type"] != "message" || content["type"] != "output_text" || content["text"] != "answer" {
		t.Fatalf("item = %#v", item)
	}
	usage := decoded["usage"].(map[string]any)
	if usage["input_tokens"].(float64) != 11 || usage["output_tokens"].(float64) != 4 {
		t.Fatalf("usage = %#v", usage)
	}
}

// TestResponsesProtocolPreStreamErrorAndInBandError: a first-frame failure
// surfaces as the typed error with no frame written; an in-band ERROR after
// text renders response.failed and stops without a completed frame.
func TestResponsesProtocolPreStreamErrorAndInBandError(t *testing.T) {
	t.Run("pre-stream", func(t *testing.T) {
		upstream := &codeartsPoolScript{script: map[string][]nativeReply{
			"AKA": {{status: 403, body: `{"error_code":"TM.00001041","error_msg":"concurrency full"}`}},
		}, used: map[string]int{}}
		server := httptest.NewServer(upstream)
		t.Cleanup(server.Close)
		writeCodeartsState(t, codeartsPoolAccount("acct-a", "AKA"))
		registry := codeartsPoolRegistry(t, "codearts-responses-preerr", server.URL)
		status, err, frames := forwardResponses(t, registry, "GLM-5.2", true)
		if err == nil {
			t.Fatal("expected pre-stream error")
		}
		if frames != "" {
			t.Fatalf("nothing may be written before the error is classified: %q", frames)
		}
		presented := PresentError(err)
		if presented.Status != 502 || presented.Code != "pool_busy" || presented.Type != "upstream_error" {
			t.Fatalf("status=%d presented=%+v", status, presented)
		}
	})
	t.Run("in-band after text", func(t *testing.T) {
		upstream := &codeartsPoolScript{script: map[string][]nativeReply{
			"AKA": {{status: 200, body: "data: {\"model\":\"GLM-5.2\",\"choices\":[{\"delta\":{\"content\":\"partial\"},\"finish_reason\":null}]}\n\n" +
				"data: {\"error_code\":\"X.500\",\"error_msg\":\"exploded mid-turn\"}\n\n"}},
		}, used: map[string]int{}}
		server := httptest.NewServer(upstream)
		t.Cleanup(server.Close)
		writeCodeartsState(t, codeartsPoolAccount("acct-a", "AKA"))
		registry := codeartsPoolRegistry(t, "codearts-responses-inband", server.URL)
		_, err, frames := forwardResponses(t, registry, "GLM-5.2", true)
		if err != nil {
			t.Fatalf("in-band error is rendered, not returned: %v", err)
		}
		names := sseFrameNames(frames)
		if len(names) == 0 || names[0] != "response.created" || names[len(names)-1] != "response.failed" {
			t.Fatalf("frame names = %v\n%s", names, frames)
		}
		if strings.Contains(frames, "response.completed") {
			t.Fatalf("response.failed must end the stream: %s", frames)
		}
		failed := decodeSSEJSON(t, frames, len(names)-1)
		response := failed["response"].(map[string]any)
		errBody := response["error"].(map[string]any)
		if response["status"] != "failed" || errBody["code"] != "X.500" || !strings.Contains(errBody["message"].(string), "exploded mid-turn") {
			t.Fatalf("failed frame = %#v", failed)
		}
	})
}
