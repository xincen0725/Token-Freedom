package httpd

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/codearts"
	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
)

// postMessages sends one Anthropic-body request through the assembled
// handler. headers are applied verbatim (Authorization, x-api-key, ...).
func postMessages(t *testing.T, srv *Server, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:9999"
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

// anthropicBody is one Anthropic /v1/messages request body bound for GLM-5.2.
func anthropicBody(extra string) string {
	body := `{"model":"GLM-5.2","max_tokens":64,"messages":[{"role":"user","content":"hi"}]`
	if extra != "" {
		body += "," + extra
	}
	return body + "}"
}

func sseNames(body string) []string {
	names := []string{}
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "event: ") {
			names = append(names, strings.TrimPrefix(line, "event: "))
		}
	}
	return names
}

func sseDataJSON(t *testing.T, body string, index int) map[string]any {
	t.Helper()
	seen := 0
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		if seen == index {
			var out map[string]any
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &out); err != nil {
				t.Fatalf("frame %d is not JSON: %v (%q)", index, err, line)
			}
			return out
		}
		seen++
	}
	t.Fatalf("no data line %d in %q", index, body)
	return nil
}

// TestMessagesDirectStreamsAnthropicSSE: POST /v1/messages on the direct
// engine answers text/event-stream with the Anthropic wire (message_start,
// content_block_*, message_delta, message_stop), cache headers, and no
// OpenAI chunk.
func TestMessagesDirectStreamsAnthropicSSE(t *testing.T) {
	srv, upstream, _ := codeartsPoolServer(t,
		[]*codearts.Account{codeartsHTTPAccount("acct-a", "AKA")},
		map[string][]upstreamReply{"AKA": {{status: 200, body: codeartsPoolSSE("messages-hello")}}})
	rec := postMessages(t, srv, anthropicBody(`"stream":true`), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content-type = %q", ct)
	}
	if rec.Header().Get("Cache-Control") != "no-cache" || rec.Header().Get("X-Accel-Buffering") != "no" {
		t.Fatalf("stream headers = %v", rec.Header())
	}
	want := []string{"message_start", "content_block_start", "content_block_delta", "content_block_stop", "message_delta", "message_stop"}
	if got := sseNames(rec.Body.String()); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("events = %v, want %v\n%s", got, want, rec.Body.String())
	}
	if rec.Body.String() == "" || strings.Contains(rec.Body.String(), "chat.completion") || strings.Contains(rec.Body.String(), "data: [DONE]") {
		t.Fatalf("OpenAI framing leaked: %s", rec.Body.String())
	}
	if delta := sseDataJSON(t, rec.Body.String(), 2); delta["delta"].(map[string]any)["text"] != "messages-hello" {
		t.Fatalf("delta = %#v", delta)
	}
	if calls, _ := upstream.snapshot(); calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
}

// TestMessagesDirectBuffersMessageJSONWhenStreamIsAbsentOrFalse: without
// stream:true the endpoint answers application/json with one Anthropic
// message document: type message, assistant role, content blocks, stop_reason
// and usage; no SSE, no cache headers.
func TestMessagesDirectBuffersMessageJSONWhenStreamIsAbsentOrFalse(t *testing.T) {
	for _, extra := range []string{"", `"stream":false`} {
		name := "stream absent"
		if extra != "" {
			name = "stream false"
		}
		t.Run(name, func(t *testing.T) {
			srv, upstream, _ := codeartsPoolServer(t,
				[]*codearts.Account{codeartsHTTPAccount("acct-a", "AKA")},
				map[string][]upstreamReply{"AKA": {{status: 200, body: codeartsPoolSSE("buffered-hello")}}})
			rec := postMessages(t, srv, anthropicBody(extra), map[string]string{"Authorization": "Bearer x"})
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
			}
			if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
				t.Fatalf("content-type = %q", ct)
			}
			if rec.Header().Get("Cache-Control") != "" || strings.Contains(rec.Body.String(), "data:") {
				t.Fatalf("buffered response carries stream artefacts: %v %q", rec.Header(), rec.Body.String())
			}
			var document map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &document); err != nil {
				t.Fatalf("document is not JSON: %v (%s)", err, rec.Body.String())
			}
			if document["type"] != "message" || document["role"] != "assistant" || document["model"] != "GLM-5.2" || document["stop_reason"] != "stop" {
				t.Fatalf("document = %#v", document)
			}
			content := document["content"].([]any)
			if len(content) != 1 || content[0].(map[string]any)["type"] != "text" || content[0].(map[string]any)["text"] != "buffered-hello" {
				t.Fatalf("content = %#v", content)
			}
			if usage := document["usage"].(map[string]any); usage["input_tokens"] == nil || usage["output_tokens"] == nil {
				t.Fatalf("usage = %#v", usage)
			}
			if calls, _ := upstream.snapshot(); calls != 1 {
				t.Fatalf("calls = %d, want 1", calls)
			}
		})
	}
}

