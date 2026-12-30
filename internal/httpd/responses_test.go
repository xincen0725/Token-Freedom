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

// postResponses sends one OpenAI Responses body through the assembled handler.
func postResponses(t *testing.T, srv *Server, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:9999"
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

// responsesBody is one OpenAI Responses request body bound for GLM-5.2.
func responsesBody(extra string) string {
	body := `{"model":"GLM-5.2","input":"hi"`
	if extra != "" {
		body += "," + extra
	}
	return body + "}"
}

// TestResponsesDirectStreamsResponsesSSE: POST /v1/responses on the direct
// engine answers text/event-stream with the OpenAI Responses wire
// (response.created, output item/text events, response.completed).
func TestResponsesDirectStreamsResponsesSSE(t *testing.T) {
	srv, upstream, _ := codeartsPoolServer(t,
		[]*codearts.Account{codeartsHTTPAccount("acct-a", "AKA")},
		map[string][]upstreamReply{"AKA": {{status: 200, body: codeartsPoolSSE("responses-hello")}}})
	rec := postResponses(t, srv, responsesBody(`"stream":true`), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content-type = %q", ct)
	}
	if rec.Header().Get("Cache-Control") != "no-cache" || rec.Header().Get("X-Accel-Buffering") != "no" {
		t.Fatalf("stream headers = %v", rec.Header())
	}
	names := sseNames(rec.Body.String())
	want := []string{
		"response.created", "response.output_item.added", "response.content_part.added",
		"response.output_text.delta", "response.output_text.done", "response.content_part.done",
		"response.output_item.done", "response.completed",
	}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("events = %v, want %v\n%s", names, want, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "chat.completion") || strings.Contains(body, "data: [DONE]") || strings.Contains(body, "message_start") {
		t.Fatalf("OpenAI chat / Anthropic residues in responses stream: %s", body)
	}
	if !strings.Contains(body, `"delta":"responses-hello"`) {
		t.Fatalf("text delta missing: %s", body)
	}
	completed := sseDataJSON(t, body, len(names)-1)
	response := completed["response"].(map[string]any)
	if response["status"] != "completed" || response["model"] != "GLM-5.2" || !strings.HasPrefix(response["id"].(string), "resp_") {
		t.Fatalf("completed response = %#v", response)
	}
	if calls, _ := upstream.snapshot(); calls != 1 {
		t.Fatalf("upstream calls = %d", calls)
	}
}

// TestResponsesDirectBuffersResponseJSONWhenStreamIsAbsentOrFalse: stream
// absent/false renders one response JSON document (status completed, output
// array, usage), never SSE.
func TestResponsesDirectBuffersResponseJSONWhenStreamIsAbsentOrFalse(t *testing.T) {
	for _, extra := range []string{"", `"stream":false`} {
		name := "absent"
		if extra != "" {
			name = "false"
		}
		t.Run(name, func(t *testing.T) {
			srv, upstream, _ := codeartsPoolServer(t,
				[]*codearts.Account{codeartsHTTPAccount("acct-a", "AKA")},
				map[string][]upstreamReply{"AKA": {{status: 200, body: codeartsPoolSSE("buffered-hello")}}})
			rec := postResponses(t, srv, responsesBody(extra), nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
			}
			if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
				t.Fatalf("content-type = %q", ct)
			}
			if strings.Contains(rec.Body.String(), "data:") || strings.Contains(rec.Body.String(), "event: ") {
				t.Fatalf("buffered response must be one JSON document: %s", rec.Body.String())
			}
			var doc map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
				t.Fatalf("not JSON: %v (%s)", err, rec.Body.String())
			}
			if doc["object"] != "response" || doc["status"] != "completed" || doc["model"] != "GLM-5.2" {
				t.Fatalf("doc = %#v", doc)
			}
			if !strings.HasPrefix(doc["id"].(string), "resp_") {
				t.Fatalf("id = %#v", doc["id"])
			}
			output, _ := doc["output"].([]any)
			if len(output) != 1 {
				t.Fatalf("output = %#v", output)
			}
			item := output[0].(map[string]any)
			if item["type"] != "message" {
				t.Fatalf("item = %#v", item)
			}
			content := item["content"].([]any)[0].(map[string]any)
			if content["type"] != "output_text" || content["text"] != "buffered-hello" {
				t.Fatalf("content = %#v", content)
			}
			if _, ok := doc["usage"].(map[string]any); !ok {
				t.Fatalf("usage missing: %#v", doc["usage"])
			}
			if calls, _ := upstream.snapshot(); calls != 1 {
				t.Fatalf("upstream calls = %d", calls)
			}
		})
	}
}

