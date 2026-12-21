// Package minimax — P6 direct-slice addition: the captured header
// set, the messages URL, and the redirect note (legacy
// providers/minimax_native.py lines 320-404).
package minimax

import (
	"strings"
)

// Wire constants from the captured header set.
const (
	UserAgent        = "MiniMaxAgent"
	MESSAGESPath     = "/mavis/api/v1/llm/v1/messages"
	TurnPhaseInitial = "initial"
)

// Account is the credential surface the wire path needs.
type Account struct {
	UID          string
	AccessToken  string
	RefreshToken string
	ExpiresAt    float64
	AgentBase    string
	Nickname     string
	Enabled      bool
}

// Headers rebuilds the captured header set, field for field.
// x-api-key is a placeholder, not a secret: the upstream rejects a real
// key here (legacy tests carry exactly this assertion).
func Headers(account Account, sessionID, turnID string) map[string]string {
	return map[string]string{
		"accept":            "application/json",
		"content-type":      "application/json",
		"authorization":     "Bearer " + account.AccessToken,
		"x-api-key":         PlaceholderAPIKey,
		"anthropic-version": AnthropicVersion,
		"anthropic-dangerous-direct-browser-access": "true",
		"user-agent":              UserAgent,
		"x-mavis-agent-id":        "main",
		"x-mavis-session-id":      sessionID,
		"x-mavis-turn-id":         turnID,
		"x-mavis-turn-phase":      TurnPhaseInitial,
		"x-mavis-timezone-offset": "28800",
	}
}

// MessagesURL joins the account's agent base with the messages path.
func MessagesURL(account Account) string {
	return strings.TrimRight(account.AgentBase, "/") + MESSAGESPath
}

// RedirectNote explains a 3xx that would otherwise be mistaken for a
// bad payload: agent.minimax.io answers 307 from mainland-China lines,
// and the desktop client never sees it because it exits overseas.
func RedirectNote(status int, location string) string {
	if status < 300 || status >= 400 {
		return ""
	}
	where := ""
	if location != "" {
		where = " -> " + location
	}
	return "minimax " + itoa(status) + " redirect" + where + ": the upstream wants another region. " +
		"This exit cannot be used; the account needs an overseas egress " +
		"(agent.minimax.io answers 307 from mainland-China lines)."
}

// WorthRepeating reports whether asking the same question again could
// get a different answer. Keyed on the classified error class, not the
// outward status (a 500 wrapped as 502 must stay retryable);
// region_redirect and invalid_access_token never clear by retrying.
func WorthRepeating(code string, errorClass string) bool {
	if code == "region_redirect" || code == "invalid_access_token" {
		return false
	}
	if errorClass != "" {
		return errorClass == "upstream_5xx" || errorClass == "network"
	}
	return code != ""
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	if value < 0 {
		return "-" + itoa(-value)
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	return digits
}
