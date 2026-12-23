// Package workbuddy — P8 channel-rescue slice: the three-stage rescue for
// channel rejections (400/403, code 11-128) (legacy
// providers/workbuddy_rescue.py lines 1-255).
//
// The upstream refuses a request when it believes the caller is not an
// official client. The signal is the combination of an identity sentence and
// a brand inside the system prompt, so a single rewrite is not enough: some
// bodies only pass once the system text is split, others once it is dropped
// entirely, and a few need a minimal neutral prompt.
//
// Stages, tried in order, each a request-level retry:
//
//  1. split_system — keep the text but break one system row into several, so
//     no single message carries the full self-description;
//  2. strip_system — drop system rows entirely;
//  3. neutral_minimal — replace the system text with one neutral line.
//
// Three rules keep this from becoming a retry storm:
//
//   - Own budget. The stages run inside the request that already failed,
//     with their own attempt cap; they never consume the account-rotation
//     budget and never mark an account as cooling. A channel rejection is
//     not the account's fault — the same account answers fine once the text
//     changes.
//   - Only retry before the first byte. A stream that already emitted a
//     token cannot be replayed; the rescue only applies to a rejection,
//     which arrives before any output.
//   - Remember what worked. The stage that succeeds is cached against
//     (realm, model, prompt_mode, system, tools) so the next request with the
//     same fingerprint skips straight to it. A cached stage that still gets
//     blocked is evicted immediately and the request falls back to the
//     original text — a stale entry must never be trusted twice.
//
// replace mode opts out: the operator has taken over the system prompt, and
// silently rewriting it would defeat that.
package workbuddy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync"
	"time"
)

// RescueStages are the stage names, in the order they are tried.
var RescueStages = []string{"split_system", "strip_system", "neutral_minimal"}

// Rescue cache lifetime and size, per the spec.
const (
	RescueCacheTTLSeconds = 30 * 60
	RescueCacheMaxEntries = 1024
)

// RescueNeutralPrompt is the minimal neutral prompt used by the last stage.
const RescueNeutralPrompt = "You are a helpful AI assistant."

// ChannelBlockCodes are the upstream codes that mean "not an official
// channel". 11128 is what the chat edge returns; the report calls the same
// condition 11-128.
var ChannelBlockCodes = []any{11128, "11128", "11-128"}

// IsChannelBlock: whether a failed response is a channel rejection rather
// than a bad request.
func IsChannelBlock(status int, code any) bool {
	if status != 400 && status != 403 {
		return false
	}
	text, isString := code.(string)
	for _, candidate := range ChannelBlockCodes {
		if isString {
			if text == stringifyValue(candidate) {
				return true
			}
			continue
		}
		if number, ok := numericOrZero(candidate); ok {
			if got, ok := numericOrZero(code); ok && got == number {
				return true
			}
		}
	}
	return false
}

// RescueFingerprint is the stable key for "this request shape has a
// known-good stage".
//
// Only called when a cache lookup is actually possible (a non-empty cache),
// so a cold gateway never pays for hashing a long system prompt it will not
// use.
func RescueFingerprint(realm, model, promptMode, system string, tools any) string {
	toolsPart := ""
	if tools != nil {
		raw, err := json.Marshal(tools)
		if err == nil {
			toolsPart = string(raw)
		} else {
			toolsPart = stringifyValue(tools)
		}
	}
	payload := strings.Join([]string{realm, model, promptMode, system, toolsPart}, "\x1f")
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:])
}

// RescueStageCache is an LRU with a TTL: which stage got through for a given
// request shape.
type RescueStageCache struct {
	mu         sync.Mutex
	ttl        float64
	maxEntries int
	// entries is a plain map plus an order slice: an LRU small enough that a
	// linear move-to-back is cheaper than a linked list.
	order   []string
	entries map[string]rescueStageEntry
	hits    int
	misses  int
	evict   int
	now     func() float64
}

type rescueStageEntry struct {
	stage string
	stamp float64
}

// NewRescueStageCache builds an empty cache with the legacy defaults.
func NewRescueStageCache() *RescueStageCache {
	return NewRescueStageCacheWith(RescueCacheTTLSeconds, RescueCacheMaxEntries)
}

// NewRescueStageCacheWith builds a cache with an explicit TTL and capacity
// (the legacy constructor took ttl= and max_entries= for tests).
func NewRescueStageCacheWith(ttl float64, maxEntries int) *RescueStageCache {
	if maxEntries < 1 {
		maxEntries = RescueCacheMaxEntries
	}
	return &RescueStageCache{
		ttl: ttl, maxEntries: maxEntries,
		entries: map[string]rescueStageEntry{},
		now:     func() float64 { return float64(time.Now().UnixNano()) / 1e9 },
	}
}

// SetClockForTest injects the clock (tests).
func (c *RescueStageCache) SetClockForTest(clock func() float64) { c.now = clock }

// NonEmpty reports whether any entry is stored; false lets the caller skip
// hashing entirely.
func (c *RescueStageCache) NonEmpty() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries) > 0
}