// TestResponsesDirectAuthAndBadBodies: bearer or x-api-key credentials are
// enforced when configured, and malformed bodies are refused before upstream.
func TestResponsesDirectAuthAndBadBodies(t *testing.T) {
	srv, upstream, _ := codeartsPoolServer(t,
		[]*codearts.Account{codeartsHTTPAccount("acct-a", "AKA")},
		map[string][]upstreamReply{"AKA": {{status: 200, body: codeartsPoolSSE("ok")}}})
	srv.Config.APIKeys = []string{"sk-good"}
	if rec := postResponses(t, srv, responsesBody(`"stream":true`), nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no key: status = %d", rec.Code)
	}
	if rec := postResponses(t, srv, responsesBody(`"stream":true`), map[string]string{"x-api-key": "wrong"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong key: status = %d", rec.Code)
	}
	if rec := postResponses(t, srv, responsesBody(`"stream":true`), map[string]string{"x-api-key": "sk-good"}); rec.Code != http.StatusOK {
		t.Fatalf("x-api-key: status = %d body %s", rec.Code, rec.Body.String())
	}
	if calls, _ := upstream.snapshot(); calls != 1 {
		t.Fatalf("upstream calls = %d", calls)
	}
	bad := []struct{ name, body, want string }{
		{"not json", `{nope`, "request body must be valid JSON"},
		{"missing model", `{"input":"hi"}`, "model is required"},
		{"bad input type", `{"model":"GLM-5.2","input":123}`, "input must be a string or a non-empty array"},
		{"bad stream type", `{"model":"GLM-5.2","input":"hi","stream":"x"}`, "stream must be a boolean"},
	}
	for _, tc := range bad {
		rec := postResponses(t, srv, tc.body, map[string]string{"Authorization": "Bearer sk-good"})
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.want) {
			t.Errorf("%s: status=%d body=%s", tc.name, rec.Code, rec.Body.String())
		}
	}
	if calls, _ := upstream.snapshot(); calls != 1 {
		t.Fatalf("bad bodies must not reach upstream: calls = %d", calls)
	}
}

// TestResponsesDirectRequireStreamRefusesNonStreamingTurns mirrors the
// stream-only operator switch on the third wire.
func TestResponsesDirectRequireStreamRefusesNonStreamingTurns(t *testing.T) {
	srv, upstream, _ := codeartsPoolServer(t,
		[]*codearts.Account{codeartsHTTPAccount("acct-a", "AKA")},
		map[string][]upstreamReply{"AKA": {{status: 200, body: codeartsPoolSSE("ok")}}})
	srv.Settings = runtimesettings.New("")
	srv.Settings.RequireStream = true
	srv.Registry.Settings = srv.Settings
	rec := postResponses(t, srv, responsesBody(""), nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "stream_required") {
		t.Fatalf("code missing: %s", rec.Body.String())
	}
	if calls, _ := upstream.snapshot(); calls != 0 {
		t.Fatalf("upstream calls = %d", calls)
	}
	if rec := postResponses(t, srv, responsesBody(`"stream":true`), nil); rec.Code != http.StatusOK {
		t.Fatalf("streaming must pass: %d %s", rec.Code, rec.Body.String())
	}
}

// TestResponsesDirectPrestreamErrorIsRealJSONError: a first-frame failure is
// a real HTTP error on both streaming and buffered paths, never SSE.
func TestResponsesDirectPrestreamErrorIsRealJSONError(t *testing.T) {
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
			rec := postResponses(t, srv, responsesBody(extra), nil)
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("status = %d, want 502 (body %s)", rec.Code, rec.Body.String())
			}
			if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
				t.Fatalf("content-type = %q", ct)
			}
			body := rec.Body.String()
			if rec.Header().Get("Retry-After") != "" || strings.Contains(body, "data:") || strings.Contains(body, "response.created") {
				t.Fatalf("no stream/retry-after on a pre-stream refusal: %v %q", rec.Header(), body)
			}
			envelope, _ := decodeErrorEnvelope(t, rec)["error"].(map[string]any)
			if envelope == nil || envelope["code"] != "pool_busy" || envelope["type"] != "upstream_error" ||
				!strings.Contains(envelope["message"].(string), "concurrency full") {
				t.Fatalf("envelope = %#v", envelope)
			}
		})
	}
}

