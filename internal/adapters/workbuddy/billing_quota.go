// Package workbuddy — P8 billing-meter slice: the credits endpoint and its
// shaper (legacy providers/workbuddy_native.py lines 3805-4054, plus
// _parse_package_time).
//
// Measured 2026-12-02: POST /v2/billing/meter/get-user-resource answers with
// data.Response.Data.Accounts[] where each package carries CapacitySize /
// CapacityUsed / CapacityRemain (and the *Precise variants). A 60 s cache
// keeps a console poll from turning into a billing round trip per refresh;
// force= skips that cache for callers that know the balance moved (a served
// turn, the daily check-in, the operator's refresh button).
package workbuddy

import (
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// BillingQuotaURL is the billing meter path appended to the account domain.
const BillingQuotaURL = "/v2/billing/meter/get-user-resource"

// BillingQuotaDetailURL is where the console sends the operator.
const BillingQuotaDetailURL = "https://www.workbuddy.ai/profile/plan"

// QuotaCacheTTLSeconds is the read cache window.
const QuotaCacheTTLSeconds = 60.0

// PackagePart is one package row from the billing meter.
type PackagePart struct {
	Name          string
	Total         float64
	Used          float64
	Remaining     float64
	Unit          string
	ExpiresAt     string
	ExpiresInDays *int
	Status        string
	PackageCode   string
	GrantReason   string
}

// BillingQuota is the console-visible credit shape.
type BillingQuota struct {
	Available        bool
	Reason           string
	Unit             string
	Total            float64
	Used             float64
	Remaining        float64
	Utilization      float64
	Plan             string
	Parts            []PackagePart
	EarliestExpiring *PackagePart
	DetailURL        string
}

// AsRow renders the shape into the console map, using the legacy keys.
func (q BillingQuota) AsRow() map[string]any {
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
			"expires_at": part.ExpiresAt, "status": part.Status,
			"package_code": part.PackageCode, "grant_reason": part.GrantReason,
		}
		if part.ExpiresInDays != nil {
			row["expires_in_days"] = *part.ExpiresInDays
		} else {
			row["expires_in_days"] = nil
		}
		parts = append(parts, row)
	}
	var earliest any
	if q.EarliestExpiring != nil {
		earliest = map[string]any{
			"name": q.EarliestExpiring.Name, "remaining": q.EarliestExpiring.Remaining,
			"expires_at": q.EarliestExpiring.ExpiresAt,
		}
	}
	return map[string]any{
		"available": true, "unit": q.Unit,
		"total": q.Total, "used": q.Used, "remaining": q.Remaining,
		"utilization": q.Utilization, "plan": q.Plan,
		"parts": parts, "earliest_expiring": earliest,
		"detail_url": q.DetailURL,
	}
}

// ParsePackageTime parses a billing timestamp: "YYYY-MM-DD HH:MM:SS",
// "YYYY-MM-DD", or an epoch s/ms number/string.
//
// CycleEndTime is a local-time string on subscription packages and a
// millisecond epoch on some bonus packs, so both shapes are accepted. A
// value that cannot be parsed yields nil rather than a fake date.
func ParsePackageTime(raw any, loc *time.Location) *time.Time {
	if raw == nil {
		return nil
	}
	if loc == nil {
		loc = time.Local
	}
	if number, ok := jsonNumber(raw); ok {
		stamp := number
		if stamp > 1e11 {
			stamp /= 1000.0
		}
		parsed := time.Unix(int64(stamp), 0).In(loc)
		return &parsed
	}
	text := strings.TrimSpace(stringifyValue(raw))
	if text == "" {
		return nil
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02"} {
		if parsed, err := time.ParseInLocation(layout, text, loc); err == nil {
			return &parsed
		}
	}
	stamp, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return nil
	}
	if stamp > 1e11 {
		stamp /= 1000.0
	}
	parsed := time.Unix(int64(stamp), 0).In(loc)
	return &parsed
}

