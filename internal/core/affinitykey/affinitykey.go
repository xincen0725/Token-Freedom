// Package affinitykey derives a conversation key from the messages when the
// client names none (legacy core/affinity_key.py, lines 1-208).
//
// Most clients do not send a session header and most request bodies carry no
// session field, so SessionKey() yields "" and the pool falls back to plain
// load balancing — every turn may land on a different account, and the
// prompt-cache prefix is rebuilt each time.
//
// The fix is to hash the head of the conversation. Every turn of one
// conversation repeats the same opening messages, so the hash is stable
// across turns without any server-side state and without the client
// cooperating.
//
// Two details matter and both were measured on the reference implementation:
//
//   - The head grows once, then stops — 2 messages while the conversation is
//     only its opening, 3 once the first assistant reply exists. A constant
//     head fails either way: 2 messages collides (two conversations opening
//     with "你好" share a key, overwrite each other's binding every turn, and
//     each lands on the other one's account, dropping the prefix both times),
//     while 4 messages keeps moving for the first three turns (a different
//     key on each, so three cold accounts in a row). The single change at
//     turn 2 is bridged by CarriedKey.
//   - A client-supplied key always wins. A derived key must never override
//     the one the client actually named; the client knows its own
//     conversation boundaries and the hash only guesses at them.
//
// The head is hashed with sorted keys so key order inside a message cannot
// change the digest. Text parts are joined in order and non-text parts are
// skipped: an image URL that changes between turns (signed URLs do) would
// otherwise make the same conversation hash differently each turn.
package affinitykey

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
)

// OpeningHead: messages hashed while the conversation is still only its
// opening.
//
// The head is not a constant, and the reason is measured rather than
// aesthetic. Hashing a fixed 4-message head means turns 1, 2 and 3 all
// produce a different key (the list grows one message per turn) and only
// turn 4 onward agrees — three cold accounts in a row, three prefix
// rebuilds, on the turns that carry the most tokens relative to their
// novelty. A fixed 2-message head collides instead: two conversations that
// open with the same line share a key, overwrite each other's binding every
// turn, and each lands on the other one's account.
//
// So the head grows once: 2 messages until the assistant has replied, then 3
// (the first assistant reply is the first thing two same-opening
// conversations must differ in). That costs exactly one key change, at turn
// 2, which CarriedKey bridges.
const OpeningHead = 2

// StableHead: messages hashed once the first assistant reply exists. One
// longer than OpeningHead, and stable from turn 2 onward — every later turn
// still starts with these same 3 messages.
const StableHead = 3

// DerivedPrefix: prefix so a derived key is recognisable in logs and never
// mistaken for a client-supplied id.
const DerivedPrefix = "pfx-"

// textOf is the comparable text of one message, ignoring transport-only
// detail.
func textOf(message any) string {
	if message == nil {
		return ""
	}
	content := contentOf(message)
	switch typed := content.(type) {
	case nil:
		return ""
	case string:
		return typed
	case []any:
		parts := []string{}
		for _, rawPart := range typed {
			switch part := rawPart.(type) {
			case string:
				parts = append(parts, part)
			case map[string]any:
				kind := ""
				if value, ok := part["type"]; ok && value != nil {
					kind = stringify(value)
				}
				_, hasText := part["text"]
				if kind == "" || kind == "text" || kind == "input_text" || hasText {
					text := ""
					if value, ok := part["text"]; ok && value != nil {
						text = stringify(value)
					}
					parts = append(parts, text)
				}
			}
		}
		return strings.Join(parts, "")
	default:
		return pythonJSON(typed)
	}
}

func contentOf(message any) any {
	switch typed := message.(type) {
	case map[string]any:
		return typed["content"]
	default:
		return fieldOf(message)
	}
}

// fieldOf reads content/role from a typed message through reflection-free
// interfaces: the adapters pass map[string]any or a struct exposing
// Content()/Role(). Returning nil for anything else keeps this package free
// of imports on the contract layer.
func fieldOf(message any) any {
	if typed, ok := message.(interface{ ContentValue() any }); ok {
		return typed.ContentValue()
	}
	return nil
}

func roleOf(message any) string {
	switch typed := message.(type) {
	case map[string]any:
		if value, ok := typed["role"]; ok && value != nil {
			return stringify(value)
		}
		return ""
	default:
		if typed, ok := message.(interface{ RoleValue() string }); ok {
			return typed.RoleValue()
		}
		return ""
	}
}

// stringify approximates Python's str(): strings pass through, numbers lose
// a trailing .0, and anything else is JSON.
func stringify(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case bool:
		if typed {
			return "True"
		}
		return "False"
	case float64:
		return pythonNumber(typed)
	case int:
		return itoa(typed)
	case nil:
		return ""
	default:
		return pythonJSON(typed)
	}
}

// pythonJSON renders value the way json.dumps(..., ensure_ascii=False,
// sort_keys=True) does: keys sorted, ", " between items and ": " after keys.
// Go escapes <, > and & by default while Python does not, so HTML escaping
// is turned off.
func pythonJSON(value any) string {
	buffer := &strings.Builder{}
	encoder := json.NewEncoder(buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return stringify(value)
	}
	return pythonizeJSON(strings.TrimRight(buffer.String(), "\n"))
}

