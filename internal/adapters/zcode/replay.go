// Package zcode — P7 replay slice: the conversation key, the prior-
// reasoning re-attachment, and the bounded thinking cache (legacy
// providers/zcode_native.py lines 747-811, 1535-1590).
package zcode

import (
	"crypto/sha1"
	"encoding/hex"
	"sync"
	"time"
)

// Thinking cache bounds.
const (
	ThinkingTTLSeconds = 300
	ThinkingCacheLimit = 64
)

// ConversationKey derives a stable key for "this conversation", for
// replaying prior thinking. OpenAI-shaped callers often send no session
// id; the first user message is the one thing that stays identical
// across turns, so it anchors the key when no explicit id is present.
func ConversationKey(sessionKey, model string, firstUserText string) string {
	if sessionKey != "" {
		return sessionKey
	}
	if firstUserText == "" {
		return ""
	}
	sum := sha1.Sum([]byte(firstUserText))
	return "h:" + model + ":" + hex.EncodeToString(sum[:])[:16]
}

// ReplayBlock is one remembered reasoning.
type ReplayBlock struct {
	Kind      string // thinking | redacted | ""
	Thinking  string
	Signature string
	Data      string
}

// ReplayThinking puts the previous turn's reasoning block back in front
// of the LAST assistant message. Two shapes exist: thinking with a
// signature, and redacted_thinking with opaque data (the upstream
// withheld the text). The block must come first: the upstream validates
// that it precedes the text/tool_use blocks of the same turn. An
// existing thinking block (an Anthropic-native caller) is left alone.
func ReplayThinking(messages []map[string]any, replay *ReplayBlock) []map[string]any {
	if replay == nil {
		return messages
	}
	block := map[string]any{}
	switch replay.Kind {
	case "redacted":
		if replay.Data == "" {
			return messages
		}
		block = map[string]any{"type": "redacted_thinking", "data": replay.Data}
	case "thinking", "":
		if replay.Thinking == "" || replay.Signature == "" {
			return messages
		}
		block = map[string]any{
			"type":      "thinking",
			"thinking":  replay.Thinking,
			"signature": replay.Signature,
		}
	default:
		return messages
	}
	for index := len(messages) - 1; index >= 0; index-- {
		row := messages[index]
		if row["role"] != "assistant" {
			continue
		}
		raw, ok := row["content"].([]map[string]any)
		if !ok || len(raw) == 0 {
			return messages
		}
		firstType := stringOfZ(raw[0]["type"])
		if firstType == "thinking" || firstType == "redacted_thinking" {
			return messages
		}
		prefixed := make([]map[string]any, 0, len(raw)+1)
		prefixed = append(prefixed, block)
		prefixed = append(prefixed, raw...)
		row["content"] = prefixed
		return messages
	}
	return messages
}

// ThinkingCache keeps one turn's reasoning per conversation key,
// bounded and aged by TTL. A stale signature must never reach an
// unrelated conversation.
type ThinkingCache struct {
	mu      sync.Mutex
	entries map[string]cacheEntry
	timeNow func() float64
}

type cacheEntry struct {
	replay ReplayBlock
	at     float64
}

// NewThinkingCache builds an empty cache with the real clock.
func NewThinkingCache() *ThinkingCache {
	return &ThinkingCache{
		entries: map[string]cacheEntry{},
		timeNow: func() float64 { return float64(time.Now().UnixNano()) / 1e9 },
	}
}

// Remember keeps one turn's reasoning under key: thinking+signature or
// a redacted blob, never both. An incomplete shape is not remembered.
func (c *ThinkingCache) Remember(key, thinking, signature, redacted string) {
	if key == "" {
		return
	}
	var replay ReplayBlock
	if redacted != "" {
		replay = ReplayBlock{Kind: "redacted", Data: redacted}
	} else if thinking != "" && signature != "" {
		replay = ReplayBlock{Kind: "thinking", Thinking: thinking, Signature: signature}
	} else {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// Bounded: expired entries go first, then the oldest.
	if len(c.entries) >= ThinkingCacheLimit {
		if _, known := c.entries[key]; !known {
			for item, entry := range c.entries {
				if c.timeNow()-entry.at > ThinkingTTLSeconds {
					delete(c.entries, item)
				}
			}
			for len(c.entries) >= ThinkingCacheLimit {
				var oldestKey string
				var oldestAt float64
				for item, entry := range c.entries {
					if oldestKey == "" || entry.at < oldestAt {
						oldestKey = item
						oldestAt = entry.at
					}
				}
				if oldestKey == "" {
					break
				}
				delete(c.entries, oldestKey)
			}
		}
	}
	c.entries[key] = cacheEntry{replay: replay, at: c.timeNow()}
}

// ReplayFor returns the remembered block, dropping a stale entry rather
// than replaying it.
func (c *ThinkingCache) ReplayFor(key string) *ReplayBlock {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok {
		return nil
	}
	if c.timeNow()-entry.at > ThinkingTTLSeconds {
		delete(c.entries, key)
		return nil
	}
	replay := entry.replay
	return &replay
}

// Len reports the current size.
func (c *ThinkingCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

// AgeForTest shifts one entry's stamp into the past; only the test suite
// uses it to age an entry past the TTL without waiting.
func (c *ThinkingCache) AgeForTest(key string, seconds float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry, ok := c.entries[key]; ok {
		entry.at = c.timeNow() - seconds
		c.entries[key] = entry
	}
}

func stringOfZ(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}
