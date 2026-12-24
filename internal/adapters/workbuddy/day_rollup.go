// Package workbuddy — P8 day-rollup slice: today's spend per account from
// the usage ledger (legacy providers/workbuddy_native.py _day_rollup lines
// 2247-2280, _estimate_credits 2133-2173, _apply_guards 2079-2131).
//
// "Today's tokens" and "today's credits" are facts read from the append-only
// ledger, not a running counter this module has to keep in sync and get
// wrong after a crash. The roll-up is cached for a minute: a burst of
// requests must not re-read the ledger once per request, and a minute of
// staleness on a *daily* cap is immaterial.
package workbuddy

import (
	"sync"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/observability"
)

// GuardRollupSeconds is how long the daily-guard roll-up may be reused
// (legacy GUARD_ROLLUP_SECONDS = 60.0).
const GuardRollupSeconds = 60.0

// EstimateCacheSeconds is the ledger-estimate cache TTL (legacy 60 s).
const EstimateCacheSeconds = 60.0

// DayUsage is one account's tokens and credits since local midnight.
type DayUsage struct {
	Tokens  int
	Credits float64
}

// DayRollup sums ledger rows since local midnight into per-account totals.
// It is the pure half: rows already filtered by `since`, then it drops
// other platforms and rows without an account name. platform "" counts
// every row, matching the legacy filter (row.platform or "") in ("", platform).
func DayRollup(rows []LedgerRow, platform string) map[string]DayUsage {
	totals := map[string]DayUsage{}
	for _, row := range rows {
		if row.Platform != "" && row.Platform != platform {
			continue
		}
		if row.Account == "" {
			continue
		}
		seen := totals[row.Account]
		seen.Tokens += row.TotalTokens
		seen.Credits += row.Credit
		totals[row.Account] = seen
	}
	return totals
}

// DayRollupCache reads the ledger at most once per GuardRollupSeconds.
// A nil Dir (or one that does not exist) makes the guards inert: zero rows
// is a measurement, and parking every account on a zero nobody measured is
// the failure this guard must not have.
type DayRollupCache struct {
	mu       sync.Mutex
	Dir      string
	Platform string

	at     float64
	valid  bool
	totals map[string]DayUsage
}

// NewDayRollupCache binds the cache to one usage ledger directory.
func NewDayRollupCache(dir, platform string) *DayRollupCache {
	return &DayRollupCache{Dir: dir, Platform: platform}
}

// Totals returns the per-account totals for "today" (local midnight in loc;
// nil reads the host's local zone). The cached value is reused while the
// clock has moved less than GuardRollupSeconds since it was taken.
func (c *DayRollupCache) Totals(now float64, loc *time.Location) map[string]DayUsage {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.valid && now-c.at < GuardRollupSeconds {
		return c.totals
	}
	totals := map[string]DayUsage{}
	if c.Dir != "" {
		if loc == nil {
			loc = time.Local
		}
		local := time.Unix(int64(now), 0).In(loc)
		midnight := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc).Unix()
		since := float64(midnight)
		rows := observability.LoadRows(c.Dir, &since)
		converted := make([]LedgerRow, 0, len(rows))
		for _, row := range rows {
			converted = append(converted, ledgerRowOf(row))
		}
		totals = DayRollup(converted, c.Platform)
	}
	c.at = now
	c.totals = totals
	c.valid = true
	return totals
}

// ledgerRowOf reads one raw usage row into the guard-facing shape. Missing
// or non-numeric fields read as zero, the same lenient parse the guards used.
func ledgerRowOf(row map[string]any) LedgerRow {
	text := func(key string) string {
		value, _ := row[key].(string)
		return value
	}
	number := func(key string) float64 {
		switch typed := row[key].(type) {
		case float64:
			return typed
		case int:
			return float64(typed)
		}
		return 0
	}
	return LedgerRow{
		Platform:    text("platform"),
		Account:     text("account"),
		Model:       text("model"),
		TotalTokens: int(number("total_tokens")),
		Credit:      number("credit"),
	}
}

// ApplyDayUsage writes the roll-up onto one account, or zeroes the two
// daily counters when there is no roll-up (legacy _apply_guards with nil
// limits does the same).
func ApplyDayUsage(account *AccountFields, used DayUsage, present bool) {
	if !present {
		account.DayTokens = 0
		account.DayCredits = 0
		return
	}
	account.DayTokens = used.Tokens
	account.DayCredits = used.Credits
}

// EstimateCache caches per-model credit estimates for EstimateCacheSeconds,
// the way the legacy client keeps _estimate_cache.
type EstimateCache struct {
	mu       sync.Mutex
	Dir      string
	Platform string

	entries map[string]estimateEntry
}

type estimateEntry struct {
	at       float64
	estimate float64
}

// NewEstimateCache binds the estimate cache to one usage ledger directory.
func NewEstimateCache(dir, platform string) *EstimateCache {
	return &EstimateCache{Dir: dir, Platform: platform, entries: map[string]estimateEntry{}}
}

// Estimate returns the predicted credit cost of one turn on model: the
// highest credit-per-token ratio among this platform's recent paid rows for
// the same model, times the caller's output cap (4096 when none). No sample
// falls back to minEstimateCredits. The estimate (not the floored answer) is
// cached, so a changed floor takes effect on the next read.
func (c *EstimateCache) Estimate(model string, maxTokens int, minEstimateCredits, now float64) float64 {
	name := BareModelName(model)
	key := name + "\x1f" + itoaW(maxTokens)
	c.mu.Lock()
	if entry, present := c.entries[key]; present && now-entry.at < EstimateCacheSeconds {
		cached := entry.estimate
		c.mu.Unlock()
		if minEstimateCredits > cached {
			return minEstimateCredits
		}
		return cached
	}
	c.mu.Unlock()
	rows := []LedgerRow{}
	if c.Dir != "" {
		for _, row := range observability.LoadRows(c.Dir, nil) {
			rows = append(rows, ledgerRowOf(row))
		}
	}
	estimate := EstimateCredits(rows, c.Platform, name, maxTokens, 0)
	c.mu.Lock()
	c.entries[key] = estimateEntry{at: now, estimate: estimate}
	c.mu.Unlock()
	if minEstimateCredits > estimate {
		return minEstimateCredits
	}
	return estimate
}