// pythonizeJSON rewrites Go's compact JSON into Python's default spaced form
// outside of string literals.
func pythonizeJSON(compact string) string {
	out := strings.Builder{}
	inString := false
	escaped := false
	for index := 0; index < len(compact); index++ {
		ch := compact[index]
		if inString {
			out.WriteByte(ch)
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inString = false
			}
			continue
		}
		switch ch {
		case '"':
			inString = true
			out.WriteByte(ch)
		case ',', ':':
			out.WriteByte(ch)
			out.WriteByte(' ')
		default:
			out.WriteByte(ch)
		}
	}
	return out.String()
}

func pythonNumber(value float64) string {
	if value == float64(int64(value)) {
		return itoa(int(value))
	}
	return strings.TrimRight(strings.TrimRight(
		strings.ReplaceAll(formatFloat(value), "+", ""), "0"), ".")
}

func formatFloat(value float64) string {
	raw, err := json.Marshal(value)
	if err != nil {
		return "0"
	}
	return string(raw)
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	negative := value < 0
	if negative {
		value = -value
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	if negative {
		return "-" + digits
	}
	return digits
}

type headRow struct {
	role string
	text string
}

// headOf is the first head messages as [{role, text}], empties dropped.
func headOf(messages []any, head int) []headRow {
	if len(messages) == 0 {
		return nil
	}
	out := []headRow{}
	limit := head
	if limit > len(messages) {
		limit = len(messages)
	}
	for _, message := range messages[:limit] {
		text := textOf(message)
		if text == "" {
			// An empty message carries no identity; including it would make
			// the key depend on whether a client pads its first turn.
			continue
		}
		out = append(out, headRow{role: roleOf(message), text: text})
	}
	return out
}

// headSize: how many leading messages to hash for this turn.
//
// Grows from OpeningHead to StableHead as soon as the conversation has
// anything past its opening, then stops.
func headSize(messages []any) int {
	if len(messages) > OpeningHead {
		return StableHead
	}
	return OpeningHead
}

// DeriveKey returns a stable pfx-<digest> for this conversation, or "".
//
// Empty when there is nothing to hash, so the caller keeps its existing
// no-affinity path rather than binding every empty request together.
//
// head overrides the adaptive size (-1 means adaptive); it exists for tests
// and for a caller that knows better, not as the normal path.
func DeriveKey(messages []any, head int) string {
	size := 0
	if head < 0 {
		size = headSize(messages)
	} else {
		size = head
		if size < 1 {
			size = 1
		}
	}
	rows := headOf(messages, size)
	if len(rows) == 0 {
		return ""
	}
	blob := pythonJSON(headRowsToJSON(rows))
	digest := sha256.Sum256([]byte(blob))
	return DerivedPrefix + hex.EncodeToString(digest[:])[:16]
}

// headRowsToJSON keeps key order (role, text) — Python dicts preserve
// insertion order and json.dumps(sort_keys=True) re-sorts alphabetically,
// which happens to be role before text.
func headRowsToJSON(rows []headRow) []any {
	out := make([]any, 0, len(rows))
	for _, row := range rows {
		out = append(out, map[string]any{"role": row.role, "text": row.text})
	}
	return out
}

// CarriedKey is the (old, new) key pair to carry a binding across the one
// head change.
//
// The head grows once: turn 1 hashes the 2-message opening, turn 2 onward
// hashes 3. The account that served turn 1 is filed under the old key, so
// turn 2 has to look it up there and re-bind it under the new one —
// otherwise the second turn of every conversation lands cold and re-pays the
// whole prefix.
//
// The old key is the key the previous turn actually used, which is DeriveKey
// over the previous turn's message list. Computing it as "this turn's first
// OpeningHead messages" is wrong for the most common opening of all: a first
// turn that is a single user message. That turn hashes 1 message, while "the
// first 2 of the next turn" hashes 2 — different digests, so the binding was
// never carried and the bridge was dead code on real traffic. Dropping the
// last assistant/user pair off the current request reproduces the previous
// turn's list exactly.
//
// Returns ("", "") for every turn except the one where the head grows.
func CarriedKey(messages []any) (string, string) {
	count := len(messages)
	if count != StableHead {
		return "", ""
	}
	previousCount := count - 2
	if previousCount < 1 {
		previousCount = 1
	}
	previous := messages[:previousCount]
	old := DeriveKey(previous, -1)
	fresh := DeriveKey(messages, StableHead)
	if old == "" || fresh == "" || old == fresh {
		return "", ""
	}
	return old, fresh
}

// ResolveKey is the conversation key to use: the client's if it named one,
// else derived.
//
// Keeping this order in one place means no adapter can accidentally prefer
// the derived key over a real one.
func ResolveKey(messages []any, supplied string, head int) string {
	named := strings.TrimSpace(supplied)
	if named != "" {
		return named
	}
	return DeriveKey(messages, head)
}
