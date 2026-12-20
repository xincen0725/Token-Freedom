package qoder_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/qoder"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

type fakeTransport struct {
	lastURL    string
	lastHeader map[string]string
	lastBody   []byte
	reply      *qoder.Response
}

func (f *fakeTransport) Do(method, url string, headers map[string]string, body []byte) (*qoder.Response, error) {
	f.lastURL = url
	f.lastHeader = headers
	f.lastBody = body
	if f.reply != nil {
		return f.reply, nil
	}
	return nil, os.ErrInvalid
}

// freshUniqueEnvelope builds a live-shaped SSE response: the outer
// envelope carries a 200 status and the inner chunk carries a text delta
// and usage. body must contain "通了".
func freshUniqueEnvelope() string {
	chunk := map[string]any{
		"id":    "chatcmpl-1",
		"model": "Qwen3.8-Flash",
		"choices": []any{
			map[string]any{
				"index":         0,
				"finish_reason": "stop",
				"delta":         map[string]any{"content": "通了"},
			},
		},
	}
	inner, _ := json.Marshal(chunk)
	outer, _ := json.Marshal(map[string]any{
		"headers":         map[string]any{},
		"body":            string(inner),
		"statusCodeValue": 200,
	})
	return "data:" + string(outer) + "\n\ndata:{\"headers\":{},\"body\":\"[DONE]\",\"statusCodeValue\":200}\n\n"
}

func qoderTestClient(t *testing.T, transport qoder.Transport) *qoder.Client {
	t.Helper()
	return &qoder.Client{
		BaseURL:   "https://api3.qoder.sh",
		Account:   testAccount(),
		Catalog:   qoder.LoadCatalog(""),
		Transport: transport,
	}
}

// TestDirectStreamSignsEncodesAndParsesEnvelope is the direct-path
// counterpart: the COSY headers ride on the request, the body is the
// custom-encoded wire form, and the envelope chunks decode to events.
func TestDirectStreamSignsEncodesAndParsesEnvelope(t *testing.T) {
	fake := &fakeTransport{
		reply: &qoder.Response{
			StatusCode: 200,
			Body:       []byte(freshUniqueEnvelope()),
		},
	}
	client := qoderTestClient(t, fake)
	request := contracts.CanonicalRequest{
		Model:    "Qwen3.8-Flash",
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strPq("hi")}},
	}
	var got []contracts.CanonicalEvent
	upErr := client.Stream(request, func(event contracts.CanonicalEvent) error {
		got = append(got, event)
		return nil
	})
	if upErr != nil {
		t.Fatalf("stream: %v", upErr)
	}
	// Fingerprint headers present with COSY bearer.
	if !strings.HasPrefix(fake.lastHeader["authorization"], "Bearer COSY.") {
		t.Errorf("authorization: %s", fake.lastHeader["authorization"])
	}
	if fake.lastHeader["cosy-clienttype"] != "5" {
		t.Errorf("cosy-clienttype: %s", fake.lastHeader["cosy-clienttype"])
	}
	if fake.lastHeader["x-model-key"] != "qfmodel" {
		t.Errorf("x-model-key: %s", fake.lastHeader["x-model-key"])
	}
	if !strings.Contains(fake.lastURL, "/algo/api/v2/service/pro/sse/agent_chat_generation") {
		t.Errorf("url: %s", fake.lastURL)
	}
	// The wire body is custom-encoded; decode it back and check the model.
	decoded := qoder.Decode(string(fake.lastBody))
	var body map[string]any
	if err := json.Unmarshal([]byte(decoded), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body["model_config"].(map[string]any)["key"] != "qfmodel" {
		t.Errorf("model_config.key: %v", body["model_config"])
	}
	// Events: text delta then done with stop.
	if len(got) < 2 {
		t.Fatalf("events: %d", len(got))
	}
	if got[len(got)-1].Type != contracts.EventTypeDone ||
		got[len(got)-1].FinishReason != "stop" {
		t.Errorf("tail: %+v", got[len(got)-1])
	}
	found := false
	for _, event := range got {
		if event.Type == contracts.EventTypeTextDelta && event.Delta != nil && *event.Delta == "通了" {
			found = true
		}
	}
	if !found {
		t.Errorf("text lost: %+v", got)
	}
}

// TestDirectStreamQueuesOnP3Signal covers the HTTP-400 queue branch: a
// p3 signal inside the budget waits and retries; the budget constants
// here are bypassed by an empty reply afterwards.
func TestDirectStreamQueuesOnP3Signal(t *testing.T) {
	calls := 0
	fake := &fakeTransport{
		reply: &qoder.Response{
			StatusCode: 200,
			Body:       []byte(freshUniqueEnvelope()),
		},
	}
	transport := &queueTransport{inner: fake, onDo: func() *qoder.Response {
		calls++
		if calls == 1 {
			return &qoder.Response{
				StatusCode: 400,
				Body:       []byte(`{"code":"10605","message":"{\"isQueued\":true,\"retryAfterSeconds\":1,\"queue_type\":\"p3\"}"}`),
			}
		}
		return fake.reply
	}}
	client := qoderTestClient(t, transport)
	request := contracts.CanonicalRequest{
		Model:    "Qwen3.8-Flash",
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strPq("hi")}},
	}
	var got []contracts.CanonicalEvent
	upErr := client.Stream(request, func(event contracts.CanonicalEvent) error {
		got = append(got, event)
		return nil
	})
	if upErr != nil {
		t.Fatalf("stream: %v", upErr)
	}
	if calls != 2 {
		t.Errorf("retry rounds: %d", calls)
	}
	if len(got) == 0 || got[len(got)-1].Type != contracts.EventTypeDone {
		t.Errorf("tail: %+v", got)
	}
}

type queueTransport struct {
	inner qoder.Transport
	onDo  func() *qoder.Response
}

func (q *queueTransport) Do(method, url string, headers map[string]string, body []byte) (*qoder.Response, error) {
	if q.onDo != nil {
		if reply := q.onDo(); reply != nil {
			return reply, nil
		}
	}
	return q.inner.Do(method, url, headers, body)
}
