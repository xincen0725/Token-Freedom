// Package qoder — P8 quota-pool slice: the /api/v2/quota/usage parser and
// the HTTP refresh face (legacy providers/qoder_native.py lines 421-550 and
// 1942-2009).
package qoder

import (
	"encoding/json"
	"math"
	"strings"
	"sync"
)

// QuotaUsageURL is the measured billing endpoint (2026-11-29).
const QuotaUsageURL = "https://openapi.qoder.sh/api/v2/quota/usage"

// QuotaCacheTTLSeconds is the read cache's window; force= bypasses it.
const QuotaCacheTTLSeconds = 60.0

// QuotaDetailURL is where the console sends the operator.
const QuotaDetailURL = "https://qoder.com/account/usage"

// NormalizePercentage rescales the upstream's ratio into 0-100.
//
// Measured 2026-12-04: totalUsagePercentage answers 0.01 on an account that
// has spent 13 of 1000 credits, so the field is a ratio, not a percentage.
// The desktop client normalizes it in pGe:
//
//	function pGe(A){ return A>=0 && A<=1 ? 100*A : A }
//
// and its validator Vaa only accepts 0 <= x <= 1 for the nested percentage
// fields, which confirms the whole family is ratio-valued. The 1 boundary
// is ambiguous (all of it as a ratio, or 1 % as a percentage) and the
// client resolves it as a ratio (A <= 1); this copies that choice rather
// than guessing, because a gateway that disagrees with the client about a
// nearly-full account is worse than one that inherits the same edge case.
func NormalizePercentage(value any) *float64 {
	var numeric float64
	switch typed := value.(type) {
	case float64:
		numeric = typed
	case int:
		numeric = float64(typed)
	case int64:
		numeric = float64(typed)
	default:
		return nil
	}
	if numeric >= 0 && numeric <= 1 {
		numeric = numeric * 100
	}
	result := math.Round(numeric*100) / 100
	return &result
}

// QuotaPart is one credit pool row.
type QuotaPart struct {
	Name      string
	Total     float64
	Used      float64
	Remaining float64
	Unit      string
	ExpiresAt *int64
	Inactive  bool
}

// quotaPartOf turns one credit pool into a parts row, or nil when it has no
// size. totalKeys exists because the pools disagree on the spelling:
// userQuota / addOnQuota / dedicatedResourcePackages[] say total, while
// orgResourcePackage says cap (QODER-USAGE-BILLING.md §4).
func quotaPartOf(node any, name string, totalKeys []string) *QuotaPart {
	data, ok := node.(map[string]any)
	if !ok {
		return nil
	}
	var total *float64
	for _, key := range totalKeys {
		value, exists := data[key]
		if !exists || value == nil {
			continue
		}
		if numeric, ok := toNumber(value); ok {
			total = &numeric
			break
		}
	}
	if total == nil {
		return nil
	}
	used, _ := toNumber(data["used"])
	remaining, _ := toNumber(data["remaining"])
	unit := "credits"
	if text, ok := data["unit"].(string); ok && text != "" {
		unit = text
	}
	return &QuotaPart{
		Name: name, Total: *total, Used: used, Remaining: remaining, Unit: unit,
	}
}

// QuotaSnapshot is the shape the console renders.
type QuotaSnapshot struct {
	Available     bool
	Reason        string
	Unit          string
	Total         float64
	Used          float64
	Remaining     float64
	Parts         []QuotaPart
	UserType      string
	Exceeded      bool
	Percentage    float64
	Utilization   float64
	IsHighestTier bool
	PlanProrated  bool
	UpgradeURL    string
	ExpiresAt     int64
	DetailURL     string
}

