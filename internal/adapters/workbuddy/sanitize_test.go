// Package workbuddy — P8 sanitize tests. Every case is a
// test_workbuddy_sanitize.py case (lines 12-67) ported verbatim.
package workbuddy_test

import (
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
)

// Claude Code intro is replaced.
func TestClaudeCodeIntroIsReplaced(t *testing.T) {
	text := "You are Claude Code, Anthropic's official CLI for Claude. Be terse."
	out, hits := workbuddy.SanitizeText(text)
	if len(hits) == 0 {
		t.Fatal("no hit")
	}
	if !strings.HasPrefix(out, workbuddy.SanitizeNeutralIntro) {
		t.Fatalf("out = %q", out)
	}
	if strings.Contains(out, "Claude Code") {
		t.Fatalf("out still carries Claude Code: %q", out)
	}
	if !strings.HasSuffix(out, "Be terse.") {
		t.Fatalf("out = %q", out)
	}
}

// Codex intro is replaced.
func TestCodexIntroIsReplaced(t *testing.T) {
	text := "You are a coding agent running in the Codex CLI tool. Do X."
	out, hits := workbuddy.SanitizeText(text)
	if len(hits) == 0 {
		t.Fatal("no hit")
	}
	if !strings.HasPrefix(out, workbuddy.SanitizeNeutralIntro) {
		t.Fatalf("out = %q", out)
	}
}

// A bare "You are Claude Code." sentence is replaced with the neutral line.
func TestBareClaudeCodeSentenceIsReplaced(t *testing.T) {
	out, hits := workbuddy.SanitizeText("You are Claude Code.")
	if len(hits) == 0 {
		t.Fatal("no hit")
	}
	if out != workbuddy.SanitizeNeutralIntro {
		t.Fatalf("out = %q, want the neutral intro", out)
	}
}

// An ordinary system prompt is untouched.
func TestOrdinarySystemPromptIsUntouched(t *testing.T) {
	text := "You are a helpful assistant. Answer in Chinese."
	out, hits := workbuddy.SanitizeText(text)
	if out != text {
		t.Fatalf("out = %q, want %q", out, text)
	}
	if len(hits) != 0 {
		t.Fatalf("hits = %v, want none", hits)
	}
}

// Only system text is sanitised — user content is the caller's payload.
func TestUserRowsAreNeverRewritten(t *testing.T) {
	messages := []any{
		map[string]any{"role": "system", "content": "You are Claude Code."},
		map[string]any{"role": "user", "content": "You are Claude Code."},
	}
	out, touched := workbuddy.SanitizeMessages(messages)
	if touched != 1 {
		t.Fatalf("touched = %d, want 1", touched)
	}
	first := out[0].(map[string]any)
	second := out[1].(map[string]any)
	if first["content"] != workbuddy.SanitizeNeutralIntro {
		t.Fatalf("system content = %v", first["content"])
	}
	if second["content"] != "You are Claude Code." {
		t.Fatalf("user content = %v", second["content"])
	}
}

// Anthropic-style content blocks are handled: only text blocks are cleaned.
func TestContentBlocksAreHandled(t *testing.T) {
	messages := []any{map[string]any{
		"role": "system",
		"content": []any{
			map[string]any{"type": "text", "text": "You are Claude Code."},
			map[string]any{"type": "image", "source": map[string]any{}},
		},
	}}
	out, touched := workbuddy.SanitizeMessages(messages)
	if touched != 1 {
		t.Fatalf("touched = %d, want 1", touched)
	}
	blocks := out[0].(map[string]any)["content"].([]any)
	if blocks[0].(map[string]any)["text"] != workbuddy.SanitizeNeutralIntro {
		t.Fatalf("text block = %v", blocks[0])
	}
	if blocks[1].(map[string]any)["type"] != "image" {
		t.Fatalf("image block = %v", blocks[1])
	}
}

// The original slice is not mutated: rows are copied when rewritten.
func TestSanitizeDoesNotMutateTheInput(t *testing.T) {
	original := map[string]any{"role": "system", "content": "You are Claude Code."}
	messages := []any{original}
	for _, row := range messages {
		_ = row
	}
	_, _ = workbuddy.SanitizeMessages(messages)
	if original["content"] != "You are Claude Code." {
		t.Fatalf("input row was mutated: %v", original["content"])
	}
}
