// Package workbuddy — P8 checkin-status-cache tests. The console-poll case
// ports test_workbuddy_native.py lines 1316-1346 verbatim; the rest cover
// the cache windows, the token-keyed entries, the parallel fetch and the
// panic guard.
package workbuddy_test

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
)

func statusBoard(t *testing.T, cache *workbuddy.CheckinStatusCache, targets []workbuddy.CheckinStatusTarget, now float64, force bool, fetch workbuddy.CheckinStatusFetcher) []workbuddy.CheckinStatusRow {
	t.Helper()
	return workbuddy.CheckinStatusBoard(targets, cache, now, force, fetch)
}

// The console-poll case: the second poll serves the cache, force= refetches,
// and a rotated token is a different credential.
func TestCheckinStatusIsCachedBetweenConsolePolls(t *testing.T) {
	cache := workbuddy.NewCheckinStatusCache()
	account := workbuddy.CheckinStatusTarget{UID: "a", AccessToken: "tok"}
	calls := []string{}
	fetch := func(uid, token string) map[string]any {
		calls = append(calls, uid)
		return map[string]any{"ok": true, "state": "checked"}
	}
	now := 1_000.0
	first := statusBoard(t, cache, []workbuddy.CheckinStatusTarget{account}, now, false, fetch)
	second := statusBoard(t, cache, []workbuddy.CheckinStatusTarget{account}, now, false, fetch)
	if len(calls) != 1 {
		t.Fatalf("calls = %v, want one fetch", calls)
	}
	if len(first) != 1 || len(second) != 1 {
		t.Fatalf("rows = %d/%d", len(first), len(second))
	}
	if first[0].Result["state"] != "checked" || second[0].Result["state"] != "checked" {
		t.Fatalf("rows = %+v / %+v", first, second)
	}
	if first[0].UID != "a" {
		t.Fatalf("uid = %q", first[0].UID)
	}
	// force= refetches.
	statusBoard(t, cache, []workbuddy.CheckinStatusTarget{account}, now, true, fetch)
	if len(calls) != 2 {
		t.Fatalf("calls = %v, want 2 after force", calls)
	}
	// A rotated token is a different credential: the cached state must not
	// leak from the old one.
	rotated := workbuddy.CheckinStatusTarget{UID: "a", AccessToken: "rotated-token"}
	statusBoard(t, cache, []workbuddy.CheckinStatusTarget{rotated}, now, false, fetch)
	if len(calls) != 3 {
		t.Fatalf("calls = %v, want 3 after rotation", calls)
	}
}

// Successes cache for five minutes, failures only thirty seconds.
func TestTheCheckinStatusCacheWindows(t *testing.T) {
	if workbuddy.CheckinStatusTTL != 300.0 || workbuddy.CheckinStatusErrorTTL != 30.0 {
		t.Fatalf("ttls = %v/%v", workbuddy.CheckinStatusTTL, workbuddy.CheckinStatusErrorTTL)
	}
	cache := workbuddy.NewCheckinStatusCache()
	now := 2_000.0
	if _, ok := cache.Get("a", "tok", now, false); ok {
		t.Fatal("an empty cache hit")
	}
	cache.Put("a", "tok", now, map[string]any{"ok": true, "state": "checked"})
	if _, ok := cache.Get("a", "tok", now+299, false); !ok {
		t.Fatal("a success expired before five minutes")
	}
	if _, ok := cache.Get("a", "tok", now+300, false); ok {
		t.Fatal("a success outlived five minutes")
	}
	cache.Put("a", "tok", now, map[string]any{"ok": false, "state": "network"})
	if _, ok := cache.Get("a", "tok", now+29, false); !ok {
		t.Fatal("a failure expired before thirty seconds")
	}
	if _, ok := cache.Get("a", "tok", now+30, false); ok {
		t.Fatal("a failure outlived thirty seconds")
	}
	// A different token never hits.
	cache.Put("a", "tok", now, map[string]any{"ok": true})
	if _, ok := cache.Get("a", "other", now, false); ok {
		t.Fatal("a different token hit the cache")
	}
	// Drop clears the entry.
	cache.Drop("a")
	if _, ok := cache.Get("a", "tok", now, false); ok {
		t.Fatal("drop did not clear the entry")
	}
	// force always misses.
	cache.Put("a", "tok", now, map[string]any{"ok": true})
	if _, ok := cache.Get("a", "tok", now, true); ok {
		t.Fatal("force hit the cache")
	}
}

// Rows keep the original target order even when results arrive unordered.
func TestTheBoardKeepsTheTargetOrder(t *testing.T) {
	cache := workbuddy.NewCheckinStatusCache()
	targets := []workbuddy.CheckinStatusTarget{
		{UID: "z", AccessToken: "t1"},
		{UID: "a", AccessToken: "t2"},
		{UID: "m", AccessToken: "t3"},
	}
	fetch := func(uid, token string) map[string]any {
		return map[string]any{"ok": true, "state": "checked", "uid": uid}
	}
	rows := statusBoard(t, cache, targets, 1_000, false, fetch)
	if len(rows) != 3 || rows[0].UID != "z" || rows[1].UID != "a" || rows[2].UID != "m" {
		t.Fatalf("rows = %+v", rows)
	}
	for _, row := range rows {
		if row.Result["uid"] != row.UID {
			t.Fatalf("row = %+v", row)
		}
	}
}