// TestMessagesDirectRequiresAnthropicOrBearerCredentials: with API keys
// configured, x-api-key and api-key are accepted like a bearer token
// (legacy require_api_key fallback); missing or wrong keys answer the same
// 401 envelopes and never reach upstream.
func TestMessagesDirectRequiresAnthropicOrBearerCredentials(t *testing.T) {
	srv, upstream, _ := codeartsPoolServer(t,
		[]*codearts.Account{codeartsHTTPAccount("acct-a", "AKA")},
		map[string][]upstreamReply{"AKA": {{status: 200, body: codeartsPoolSSE("hello")}}})
	srv.Config.APIKeys = []string{"sk-good"}
	cases := []struct {
		name    string
		headers map[string]string
		status  int
		code    string
		message string
	}{
		{"x-api-key good", map[string]string{"x-api-key": "sk-good"}, 200, "", ""},
		{"api-key good", map[string]string{"api-key": "sk-good"}, 200, "", ""},
		{"bearer good", map[string]string{"Authorization": "Bearer sk-good"}, 200, "", ""},
		{"x-api-key wrong", map[string]string{"x-api-key": "nope"}, 401, "invalid_api_key", "invalid api key"},
		{"api-key wrong", map[string]string{"api-key": "nope"}, 401, "invalid_api_key", "invalid api key"},
		{"bearer wrong", map[string]string{"Authorization": "Bearer nope"}, 401, "invalid_api_key", "invalid api key"},
		{"no credentials", nil, 401, "invalid_api_key", "missing bearer token"},
		{"bearer wins when both present", map[string]string{"Authorization": "Bearer nope", "x-api-key": "sk-good"}, 401, "invalid_api_key", "invalid api key"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := postMessages(t, srv, anthropicBody(`"stream":true`), tc.headers)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tc.status, rec.Body.String())
			}
			if tc.status == 200 {
				if !strings.Contains(rec.Body.String(), "message_stop") {
					t.Fatalf("stream body: %s", rec.Body.String())
				}
				return
			}
			envelope, _ := decodeErrorEnvelope(t, rec)["error"].(map[string]any)
			if envelope == nil || envelope["code"] != tc.code || envelope["type"] != "authentication_error" || envelope["message"] != tc.message {
				t.Fatalf("envelope = %#v", envelope)
			}
		})
	}
	if calls, _ := upstream.snapshot(); calls != 3 {
		t.Fatalf("only the three accepted credentials may reach upstream: calls=%d", calls)
	}
}

