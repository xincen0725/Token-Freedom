package zcode_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

type fakeTransport struct {
	lastURL    string
	lastHeader map[string]string
	lastBody   []byte
	reply      *zcode.Response
}

func (f *fakeTransport) Do(method, url string, headers map[string]string, body []byte) (*zcode.Response, error) {
	f.lastURL = url
	f.lastHeader = headers
	f.lastBody = body
	if f.reply != nil {
		return f.reply, nil
	}
	return nil, os.ErrInvalid
}

const fixedSSETurn = `event: message_start
data: {"type":"message_start","message":{"usage":{"input_tokens":10,"output_tokens":0}}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"通了"}}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":10,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"output_tokens":12}}
`

func zcodeTestClient(t *testing.T, transport zcode.Transport) *zcode.Client {
	t.Helper()
	root := zcodeRepoRootT()
	sections, prefix, err := zcode.LoadSystemSections(filepath.Join(root, "_internal", "platform-assets", "zcode_system.json"))
	if err != nil {
		t.Fatalf("system sections: %v", err)
	}
	catalog, err := zcode.LoadCatalog(filepath.Join(root, "_internal", "platform-assets", "zcode_catalog.json"))
	if err != nil {
		t.Fatalf("catalog: %v", err)
	}
	return &zcode.Client{
		BaseURL:      "https://zcode.z.ai",
		Account:      zcode.Account{Token: "tok-1", DeviceMID: "mid-1"},
		Sections:     sections,
		PrefixSource: prefix,
		Catalog:      catalog,
		Transport:    transport,
	}
}

func TestDirectStreamSendsFingerprintAndParsesTurn(t *testing.T) {
	fake := &fakeTransport{
		reply: &zcode.Response{
			StatusCode: 200,
			Headers:    map[string]string{"Content-Type": "text/event-stream"},
			Body:       []byte(fixedSSETurn),
		},
	}
	client := zcodeTestClient(t, fake)
	request := contracts.CanonicalRequest{
		Model: "GLM-5.4",
		Messages: []contracts.Message{
			{Role: contracts.RoleUser, Content: strPT("hi")},
		},
	}
	var got []contracts.CanonicalEvent
	err := client.Stream(request, func(event contracts.CanonicalEvent) error {
		got = append(got, event)
		return nil
	})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	// header fingerprint: the two auth headers carry the SAME token.
	if fake.lastHeader["x-api-key"] != "tok-1" ||
		fake.lastHeader["authorization"] != "Bearer tok-1" {
		t.Errorf("auth headers: %v", fake.lastHeader)
	}
	if fake.lastHeader["anthropic-version"] != "2023-06-01" {
		t.Errorf("anthropic-version missing")
	}
	if fake.lastURL != "https://zcode.z.ai/api/v1/zcode-plan/anthropic/v1/messages" {
		t.Errorf("url: %s", fake.lastURL)
	}
	// body carries the official system blocks and the caller text merged.
	var body map[string]any
	if err := json.Unmarshal(fake.lastBody, &body); err != nil {
		t.Fatalf("body decode: %v", err)
	}
	if body["model"] != "GLM-5.4" {
		t.Errorf("upstream model: %v", body["model"])
	}
	system, _ := body["system"].([]any)
	if len(system) != 3 {
		t.Fatalf("system blocks: %d", len(system))
	}
	if meta, ok := body["metadata"].(map[string]any); !ok {
		t.Error("metadata missing")
	} else if _, ok := meta["user_id"].(string); !ok {
		t.Errorf("metadata.user_id: %v", meta["user_id"])
	}
	// the events: text delta, then done.
	if len(got) < 2 {
		t.Fatalf("events: %d", len(got))
	}
	last := got[len(got)-1]
	if last.Type != contracts.EventTypeDone || last.FinishReason != "stop" {
		t.Errorf("tail event: %+v", last)
	}
	foundText := false
	for _, event := range got {
		if event.Type == contracts.EventTypeTextDelta && event.Delta != nil && *event.Delta == "通了" {
			foundText = true
		}
	}
	if !foundText {
		t.Errorf("text delta lost: %+v", got)
	}
}

func TestDirectStreamEmptyAnswerErrors(t *testing.T) {
	fake := &fakeTransport{
		reply: &zcode.Response{
			StatusCode: 200,
			Headers:    map[string]string{"Content-Type": "text/event-stream"},
			Body:       []byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{}}\n\n"),
		},
	}
	client := zcodeTestClient(t, fake)
	request := contracts.CanonicalRequest{
		Model:    "GLM-5.4",
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strPT("hi")}},
	}
	var got []contracts.CanonicalEvent
	err := client.Stream(request, func(event contracts.CanonicalEvent) error {
		got = append(got, event)
		return nil
	})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	last := got[len(got)-1]
	if last.Type != contracts.EventTypeError || last.Error == nil ||
		last.Error.Code != "upstream_empty_answer" || !last.Error.Retryable {
		t.Errorf("empty answer error: %+v", last)
	}
}

func TestDirectStreamHTTPErrorClassifies(t *testing.T) {
	fake := &fakeTransport{
		reply: &zcode.Response{
			StatusCode: 401,
			Body:       []byte(`{"code": 1006, "msg": "invalid token"}`),
		},
	}
	client := zcodeTestClient(t, fake)
	request := contracts.CanonicalRequest{
		Model:    "GLM-5.4",
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strPT("hi")}},
	}
	err := client.Stream(request, func(contracts.CanonicalEvent) error { return nil })
	if err == nil {
		t.Fatal("want an error")
	}
	upstream := err
	if upstream.Status != 401 {
		t.Errorf("status: %d", upstream.Status)
	}
	if !zcode.AuthFailure(401, fake.reply.Body) {
		t.Error("401 with code 1006 must read as auth failure")
	}
}
