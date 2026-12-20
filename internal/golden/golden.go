// Package golden ports scripts/golden.py (legacy QG6): the replay harness
// that re-parses a *recorded raw upstream stream* through the production
// parsers and compares the canonical event sequence against the sequence
// recorded at capture time. A parser change that alters semantics fails
// the replay; a change that only alters transport does not.
//
// The recorded pairs live in fixtures/golden/<platform>_chat.{sse,json}
// (copied verbatim from the legacy tests/golden/ set — the same samples
// whose 100% replay was legacy acceptance criterion #4).
package golden

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/events"
)

// Meta is the recorded sample metadata (gh <platform>_chat.json).
type Meta struct {
	Platform string           `json:"platform"`
	Model    string           `json:"model"`
	Protocol string           `json:"protocol"`
	Prompt   string           `json:"prompt"`
	SHA256   string           `json:"sha256"`
	Bytes    int              `json:"bytes"`
	Text     string           `json:"text"`
	Events   []map[string]any `json:"events"`
}

// LoadMeta reads one <platform>_chat.json.
func LoadMeta(path string) (Meta, error) {
	var meta Meta
	raw, err := os.ReadFile(path)
	if err != nil {
		return meta, err
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return meta, err
	}
	return meta, nil
}

// VerifyRaw checks the byte identity the legacy test pinned: sha256 and
// the raw length.
func VerifyRaw(path string, meta Meta) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != meta.SHA256 {
		return fmt.Errorf("sha256 mismatch: got %s, recorded %s",
			hex.EncodeToString(sum[:]), meta.SHA256)
	}
	if len(raw) != meta.Bytes {
		return fmt.Errorf("length mismatch: got %d, recorded %d", len(raw), meta.Bytes)
	}
	return nil
}

// Summarize is the stable projection scripts/golden.summarize: the event
// type plus each non-empty field. usage carries exactly input/output —
// the recorded rows never carry the wider Usage members.
func Summarize(value []contracts.CanonicalEvent) []map[string]any {
	rows := []map[string]any{}
	for _, event := range value {
		row := map[string]any{"type": string(event.Type)}
		if event.Delta != nil {
			row["delta"] = *event.Delta
		}
		if event.FinishReason != "" {
			row["finish_reason"] = event.FinishReason
		}
		if event.Usage != nil {
			row["usage"] = map[string]any{
				"input":  event.Usage.InputTokens,
				"output": event.Usage.OutputTokens,
			}
		}
		if event.ToolCall != nil {
			var id any
			var name any
			if event.ToolCall.ID != nil {
				id = *event.ToolCall.ID
			}
			if event.ToolCall.Name != nil {
				name = *event.ToolCall.Name
			}
			row["tool_call"] = map[string]any{
				"index":           event.ToolCall.Index,
				"id":              id,
				"name":            name,
				"arguments_delta": event.ToolCall.ArgumentsDelta,
			}
		}
		if event.Error != nil {
			row["error"] = map[string]any{
				"code":    event.Error.Code,
				"message": event.Error.Message,
			}
		}
		rows = append(rows, row)
	}
	return rows
}

// TextOf concatenates the text deltas (legacy golden.text_of).
func TextOf(rows []map[string]any) string {
	var out strings.Builder
	for _, row := range rows {
		if row["type"] == "text_delta" {
			if text, ok := row["delta"].(string); ok {
				out.WriteString(text)
			}
		}
	}
	return out.String()
}

// FrameParser maps one SSE frame (event name + payload) to canonical
// events — the platform's own production parser.
type FrameParser func(event string, payload map[string]any) []contracts.CanonicalEvent

// ReplayOpenAI is legacy replay_sidecar: OpenAI-shaped “data:“ lines
// through core/events.EventsFromChunk, finish_reason accumulated, the
// [DONE] marker closes the turn.
func ReplayOpenAI(raw string) []contracts.CanonicalEvent {
	out := []contracts.CanonicalEvent{}
	finishReason := "stop"
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(line[5:])
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			out = append(out, contracts.CanonicalEvent{
				Type: contracts.EventTypeDone, FinishReason: finishReason,
			})
			return out
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(data), &payload); err != nil {
			continue
		}
		batch, reason := events.EventsFromChunk(payload)
		out = append(out, batch...)
		if reason != "" {
			finishReason = reason
		}
	}
	out = append(out, contracts.CanonicalEvent{
		Type: contracts.EventTypeDone, FinishReason: finishReason,
	})
	return out
}

// ReplayAnthropic is legacy replay_anthropic: “event:“ + “data:“
// pairs through the platform's events_from_sse; a stream that never
// emitted done gets one appended with stop.
func ReplayAnthropic(raw string, parse FrameParser) []contracts.CanonicalEvent {
	out := []contracts.CanonicalEvent{}
	eventName := "message"
	terminated := false
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "event:") {
			eventName = strings.TrimSpace(line[6:])
			if eventName == "" {
				eventName = "message"
			}
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(line[5:])
		if data == "" || data == "[DONE]" {
			continue
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(data), &payload); err != nil {
			continue
		}
		produced := parse(eventName, payload)
		for _, event := range produced {
			if event.Type == contracts.EventTypeDone {
				terminated = true
			}
		}
		out = append(out, produced...)
	}
	if !terminated {
		out = append(out, contracts.CanonicalEvent{
			Type: contracts.EventTypeDone, FinishReason: "stop",
		})
	}
	return out
}

// ReplayOrca is legacy replay_orca: content/reasoningContent parts are
// accumulated exactly like the native adapter does, then the completed
// text goes through the production envelope parser once.
func ReplayOrca(raw string, complete func(rawText, thinkText string) []contracts.CanonicalEvent) []contracts.CanonicalEvent {
	rawParts := []string{}
	thinkParts := []string{}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(line[5:])
		if data == "" || data == "[DONE]" {
			continue
		}
		var frame any
		if err := json.Unmarshal([]byte(data), &frame); err != nil {
			continue
		}
		dict, ok := frame.(map[string]any)
		if !ok {
			continue
		}
		if content, ok := dict["content"].(string); ok && content != "" {
			rawParts = append(rawParts, content)
		}
		if reasoning, ok := dict["reasoningContent"].(string); ok && reasoning != "" {
			thinkParts = append(thinkParts, reasoning)
		}
	}
	return complete(strings.Join(rawParts, ""), strings.Join(thinkParts, ""))
}
