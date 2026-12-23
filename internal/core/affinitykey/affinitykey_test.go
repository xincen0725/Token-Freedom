// Package affinitykey — P8 affinity-key tests. The eight derivation cases
// port test_affinity.py lines 36-162 verbatim; the table cases (168-183) port
// through scheduler.AffinityKey in the scheduler package and are covered by
// its own tests, so only the derivation side lives here.
package affinitykey_test

import (
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/affinitykey"
)

func msg(role, text string) map[string]any {
	return map[string]any{"role": role, "content": text}
}

// The derived key is stable from the second turn on: the head stops growing
// once the first assistant reply exists.
func TestDerivedKeyIsStableFromTheSecondTurnOn(t *testing.T) {
	second := []any{
		msg("user", "帮我看看这个 bug"),
		msg("assistant", "看起来是空指针"),
		msg("user", "对，怎么修"),
	}
	third := append(append([]any{}, second...),
		msg("assistant", "先加个判空"), msg("user", "加了，还是崩"))
	if affinitykey.DeriveKey(second, -1) != affinitykey.DeriveKey(third, -1) {
		t.Fatal("turn 2 and turn 3 disagree on the key")
	}
}

// The carried key bridges the one head change.
func TestCarriedKeyBridgesTheOneHeadChange(t *testing.T) {
	turnOne := []any{msg("user", "帮我看看这个 bug")}
	turnTwo := []any{
		msg("user", "帮我看看这个 bug"),
		msg("assistant", "看起来是空指针"),
		msg("user", "对，怎么修"),
	}
	old, fresh := affinitykey.CarriedKey(turnTwo)
	// The carried old key must match what turn 1 stored.
	if old != affinitykey.DeriveKey(turnOne, -1) {
		t.Fatalf("old = %q, want %q", old, affinitykey.DeriveKey(turnOne, -1))
	}
	if fresh != affinitykey.DeriveKey(turnTwo, -1) {
		t.Fatalf("new = %q, want %q", fresh, affinitykey.DeriveKey(turnTwo, -1))
	}
	if old == fresh {
		t.Fatal("old and new must differ")
	}
}

// Only the turn where the head grows needs bridging.
func TestCarriedKeyIsQuietOnEveryOtherTurn(t *testing.T) {
	opening := []any{msg("user", "帮我看看这个 bug")}
	later := []any{
		msg("user", "帮我看看这个 bug"),
		msg("assistant", "看起来是空指针"),
		msg("user", "对，怎么修"),
		msg("assistant", "先加个判空"),
	}
	for _, messages := range [][]any{opening, later, nil} {
		old, fresh := affinitykey.CarriedKey(messages)
		if old != "" || fresh != "" {
			t.Fatalf("carried key quiet violated: %q/%q", old, fresh)
		}
	}
}

// Different conversations get different keys.
func TestDifferentConversationsGetDifferentKeys(t *testing.T) {
	one := []any{msg("user", "你好")}
	two := []any{msg("user", "你好呀")}
	if affinitykey.DeriveKey(one, -1) == affinitykey.DeriveKey(two, -1) {
		t.Fatal("two different openings shared a key")
	}
}

// Two conversations that open with the same line diverge once the assistant
// replies.
func TestSameOpeningDivergesOnceTheAssistantReplies(t *testing.T) {
	one := []any{
		msg("user", "你好"),
		msg("assistant", "你好，有什么可以帮你"),
		msg("user", "帮我写个正则"),
	}
	two := []any{
		msg("user", "你好"),
		msg("assistant", "你好，请说"),
		msg("user", "帮我看看日志"),
	}
	if affinitykey.DeriveKey(one, -1) == affinitykey.DeriveKey(two, -1) {
		t.Fatal("same-opening conversations did not diverge")
	}
}

// A client-supplied key always wins.
func TestClientSuppliedKeyAlwaysWins(t *testing.T) {
	messages := []any{msg("user", "hi")}
	if got := affinitykey.ResolveKey(messages, "sess-1", -1); got != "sess-1" {
		t.Fatalf("resolve = %q, want sess-1", got)
	}
	// Even when the messages could yield a key of their own.
	if got := affinitykey.ResolveKey(messages, "", -1); got == "sess-1" {
		t.Fatalf("blank supplied key returned sess-1")
	}
}

// An empty conversation derives nothing.
func TestEmptyConversationDerivesNothing(t *testing.T) {
	if got := affinitykey.DeriveKey(nil, -1); got != "" {
		t.Fatalf("empty = %q", got)
	}
	if got := affinitykey.DeriveKey([]any{msg("user", "")}, -1); got != "" {
		t.Fatalf("empty content = %q", got)
	}
}

// A signed image URL changes between turns; the key must not follow it.
func TestNonTextPartsDoNotChangeTheKey(t *testing.T) {
	textOnly := []any{map[string]any{
		"role": "user",
		"content": []any{
			map[string]any{"type": "text", "text": "看图"},
		},
	}}
	withImage := []any{map[string]any{
		"role": "user",
		"content": []any{
			map[string]any{"type": "text", "text": "看图"},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://x/1.png?sig=a"}},
		},
	}}
	if affinitykey.DeriveKey(textOnly, -1) != affinitykey.DeriveKey(withImage, -1) {
		t.Fatal("the image URL changed the key")
	}
}

// The digest matches the legacy formula byte for byte.
func TestTheDigestMatchesTheLegacyFormula(t *testing.T) {
	// python: json.dumps([{"role":"user","text":"hi"}], ensure_ascii=False,
	// sort_keys=True) -> '[{"role": "user", "text": "hi"}]'
	// sha256(...)[:16] with the pfx- prefix.
	if got := affinitykey.DeriveKey([]any{msg("user", "hi")}, -1); got != "pfx-707dac40e5aa91dc" {
		t.Fatalf("digest = %q, want pfx-707dac40e5aa91dc", got)
	}
}

// The text-only image join: two text parts join without a separator, and
// non-text parts are skipped even when text is absent.
func TestTextPartsJoinAndNonTextPartsAreSkipped(t *testing.T) {
	messages := []any{map[string]any{
		"role": "user",
		"content": []any{
			map[string]any{"type": "text", "text": "看"},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "x"}},
			map[string]any{"type": "text", "text": "图"},
		},
	}}
	if got := affinitykey.DeriveKey(messages, -1); got == "" {
		t.Fatal("no key derived from text parts")
	}
}
