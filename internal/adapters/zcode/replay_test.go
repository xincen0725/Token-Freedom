package zcode_test

import (
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
)

// Legacy test_replay_thinking_puts_the_block_first: a thinking block
// must precede text/tool_use in the same assistant turn.
func TestReplayThinkingPutsTheBlockFirst(t *testing.T) {
	messages := []map[string]any{
		{"role": "user", "content": []map[string]any{{"type": "text", "text": "q"}}},
		{"role": "assistant", "content": []map[string]any{{"type": "text", "text": "a"}}},
	}
	out := zcode.ReplayThinking(messages, &zcode.ReplayBlock{Thinking: "reasoning", Signature: "sig"})
	blocks := out[len(out)-1]["content"].([]map[string]any)
	if len(blocks) != 2 {
		t.Fatalf("blocks: %v", blocks)
	}
	if blocks[0]["type"] != "thinking" || blocks[0]["thinking"] != "reasoning" || blocks[0]["signature"] != "sig" {
		t.Errorf("first block: %v", blocks[0])
	}
	if blocks[1]["type"] != "text" || blocks[1]["text"] != "a" {
		t.Errorf("second block: %v", blocks[1])
	}
}

// Legacy test_replay_thinking_leaves_an_existing_block_alone.
func TestReplayThinkingLeavesAnExistingBlockAlone(t *testing.T) {
	messages := []map[string]any{
		{"role": "assistant", "content": []map[string]any{{"type": "thinking", "thinking": "own"}}},
	}
	out := zcode.ReplayThinking(messages, &zcode.ReplayBlock{Thinking: "cached", Signature: "sig"})
	blocks := out[len(out)-1]["content"].([]map[string]any)
	if len(blocks) != 1 || blocks[0]["thinking"] != "own" {
		t.Errorf("blocks: %v", blocks)
	}
}

// Legacy test_replay_thinking_skips_when_nothing_was_cached.
func TestReplayThinkingSkipsWhenNothingWasCached(t *testing.T) {
	messages := []map[string]any{
		{"role": "assistant", "content": []map[string]any{{"type": "text", "text": "a"}}},
	}
	got := zcode.ReplayThinking(messages, nil)
	if len(got[0]["content"].([]map[string]any)) != 1 {
		t.Error("nil replay must not touch")
	}
	if zcode.ReplayThinking(messages, &zcode.ReplayBlock{Thinking: "t"})[0]["content"].([]map[string]any)[0]["type"] != "text" {
		t.Error("thinking without signature must skip")
	}
	if got := zcode.ReplayThinking(messages, &zcode.ReplayBlock{Signature: "s"}); got[0]["content"].([]map[string]any)[0]["type"] != "text" {
		t.Error("signature without thinking must skip")
	}
}

// Legacy test_replay_redacted_thinking_uses_the_opaque_blob.
func TestReplayRedactedThinkingUsesTheOpaqueBlob(t *testing.T) {
	messages := []map[string]any{
		{"role": "assistant", "content": []map[string]any{{"type": "text", "text": "a"}}},
	}
	out := zcode.ReplayThinking(messages, &zcode.ReplayBlock{Kind: "redacted", Data: "blob"})
	blocks := out[0]["content"].([]map[string]any)
	if blocks[0]["type"] != "redacted_thinking" || blocks[0]["data"] != "blob" {
		t.Errorf("redacted: %v", blocks[0])
	}
}

// Legacy test_remember_thinking_accepts_either_shape: a turn carries
// thinking+signature or a redacted blob, never both; incomplete shapes
// are not remembered.
func TestRememberThinkingAcceptsEitherShape(t *testing.T) {
	cache := zcode.NewThinkingCache()
	cache.Remember("a", "why", "sig", "")
	if replay := cache.ReplayFor("a"); replay == nil || replay.Kind != "thinking" {
		t.Errorf("thinking: %+v", replay)
	}
	cache.Remember("b", "", "", "opaque")
	if replay := cache.ReplayFor("b"); replay == nil || replay.Kind != "redacted" {
		t.Errorf("redacted: %+v", replay)
	}
	cache.Remember("c", "why", "", "")
	if replay := cache.ReplayFor("c"); replay != nil {
		t.Error("thinking without signature must not be remembered")
	}
	cache.Remember("d", "", "sig", "")
	if replay := cache.ReplayFor("d"); replay != nil {
		t.Error("signature without thinking must not be remembered")
	}
}

// Legacy test_thinking_cache_expires_and_stays_bounded: a stale
// signature must never reach an unrelated conversation.
func TestThinkingCacheExpiresAndStaysBounded(t *testing.T) {
	cache := zcode.NewThinkingCache()
	cache.Remember("k", "thinking", "sig", "")
	if cache.ReplayFor("k") == nil {
		t.Fatal("fresh entry must replay")
	}
	// Age the entry past the TTL and it must be dropped.
	cache.AgeForTest("k", zcode.ThinkingTTLSeconds+1)
	if cache.ReplayFor("k") != nil {
		t.Error("stale entry must be dropped, not replayed")
	}
	if cache.Len() != 0 {
		t.Error("the stale entry must be evicted")
	}
	for index := 0; index < zcode.ThinkingCacheLimit+5; index++ {
		cache.Remember("k"+itoaZ(index), "t", "s", "")
	}
	if cache.Len() > zcode.ThinkingCacheLimit {
		t.Errorf("cap: %d", cache.Len())
	}
}

// Legacy test_conversation_key: explicit session wins; otherwise the
// first user message anchors the key.
func TestConversationKey(t *testing.T) {
	if got := zcode.ConversationKey("sess-1", "GLM-5.4", "x"); got != "sess-1" {
		t.Errorf("explicit: %s", got)
	}
	first := zcode.ConversationKey("", "GLM-5.4", "same opening")
	second := zcode.ConversationKey("", "GLM-5.4", "same opening")
	if first != second {
		t.Errorf("stable: %s vs %s", first, second)
	}
	if len(first) != 2+len("GLM-5.4")+1+16 {
		t.Errorf("shape: %s", first)
	}
	if got := zcode.ConversationKey("", "GLM-5.4", ""); got != "" {
		t.Errorf("nothing to anchor on: %s", got)
	}
}

func itoaZ(value int) string {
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
