// Package workbuddy — P8 checkin-status-cache slice: the console's check-in
// status board with its cached reads (legacy providers/workbuddy_native.py
// CHECKIN_STATUS_TTL/CHECKIN_STATUS_ERROR_TTL and checkin_status lines
// 1678-1748).
//
// The overview embeds check-in status on every poll; it must not issue a
// billing round trip per account per poll (measured 2026-12-17: 9 blocking
// requests per overview froze the event loop and the console). Successes
// cache for five minutes, failures only briefly, and a rotated token is a
// different credential whose cached state must not leak.
package workbuddy

import (
	"sync"
)

// Checkin status cache windows.
const (
	CheckinStatusTTL      = 300.0
	CheckinStatusErrorTTL = 30.0
)

// CheckinStatusCache is the per-uid cache of check-in status payloads. Each
// entry remembers the access token it was fetched with: a rotated token is
// a different credential and must not inherit the old answer.
type CheckinStatusCache struct {
	mu      sync.Mutex
	entries map[string]checkinStatusEntry
}

type checkinStatusEntry struct {
	at     float64
	token  string
	result map[string]any
}

// NewCheckinStatusCache builds an empty cache.
func NewCheckinStatusCache() *CheckinStatusCache {
	return &CheckinStatusCache{entries: map[string]checkinStatusEntry{}}
}

// Get returns the cached status when it is fresh for its token and the
// caller did not force a refresh. The TTL depends on whether the cached
// answer was OK: a success caches for five minutes, a failure only briefly.
func (c *CheckinStatusCache) Get(uid, token string, now float64, force bool) (map[string]any, bool) {
	if force {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[uid]
	if !ok || entry.token != token || entry.result == nil {
		return nil, false
	}
	ttl := CheckinStatusErrorTTL
	if checked, _ := entry.result["ok"].(bool); checked {
		ttl = CheckinStatusTTL
	}
	if now-entry.at >= ttl {
		return nil, false
	}
	return entry.result, true
}

// Put stores one fetched status.
func (c *CheckinStatusCache) Put(uid, token string, now float64, result map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[uid] = checkinStatusEntry{at: now, token: token, result: result}
}

// Drop forgets one account's status. A check-in credits the account, so the
// console needs a fresh balance read; a repeated click must not multiply the
// reads.
func (c *CheckinStatusCache) Drop(uid string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, uid)
}

// CheckinStatusTarget is one account the status board asks about.
type CheckinStatusTarget struct {
	UID         string
	AccessToken string
}

// CheckinStatusFetcher reads one account's status. The shipped adapter
// wraps CheckinStatus; tests inject a fake. It returns the payload the
// console embeds (ok/state/…) and never raises.
type CheckinStatusFetcher func(uid, accessToken string) map[string]any

// CheckinStatusRow is one row of the board: the uid plus the status payload.
type CheckinStatusRow struct {
	UID    string
	Result map[string]any
}

// CheckinStatusBoard ports checkin_status: resolve targets (one uid or all
// accounts), serve fresh cache entries, fetch the rest (at most 8 in
// parallel), store their results, and hand back one row per target in the
// original order.
//
// force=true bypasses the cache for every target. A fetcher that returns
// nil is recorded as "unexpected status payload"; a panic is caught and
// recorded as a network failure — a probe must not fail the card.
func CheckinStatusBoard(
	targets []CheckinStatusTarget,
	cache *CheckinStatusCache,
	now float64,
	force bool,
	fetch CheckinStatusFetcher,
) []CheckinStatusRow {
	if cache == nil {
		cache = NewCheckinStatusCache()
	}
	outcomes := map[string]map[string]any{}
	missing := []CheckinStatusTarget{}
	for _, target := range targets {
		if cached, ok := cache.Get(target.UID, target.AccessToken, now, force); ok {
			outcomes[target.UID] = cached
			continue
		}
		missing = append(missing, target)
	}
	if len(missing) > 0 {
		fetched := make([]map[string]any, len(missing))
		if fetch == nil {
			for index := range fetched {
				fetched[index] = map[string]any{
					"ok": false, "state": "network", "error": "fetcher not configured",
				}
			}
		} else {
			workers := len(missing)
			if workers > 8 {
				workers = 8
			}
			jobs := make(chan int)
			var wg sync.WaitGroup
			for worker := 0; worker < workers; worker++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for index := range jobs {
						fetched[index] = safeFetchStatus(fetch, missing[index])
					}
				}()
			}
			for index := range missing {
				jobs <- index
			}
			close(jobs)
			wg.Wait()
		}
		stamp := now
		for index, target := range missing {
			result := fetched[index]
			cache.Put(target.UID, target.AccessToken, stamp, result)
			outcomes[target.UID] = result
		}
	}
	rows := []CheckinStatusRow{}
	for _, target := range targets {
		result := outcomes[target.UID]
		if result == nil {
			result = map[string]any{}
		}
		rows = append(rows, CheckinStatusRow{UID: target.UID, Result: result})
	}
	return rows
}

// safeFetchStatus wraps one fetch: a nil payload becomes the failure row, a
// panic is reported as a network error with its type text.
func safeFetchStatus(fetch CheckinStatusFetcher, target CheckinStatusTarget) (result map[string]any) {
	defer func() {
		if recovered := recover(); recovered != nil {
			result = map[string]any{
				"ok": false, "state": "network",
				"error": "panic: " + panicText(recovered),
			}
		}
	}()
	result = fetch(target.UID, target.AccessToken)
	if result == nil {
		return map[string]any{
			"ok": false, "state": "failure", "error": "unexpected status payload",
		}
	}
	return result
}

func panicText(recovered any) string {
	if text, ok := recovered.(string); ok {
		return text
	}
	if err, ok := recovered.(error); ok {
		return err.Error()
	}
	return "unknown"
}

// CheckinStatusCacheWindow reports the TTL that applies to one stored answer
// (tests and troubleshooting).
func CheckinStatusCacheWindow(ok bool) float64 {
	if ok {
		return CheckinStatusTTL
	}
	return CheckinStatusErrorTTL
}