func stringifyValue(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	}
	return ""
}

func quotaValue(node map[string]any, keys ...string) float64 {
	for _, key := range keys {
		raw, exists := node[key]
		if !exists || raw == nil || raw == "" {
			continue
		}
		if number, ok := jsonNumber(raw); ok {
			return number
		}
	}
	return 0
}

// ParseBillingQuota ports _quota_fetch's shaper. now is the wall clock;
// loc is the local timezone for the package timestamps.
func ParseBillingQuota(payload map[string]any, now float64, loc *time.Location) BillingQuota {
	if loc == nil {
		loc = time.Local
	}
	// data.Response.Data.Accounts — every level must be a map, and a shape
	// that is not is refused rather than guessed at.
	current := any(payload)
	for _, key := range []string{"data", "Response", "Data"} {
		object, ok := current.(map[string]any)
		if !ok {
			return BillingQuota{Reason: "invalid shape"}
		}
		current = object[key]
	}
	container, ok := current.(map[string]any)
	if !ok {
		return BillingQuota{Reason: "invalid shape"}
	}
	accounts, ok := container["Accounts"].([]any)
	if !ok {
		return BillingQuota{Reason: "invalid shape"}
	}
	nowTime := time.Unix(int64(now), 0).In(loc)
	parts := []PackagePart{}
	total, used, remaining := 0.0, 0.0, 0.0
	for _, rawEntry := range accounts {
		entry, ok := rawEntry.(map[string]any)
		if !ok {
			continue
		}
		size := quotaValue(entry,
			"CycleCapacitySizePrecise", "CycleCapacitySize",
			"CapacitySizePrecise", "CapacitySize")
		remain := quotaValue(entry,
			"CycleCapacityRemainPrecise", "CycleCapacityRemain",
			"CapacityRemainPrecise", "CapacityRemain")
		spend := quotaValue(entry,
			"CycleCapacityUsedPrecise", "CycleCapacityUsed",
			"CapacityUsedPrecise", "CapacityUsed")
		// The upstream fills these inconsistently; derive the missing third
		// from the other two rather than showing a zero.
		if size > 0 && spend <= 0 && remain <= size {
			spend = math.Max(0, size-remain)
		} else if size > 0 && remain <= 0 && spend < size {
			remain = math.Max(0, size-spend)
		}
		expiresAt := ParsePackageTime(entry["CycleEndTime"], loc)
		var expiresIn *int
		if expiresAt != nil {
			days := int(math.Ceil(expiresAt.Sub(nowTime).Seconds() / 86400))
			if days < 0 {
				days = 0
			}
			expiresIn = &days
		}
		status := "active"
		switch {
		case remain <= 0:
			status = "used_up"
		case expiresIn != nil && *expiresIn <= 0:
			status = "expired"
		case expiresIn != nil && *expiresIn <= 3:
			status = "expiring"
		}
		grant := ""
		if attributes, ok := entry["AccountAttributes"].([]any); ok {
			for _, rawAttr := range attributes {
				attr, ok := rawAttr.(map[string]any)
				if ok && attr["Key"] == "grantReason" {
					grant = strOr(attr["Value"], "")
					break
				}
			}
		}
		name := "Package"
		if text, ok := entry["PackageName"].(string); ok && text != "" {
			name = text
		}
		unit := "credits"
		if text, ok := entry["CapacityUnit"].(string); ok && text != "" {
			unit = text
		}
		expiresText := ""
		if expiresAt != nil {
			expiresText = expiresAt.Format("2006-01-02 15:04:05")
		}
		parts = append(parts, PackagePart{
			Name: name, Total: round2(size), Used: round2(spend),
			Remaining: round2(remain), Unit: unit,
			ExpiresAt: expiresText, ExpiresInDays: expiresIn,
			Status: status, PackageCode: strOr(entry["PackageCode"], ""),
			GrantReason: grant,
		})
		total += size
		used += spend
		remaining += remain
	}
	// Soonest expiry first; used-up packs go last, they cannot be spent.
	sort.SliceStable(parts, func(i, j int) bool {
		leftUsed := parts[i].Status == "used_up"
		rightUsed := parts[j].Status == "used_up"
		if leftUsed != rightUsed {
			return !leftUsed
		}
		leftExpiry := parts[i].ExpiresAt
		if leftExpiry == "" {
			leftExpiry = "9999"
		}
		rightExpiry := parts[j].ExpiresAt
		if rightExpiry == "" {
			rightExpiry = "9999"
		}
		return leftExpiry < rightExpiry
	})
	var soonest *PackagePart
	for index := range parts {
		if parts[index].Remaining > 0 && parts[index].ExpiresAt != "" {
			soonest = &parts[index]
			break
		}
	}
	plan := ""
	for _, part := range parts {
		lowered := strings.ToLower(part.Name)
		if !strings.Contains(lowered, "bonus") && !strings.Contains(lowered, "pack") {
			plan = part.Name
			break
		}
	}
	utilization := 0.0
	if total > 0 {
		utilization = round1(used / total * 100)
	}
	return BillingQuota{
		Available: true, Unit: "credits",
		Total: round2(total), Used: round2(used), Remaining: round2(remaining),
		Utilization: utilization, Plan: plan, Parts: parts,
		EarliestExpiring: soonest, DetailURL: BillingQuotaDetailURL,
	}
}

