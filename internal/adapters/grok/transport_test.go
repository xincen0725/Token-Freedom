package grok_test

import (
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/grok"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// accountFixture mirrors the legacy _account fixture.
func accountFixture() grok.Account {
	return grok.Account{UID: "u1", AccessToken: "tok", UserID: "uid-1"}
}

// requestFixture mirrors the legacy _request fixture.
func requestFixture(text string) contracts.CanonicalRequest {
	return contracts.CanonicalRequest{
		Model:  "grok-4.7",
		Stream: true,
		Messages: []contracts.Message{
			{Role: contracts.RoleUser, Content: strPg(text)},
		},
	}
}

func strPg(text string) *string { return &text }

// Legacy test_the_token_auth_header_is_the_enumerated_value, ported.
func TestTheTokenAuthHeaderIsTheEnumeratedValue(t *testing.T) {
	head := grok.Headers(accountFixture())
	if head["x-xai-token-auth"] != "xai-grok-cli" {
		t.Errorf("x-xai-token-auth: %s", head["x-xai-token-auth"])
	}
	if head["authorization"] != "Bearer tok" {
		t.Errorf("authorization: %s", head["authorization"])
	}
}

// Legacy test_the_billing_identity_travels_on_every_request, ported.
func TestTheBillingIdentityTravelsOnEveryRequest(t *testing.T) {
	account := accountFixture()
	account.TeamID = "team-9"
	head := grok.Headers(account)
	if head["x-userid"] != "uid-1" {
		t.Errorf("x-userid: %s", head["x-userid"])
	}
	if head["x-grok-team-id"] != "team-9" {
		t.Errorf("x-grok-team-id: %s", head["x-grok-team-id"])
	}
}

// Legacy test_the_device_id_header_is_present, ported.
func TestTheDeviceIDHeaderIsPresent(t *testing.T) {
	account := accountFixture()
	account.AgentID = "agent-abc"
	head := grok.Headers(account)
	if head["x-grok-agent-id"] != "agent-abc" {
		t.Errorf("x-grok-agent-id: %s", head["x-grok-agent-id"])
	}
}

// Legacy test_the_default_backend_is_responses, ported.
func TestTheDefaultBackendIsResponses(t *testing.T) {
	body := grok.BuildBody(requestFixture("hi"), nil)
	if _, ok := body["input"]; !ok {
		t.Error("input missing")
	}
	if _, ok := body["messages"]; ok {
		t.Error("messages must not appear on a /responses body")
	}
}

// Legacy test_the_body_asks_for_usage, ported.
func TestTheBodyAsksForUsage(t *testing.T) {
	body := grok.BuildBody(requestFixture("hi"), nil)
	if body["include_usage"] != true {
		t.Errorf("include_usage: %v", body["include_usage"])
	}
	if body["stream"] != true {
		t.Errorf("stream: %v", body["stream"])
	}
	if body["model"] != "grok-4.7" {
		t.Errorf("model: %v", body["model"])
	}
}

// TestTurnIndexRidesAsAHeader covers the optional turn field.
func TestTurnIndexRidesAsAHeader(t *testing.T) {
	account := accountFixture()
	index := 3
	account.TurnIndex = &index
	head := grok.Headers(account)
	if head["x-grok-turn-idx"] != "3" {
		t.Errorf("x-grok-turn-idx: %s", head["x-grok-turn-idx"])
	}
	if strings.HasPrefix(head["x-grok-req-id"], "") && len(head["x-grok-req-id"]) != 32 {
		t.Errorf("x-grok-req-id shape: %s", head["x-grok-req-id"])
	}
}
