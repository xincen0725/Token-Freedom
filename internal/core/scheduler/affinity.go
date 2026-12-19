package scheduler

import (
	"strings"
	"sync"
	"time"
)

// AffinityKey builds the table key for one conversation. Platform and realm
// are part of the key, not the lookup, so two platforms that see the same
// client session id keep separate bindings. A blank session key yields "",
// which every method treats as "no affinity".
func AffinityKey(platform, realm, sessionKey string) string {
	key := strings.TrimSpace(sessionKey)
	if key == "" {
		return ""
	}
	return platform + ":" + realm + ":" + key
}

// SessionAffinity remembers which account served a conversation
// (per platform/realm/session), most recent first.
type SessionAffinity struct {
	TTL        float64
	History    int
	mu         sync.Mutex
	bindings   map[string][]affinityEntry
	nowFn      func() float64
	maxEntries int
}

type affinityEntry struct {
	accountID string
	expiresAt float64
}

func NewSessionAffinity(ttl float64, maxEntries, history int, nowFn func() float64) *SessionAffinity {
	if history < 1 {
		history = 1
	}
	if nowFn == nil {
		nowFn = func() float64 { return float64(time.Now().Unix()) }
	}
	return &SessionAffinity{
		TTL: ttl, maxEntries: maxEntries, History: history,
		bindings: map[string][]affinityEntry{}, nowFn: nowFn,
	}
}

func (a *SessionAffinity) live(key string, now float64) []affinityEntry {
	entries := a.bindings[key]
	live := make([]affinityEntry, 0, len(entries))
	for _, e := range entries {
		if e.expiresAt > now {
			live = append(live, e)
		}
	}
	if len(live) > 0 {
		a.bindings[key] = live
	} else {
		delete(a.bindings, key)
	}
	return live
}

// Get returns the account the last turn went to (sliding its expiry), or "".
func (a *SessionAffinity) Get(key string) string {
	if key == "" {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.nowFn()
	live := a.live(key, now)
	if len(live) == 0 {
		return ""
	}
	live[0].expiresAt = now + a.TTL
	return live[0].accountID
}

// Recent lists unexpired accounts, most recent first.
func (a *SessionAffinity) Recent(key string) []string {
	if key == "" {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	live := a.live(key, a.nowFn())
	out := make([]string, 0, len(live))
	for _, e := range live {
		out = append(out, e.accountID)
	}
	return out
}

// Carry re-points old's accounts at new; true when anything moved.
func (a *SessionAffinity) Carry(old, newKey string) bool {
	if old == "" || newKey == "" || old == newKey {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.nowFn()
	live := a.live(old, now)
	if len(live) == 0 {
		return false
	}
	entries := make([]affinityEntry, 0, len(live))
	for _, e := range live {
		if e.accountID != newKey {
			entries = append(entries, affinityEntry{e.accountID, now + a.TTL})
		}
	}
	if len(entries) > a.History {
		entries = entries[:a.History]
	}
	a.bindings[newKey] = entries
	return true
}

// Bind makes accountID the front entry, deduped and capped.
func (a *SessionAffinity) Bind(key, accountID string) {
	if key == "" || accountID == "" {
		return
	}
	now := a.nowFn()
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.bindings) >= a.maxEntries {
		for k, v := range a.bindings {
			if len(v) == 0 || v[0].expiresAt <= now {
				delete(a.bindings, k)
			}
		}
	}
	entries := make([]affinityEntry, 0, len(a.bindings[key])+1)
	for _, e := range a.bindings[key] {
		if e.accountID != accountID {
			entries = append(entries, e)
		}
	}
	entries = append([]affinityEntry{{accountID, now + a.TTL}}, entries...)
	if len(entries) > a.History {
		entries = entries[:a.History]
	}
	a.bindings[key] = entries
}

// Demote drops one account from the conversation, keeping the others.
// A nil accountID drops the front entry.
func (a *SessionAffinity) Demote(key string, accountID *string) {
	if key == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	entries := a.bindings[key]
	if accountID == nil {
		if len(entries) > 0 {
			entries = entries[1:]
		}
	} else {
		kept := make([]affinityEntry, 0, len(entries))
		for _, e := range entries {
			if e.accountID != *accountID {
				kept = append(kept, e)
			}
		}
		entries = kept
	}
	if len(entries) > 0 {
		a.bindings[key] = entries
	} else {
		delete(a.bindings, key)
	}
}

// Unbind forgets the conversation entirely.
func (a *SessionAffinity) Unbind(key string) {
	if key == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.bindings, key)
}

// KeysFor lists conversations currently bound to one account.
func (a *SessionAffinity) KeysFor(accountID string) []string {
	if accountID == "" {
		return nil
	}
	now := a.nowFn()
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []string
	for key, entries := range a.bindings {
		for _, e := range entries {
			if e.accountID == accountID && e.expiresAt > now {
				out = append(out, key)
				break
			}
		}
	}
	return out
}

// Snapshot returns a plain console view: key -> account ids, most recent first.
func (a *SessionAffinity) Snapshot() map[string][]string {
	now := a.nowFn()
	a.mu.Lock()
	defer a.mu.Unlock()
	out := map[string][]string{}
	for key, entries := range a.bindings {
		live := make([]string, 0, len(entries))
		any := false
		for _, e := range entries {
			if e.expiresAt > now {
				live = append(live, e.accountID)
				any = true
			}
		}
		if any {
			out[key] = live
		}
	}
	return out
}
