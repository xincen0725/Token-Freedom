package vibe_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/vibe"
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

func TestDirectStreamSendsIDTokenTenantAndParses(t *testing.T) {
	fake := &fakeTransport{reply: &zcode.Response{
		StatusCode: 200,
		Body: []byte("data: {\"choices\":[{\"delta\":{\"content\":[{\"type\":\"text\",\"text\":\"hi\"}]},\"finish_reason\":\"stop\"}]}\n\n" +
			"data: [DONE]\n\n"),
	}}
	client := &vibe.Client{
		Account: vibe.Account{
			AccessToken: "ory_at_x", IDToken: "signed-id",
			OrgID: "org-1", WorkspaceID: "ws-1", Enabled: true,
		},
		Transport: fake,
	}
	request := contracts.CanonicalRequest{
		Model:    "zai-glm-5-3-flash-vibe-free",
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strPv("hi")}},
	}
	var got []contracts.CanonicalEvent
	if err := client.Stream(request, func(event contracts.CanonicalEvent) error {
		got = append(got, event)
		return nil
	}); err != nil {
		t.Fatalf("stream: %v", err)
	}
	// The bearer is the id_token, not the ory access token.
	if fake.lastHeader["authorization"] != "Bearer signed-id" {
		t.Errorf("authorization: %s", fake.lastHeader["authorization"])
	}
	if fake.lastHeader["x-external-organization-id"] != "org-1" ||
		fake.lastHeader["x-external-workspace-id"] != "ws-1" {
		t.Errorf("tenant headers: %v", fake.lastHeader)
	}
	if fake.lastURL != vibe.BaseURL+"/chat/completions" {
		t.Errorf("url: %s", fake.lastURL)
	}
	var body map[string]any
	if err := json.Unmarshal(fake.lastBody, &body); err != nil {
		t.Fatalf("body: %v", err)
	}
	if body["stream"] != true {
		t.Errorf("stream: %v", body["stream"])
	}
	if body["model"] != "zai-glm-5-3-flash-vibe-free" {
		t.Errorf("model: %v", body["model"])
	}
	text := ""
	done := 0
	for _, event := range got {
		if event.Type == contracts.EventTypeTextDelta && event.Delta != nil {
			text += *event.Delta
		}
		if event.Type == contracts.EventTypeDone {
			done++
		}
	}
	if text != "hi" {
		t.Errorf("text: %q", text)
	}
	if done != 1 {
		t.Errorf("done: %d", done)
	}
}

func TestDirectStream401IsATypedFailure(t *testing.T) {
	fake := &fakeTransport{reply: &zcode.Response{
		StatusCode: 401,
		Body:       []byte(`{"error":"Invalid API Key"}`),
	}}
	client := &vibe.Client{
		Account:   vibe.Account{IDToken: "x", OrgID: "o", WorkspaceID: "w"},
		Transport: fake,
	}
	request := contracts.CanonicalRequest{
		Model:    "m",
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strPv("hi")}},
	}
	err := client.Stream(request, func(contracts.CanonicalEvent) error { return nil })
	if err == nil || err.Status != 401 {
		t.Fatalf("err: %v", err)
	}
}