// ParseQuota ports parse_quota: every pool the upstream reports is kept as
// its own row instead of being folded into one number. A team account
// spends from the organisation pool and its dedicated allocations, and
// showing only userQuota reported "0 left" on an account that still had
// credits.
func ParseQuota(data map[string]any) QuotaSnapshot {
	parts := []QuotaPart{}
	if part := quotaPartOf(data["userQuota"], "套餐", []string{"total"}); part != nil {
		parts = append(parts, *part)
	}
	if part := quotaPartOf(data["addOnQuota"], "加购/签到", []string{"total"}); part != nil {
		parts = append(parts, *part)
	}
	if part := quotaPartOf(data["orgResourcePackage"], "组织资源包", []string{"cap", "total"}); part != nil {
		parts = append(parts, *part)
	}
	// Per-team allocations arrive as a list, one row each. A member of two
	// teams sees two pools, so they stay separate rather than being summed
	// into one anonymous number.
	if dedicated, ok := data["dedicatedResourcePackages"].([]any); ok {
		for index, raw := range dedicated {
			pkg, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			label := ""
			if text, ok := pkg["name"].(string); ok {
				label = strings.TrimSpace(text)
			}
			if label == "" {
				label = "专属资源包 " + intToString(index+1)
			}
			built := quotaPartOf(pkg, label, []string{"total"})
			if built == nil {
				continue
			}
			if expires, ok := toNumber(pkg["expiresAt"]); ok && expires != 0 {
				stamp := int64(expires)
				if expires > 1e11 {
					stamp = int64(expires / 1000)
				}
				built.ExpiresAt = &stamp
			}
			if available, ok := pkg["available"].(bool); ok && !available {
				built.Inactive = true
			}
			parts = append(parts, *built)
		}
	}
	total, used, remaining := 0.0, 0.0, 0.0
	for _, part := range parts {
		total += part.Total
		used += part.Used
		remaining += part.Remaining
	}
	// The upstream's own percentage wins: it accounts for pools this parser
	// may not know about yet, and it is the number the client uses to decide
	// "almost out".
	var percentage float64
	if normalized := NormalizePercentage(data["totalUsagePercentage"]); normalized != nil {
		percentage = *normalized
	} else if total > 0 {
		percentage = math.Round(used/total*100*100) / 100
	}
	// isQuotaExceeded defaults to "percentage >= 100" upstream, so a missing
	// field is derived the same way rather than read as false.
	exceeded := percentage >= 100
	if value, exists := data["isQuotaExceeded"]; exists && value != nil {
		exceeded = pyBool(value)
	}
	unit := "credits"
	if text, ok := data["usageType"].(string); ok && text != "" {
		unit = text
	}
	userType := ""
	if text, ok := data["userType"].(string); ok {
		userType = text
	}
	upgradeURL := ""
	if text, ok := data["upgradeUrl"].(string); ok {
		upgradeURL = text
	}
	expiresAt := 0.0
	if numeric, ok := toNumber(data["expiresAt"]); ok {
		expiresAt = numeric
	}
	return QuotaSnapshot{
		Available:     true,
		Unit:          unit,
		Total:         roundTo(total, 2),
		Used:          roundTo(used, 2),
		Remaining:     roundTo(remaining, 2),
		Parts:         parts,
		UserType:      userType,
		Exceeded:      exceeded,
		Percentage:    percentage,
		Utilization:   roundTo(percentage, 1),
		IsHighestTier: pyBool(data["isHighestTier"]),
		PlanProrated:  pyBool(data["isPlanQuotaProrated"]),
		UpgradeURL:    upgradeURL,
		ExpiresAt:     int64(expiresAt / 1000),
		DetailURL:     QuotaDetailURL,
	}
}

// AsRow renders the snapshot into the console map shape (the spelling the
// legacy dict carries), keeping the same keys.
func (q QuotaSnapshot) AsRow() map[string]any {
	if !q.Available {
		row := map[string]any{"available": false}
		if q.Reason != "" {
			row["reason"] = q.Reason
		}
		return row
	}
	parts := []any{}
	for _, part := range q.Parts {
		row := map[string]any{
			"name": part.Name, "total": part.Total, "used": part.Used,
			"remaining": part.Remaining, "unit": part.Unit,
		}
		if part.ExpiresAt != nil {
			row["expires_at"] = *part.ExpiresAt
		}
		if part.Inactive {
			row["inactive"] = true
		}
		parts = append(parts, row)
	}
	return map[string]any{
		"available":        true,
		"unit":             q.Unit,
		"total":            q.Total,
		"used":             q.Used,
		"remaining":        q.Remaining,
		"parts":            parts,
		"user_type":        q.UserType,
		"exceeded":         q.Exceeded,
		"usage_percentage": q.Percentage,
		"utilization":      q.Utilization,
		"is_highest_tier":  q.IsHighestTier,
		"plan_prorated":    q.PlanProrated,
		"upgrade_url":      q.UpgradeURL,
		"expires_at":       q.ExpiresAt,
		"detail_url":       q.DetailURL,
	}
}

// QuotaGet is the transport the quota face uses: URL and headers in, raw
// body out. The egress slot and per-account connection belong to the
// caller.
type QuotaGet func(url string, headers map[string]string) ([]byte, error)

