// Package orca — P7 affinity slice: the conversation-key derivation and
// the bounded credential-affinity table (legacy
// vendor/orca2api/affinity.py lines 20-119).
package orca

import (
	"crypto/sha1"
	"encoding/hex"
	"sync"
	"time"
)

// AffinityTTLSeconds is how long a binding lives without being
// refreshed by traffic.
const AffinityTTLSeconds = 2 * 60 * 60

// AffinityMaxEntries is the hard cap on remembered conversations.
const AffinityMaxEntries = 5000

// SessionKey derives a stable conversation key from the prefix, nim-
// style: the first user text, plus the model so different models do not
// displace each other's upstream caches. No normalisation on purpose —
// normalising hides real differences.
func SessionKey(messages any, model string) string {
	head := ""
	if rows, ok := messages.([]any); ok {
		for _, raw := range rows {
			message, ok := raw.(map[string]any)
			if !ok || message["role"] != "user" {
				continue
			}
			content := message["content"]
			switch typed := content.(type) {
			case string:
				head = typed
			case []any:
				parts := ""
				for _, rawPart := range typed {
					part, ok := rawPart.(map[string]any)
					if ok && part["type"] == "text" {
						if text, ok := part["text"].(string); ok {
							parts += text
						}
					}
				}
				head = parts
			}
			break
		}
	}
	if len(head) > 1000 {
		head = head[:1000]
	}
	blob := "[\"" + model + "\",\"" + head + "\"]"
	sum := sha1.Sum([]byte(blob))
	return hex.EncodeToString(sum[:])
}

// Affinity binds a conversation to the credential fingerprint that
// served it, bounded and aged by TTL. Four rules: bind by fingerprint
// (never a lane index — a rebuilt pool must not silently move a
// conversation), every hit refreshes the TTL, the table stays bounded,
// and every failure path unbinds.
type Affinity struct {
	ttl        time.Duration
	maxEntries int
	mu         sync.Mutex
	bindings   map[string]affinityEntry
}

type affinityEntry struct {
	fingerprint string
	expires     time.Time
}

// NewAffinity builds an empty affinity table with the default TTL and cap.
func NewAffinity() *Affinity {
	return &Affinity{
		ttl:        AffinityTTLSeconds * time.Second,
		maxEntries: AffinityMaxEntries,
		bindings:   map[string]affinityEntry{},
	}
}

func (a *Affinity) sweepLocked(now time.Time) {
	for key, entry := range a.bindings {
		if !entry.expires.After(now) {
			delete(a.bindings, key)
		}
	}
}

// Lookup returns the bound fingerprint, or "" when absent or expired. A
// hit refreshes the TTL.
func (a *Affinity) Lookup(session string) string {
	if session == "" {
		return ""
	}
	now := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	entry, ok := a.bindings[session]
	if !ok {
		return ""
	}
	if !entry.expires.After(now) {
		delete(a.bindings, session)
		return ""
	}
	entry.expires = now.Add(a.ttl)
	a.bindings[session] = entry
	return entry.fingerprint
}

// Bind records (or refreshes) one binding. When full, expired entries
// are swept first; if still full the soonest-expiring entry is evicted —
// the table never grows unbounded.
func (a *Affinity) Bind(session, fingerprint string) {
	if session == "" || fingerprint == "" {
		return
	}
	now := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, known := a.bindings[session]; !known && len(a.bindings) >= a.maxEntries {
		a.sweepLocked(now)
		for len(a.bindings) >= a.maxEntries {
			var oldestKey string
			var oldestExpiry time.Time
			for key, entry := range a.bindings {
				if oldestKey == "" || entry.expires.Before(oldestExpiry) {
					oldestKey = key
					oldestExpiry = entry.expires
				}
			}
			if oldestKey == "" {
				break
			}
			delete(a.bindings, oldestKey)
		}
	}
	a.bindings[session] = affinityEntry{fingerprint: fingerprint, expires: now.Add(a.ttl)}
}

// Unbind is the failure path: this conversation must not come back to
// this credential.
func (a *Affinity) Unbind(session string) {
	if session == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.bindings, session)
}

// Len reports the current table size.
func (a *Affinity) Len() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.bindings)
}

// Stats reports live vs total bindings.
func (a *Affinity) Stats() (total, live int) {
	now := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	total = len(a.bindings)
	for _, entry := range a.bindings {
		if entry.expires.After(now) {
			live++
		}
	}
	return total, live
}
