// Package vibe — P6 direct-slice addition: the A-face headers and the
// chat request body (legacy providers/vibe_native.py lines 656-682,
// 2521-2591, 2964-2993).
package vibe

import (
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// UserAgentMain is the main-face UA the desktop client sends.
const UserAgentMain = "mistral-client-python/Mistral-Vibe/3.2.1"

// Account is the credential surface the wire path needs.
type Account struct {
	UID          string
	AccessToken  string
	RefreshToken string
	IDToken      string
	OrgID        string
	WorkspaceID  string
	Subject      string
	Email        string
	Label        string
	Enabled      bool
	ExpiresAt    float64
	EgressID     string
	Proxy        string
	// RefreshRevoked records that the issuer answered invalid_grant /
	// revoked / invalid_token for the current refresh token. The stamp is
	// the cool-off expiry: after renewal.RevokeRetryAfter one probe is
	// allowed again, so a misread verdict can heal.
	RefreshRevoked   bool
	RefreshRevokedAt float64
	// RenewExit is the proxy line ("" = direct) that last renewed the
	// account successfully.
	RenewExit string
}

// expiredAt mirrors VibeAccount.expired: a token with no stated expiry is
// not expired; otherwise it is expired from 60 s before its death instant.
func (a Account) expiredAt(now float64) bool {
	if a.ExpiresAt == 0 {
		return false
	}
	return a.ExpiresAt-60.0 <= now
}

// serviceableAt mirrors renewal.serviceable for the direct path: an
// unexpired (or timeless) account serves; an expired one serves only while
// it has a refresh token and no recorded revocation verdict.
func (a Account) serviceableAt(now float64) bool {
	if a.ExpiresAt == 0 || a.ExpiresAt-60.0 > now {
		return true
	}
	return a.RefreshToken != "" && !a.RefreshRevoked
}

// Usable reports whether the account can serve a turn at all: a token
// alone is not enough — the two tenant headers are mandatory and their
// absence answers 401 "Invalid API Key", which reads like an expired
// token and is not.
func (a Account) Usable() bool {
	if !a.Enabled {
		return false
	}
	if a.IDToken == "" && a.AccessToken == "" {
		return false
	}
	return a.OrgID != "" && a.WorkspaceID != ""
}

// Headers rebuilds the 11 headers the A face actually sends.
//
// The bearer is the id_token, not the access_token: the access token is
// an opaque ory_at_ handle that the edge refuses with 401, while the
// signed id_token is what it verifies — measured live.
func Headers(account Account) map[string]string {
	bearer := account.IDToken
	if bearer == "" {
		bearer = account.AccessToken
	}
	return map[string]string{
		"authorization":              "Bearer " + bearer,
		"content-type":               "application/json",
		"accept":                     "text/event-stream",
		"user-agent":                 UserAgentMain,
		"x-external-organization-id": account.OrgID,
		"x-external-workspace-id":    account.WorkspaceID,
	}
}

// MessagePayload maps a canonical message to the wire shape.
// tool_call_id travels verbatim: a result under a different id is not
// paired and the model asks for the same tool again.
func MessagePayload(message contracts.Message) map[string]any {
	payload := map[string]any{
		"role":    string(message.Role),
		"content": message.Text(),
	}
	if message.Name != "" {
		payload["name"] = message.Name
	}
	if message.ToolCallID != "" {
		payload["tool_call_id"] = message.ToolCallID
	}
	if len(message.ToolCalls) > 0 {
		calls := []map[string]any{}
		for _, call := range message.ToolCalls {
			calls = append(calls, map[string]any{
				"id":   call.ID,
				"type": "function",
				"function": map[string]any{
					"name":      call.Function.Name,
					"arguments": call.Function.Arguments,
				},
			})
		}
		payload["tool_calls"] = calls
	}
	return payload
}

// BuildBody maps a canonical request onto the A-face body.
//
// metadata is not decoration: the upstream uses those fields for
// attribution, and session_id inside it must equal the x-affinity header
// (measured). parallel_tool_calls rides only with tools. Thinking off is
// expressed by omitting reasoning_effort.
func BuildBody(request contracts.CanonicalRequest, messages []contracts.Message) map[string]any {
	if messages == nil {
		messages = request.Messages
	}
	wireMessages := []map[string]any{}
	for _, message := range messages {
		wireMessages = append(wireMessages, MessagePayload(message))
	}
	temperature := 1.0
	if request.Temperature != nil {
		temperature = *request.Temperature
	}
	body := map[string]any{
		"model":       request.Model,
		"messages":    wireMessages,
		"stream":      true,
		"temperature": temperature,
	}
	if len(request.Tools) > 0 {
		tools := []map[string]any{}
		for _, tool := range request.Tools {
			tools = append(tools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        tool.Function.Name,
					"description": tool.Function.Description,
					"parameters":  tool.Function.Parameters,
				},
			})
		}
		body["tools"] = tools
		// Only the main agent call carries this; measured.
		parallel := true
		if request.ParallelToolCalls != nil {
			parallel = *request.ParallelToolCalls
		}
		body["parallel_tool_calls"] = parallel
	}
	if request.MaxTokens != 0 {
		body["max_tokens"] = request.MaxTokens
	}
	if request.TopP != nil {
		// Greedy sampling (temperature=0) must send top_p=1.0, not omit it and
		// not send the caller's value: Mistral answers 400 code 3054 for
		// top_p != 1 under greedy, while omitting it lets some models default
		// below 1 (vibe 3.2.9 completion.py:289-296).
		if request.Temperature != nil && *request.Temperature == 0 {
			body["top_p"] = 1.0
		} else {
			body["top_p"] = *request.TopP
		}
	}
	if len(request.Stop) > 0 {
		body["stop"] = request.Stop
	}
	if request.ResponseFormat != nil {
		body["response_format"] = request.ResponseFormat
	}
	if request.ToolChoice != nil {
		body["tool_choice"] = request.ToolChoice
	}
	if request.Thinking != contracts.ThinkingOff {
		body["reasoning_effort"] = string(request.Thinking)
	}
	sessionID := request.Metadata.SessionID
	metadata := map[string]any{
		"client_name":       "vibe_gateway",
		"client_version":    "1.0.0",
		"agent_entrypoint":  "gateway",
		"agent_version":     "3.2.1",
		"call_source":       "vibe_code",
		"call_type":         "main",
		"host_kind":         "local",
		"terminal_emulator": "unknown",
	}
	if len(request.Tools) > 0 {
		metadata["call_type"] = "follow_up"
	}
	if sessionID != "" {
		metadata["session_id"] = sessionID
	}
	body["metadata"] = metadata
	return body
}
