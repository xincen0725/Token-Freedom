package ctxtrim

import (
	"strings"
	"testing"
)

func trimMsg(role string, content any, extra map[string]any) map[string]any {
	row := map[string]any{"role": role, "content": content}
	for key, value := range extra {
		row[key] = value
	}
	return row
}

func TestTrimShortHistoryIsReturnedUntouched(t *testing.T) {
	messages := []any{
		trimMsg("system", "rules", nil),
		trimMsg("user", "hi", nil),
		trimMsg("assistant", "hello", nil),
	}
	kept, info := TrimHistory(messages, 0, 0, 0)
	if len(kept) != len(messages) {
		t.Fatalf("kept = %d, want %d", len(kept), len(messages))
	}
	if info.Trimmed || info.Dropped != 0 {
		t.Fatalf("info = %+v", info)
	}
	if info.BeforeChars != info.AfterChars {
		t.Fatalf("chars changed: %d -> %d", info.BeforeChars, info.AfterChars)
	}
}

func TestTrimLongHistoryKeepsSystemAndRecentTurns(t *testing.T) {
	system := trimMsg("system", strings.Repeat("S", 100), nil)
	messages := []any{system}
	for i := 0; i < 25; i++ {
		messages = append(messages, trimMsg("user", strings.Repeat("o", 20_000), nil))
	}
	for i := 0; i < KeepRecentMessages; i++ {
		messages = append(messages, trimMsg("user", "r"+itoaT(i), nil))
	}
	kept, info := TrimHistory(messages, 0, 0, 0)
	if !info.Trimmed {
		t.Fatal("should trim")
	}
	if kept[0].(map[string]any)["content"] != system["content"] {
		t.Fatal("system prefix must survive")
	}
	if kept[len(kept)-1].(map[string]any)["content"] != messages[len(messages)-1].(map[string]any)["content"] {
		t.Fatal("newest message must stay last")
	}
	if info.AfterChars > TrimTargetChars+100+8*3 {
		t.Fatalf("after_chars = %d, want <= target+slack", info.AfterChars)
	}
	if info.Dropped <= 0 {
		t.Fatalf("dropped = %d", info.Dropped)
	}
}

func TestTrimThresholdIsTheTrigger(t *testing.T) {
	body := []any{
		trimMsg("system", "rules", nil),
		trimMsg("user", strings.Repeat("x", 1_000), nil),
		trimMsg("user", "tail", nil),
	}
	kept, info := TrimHistory(body, 5_000, 2_000, 0)
	if info.Trimmed || len(kept) != len(body) {
		t.Fatalf("under threshold trimmed: %+v", info)
	}
	body = []any{
		trimMsg("system", "rules", nil),
		trimMsg("user", strings.Repeat("x", 6_000), nil),
		trimMsg("user", "tail", nil),
	}
	kept, info = TrimHistory(body, 5_000, 2_000, 1)
	if !info.Trimmed {
		t.Fatal("over threshold must trim")
	}
	if kept[0].(map[string]any)["role"] != "system" {
		t.Fatal("system not kept first")
	}
	if kept[len(kept)-1].(map[string]any)["content"] != "tail" {
		t.Fatalf("tail lost: %v", kept[len(kept)-1])
	}
}

func TestTrimToolResultIsNotSeparatedFromItsCall(t *testing.T) {
	system := trimMsg("system", "rules", nil)
	filler := []any{}
	for i := 0; i < 6; i++ {
		filler = append(filler, trimMsg("user", strings.Repeat("f", 30_000), nil))
	}
	call := trimMsg("assistant", []any{map[string]any{"type": "tool-call", "name": "read", "arguments": "{}"}}, nil)
	result := trimMsg("tool", strings.Repeat("y", 1_000), map[string]any{"tool_call_id": "c1"})
	messages := append([]any{system}, filler...)
	messages = append(messages, call, result)
	kept, info := TrimHistory(messages, 50_000, 2_000, 1)
	if !info.Trimmed {
		t.Fatal("should trim")
	}
	if kept[0].(map[string]any)["content"] != "rules" {
		t.Fatal("system lost")
	}
	if kept[1].(map[string]any)["role"] == "tool" {
		t.Fatal("kept slice starts with an orphaned tool result")
	}
}

func TestMessageCharsIgnoresImages(t *testing.T) {
	message := trimMsg("user", []any{
		map[string]any{"type": "text", "text": "look"},
		map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:..."}},
	}, nil)
	if got := MessageChars(message); got != len("look") {
		t.Fatalf("MessageChars = %d, want 4", got)
	}
	if got := TotalChars([]any{message}); got != len("look") {
		t.Fatalf("TotalChars = %d, want 4", got)
	}
}

func TestMessageCharsCountsToolCallArguments(t *testing.T) {
	message := trimMsg("assistant", []any{
		map[string]any{"type": "reasoning", "text": "think"},
		map[string]any{"type": "tool-call", "name": "read", "arguments": "{\"a\":1}"},
		map[string]any{"type": "image_url", "image_url": map[string]any{"url": "x"}},
	}, nil)
	want := len("think") + len("read") + len("{\"a\":1}")
	if got := MessageChars(message); got != want {
		t.Fatalf("MessageChars = %d, want %d", got, want)
	}
	if got := MessageChars("not a dict"); got != 0 {
		t.Fatalf("non-dict chars = %d", got)
	}
}

func TestOverflowDetectionAndMessage(t *testing.T) {
	if !IsContextOverflow("context_length_exceeded: 300000 > 200000") {
		t.Fatal("context_length_exceeded must match")
	}
	if !IsContextOverflow("Prompt is too long") {
		t.Fatal("Prompt is too long must match")
	}
	if IsContextOverflow("rate limit exceeded") {
		t.Fatal("rate limit must not look like an overflow")
	}
	if !IsContextOverflow("请求上下文过长") {
		t.Fatal("中文 上下文 marker must match")
	}
	text := OverflowMessage(240_000, true)
	if !strings.Contains(text, "240,000") {
		t.Fatalf("message = %q, want thousands separator", text)
	}
	if !strings.Contains(text, "精简") {
		t.Fatalf("message = %q, want 精简", text)
	}
	if plain := OverflowMessage(0, false); strings.Contains(plain, "本次约") || strings.Contains(plain, "已尝试自动精简") {
		t.Fatalf("plain message = %q", plain)
	}
}

func TestTrimInfoCarriesBeforeAndAfterTokens(t *testing.T) {
	big := strings.Repeat("a", 30_000)
	messages := []any{trimMsg("user", big, nil), trimMsg("user", big, nil)}
	_, info := TrimHistory(messages, 100, 100, 1)
	if !info.Trimmed {
		t.Fatal("expected trimming")
	}
	if info.BeforeToks <= info.AfterToks {
		t.Fatalf("tokens before/after = %d/%d, want before > after", info.BeforeToks, info.AfterToks)
	}
}

func itoaT(value int) string {
	if value == 0 {
		return "0"
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	return digits
}