func round2(value float64) float64 { return math.Round(value*100) / 100 }
func round1(value float64) float64 { return math.Round(value*10) / 10 }

// BillingQuotaHeaders is the measured header set for the billing meter.
func BillingQuotaHeaders(accessToken, uid, domain string) map[string]string {
	ua := "WorkBuddy/" + DesktopVersionIntl + " workbuddy-ai/" + DesktopVersionIntl +
		" CLI/" + DesktopCLIVersion
	return map[string]string{
		"Authorization": "Bearer " + accessToken,
		"X-User-Id":     uid,
		"X-Domain":      domain,
		"X-Product":     "SaaS",
		"Content-Type":  "application/json",
		"Accept":        "application/json",
		"User-Agent":    ua,
	}
}

// BillingQuotaBody is the request body for the billing meter: page 1, 100
// per page, product p_tcaca, statuses [0,3], and the package end-time
// window from now to 2036-01-01.
func BillingQuotaBody(now time.Time, loc *time.Location) map[string]any {
	if loc == nil {
		loc = time.Local
	}
	return map[string]any{
		"PageNumber":               1,
		"PageSize":                 100,
		"ProductCode":              "p_tcaca",
		"Status":                   []any{0, 3},
		"PackageEndTimeRangeBegin": now.In(loc).Format("2006-01-02 15:04:05"),
		"PackageEndTimeRangeEnd":   "2036-01-01 00:00:00",
	}
}

// BillingQuotaPost is the transport the quota face uses: URL, headers and
// body in, payload out plus the HTTP status. status < 0 stands for a
// transport error and err carries its text.
type BillingQuotaPost func(url string, headers map[string]string, body map[string]any) (status int, payload map[string]any, err error)

