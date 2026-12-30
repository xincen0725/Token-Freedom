// Package codearts — P6 direct-slice addition: the business identity
// headers, the stable per-account session id, and the request body
// (legacy providers/codearts_native.py lines 1094-1189).
package codearts

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// Business constants from the legacy adapter (lines 126-130).
const (
	PluginName    = "snap_vscode"
	PluginVersion = "26.11.300"
	IDEName       = "CodeArts Agent"
	IDEVersion    = "26.11.300"
	AppID         = "CodeAgent3.0"
	IDEUserAgent  = "codearts/" + IDEVersion
)

// Account is the credential surface: the STS AK/SK triple plus the
// refresh credential that mints the next one.
type Account struct {
	AccountID     string
	AccessKey     string
	SecretKey     string
	SecurityToken string
	ExpiresAt     float64
	RefreshToken  string
	PKCEVerifier  string
	DomainID      string
	Label         string
	Enabled       bool
	Proxy         string
	EgressID      string
	LastSeen      float64
	Quota         map[string]any
	UserName      string
	// RefreshRevoked: the STS said the refresh token is dead
	// (STS5.1806 / STS5.1804 / invalid_grant). Recorded rather than
	// inferred — a revoked token is a non-empty string, so "has a
	// refresh token" stays true forever and the card kept promising
	// renewal for a credential that could not renew.
	RefreshRevoked bool
	RefreshError   string
	// HasDpop reports whether the bound DPoP key pair is present. The
	// key itself lives in the state file, not in this record.
	HasDpop bool
	// DPoP is the bound P-256 key pair used to sign renewal proofs. The
	// refresh token carries its thumbprint; without it renewal is refused.
	DPoP *DPoPKeyPair
	// CreditCoolUntil is the adapter-owned credit wall: epoch seconds until
	// which a credit-exhausted account stays out of rotation. Zero means not
	// parked. Persisted as credit_cool_until.
	CreditCoolUntil float64
	// CreditStreak is the consecutive credit-wall count driving the doubling
	// cooldown ladder (1..CreditStreakCap). Persisted as
	// credit_exhausted_streak.
	CreditStreak int
}

// CredentialState is the subset of Account the renewal flow mutates under
// its per-account lock.
func (a *Account) CredentialState() map[string]any {
	return map[string]any{
		"access_key": a.AccessKey, "secret_key": a.SecretKey,
		"security_token": a.SecurityToken, "expires_at": a.ExpiresAt,
		"refresh_token": a.RefreshToken, "refresh_revoked": a.RefreshRevoked,
		"refresh_error": a.RefreshError,
	}
}

// IdentityHeaders rebuilds the business headers the edge requires.
// Agent-Type is mandatory on the metadata endpoints (a request without
// it answers TM.00001001). user-session-id is what the concurrency
// counter keys on.
func IdentityHeaders(language, sessionID, messageID string) map[string]string {
	if language == "" {
		language = "zh-cn"
	}
	headers := map[string]string{
		"Agent-Type":       "PromptCenter",
		"X-Language":       language,
		"x-language":       language,
		"plugin-name":      PluginName,
		"plugin-version":   PluginVersion,
		"ide-name":         IDEName,
		"ide-version":      IDEVersion,
		"app-id":           AppID,
		"x-ot-client-type": "IDE",
		"x-ot-function":    "agent-general",
		"User-Agent":       IDEUserAgent,
	}
	if sessionID != "" {
		headers["user-session-id"] = sessionID
		headers["x-ot-session-id"] = sessionID
	}
	if messageID != "" {
		headers["user-msg-id"] = messageID
	}
	return headers
}

// SessionIDFor derives a stable session id per credential: the upstream
// counts concurrent sessions by this value, so a random one per request
// exhausts the 3-seat budget in a few calls and then every turn answers
// TM.00001041.
func SessionIDFor(account Account) string {
	sum := sha256.Sum256([]byte(account.AccessKey))
	return "ses_" + hex.EncodeToString(sum[:])[:24]
}

// EffortLadder is the model's declared reasoning ladder.
type EffortLadder []string

// Tier ordering, weakest first, for clamping against a declared ladder.
var tierOrder = []string{"low", "high", "max"}

// reasoningEffortMap is the gateway thinking scale -> the upstream
// reasoning_effort, measured per model ladder.
var reasoningEffortMap = map[contracts.ThinkingLevel]string{
	contracts.ThinkingOff:     "",
	contracts.ThinkingMinimal: "low",
	contracts.ThinkingLow:     "low",
	contracts.ThinkingMedium:  "high",
	contracts.ThinkingHigh:    "high",
	contracts.ThinkingXHigh:   "max",
	contracts.ThinkingMax:     "max",
}

