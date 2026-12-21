// Package minimax — P7 quota slice: the credit-pool shaper and the
// console 明细 rows (legacy providers/minimax_native.py lines 822-846,
// 849-917, 2217-2335).
package minimax

import (
	"math"
	"sort"
	"time"
)

// CreditTypeLabels comes from the client's own enum (Purchased=1 /
// Free=2) and its i18n table, not a guess.
var CreditTypeLabels = map[int]string{1: "购买积分", 2: "签到积分"}

// ExpiringDays flags pools this close to expiry in the 明细 table.
const ExpiringDays = 3

// asFloat keeps the fraction: credits arrive as decimal strings. A
// missing value stays absent rather than reading as 0.
func asFloatQuota(value any) (float64, bool) {
	switch typed := value.(type) {
	case nil:
		return 0, false
	case bool:
		return 0, false
	case string:
		number, ok := parseFloat(typed)
		if !ok || math.IsNaN(number) {
			return 0, false
		}
		return number, true
	case float64:
		if math.IsNaN(typed) {
			return 0, false
		}
		return typed, true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	}
	return 0, false
}

func parseFloat(text string) (float64, bool) {
	text = trimSpaceString(text)
	if text == "" {
		return 0, false
	}
	sign := 1.0
	index := 0
	if text[0] == '-' {
		sign = -1
		index++
	} else if text[0] == '+' {
		index++
	}
	whole := 0.0
	seenDigit := false
	for index < len(text) && text[index] >= '0' && text[index] <= '9' {
		whole = whole*10 + float64(text[index]-'0')
		seenDigit = true
		index++
	}
	if index < len(text) && text[index] == '.' {
		index++
		fraction := 0.0
		scale := 0.1
		for index < len(text) && text[index] >= '0' && text[index] <= '9' {
			fraction += float64(text[index]-'0') * scale
			scale *= 0.1
			seenDigit = true
			index++
		}
		whole += fraction
	}
	if !seenDigit || index != len(text) {
		return 0, false
	}
	return sign * whole, true
}

func trimSpaceString(text string) string {
	start, end := 0, len(text)
	for start < end && isSpaceByte(text[start]) {
		start++
	}
	for end > start && isSpaceByte(text[end-1]) {
		end--
	}
	return text[start:end]
}

// AsFloatQuotaString is the test-visible NaN/parse check mirroring
// _as_float for strings.
func AsFloatQuotaString(text string) (float64, bool) {
	return parseFloat(text)
}

func isSpaceByte(ch byte) bool {
	return ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r'
}

// asIntQuota is _as_int: int(float(value)), missing or bool -> absent.
func asIntQuota(value any) (int, bool) {
	if value == nil {
		return 0, false
	}
	if _, isBool := value.(bool); isBool {
		return 0, false
	}
	if number, ok := asFloatQuota(value); ok {
		return int(number), true
	}
	return 0, false
}

// CreditPart is one row of the console's 明细 table.
type CreditPart struct {
	Name          string
	Total         float64
	Used          float64
	Remaining     float64
	Unit          string
	ExpiresAt     string
	ExpiresInDays *int
	Status        string
	GrantReason   string
}

// creditPart ports _credit_part, computing the status token and the
// rounded day count (ceil so 3.2 days reads "剩 4 天" — a warning
// should not expire early on screen).
func creditPart(creditType int, remaining, granted, consumed float64, expiresAtMs, grantedAtMs int, now float64) CreditPart {
	expiresAt := 0.0
	if expiresAtMs != 0 {
		expiresAt = float64(expiresAtMs) / 1000.0
	}
	expiresIn := -1
	if expiresAt != 0 {
		days := (expiresAt - now) / 86400.0
		rounded := int(math.Ceil(days))
		if rounded < 0 {
			rounded = 0
		}
		expiresIn = rounded
	}
	status := "active"
	switch {
	case remaining <= 0:
		status = "used_up"
	case expiresIn >= 0 && expiresIn <= 0:
		status = "expired"
	case expiresIn > 0 && expiresIn <= ExpiringDays:
		status = "expiring"
	}
	name := CreditTypeLabels[creditType]
	if name == "" {
		name = itoaInt(creditType)
		name = "积分（类型 " + name + "）"
	}
	part := CreditPart{
		Name:      name,
		Total:     round2(granted),
		Used:      round2(consumed),
		Remaining: round2(remaining),
		Unit:      "credits",
		Status:    status,
	}
	if expiresAt != 0 {
		part.ExpiresAt = time.Unix(int64(expiresAt), 0).Format("2006-01-02 15:04:05")
		if expiresIn >= 0 {
			part.ExpiresInDays = &expiresIn
		}
	}
	if grantedAtMs != 0 {
		part.GrantReason = "发放于 " + time.Unix(int64(grantedAtMs)/1000, 0).Format("2006-01-02")
	}
	return part
}