// TestResponsesDirectMidStreamErrorShape: text then an in-band ERROR frame.
// Streaming: HTTP 200 SSE ending in response.failed and no response.completed.
// Buffered: a real JSON HTTP error, because collect raises on the ERROR event.
func TestResponsesDirectMidStreamErrorShape(t *testing.T) {
	reply := upstreamReply{status: 200, body: "data: {\"model\":\"GLM-5.2\",\"choices\":[{\"delta\":{\"content\":\"partial\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"error_code\":\"X.500\",\"error_msg\":\"exploded mid-turn\"}\n\n"}
	t.Run("streaming", func(t *testing.T) {
		srv, _, _ := codeartsPoolServer(t, []*codearts.Account{codeartsHTTPAccount("acct-a", "AKA")}, map[string][]upstreamReply{"AKA": {reply}})
		rec := postResponses(t, srv, responsesBody(`"stream":true`), nil)
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
			t.Fatalf("status=%d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
		}
		names := sseNames(rec.Body.String())
		if len(names) == 0 || names[len(names)-1] != "response.failed" || names[0] != "response.created" {
			t.Fatalf("events = %v\n%s", names, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "response.completed") {
			t.Fatalf("failure frame must end the stream without response.completed: %s", rec.Body.String())
		}
		last := sseDataJSON(t, rec.Body.String(), len(names)-1)
		response := last["response"].(map[string]any)
		errBody := response["error"].(map[string]any)
		if response["status"] != "failed" || errBody["code"] != "X.500" || !strings.Contains(errBody["message"].(string), "exploded mid-turn") {
			t.Fatalf("failed frame = %#v", last)
		}
	})
	t.Run("buffered", func(t *testing.T) {
		srv, _, _ := codeartsPoolServer(t, []*codearts.Account{codeartsHTTPAccount("acct-a", "AKA")}, map[string][]upstreamReply{"AKA": {reply}})
		rec := postResponses(t, srv, responsesBody(""), nil)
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

// TestResponsesPassthroughValidatesAndForwardsVerbatim: in passthrough mode
// the endpoint validates the Responses body locally, then forwards the
// verbatim bytes to the legacy /v1/responses URL with the caller's
// credentials and relays status/content-type/body unchanged.
func TestResponsesPassthroughValidatesAndForwardsVerbatim(t *testing.T) {
	stub := &stubTransport{reply: func(body []byte) *Response {
		return &Response{StatusCode: 200, Headers: map[string]string{"content-type": "text/event-stream"}, Body: []byte("event: response.created\ndata: {}\n\n")}
	}}
	srv := passthroughServer(t, stub)
	srv.Config.APIKeys = []string{"sk-good"}
	body := responsesBody(`"stream":true`)
	rec := postResponses(t, srv, body, map[string]string{"Authorization": "Bearer sk-good"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "event: response.created") {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(stub.calls) != 1 || !bytes.Equal(stub.calls[0], []byte(body)) {
		t.Fatalf("forwarded body must be the verbatim request: %#v", stub.calls)
	}
	// Bad token never reaches legacy.
	rec = postResponses(t, srv, body, map[string]string{"Authorization": "Bearer wrong"})
	if rec.Code != http.StatusUnauthorized || len(stub.calls) != 1 {
		t.Fatalf("bad token: status=%d calls=%d", rec.Code, len(stub.calls))
	}
	// x-api-key is accepted too.
	rec = postResponses(t, srv, body, map[string]string{"x-api-key": "sk-good"})
	if rec.Code != http.StatusOK || len(stub.calls) != 2 {
		t.Fatalf("x-api-key: status=%d calls=%d", rec.Code, len(stub.calls))
	}
	// Invalid shape is refused locally with 400.
	rec = postResponses(t, srv, `{"model":"m","input":123}`, map[string]string{"Authorization": "Bearer sk-good"})
	if rec.Code != http.StatusBadRequest || len(stub.calls) != 2 || !strings.Contains(rec.Body.String(), "input must be a string or a non-empty array") {
		t.Fatalf("invalid shape: status=%d calls=%d body=%s", rec.Code, len(stub.calls), rec.Body.String())
	}
	// Legacy down -> 502 upstream_error envelope.
	srv.Legacy = failingMessagesTransport{}
	rec = postResponses(t, srv, body, map[string]string{"Authorization": "Bearer sk-good"})
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), `"code":"upstream_error"`) {
		t.Fatalf("legacy down: status=%d body=%s", rec.Code, rec.Body.String())
	}
}