// ClampEffort reduces an effort to the strongest tier "allowed"
// contains (legacy clamp_effort): below the ceiling it keeps the request;
// above it the ceiling; a model with no declared ladder gets "".
func ClampEffort(effort string, ladder EffortLadder) string {
	return clampEffort(effort, ladder)
}

// clampEffort reduces an effort to the strongest tier "allowed"
// contains (legacy clamp_effort): below the ceiling it keeps the request;
// above it the ceiling; a model with no declared ladder gets "".
func clampEffort(effort string, ladder EffortLadder) string {
	if effort == "" {
		return ""
	}
	declared := []string{}
	for _, tier := range ladder {
		if indexOf(tier, tierOrder) >= 0 {
			declared = append(declared, tier)
		}
	}
	if len(declared) == 0 {
		return ""
	}
	if contains(declared, effort) {
		return effort
	}
	wanted := indexOf(effort, tierOrder)
	if wanted < 0 {
		wanted = len(tierOrder) - 1
	}
	// Walk down from the requested strength to the strongest declared
	// tier that does not exceed it; if the model's floor is above the
	// request, use that floor.
	for index := wanted; index >= 0; index-- {
		if contains(declared, tierOrder[index]) {
			return tierOrder[index]
		}
	}
	return minimum(declared)
}

// ReasoningEffort maps the gateway thinking scale (legacy
// reasoning_effort), keeping xhigh and the medium->high fold.
func ReasoningEffort(thinking contracts.ThinkingLevel) string {
	return reasoningEffortMap[thinking]
}

func indexOf(target string, items []string) int {
	for index, item := range items {
		if item == target {
			return index
		}
	}
	return -1
}

func contains(items []string, target string) bool {
	return indexOf(target, items) >= 0
}

func minimum(items []string) string {
	best := ""
	for _, item := range items {
		if best == "" || indexOf(item, tierOrder) < indexOf(best, tierOrder) {
			best = item
		}
	}
	return best
}

// BuildBody is the chat request body (legacy build_body).
//
// stream is always true: glm-5.3 answers HTTP 400 with an EMPTY body
// when asked for a non-streaming turn, which is indistinguishable from a
// network fault. allowed_efforts is the model's own ladder as declared
// upstream; when known a requested tier is clamped onto it, when not the
// tier is sent through and the upstream decides.
func BuildBody(
	request contracts.CanonicalRequest,
	model string,
	allowedEfforts EffortLadder,
	messages []contracts.Message,
) map[string]any {
	if messages == nil {
		messages = request.Messages
	}
	body := map[string]any{
		"model":    model,
		"messages": toMessages(messages),
		"stream":   true,
	}
	if tools := toTools(request.Tools); len(tools) > 0 {
		body["tools"] = tools
	}
	if request.MaxTokens != 0 {
		body["max_tokens"] = request.MaxTokens
	}
	if request.Temperature != nil {
		body["temperature"] = *request.Temperature
	}
	if request.TopP != nil {
		body["top_p"] = *request.TopP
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
	if request.ParallelToolCalls != nil {
		body["parallel_tool_calls"] = *request.ParallelToolCalls
	}
	effort := ReasoningEffort(request.Thinking)
	if len(allowedEfforts) > 0 {
		effort = clampEffort(effort, allowedEfforts)
	}
	if effort != "" {
		body["reasoning_effort"] = effort
	}
	return body
}

// toMessages keeps the OpenAI role/content wire shape: system keeps its
// role; text stays a plain string; tool turns keep id/name.
func toMessages(messages []contracts.Message) []map[string]any {
	out := []map[string]any{}
	for _, message := range messages {
		row := map[string]any{"role": string(message.Role), "content": message.Text()}
		if message.Name != "" {
			row["name"] = message.Name
		}
		if message.ToolCallID != "" {
			row["tool_call_id"] = message.ToolCallID
		}
		out = append(out, row)
	}
	return out
}

// toTools renders the OpenAI function shape.
func toTools(tools []contracts.ToolDefinition) []map[string]any {
	out := []map[string]any{}
	for _, tool := range tools {
		out = append(out, map[string]any{
			"type": tool.Type,
			"function": map[string]any{
				"name":        tool.Function.Name,
				"description": tool.Function.Description,
				"parameters":  tool.Function.Parameters,
			},
		})
	}
	return out
}
