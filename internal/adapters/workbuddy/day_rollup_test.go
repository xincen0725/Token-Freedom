// Package workbuddy — P8 day-rollup tests: ports the legacy day-rollup
// behaviour behind _apply_guards / _estimate_credits (test_workbuddy_native
// estimate + guards cases) and pins the 60 s caches.
package workbuddy_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
)

func writeUsage(t *testing.T, dir string, rows []map[string]any) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	body := ""
	for _, row := range rows {
		raw, _ := json.Marshal(row)
		body += string(raw) + "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "usage.jsonl"), []byte(body), 0o644); err != nil {
		t.Fatalf("write ledger: %v", err)
	}
}

func TestDayRollupSumsOnlyThisPlatformAndNamedAccounts(t *testing.T) {
	rows := []workbuddy.LedgerRow{
		{Platform: "workbuddy", Account: "a", TotalTokens: 100, Credit: 1.5},
		{Platform: "workbuddy", Account: "a", TotalTokens: 50, Credit: 0.5},
		{Platform: "workbuddy", Account: "b", TotalTokens: 7, Credit: 0},
		{Platform: "kiro", Account: "a", TotalTokens: 999, Credit: 99},
		{Platform: "workbuddy", Account: "", TotalTokens: 42, Credit: 42},
		{Platform: "", Account: "a", TotalTokens: 3, Credit: 0.25},
	}
	totals := workbuddy.DayRollup(rows, "workbuddy")
	a := totals["a"]
	if a.Tokens != 153 || a.Credits != 2.25 {
		t.Fatalf("account a = %+v, want 153 tokens / 2.25 credits", a)
	}
	if b := totals["b"]; b.Tokens != 7 {
		t.Fatalf("account b = %+v", b)
	}
	if _, present := totals[""]; present {
		t.Fatal("a row without an account must be dropped")
	}
}

func TestDayRollupCacheReadsOncePerMinute(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "usage")
	loc := time.FixedZone("CST", 8*3600)
	now := float64(time.Date(2026, 12, 23, 12, 0, 0, 0, loc).Unix())
	writeUsage(t, dir, []map[string]any{
		{"at": now - 60, "platform": "workbuddy", "account": "a", "total_tokens": 100, "credit": 2.0},
	})
	cache := workbuddy.NewDayRollupCache(dir, "workbuddy")
	first := cache.Totals(now, loc)
	if first["a"].Tokens != 100 || first["a"].Credits != 2.0 {
		t.Fatalf("first rollup = %+v", first)
	}
	// A new ledger row inside the 60 s window must not be seen yet.
	writeUsage(t, dir, []map[string]any{
		{"at": now, "platform": "workbuddy", "account": "a", "total_tokens": 500, "credit": 9.0},
	})
	if again := cache.Totals(now+30, loc); again["a"].Tokens != 100 {
		t.Fatalf("cache missed the 60 s window: %+v", again)
	}
	if fresh := cache.Totals(now+60.5, loc); fresh["a"].Tokens != 500 {
		t.Fatalf("cache did not refresh after the window: %+v", fresh)
	}
}

func TestDayRollupCacheUsesLocalMidnight(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "usage")
	loc := time.FixedZone("CST", 8*3600)
	// 2026-12-23 00:30 local: yesterday's 23:50 local row is before midnight
	// and must be excluded, this morning's row must be counted.
	now := time.Date(2026, 12, 23, 0, 30, 0, 0, loc)
	yesterday := time.Date(2026, 12, 22, 23, 50, 0, 0, loc).Unix()
	morning := time.Date(2026, 12, 23, 0, 10, 0, 0, loc).Unix()
	writeUsage(t, dir, []map[string]any{
		{"at": float64(yesterday), "platform": "workbuddy", "account": "a", "total_tokens": 1000, "credit": 5.0},
		{"at": float64(morning), "platform": "workbuddy", "account": "a", "total_tokens": 10, "credit": 1.0},
	})
	cache := workbuddy.NewDayRollupCache(dir, "workbuddy")
	totals := cache.Totals(float64(now.Unix()), loc)
	if totals["a"].Tokens != 10 || totals["a"].Credits != 1.0 {
		t.Fatalf("rollup = %+v, want only the post-midnight row", totals["a"])
	}
}

