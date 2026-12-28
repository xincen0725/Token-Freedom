package codearts_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/codearts"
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

func TestDirectStreamSignsSendsPlainAndParses(t *testing.T) {
	fake := &fakeTransport{reply: &zcode.Response{
		StatusCode: 200,
		Body:       []byte("data: {\"choices\":[{\"delta\":{\"content\":\"ans\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"),
	}}
	client := &codearts.Client{
		Account: codearts.Account{
			AccessKey: "ak-1", SecretKey: "sk-1", SecurityToken: "st-1",
		},
		Transport: fake,
	}
	request := contracts.CanonicalRequest{
		Model:    "glm-5.3",
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strPc("hi")}},
	}
	var got []contracts.CanonicalEvent
	if err := client.Stream(request, func(event contracts.CanonicalEvent) error {
		got = append(got, event)
		return nil
	}); err != nil {
		t.Fatalf("stream: %v", err)
	}
	// The body is PLAIN OpenAI: no encryption envelope anywhere.
	var body map[string]any
	if err := json.Unmarshal(fake.lastBody, &body); err != nil {
		t.Fatalf("body: %v", err)
	}
	if body["model"] != "glm-5.3" || body["stream"] != true {
		t.Errorf("body: %v", body)
	}
	if strings.Contains(strings.ToLower(string(fake.lastBody)), "encrypt") {
		t.Error("body must be plain")
	}
	// Business identity + signed auth both ride.
	if fake.lastHeader["Agent-Type"] != "PromptCenter" {
		t.Errorf("Agent-Type: %s", fake.lastHeader["Agent-Type"])
	}
	if !strings.HasPrefix(fake.lastHeader["Authorization"], "SDK-HMAC-SHA256") {
		t.Errorf("Authorization: %s", fake.lastHeader["Authorization"])
	}
	if fake.lastHeader["X-Sdk-Date"] == "" {
		t.Error("X-Sdk-Date missing")
	}
	if fake.lastURL != codearts.HostIntl+codearts.ChatPath {
		t.Errorf("url: %s", fake.lastURL)
	}
	text := ""
	for _, event := range got {
		if event.Type == contracts.EventTypeTextDelta && event.Delta != nil {
			text += *event.Delta
		}
	}
	if text != "ans" {
		t.Errorf("text: %q", text)
	}
	if got[len(got)-1].Type != contracts.EventTypeDone {
		t.Errorf("tail: %+v", got[len(got)-1])
	}
}

func TestDirectStreamTMErrorIsTyped(t *testing.T) {
	fake := &fakeTransport{reply: &zcode.Response{
		StatusCode: 403,
		Body:       []byte(`{"error_code":"TM.00001041","error_msg":"concurrency"}`),
	}}
	client := &codearts.Client{
		Account:   codearts.Account{AccessKey: "a", SecretKey: "s"},
		Transport: fake,
	}
	request := contracts.CanonicalRequest{
		Model:    "m",
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strPc("hi")}},
	}
	err := client.Stream(request, func(contracts.CanonicalEvent) error { return nil })
	// TM.00001041 is classified through legacy classify_error: the HTTP 403
	// upstream is a concurrency ceiling (PoolBusy), rendered as 429
	// pool_busy with Retry-After 5, not passed through as 403.
	if err == nil || err.Status != 429 || err.Code != "pool_busy" || err.Type != "rate_limit_error" {
		t.Fatalf("err: %+v", err)
	}
	if err.Headers["Retry-After"] != "5" || err.Decision != nil {
		t.Fatalf("headers=%v decision=%v, want Retry-After 5 and no attached decision", err.Headers, err.Decision)
	}
	if !strings.Contains(err.Message, "CodeArts 并发会话已满（每账号 3 个）：concurrency") {
		t.Fatalf("message: %s", err.Message)
	}
}