// TestMessagesDirectRejectsBadBodiesBeforeUpstream: invalid JSON and
// invalid Anthropic shapes answer 400 invalid_request JSON, and no upstream
// call is made.
func TestMessagesDirectRejectsBadBodiesBeforeUpstream(t *testing.T) {
	srv, upstream, _ := codeartsPoolServer(t,
		[]*codearts.Account{codeartsHTTPAccount("acct-a", "AKA")}, map[string][]upstreamReply{})
	cases := []struct{ name, body, message string }{
		{"invalid JSON", `{"model":`, "request body must be valid JSON"},
		{"messages not an array", `{"model":"GLM-5.2","messages":"hi"}`, "messages must be a non-empty array"},
		{"missing model", `{"messages":[{"role":"user","content":"hi"}]}`, "model is required"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := postMessages(t, srv, tc.body, nil)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body %s)", rec.Code, rec.Body.String())
			}
			envelope, _ := decodeErrorEnvelope(t, rec)["error"].(map[string]any)
			if envelope == nil || envelope["code"] != "invalid_request" || envelope["type"] != "invalid_request_error" || envelope["message"] != tc.message {
				t.Fatalf("envelope = %#v", envelope)
			}
		})
	}
	if calls, _ := upstream.snapshot(); calls != 0 {
		t.Fatalf("bad bodies must never reach upstream: calls=%d", calls)
	}
}

// TestMessagesDirectRequireStreamRefusesNonStreamingTurns: with the runtime
// switch require_stream on, a non-streaming /v1/messages turn answers 400
// stream_required with the legacy message and no upstream call; the
// stream:true form passes. The switch is round-tripped through the console
// runtime endpoint.
func TestMessagesDirectRequireStreamRefusesNonStreamingTurns(t *testing.T) {
	srv, upstream, _ := codeartsPoolServer(t,
		[]*codearts.Account{codeartsHTTPAccount("acct-a", "AKA")},
		map[string][]upstreamReply{"AKA": {{status: 200, body: codeartsPoolSSE("served")}}})
	srv.Settings = runtimesettings.New(t.TempDir() + "/settings.json")
	// main wires the same Settings document into the registry; do the same.
	srv.Registry.Settings = srv.Settings
	rec := do(t, srv, "POST", "/api/console/settings/runtime", `{"require_stream":true}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"require_stream":true`) {
		t.Fatalf("runtime toggle: status=%d body=%s", rec.Code, rec.Body.String())
	}
	// Non-streaming messages → 400 stream_required.
	refused := postMessages(t, srv, anthropicBody(""), nil)
	if refused.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body %s)", refused.Code, refused.Body.String())
	}
	envelope, _ := decodeErrorEnvelope(t, refused)["error"].(map[string]any)
	if envelope == nil || envelope["code"] != "stream_required" || envelope["type"] != "invalid_request_error" ||
		envelope["message"] != "本网关已开启「仅流式」：请把 stream 设为 true 再请求（服务端不缓冲长响应，非流式容易超时）" {
		t.Fatalf("envelope = %#v", envelope)
	}
	if calls, _ := upstream.snapshot(); calls != 0 {
		t.Fatalf("refused turn must not reach upstream: calls=%d", calls)
	}
	// Non-streaming chat shares the guard.
	chat := postChat(t, srv, []byte(`{"model":"GLM-5.2","messages":[{"role":"user","content":"hi"}]}`))
	if chat.Code != http.StatusBadRequest || !strings.Contains(chat.Body.String(), `"code":"stream_required"`) {
		t.Fatalf("chat non-stream: status=%d body=%s", chat.Code, chat.Body.String())
	}
	// stream:true passes and is served.
	served := postMessages(t, srv, anthropicBody(`"stream":true`), nil)
	if served.Code != http.StatusOK || !strings.Contains(served.Body.String(), "message_stop") {
		t.Fatalf("streaming turn: status=%d body=%s", served.Code, served.Body.String())
	}
	if calls, _ := upstream.snapshot(); calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
}