// The fetch runs in parallel, bounded to eight workers.
func TestTheBoardFetchesInParallel(t *testing.T) {
	cache := workbuddy.NewCheckinStatusCache()
	targets := make([]workbuddy.CheckinStatusTarget, 0, 12)
	for index := 0; index < 12; index++ {
		targets = append(targets, workbuddy.CheckinStatusTarget{
			UID: fmt.Sprintf("u%02d", index), AccessToken: "tok",
		})
	}
	var active atomic.Int32
	var peak atomic.Int32
	fetch := func(uid, token string) map[string]any {
		current := active.Add(1)
		for {
			previous := peak.Load()
			if current <= previous || peak.CompareAndSwap(previous, current) {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
		active.Add(-1)
		return map[string]any{"ok": true, "state": "checked"}
	}
	rows := statusBoard(t, cache, targets, 1_000, false, fetch)
	if len(rows) != 12 {
		t.Fatalf("rows = %d, want 12", len(rows))
	}
	if peak.Load() < 2 {
		t.Fatalf("peak concurrency = %d, want parallel fetches", peak.Load())
	}
	if peak.Load() > 8 {
		t.Fatalf("peak concurrency = %d, want at most 8 workers", peak.Load())
	}
}

// A nil payload is recorded as a failure row; a panic is a network row; a
// panic must not take the board down.
func TestTheBoardSurvivesABrokenFetcher(t *testing.T) {
	cache := workbuddy.NewCheckinStatusCache()
	targets := []workbuddy.CheckinStatusTarget{
		{UID: "nil", AccessToken: "t"},
		{UID: "panics", AccessToken: "t"},
	}
	fetch := func(uid, token string) map[string]any {
		if uid == "panics" {
			panic("boom")
		}
		return nil
	}
	rows := statusBoard(t, cache, targets, 1_000, false, fetch)
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	byUID := map[string]map[string]any{}
	for _, row := range rows {
		byUID[row.UID] = row.Result
	}
	if byUID["nil"]["state"] != "failure" || byUID["nil"]["error"] != "unexpected status payload" {
		t.Fatalf("nil row = %v", byUID["nil"])
	}
	if byUID["panics"]["state"] != "network" || byUID["panics"]["ok"] != false {
		t.Fatalf("panic row = %v", byUID["panics"])
	}
	// A nil fetcher produces network rows for everyone rather than a panic.
	rows = statusBoard(t, workbuddy.NewCheckinStatusCache(), targets, 1_000, false, nil)
	for _, row := range rows {
		if row.Result["state"] != "network" {
			t.Fatalf("nil fetcher row = %v", row)
		}
	}
}

// A mixed cache hit/miss round fetches only the misses and returns every
// target's row.
func TestTheBoardFetchesOnlyTheMisses(t *testing.T) {
	cache := workbuddy.NewCheckinStatusCache()
	hit := workbuddy.CheckinStatusTarget{UID: "hit", AccessToken: "tok"}
	miss := workbuddy.CheckinStatusTarget{UID: "miss", AccessToken: "tok"}
	cache.Put("hit", "tok", 1_000, map[string]any{"ok": true, "state": "checked"})
	fetched := []string{}
	fetch := func(uid, token string) map[string]any {
		fetched = append(fetched, uid)
		return map[string]any{"ok": true, "state": "checked"}
	}
	rows := statusBoard(t, cache, []workbuddy.CheckinStatusTarget{hit, miss}, 1_000, false, fetch)
	if len(fetched) != 1 || fetched[0] != "miss" {
		t.Fatalf("fetched = %v, want only miss", fetched)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	// The fetched result is cached too: a third call fetches nothing.
	statusBoard(t, cache, []workbuddy.CheckinStatusTarget{hit, miss}, 1_000, false, fetch)
	if len(fetched) != 1 {
		t.Fatalf("fetched = %v, want no further fetch", fetched)
	}
}

// Concurrent Get/Put on the cache is race-free.
func TestTheCheckinStatusCacheIsSafeForConcurrentUse(t *testing.T) {
	cache := workbuddy.NewCheckinStatusCache()
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			uid := fmt.Sprintf("u%d", worker%3)
			for round := 0; round < 50; round++ {
				cache.Put(uid, "tok", 1_000, map[string]any{"ok": true, "state": "checked"})
				_, _ = cache.Get(uid, "tok", 1_000, false)
				if round%10 == 0 {
					cache.Drop(uid)
				}
			}
		}(worker)
	}
	wg.Wait()
}