func round2(value float64) float64 {
	return math.RoundToEven(value*100) / 100
}

func round1(value float64) float64 {
	return math.RoundToEven(value*10) / 10
}

func itoaInt(value int) string {
	if value == 0 {
		return "0"
	}
	if value < 0 {
		return "-" + itoaInt(-value)
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	return digits
}

// QuotaPool is one raw credit pool row.
type QuotaPool struct {
	CreditType  int
	Remaining   float64
	Granted     float64
	Consumed    float64
	ExpiresAtMs int
}

// ShapedQuota is the console-visible quota shape.
type ShapedQuota struct {
	OK               bool
	Available        bool
	Reason           string
	RawKeys          []string
	Remaining        float64
	Granted          float64
	Total            float64
	Used             float64
	Utilization      float64
	Pools            []QuotaPool
	Parts            []CreditPart
	EarliestExpiring *CreditPart
}

// ShapeQuota ports _shape_quota: read the credit pools from details[],
// amounts parsed as floats (they arrive as decimal strings), each pool
// keeps its own expiry, wanted-first ordering for the dialog.
func ShapeQuota(payload map[string]any, now float64) ShapedQuota {
	if now == 0 {
		now = float64(time.Now().UnixNano()) / 1e9
	}
	rows, ok := payload["details"].([]any)
	if !ok || len(rows) == 0 {
		keys := make([]string, 0, len(payload))
		for key := range payload {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		if len(keys) > 12 {
			keys = keys[:12]
		}
		return ShapedQuota{
			OK: false, Available: false,
			Reason:  "上游未返回积分明细（details 为空）",
			RawKeys: keys,
		}
	}
	pools := []QuotaPool{}
	parts := []CreditPart{}
	totalRemaining, totalGranted, totalConsumed := 0.0, 0.0, 0.0
	for _, rawRow := range rows {
		row, ok := rawRow.(map[string]any)
		if !ok {
			continue
		}
		remaining, _ := asFloatQuota(row["remaining_amount"])
		granted, _ := asFloatQuota(row["granted_amount"])
		consumed, _ := asFloatQuota(row["consumed_amount"])
		creditType, _ := asIntQuota(row["credit_type"])
		expiresAtMs, _ := asIntQuota(row["expire_at_ms"])
		grantedAtMs, _ := asIntQuota(row["granted_at_ms"])
		pools = append(pools, QuotaPool{
			CreditType:  creditType,
			Remaining:   remaining,
			Granted:     granted,
			Consumed:    consumed,
			ExpiresAtMs: expiresAtMs,
		})
		parts = append(parts, creditPart(creditType, remaining, granted, consumed, expiresAtMs, grantedAtMs, now))
		totalRemaining += remaining
		totalGranted += granted
		totalConsumed += consumed
	}
	if len(pools) == 0 {
		return ShapedQuota{
			OK: false, Available: false,
			Reason: "details 中没有可用条目",
		}
	}
	// Soonest expiry first, spent pools last.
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
	var soonest *CreditPart
	for index := range parts {
		part := &parts[index]
		if part.Remaining > 0 && part.ExpiresAt != "" &&
			part.ExpiresInDays != nil && *part.ExpiresInDays > 0 {
			soonest = part
			break
		}
	}
	utilization := 0.0
	if totalGranted != 0 {
		utilization = round1(totalConsumed / totalGranted * 100)
	}
	quota := ShapedQuota{
		OK:          true,
		Available:   true,
		Remaining:   round2(totalRemaining),
		Granted:     round2(totalGranted),
		Total:       round2(totalGranted),
		Used:        round2(totalConsumed),
		Utilization: utilization,
		Pools:       pools,
		Parts:       parts,
		Reason:      "",
	}
	if soonest != nil {
		quota.EarliestExpiring = soonest
	}
	return quota
}

// QuotaWindow is a window that needs a credential we do not hold.
type QuotaWindow struct {
	Available bool
	Reason    string
}

// UnreachableWindows are the 5-hour and weekly windows: reading 0
// would read as "exhausted" and park a healthy account, so they carry
// a reason instead of a number.
func UnreachableWindows() map[string]QuotaWindow {
	return map[string]QuotaWindow{
		"five_hour": {Available: false, Reason: "需要平台 cookie 会话，网关未持有"},
		"weekly":    {Available: false, Reason: "需要平台 cookie 会话，网关未持有"},
	}
}