// TestChatDirectBuffersChatCompletionJSONWhenStreamIsAbsent: the OpenAI wire
// gains the same buffered path side by side with streaming: no stream flag
// answers one chat.completion JSON document instead of SSE.
func TestChatDirectBuffersChatCompletionJSONWhenStreamIsAbsent(t *testing.T) {
	srv, upstream, _ := codeartsPoolServer(t,
		[]*codearts.Account{codeartsHTTPAccount("acct-a", "AKA")},
		map[string][]upstreamReply{"AKA": {{status: 200, body: codeartsPoolSSE("chat-buffered")}}})
	rec := postChat(t, srv, []byte(`{"model":"GLM-5.2","messages":[{"role":"user","content":"hi"}]}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("content-type = %q", ct)
	}
	if strings.Contains(rec.Body.String(), "data:") {
		t.Fatalf("buffered chat must not be SSE: %s", rec.Body.String())
	}
	var document map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &document); err != nil {
		t.Fatalf("not JSON: %v (%s)", err, rec.Body.String())
	}
	if document["object"] != "chat.completion" {
		t.Fatalf("object = %v", document["object"])
	}
	choice := document["choices"].([]any)[0].(map[string]any)
	if choice["message"].(map[string]any)["content"] != "chat-buffered" || choice["finish_reason"] != "stop" {
		t.Fatalf("choice = %#v", choice)
	}
	if calls, _ := upstream.snapshot(); calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
}

// TestMessagesDirectPrestreamErrorIsRealJSONError: an upstream refusal
// before any token answers a real JSON error on /v1/messages for both the
// streaming and buffered shapes, never a 200 stream/document, and the
// adapter's Retry-After is not forwarded by the presenter.
func TestMessagesDirectPrestreamErrorIsRealJSONError(t *testing.T) {
	for _, stream := range []bool{true, false} {
		name := "buffered"
		extra := ""
		if stream {
			name = "streaming"
			extra = `"stream":true`
		}
		t.Run(name, func(t *testing.T) {
			srv, _, _ := codeartsPoolServer(t,
				[]*codearts.Account{codeartsHTTPAccount("acct-a", "AKA")},
				map[string][]upstreamReply{"AKA": {{status: 403, body: `{"error_code":"TM.00001041","error_msg":"concurrency full"}`}}})
			rec := postMessages(t, srv, anthropicBody(extra), nil)
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("status = %d, want 502 (body %s)", rec.Code, rec.Body.String())
			}
			if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
				t.Fatalf("content-type = %q", ct)
			}
			if rec.Header().Get("Retry-After") != "" || strings.Contains(rec.Body.String(), "data:") || strings.Contains(rec.Body.String(), "message_start") {
				t.Fatalf("no stream/retry-after on a pre-stream refusal: %v %q", rec.Header(), rec.Body.String())
			}
			envelope, _ := decodeErrorEnvelope(t, rec)["error"].(map[string]any)
			if envelope == nil || envelope["code"] != "pool_busy" || envelope["type"] != "upstream_error" ||
				!strings.Contains(envelope["message"].(string), "concurrency full") {
				t.Fatalf("envelope = %#v", envelope)
			}
		})
	}
}

// TestMessagesDirectMidStreamErrorShape: text then an in-band ERROR frame.
// Streaming: HTTP 200 SSE ending in event: error (api_error) and no
// message_stop. Buffered: a real JSON HTTP error, because collect raises on
// the ERROR event even after partial text.
func TestMessagesDirectMidStreamErrorShape(t *testing.T) {
	reply := upstreamReply{status: 200, body: "data: {\"model\":\"GLM-5.2\",\"choices\":[{\"delta\":{\"content\":\"partial\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"error_code\":\"X.500\",\"error_msg\":\"exploded mid-turn\"}\n\n"}
	t.Run("streaming", func(t *testing.T) {
		srv, _, _ := codeartsPoolServer(t, []*codearts.Account{codeartsHTTPAccount("acct-a", "AKA")}, map[string][]upstreamReply{"AKA": {reply}})
		rec := postMessages(t, srv, anthropicBody(`"stream":true`), nil)
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
			t.Fatalf("status=%d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
		}
		names := sseNames(rec.Body.String())
		if len(names) == 0 || names[len(names)-1] != "error" || names[0] != "message_start" {
			t.Fatalf("events = %v\n%s", names, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "message_stop") {
			t.Fatalf("error frame must end the stream without message_stop: %s", rec.Body.String())
		}
		last := sseDataJSON(t, rec.Body.String(), len(names)-1)
		body := last["error"].(map[string]any)
		if body["type"] != "api_error" || !strings.Contains(body["message"].(string), "exploded mid-turn") {
			t.Fatalf("error frame = %#v", last)
		}
	})
	t.Run("buffered", func(t *testing.T) {
		srv, _, _ := codeartsPoolServer(t, []*codearts.Account{codeartsHTTPAccount("acct-a", "AKA")}, map[string][]upstreamReply{"AKA": {reply}})
		rec := postMessages(t, srv, anthropicBody(""), nil)
		if rec.Code == http.StatusOK {
			t.Fatalf("buffered mid-stream error must not be a 200 document: %s", rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Fatalf("content-type = %q", ct)
		}
		envelope, _ := decodeErrorEnvelope(t, rec)["error"].(map[string]any)
		if envelope == nil || envelope["code"] != "X.500" || !strings.Contains(envelope["message"].(string), "exploded mid-turn") {
			t.Fatalf("envelope = %#v", envelope)
		}
	})
}

// TestMessagesPassthroughValidatesAndForwardsVerbatim: in passthrough mode
// the endpoint validates the Anthropic body locally, then forwards the
// verbatim bytes to the legacy /v1/messages URL with the caller's
// credentials, and relays status/content-type/body unchanged.
func TestMessagesPassthroughValidatesAndForwardsVerbatim(t *testing.T) {
	stub := &stubTransport{reply: func(body []byte) *Response {
		return &Response{StatusCode: 200, Headers: map[string]string{"content-type": "text/event-stream"}, Body: []byte("event: message_start\ndata: {}\n\n")}
	}}
	srv := passthroughServer(t, stub)
	srv.Config.APIKeys = []string{"sk-good"}
	body := anthropicBody(`"stream":true`)
	rec := postMessages(t, srv, body, map[string]string{"x-api-key": "sk-good"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "event: message_start") {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(stub.calls) != 1 || !bytes.Equal(stub.calls[0], []byte(body)) {
		t.Fatalf("forwarded body must be the verbatim request: %#v", stub.calls)
	}
	// Bad token never reaches legacy.
	rec = postMessages(t, srv, body, map[string]string{"x-api-key": "wrong"})
	if rec.Code != http.StatusUnauthorized || len(stub.calls) != 1 {
		t.Fatalf("bad token: status=%d calls=%d", rec.Code, len(stub.calls))
	}
	// Invalid shape is refused locally with 400.
	rec = postMessages(t, srv, `{"model":"m","messages":"nope"}`, map[string]string{"Authorization": "Bearer sk-good"})
	if rec.Code != http.StatusBadRequest || len(stub.calls) != 1 || !strings.Contains(rec.Body.String(), "messages must be a non-empty array") {
		t.Fatalf("invalid shape: status=%d calls=%d body=%s", rec.Code, len(stub.calls), rec.Body.String())
	}
	// Legacy down → 502 upstream_error envelope.
	srv.Legacy = failingMessagesTransport{}
	rec = postMessages(t, srv, body, map[string]string{"Authorization": "Bearer sk-good"})
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), `"code":"upstream_error"`) {
		t.Fatalf("legacy down: status=%d body=%s", rec.Code, rec.Body.String())
	}
}

type failingMessagesTransport struct{}

func (failingMessagesTransport) Do(method, url string, headers map[string]string, body []byte) (*Response, error) {
	return nil, http.ErrHandlerTimeout
}