func TestDayRollupCacheWithoutALedgerIsInert(t *testing.T) {
	cache := workbuddy.NewDayRollupCache("", "workbuddy")
	loc := time.FixedZone("CST", 8*3600)
	if totals := cache.Totals(float64(time.Now().Unix()), loc); len(totals) != 0 {
		t.Fatalf("nil dir produced totals: %+v", totals)
	}
	// A missing directory is the same: a zero nobody measured.
	missing := workbuddy.NewDayRollupCache(filepath.Join(t.TempDir(), "nope"), "workbuddy")
	if totals := missing.Totals(float64(time.Now().Unix()), loc); len(totals) != 0 {
		t.Fatalf("missing dir produced totals: %+v", totals)
	}
}

func TestApplyDayUsageWritesOrZeroesTheCounters(t *testing.T) {
	account := workbuddy.AccountFields{UID: "a"}
	workbuddy.ApplyDayUsage(&account, workbuddy.DayUsage{Tokens: 1234, Credits: 5.5}, true)
	if account.DayTokens != 1234 || account.DayCredits != 5.5 {
		t.Fatalf("applied = %d / %v", account.DayTokens, account.DayCredits)
	}
	workbuddy.ApplyDayUsage(&account, workbuddy.DayUsage{}, false)
	if account.DayTokens != 0 || account.DayCredits != 0 {
		t.Fatalf("cleared = %d / %v", account.DayTokens, account.DayCredits)
	}
}

func TestEstimateCacheReadsTheLedgerAndFallsBackToTheFloor(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "usage")
	cache := workbuddy.NewEstimateCache(dir, "workbuddy")
	now := 1_800_000_000.0
	if got := cache.Estimate("deepseek-v4.1-flash", 0, 0, now); got != 0 {
		t.Fatalf("empty ledger = %v, want 0", got)
	}
	if got := cache.Estimate("deepseek-v4.1-flash", 0, 7, now); got != 7 {
		t.Fatalf("floor = %v, want 7", got)
	}
	// 20 credit / 1000 tokens * 4096 default output tokens = 81.92.
	writeUsage(t, dir, []map[string]any{
		{"platform": "workbuddy", "model": "deepseek-v4.1-flash", "total_tokens": 1000, "credit": 20.0},
	})
	// A different cache sees the freshly written row.
	fresh := workbuddy.NewEstimateCache(dir, "workbuddy")
	got := fresh.Estimate("deepseek-v4.1-flash", 0, 0, now)
	if got < 81.9 || got > 82.0 {
		t.Fatalf("ledger estimate = %v, want ~81.92", got)
	}
	// An explicit output cap scales the estimate.
	if capped := fresh.Estimate("deepseek-v4.1-flash", 1000, 0, now); capped < 19.99 || capped > 20.01 {
		t.Fatalf("capped estimate = %v, want 20", capped)
	}
	// Foreign platforms never feed this platform's estimate.
	foreign := workbuddy.NewEstimateCache(dir, "kiro")
	if got := foreign.Estimate("deepseek-v4.1-flash", 0, 0, now); got != 0 {
		t.Fatalf("foreign rows leaked: %v", got)
	}
	// The platform-qualified id resolves to the same estimate.
	if qualified := fresh.Estimate("workbuddy/deepseek-v4.1-flash", 0, 0, now); qualified < 81.9 || qualified > 82.0 {
		t.Fatalf("qualified id estimate = %v", qualified)
	}
}

func TestEstimateCacheHonoursTheSixtySecondWindow(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "usage")
	writeUsage(t, dir, []map[string]any{
		{"platform": "workbuddy", "model": "m1", "total_tokens": 1000, "credit": 10.0},
	})
	cache := workbuddy.NewEstimateCache(dir, "workbuddy")
	now := 1_800_000_000.0
	first := cache.Estimate("m1", 0, 0, now)
	if first < 40.95 || first > 41.0 {
		t.Fatalf("first estimate = %v, want 40.96", first)
	}
	// A much cheaper row appears inside the window; the cached value stays.
	writeUsage(t, dir, []map[string]any{
		{"platform": "workbuddy", "model": "m1", "total_tokens": 1000, "credit": 1.0},
	})
	if again := cache.Estimate("m1", 0, 0, now+30); again != first {
		t.Fatalf("cached estimate changed inside the window: %v vs %v", again, first)
	}
	if later := cache.Estimate("m1", 0, 0, now+61); later < 4.0 || later > 4.2 {
		t.Fatalf("after the window = %v, want ~4.096", later)
	}
}