// QuotaHeaders is the measured header set for the billing endpoint:
// the account's bearer plus the desktop identity triple.
func QuotaHeaders(accessToken string) map[string]string {
	return map[string]string{
		"Authorization":   "Bearer " + accessToken,
		"Accept":          "application/json",
		"cosy-version":    desktopVersion,
		"cosy-clienttype": desktopClientType,
		"User-Agent":      quotaUserAgent,
	}
}

const quotaUserAgent = "Qoder/1.1.75"

// QuotaFromUsage fetches and parses one account's usage. A dead exit, a
// network error, an HTTP status >= 400, bad JSON or a non-object body are
// all reported as available=false with the legacy reason text — the caller
// treats them as "this reading is unavailable", never as a crash.
func QuotaFromUsage(accessToken string, get QuotaGet) QuotaSnapshot {
	if get == nil {
		return QuotaSnapshot{Available: false, Reason: "出口未配置，无法发起额度查询"}
	}
	raw, err := get(QuotaUsageURL, QuotaHeaders(accessToken))
	if err != nil {
		return QuotaSnapshot{Available: false, Reason: err.Error()}
	}
	return QuotaFromRaw(raw)
}

// QuotaFromRaw parses one usage body; split out so a replay test can feed
// a recorded body without a transport.
func QuotaFromRaw(raw []byte) QuotaSnapshot {
	var data any
	if json.Unmarshal(raw, &data) != nil {
		return QuotaSnapshot{Available: false, Reason: "invalid json"}
	}
	object, ok := data.(map[string]any)
	if !ok {
		return QuotaSnapshot{Available: false, Reason: "invalid shape"}
	}
	return ParseQuota(object)
}

// QuotaReading is the cached reading: the snapshot and the instant it was
// taken. The 60 s cache exists so the console's poll does not hammer the
// billing endpoint; force= exists because the console's refresh button
// must reach the upstream, not the cache.
type QuotaReading struct {
	At       float64
	Snapshot QuotaSnapshot
}

// QuotaCache is the per-uid read cache behind the quota endpoint.
type QuotaCache struct {
	mu      sync.Mutex
	entries map[string]QuotaReading
}

// NewQuotaCache builds an empty cache.
func NewQuotaCache() *QuotaCache {
	return &QuotaCache{entries: map[string]QuotaReading{}}
}

// Get returns the cached reading when it is fresher than the TTL and the
// caller did not force a refresh.
func (c *QuotaCache) Get(uid string, now float64, force bool) (QuotaSnapshot, bool) {
	if force {
		return QuotaSnapshot{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[uid]
	if !ok || now-entry.At >= QuotaCacheTTLSeconds {
		return QuotaSnapshot{}, false
	}
	return entry.Snapshot, true
}

// Put stores one reading.
func (c *QuotaCache) Put(uid string, now float64, snapshot QuotaSnapshot) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[uid] = QuotaReading{At: now, Snapshot: snapshot}
}

// Drop forgets one account's reading (used when a check-in changes what the
// next read would say, or a manual refresh wants a clean slate).
func (c *QuotaCache) Drop(uid string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, uid)
}

// QuotaStateField is the account-file writeback the quota read performs:
// the upstream just stated the real tier, and the file used to keep
// whatever fallback the login wrote ("trial" for every account), which
// made the console believe a free account was on a trial it had never been
// granted (2026-12-03).
type QuotaStateField struct {
	UserType string
}

// StatedUserType is the tier the usage body states, or "" when absent.
func StatedUserType(snapshot QuotaSnapshot) string {
	return snapshot.UserType
}

// pyBool mirrors Python's bool() coercion: any non-empty string, non-zero
// number and non-empty container are true. The legacy code writes
// bool(data["isQuotaExceeded"]) and bool(data.get("isHighestTier")), so the
// string "false" is true there — matching Python here keeps the wire
// behaviour identical.
func pyBool(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case float64:
		return typed != 0
	case int:
		return typed != 0
	case int64:
		return typed != 0
	case []any:
		return len(typed) > 0
	case map[string]any:
		return len(typed) > 0
	}
	return true
}

func roundTo(value float64, places int) float64 {
	scale := math.Pow(10, float64(places))
	return math.Round(value*scale) / scale
}

func intToString(value int) string {
	if value == 0 {
		return "0"
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	return digits
}
