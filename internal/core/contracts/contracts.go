// Package contracts holds the canonical request/response IR for the Go
// gateway. Shapes follow the frozen legacy contracts (legacy
// src/apihub/core/contracts.py; P2 module #1 behaviour pinned by tests).
package contracts

import "errors"

type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

type ThinkingLevel string

const (
	ThinkingOff ThinkingLevel = "off"
	// Minimal is OpenAI's reasoning_effort:"minimal", the weakest requestable
	// tier; distinct from OFF, which the parser returns when the caller named
	// no level at all.
	ThinkingMinimal ThinkingLevel = "minimal"
	ThinkingLow     ThinkingLevel = "low"
	ThinkingMedium  ThinkingLevel = "medium"
	ThinkingHigh    ThinkingLevel = "high"
	ThinkingXHigh   ThinkingLevel = "xhigh"
	ThinkingMax     ThinkingLevel = "max"
)

func ValidThinkingLevel(s string) bool {
	switch ThinkingLevel(s) {
	case ThinkingOff, ThinkingMinimal, ThinkingLow, ThinkingMedium,
		ThinkingHigh, ThinkingXHigh, ThinkingMax:
		return true
	}
	return false
}

type ImageRef struct {
	URL    string
	Detail string // "auto" unless the caller named a detail level
}

type FunctionCall struct {
	Name      string
	Arguments string
}

type ToolCall struct {
	ID       string
	Type     string // "function"
	Function FunctionCall
}

type FunctionDefinition struct {
	Name        string
	Description string
	Parameters  map[string]any
}

type ToolDefinition struct {
	Type     string // "function"
	Function FunctionDefinition
}

type Message struct {
	Role Role
	// Content is nil when the message carries no text; a tool result may be
	// "" (a real empty outcome). Mirrors legacy content: str | None.
	Content    *string
	Name       string
	ToolCallID string
	ToolCalls  []ToolCall
	Images     []ImageRef
	// ReasoningContent is the reasoning trace an assistant turn produced when
	// the caller replayed it (legacy Message.reasoning_content). Carried
	// beside Content and never synthesised when absent, so sidecar routes can
	// hand interleaved-thinking history back to their upstream.
	ReasoningContent string
}

// Text returns the message's text with nil collapsed to "", the same fold
// every consumer of the IR wants.
func (m Message) Text() string {
	if m.Content == nil {
		return ""
	}
	return *m.Content
}

// HasAnyContent mirrors the legacy shape check: a message counts as having
// content when it carries text, tool calls or images.
func (m Message) HasAnyContent() bool {
	return m.Content != nil || len(m.ToolCalls) > 0 || len(m.Images) > 0
}

type RequestMetadata struct {
	SessionID      string
	IdempotencyKey string
	Client         string
	User           string
	// ReasoningRequested records presence, not value: an omitted level must
	// leave the upstream default alone while an explicit "off" is real.
	ReasoningRequested bool
	// UIServer is the tool server the client published its tools under;
	// empty means the caller never named one.
	UIServer string
}

type CanonicalRequest struct {
	Model             string
	Messages          []Message
	Tools             []ToolDefinition
	Stream            bool
	Thinking          ThinkingLevel
	MaxTokens         int
	Temperature       *float64
	TopP              *float64
	Stop              []string
	ResponseFormat    map[string]any
	ParallelToolCalls *bool
	ToolChoice        any
	Metadata          RequestMetadata
}

// CanonicalEvent is the single event shape the kernel sees (legacy
// CanonicalEvent; the adapter layer converts provider frames into these).
type CanonicalEvent struct {
	Type         EventType
	Delta        *string
	ToolCall     *ToolCallDelta
	Usage        *Usage
	Error        *EventError
	FinishReason string
	// UpstreamModel is the model the upstream says actually served the
	// chunk (OpenAI chunks carry "model"). Empty when the frame does not
	// report one (tool calls, error frames, standalone usage).
	UpstreamModel string
}

type EventType string

const (
	EventTypeTextDelta      EventType = "text_delta"
	EventTypeReasoningDelta EventType = "reasoning_delta"
	EventTypeToolCallDelta  EventType = "tool_call_delta"
	EventTypeUsage          EventType = "usage"
	EventTypeError          EventType = "error"
	EventTypeDone           EventType = "done"
)

type ToolCallDelta struct {
	Index          int
	ID             *string
	Name           *string
	ArgumentsDelta string
}

type EventError struct {
	Code      string
	Message   string
	Retryable bool
}

type Usage struct {
	InputTokens  int
	OutputTokens int
	// CachedTokens is the read side of the cache traffic only (the cached
	// numerator for the console's cache-hit rate; a write is not a hit).
	CachedTokens int
	// CacheWriteTokens is the write side, reported separately because a write
	// is not a hit.
	CacheWriteTokens int
	ReasoningTokens  int
	// UsageCluster is the upstream's own price-band label, legacy
	// Usage.usage_cluster (kept verbatim when the upstream names one).
	UsageCluster       string
	Credits            *float64
	CreditUnit         string
	ContextUsedPercent *float64
	Source             string
}

// SessionKey returns the conversation key the client named, or ""; it never
// derives one (adapter affinity derives its own key separately).
func (r CanonicalRequest) SessionKey() string {
	if r.Metadata.SessionID != "" {
		return r.Metadata.SessionID
	}
	return r.Metadata.IdempotencyKey
}
func (r CanonicalRequest) Validate() error {
	if len(r.Messages) == 0 {
		return errors.New("messages must not be empty")
	}
	if r.MaxTokens < 0 {
		return errors.New("max_tokens must be positive")
	}
	if r.Temperature != nil && (*r.Temperature < 0 || *r.Temperature > 2) {
		return errors.New("temperature must be within [0, 2]")
	}
	if r.TopP != nil && (*r.TopP < 0 || *r.TopP > 1) {
		return errors.New("top_p must be within [0, 1]")
	}
	for _, m := range r.Messages {
		switch {
		case m.Role == RoleTool && m.ToolCallID == "":
			return errors.New("tool messages require tool_call_id")
		case !m.HasAnyContent() && m.Role != RoleAssistant:
			return errors.New(string(m.Role) + " messages require content")
		}
	}
	return nil
}
