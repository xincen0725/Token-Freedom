// Package prompt — P8 prompt-injection tests. Every case is a
// test_prompt_injection.py case (lines 28-101) ported verbatim.
package prompt_test

import (
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/prompt"
)

func history() []any {
	return []any{
		map[string]any{"role": "system", "content": "客户端提示"},
		map[string]any{"role": "user", "content": "hi"},
	}
}

// passthrough is byte for byte.
func TestPassthroughIsByteForByte(t *testing.T) {
	messages := history()
	out, action := prompt.ApplyPrompt(messages, "运营提示", "passthrough")
	if action != "passthrough" {
		t.Fatalf("action = %q", action)
	}
	if len(out) != len(messages) || out[0].(map[string]any)["content"] != "客户端提示" {
		t.Fatalf("out = %v", out)
	}
}

// Even a non-empty prompt does nothing in passthrough.
func TestPassthroughIgnoresThePromptText(t *testing.T) {
	out, action := prompt.ApplyPrompt(history(), "运营提示", "passthrough")
	if action != "passthrough" {
		t.Fatalf("action = %q", action)
	}
	if out[0].(map[string]any)["content"] != "客户端提示" {
		t.Fatalf("content = %v", out[0].(map[string]any)["content"])
	}
}

// append puts the operator prompt first.
func TestAppendPutsTheOperatorPromptFirst(t *testing.T) {
	out, action := prompt.ApplyPrompt(history(), "运营提示", "append")
	if action != "appended" {
		t.Fatalf("action = %q", action)
	}
	first := out[0].(map[string]any)["content"].(string)
	if !strings.HasPrefix(first, "运营提示") || !strings.Contains(first, "客户端提示") {
		t.Fatalf("first = %q", first)
	}
	if out[1].(map[string]any)["content"] != "hi" {
		t.Fatalf("out[1] = %v", out[1])
	}
}

// append merges multiple system rows.
func TestAppendMergesMultipleSystemRows(t *testing.T) {
	messages := []any{
		map[string]any{"role": "system", "content": "a"},
		map[string]any{"role": "developer", "content": "b"},
		map[string]any{"role": "user", "content": "hi"},
	}
	out, action := prompt.ApplyPrompt(messages, "运营提示", "append")
	if action != "appended" {
		t.Fatalf("action = %q", action)
	}
	if out[0].(map[string]any)["content"] != "运营提示\n\na\n\nb" {
		t.Fatalf("content = %q", out[0].(map[string]any)["content"])
	}
	if len(out) != 2 {
		t.Fatalf("len = %d, want 2", len(out))
	}
}

// replace drops client system and developer.
func TestReplaceDropsClientSystemAndDeveloper(t *testing.T) {
	messages := []any{
		map[string]any{"role": "system", "content": "a"},
		map[string]any{"role": "developer", "content": "b"},
		map[string]any{"role": "user", "content": "hi"},
	}
	out, action := prompt.ApplyPrompt(messages, "运营提示", "replace")
	if action != "replaced" {
		t.Fatalf("action = %q", action)
	}
	roles := []any{}
	for _, row := range out {
		roles = append(roles, row.(map[string]any)["role"])
	}
	if len(roles) != 2 || roles[0] != "system" || roles[1] != "user" {
		t.Fatalf("roles = %v", roles)
	}
	if out[0].(map[string]any)["content"] != "运营提示" {
		t.Fatalf("content = %v", out[0].(map[string]any)["content"])
	}
}

// Switching the mode on must inject something, not silently do nothing.
func TestEmptyPromptFallsBackToTheDefault(t *testing.T) {
	for _, mode := range []string{"append", "replace"} {
		out, action := prompt.ApplyPrompt(history(), "   ", mode)
		if action != "appended" && action != "replaced" {
			t.Fatalf("mode %s: action = %q", mode, action)
		}
		if !strings.Contains(out[0].(map[string]any)["content"].(string), prompt.DefaultPrompt) {
			t.Fatalf("mode %s: content = %v", mode, out[0])
		}
	}
}

// A missing system row is inserted.
func TestMissingSystemRowIsInserted(t *testing.T) {
	messages := []any{map[string]any{"role": "user", "content": "hi"}}
	out, action := prompt.ApplyPrompt(messages, "运营提示", "append")
	if action != "appended" {
		t.Fatalf("action = %q", action)
	}
	first := out[0].(map[string]any)
	if first["role"] != "system" || first["content"] != "运营提示" {
		t.Fatalf("out[0] = %v", first)
	}
}

// An unknown mode is treated as passthrough.
func TestUnknownModeIsTreatedAsPassthrough(t *testing.T) {
	out, action := prompt.ApplyPrompt(history(), "运营提示", "bogus")
	if action != "passthrough" {
		t.Fatalf("action = %q", action)
	}
	if out[0].(map[string]any)["content"] != "客户端提示" {
		t.Fatalf("content = %v", out[0].(map[string]any)["content"])
	}
}

// The prompt is capped at 64 KiB.
func TestPromptIsCappedAt64KiB(t *testing.T) {
	huge := strings.Repeat("x", prompt.MaxPromptChars+500)
	if got := prompt.ClampPrompt(huge); len(got) != prompt.MaxPromptChars {
		t.Fatalf("clamped length = %d, want %d", len(got), prompt.MaxPromptChars)
	}
	out, _ := prompt.ApplyPrompt(history(), huge, "replace")
	if got := len(out[0].(map[string]any)["content"].(string)); got != prompt.MaxPromptChars {
		t.Fatalf("replaced content length = %d, want %d", got, prompt.MaxPromptChars)
	}
}