// QuotaFromMeter fetches and shapes one account's credits.
//
// A dead exit, a network error, HTTP >= 400, bad JSON or a non-object body
// are all reported as available=false with the legacy reason text. A 401
// triggers one refresh attempt; if the refresh fails the answer is
// "登录已过期" rather than a stale reading.
func QuotaFromMeter(account *AccountFields, now float64, loc *time.Location, post BillingQuotaPost, refresh func() bool) BillingQuota {
	if post == nil {
		return BillingQuota{Reason: "出口未配置，无法发起额度查询"}
	}
	url := "https://" + account.Domain + BillingQuotaURL
	headers := BillingQuotaHeaders(account.AccessToken, account.UID, account.Domain)
	body := BillingQuotaBody(time.Unix(int64(now), 0), loc)
	status, payload, err := post(url, headers, body)
	if err != nil {
		return BillingQuota{Reason: err.Error()}
	}
	if status == 401 {
		if refresh == nil || !refresh() {
			return BillingQuota{Reason: "登录已过期"}
		}
		headers["Authorization"] = "Bearer " + account.AccessToken
		status, payload, err = post(url, headers, body)
		if err != nil {
			return BillingQuota{Reason: err.Error()}
		}
	}
	if status >= 400 {
		return BillingQuota{Reason: "HTTP " + strconv.Itoa(status)}
	}
	if payload == nil {
		return BillingQuota{Reason: "invalid json"}
	}
	return ParseBillingQuota(payload, now, loc)
}

// ParseBillingQuotaRaw is QuotaFromMeter's parse half, reading raw bytes.
func ParseBillingQuotaRaw(raw []byte, now float64, loc *time.Location) BillingQuota {
	var payload any
	if json.Unmarshal(raw, &payload) != nil {
		return BillingQuota{Reason: "invalid json"}
	}
	object, ok := payload.(map[string]any)
	if !ok {
		return BillingQuota{Reason: "invalid shape"}
	}
	return ParseBillingQuota(object, now, loc)
}

// CreditPack is one live package the picker reads: the raw expiry instant
// and the remaining credits.
type CreditPack struct {
	ExpireAt float64
	Remain   float64
	Status   int
}

// RememberPacks keeps the raw expiry instants where the preference can read
// them.
//
// The quota dict is for humans (formatted dates, day counts); the picker
// needs epoch seconds, because it recomputes "hours left" on every pick and
// a formatted string would force a re-parse — or worse, a re-poll — inside
// the hot path.
//
// Only packs the upstream actually dates are kept. An undated pack is not
// "expiring soon"; treating it as such would send traffic to an account
// with nothing to rescue.
func RememberPacks(quota BillingQuota, now float64, loc *time.Location) []CreditPack {
	if loc == nil {
		loc = time.Local
	}
	packs := []CreditPack{}
	for _, part := range quota.Parts {
		if part.ExpiresAt == "" {
			continue
		}
		stamp, err := time.ParseInLocation("2006-01-02 15:04:05", part.ExpiresAt, loc)
		if err != nil {
			continue
		}
		if float64(stamp.Unix()) <= now {
			continue
		}
		if part.Remaining <= 0 {
			continue
		}
		packs = append(packs, CreditPack{
			ExpireAt: float64(stamp.Unix()), Remain: part.Remaining,
			Status: 0,
		})
	}
	return packs
}

// BillingQuotaCache is the per-uid 60 s read cache behind the quota endpoint.
type BillingQuotaCache struct {
	entries map[string]billingQuotaEntry
}

type billingQuotaEntry struct {
	at    float64
	quota BillingQuota
}

// NewBillingQuotaCache builds an empty cache.
func NewBillingQuotaCache() *BillingQuotaCache {
	return &BillingQuotaCache{entries: map[string]billingQuotaEntry{}}
}

// Get returns the cached reading when it is fresher than the TTL and the
// caller did not force a refresh.
func (c *BillingQuotaCache) Get(uid string, now float64, force bool) (BillingQuota, bool) {
	if force {
		return BillingQuota{}, false
	}
	entry, ok := c.entries[uid]
	if !ok || now-entry.at >= QuotaCacheTTLSeconds {
		return BillingQuota{}, false
	}
	return entry.quota, true
}

// Put stores one reading.
func (c *BillingQuotaCache) Put(uid string, now float64, quota BillingQuota) {
	c.entries[uid] = billingQuotaEntry{at: now, quota: quota}
}

// Drop forgets one account's reading.
func (c *BillingQuotaCache) Drop(uid string) {
	delete(c.entries, uid)
}