// Get returns the cached stage for key, or "" on miss/expiry.
func (c *RescueStageCache) Get(key string) string {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok {
		c.misses++
		return ""
	}
	if now-entry.stamp > c.ttl {
		delete(c.entries, key)
		c.order = removeString(c.order, key)
		c.misses++
		return ""
	}
	// Move to the back.
	c.order = removeString(c.order, key)
	c.order = append(c.order, key)
	c.hits++
	return entry.stage
}

// Set stores the stage that got through; an empty stage is ignored.
func (c *RescueStageCache) Set(key, stage string) {
	if stage == "" {
		return
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[key] = rescueStageEntry{stage: stage, stamp: now}
	c.order = removeString(c.order, key)
	c.order = append(c.order, key)
	for len(c.order) > c.maxEntries {
		oldest := c.order[0]
		c.order = c.order[1:]
		delete(c.entries, oldest)
		c.evict++
	}
}

// Invalidate drops one entry: the cached stage was blocked, do not trust it
// again.
func (c *RescueStageCache) Invalidate(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, key)
	c.order = removeString(c.order, key)
}

// Clear empties the cache.
func (c *RescueStageCache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = map[string]rescueStageEntry{}
	c.order = nil
}

// RescueCacheStats is the cache's counters.
type RescueCacheStats struct {
	Size       int
	Hits       int
	Misses     int
	Evictions  int
	TTL        float64
	MaxEntries int
}

// Stats returns the cache counters.
func (c *RescueStageCache) Stats() RescueCacheStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return RescueCacheStats{
		Size: len(c.entries), Hits: c.hits, Misses: c.misses, Evictions: c.evict,
		TTL: c.ttl, MaxEntries: c.maxEntries,
	}
}

func removeString(rows []string, target string) []string {
	out := rows[:0]
	for _, row := range rows {
		if row != target {
			out = append(out, row)
		}
	}
	return out
}

func isSystemRow(row any) bool {
	object, ok := row.(map[string]any)
	if !ok {
		return false
	}
	role, _ := object["role"].(string)
	return role == "system" || role == "developer"
}

func systemTextRow(row any) string {
	object, ok := row.(map[string]any)
	if !ok {
		return ""
	}
	content := object["content"]
	if text, ok := content.(string); ok {
		return text
	}
	if parts, ok := content.([]any); ok {
		texts := []string{}
		for _, rawPart := range parts {
			part, ok := rawPart.(map[string]any)
			if !ok || part["type"] != "text" {
				continue
			}
			if text, ok := part["text"].(string); ok && text != "" {
				texts = append(texts, text)
			}
		}
		return strings.Join(texts, "\n")
	}
	return ""
}

// splitParagraphs breaks a system prompt into paragraphs, keeping the order.
func splitParagraphs(text string) []string {
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	parts := strings.Split(normalized, "\n\n")
	out := []string{}
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// BuildStage returns the message list for one rescue stage.
//
// stage "" or an unknown stage returns the input unchanged, which is what
// the caller uses for the original attempt.
func BuildStage(messages []any, stage string) []any {
	known := false
	for _, candidate := range RescueStages {
		if candidate == stage {
			known = true
			break
		}
	}
	if !known {
		return messages
	}
	if stage == "split_system" {
		out := []any{}
		for _, row := range messages {
			if !isSystemRow(row) {
				out = append(out, row)
				continue
			}
			text := strings.TrimSpace(systemTextRow(row))
			if text == "" {
				out = append(out, row)
				continue
			}
			paragraphs := splitParagraphs(text)
			if len(paragraphs) <= 1 {
				// Nothing to split: send it as-is and let the next stage act.
				out = append(out, row)
				continue
			}
			object := row.(map[string]any)
			for _, paragraph := range paragraphs {
				copied := map[string]any{}
				for key, value := range object {
					copied[key] = value
				}
				copied["content"] = paragraph
				out = append(out, copied)
			}
		}
		return out
	}
	if stage == "strip_system" {
		out := []any{}
		for _, row := range messages {
			if !isSystemRow(row) {
				out = append(out, row)
			}
		}
		return out
	}
	// neutral_minimal
	out := []any{}
	placed := false
	for _, row := range messages {
		if !isSystemRow(row) {
			out = append(out, row)
			continue
		}
		if placed {
			continue
		}
		copied := map[string]any{}
		object := row.(map[string]any)
		for key, value := range object {
			copied[key] = value
		}
		copied["role"] = "system"
		copied["content"] = RescueNeutralPrompt
		out = append(out, copied)
		placed = true
	}
	if !placed {
		out = append([]any{map[string]any{"role": "system", "content": RescueNeutralPrompt}}, out...)
	}
	return out
}

// SystemTextOf is the concatenated system text, used only for the cache
// fingerprint.
func SystemTextOf(messages []any) string {
	parts := []string{}
	for _, row := range messages {
		if !isSystemRow(row) {
			continue
		}
		trimmed := strings.TrimSpace(systemTextRow(row))
		if trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	return strings.Join(parts, "\n\n")
}
