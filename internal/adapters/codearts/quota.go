// Package codearts — P7 quota slice: the package ledger shaper, the
// date-parsing traps, and the console row status (legacy
// providers/codearts_native.py lines 121-139, 1223-1337, 2390-2476,
// 2478-2552).
package codearts

import (
	"time"
)

// QuotaTTLSeconds is the console cache window; a 「刷新额度」 click
// (force) bypasses it, or the click would splice in the pre-click number
// and look inert.
const QuotaTTLSeconds = 60.0

// CatalogTTLSeconds is the model-list cache window.
const CatalogTTLSeconds = 300.0

// ShapedQuota is the console-visible ledger shape.
type ShapedQuota struct {
	OK            bool
	Available     bool
	Remaining     *float64
	Total         *float64
	Used          *float64
	Unit          string
	ResetsAt      *float64
	PeriodStart   *float64
	PeriodEnd     *float64
	Plan          string
	PlanName      string
	PackageStatus string
	Reason        string
}

// ShapeQuota ports shape_quota: read the package ledger out of a
// statistics/plugin body. Two traps: the ledger is token-denominated on
// a trial package and credit-denominated on a paid one (the unit is
// read, never assumed), and metrics carries rows the vendor itself
// hides (show: false, value: -1) — placeholders, not spend.
func ShapeQuota(payload any) ShapedQuota {
	body, ok := payload.(map[string]any)
	if !ok {
		return ShapedQuota{OK: false, Available: false, Reason: "额度响应不是对象"}
	}
	packageRow, _ := body["package"].(map[string]any)
	if packageRow == nil {
		packageRow = map[string]any{}
	}
	unit := "token"
	amountKey := "package_token_amount"
	if packageRow["is_credit_package"] == true {
		unit = "credit"
		amountKey = "package_credit_amount"
	}
	var total, used *float64
	metrics, _ := body["metrics"].([]any)
	for _, rawMetric := range metrics {
		metric, ok := rawMetric.(map[string]any)
		if !ok || metric["show"] != true {
			continue
		}
		if metric[amountKey] == nil && metric["package_token_amount"] == nil {
			continue
		}
		usedNumber, usedOK := asFloatC(metric["usage_token_num"])
		totalNumber, totalOK := asFloatC(metric[amountKey])
		if !usedOK && !totalOK {
			continue
		}
		if usedOK {
			used = &usedNumber
		}
		if totalOK {
			total = &totalNumber
		}
		break
	}
	var remaining *float64
	if total != nil && used != nil {
		value := *total - *used
		if value < 0 {
			value = 0
		}
		remaining = &value
	}
	reason := ""
	if remaining == nil {
		reason = "上游未下发额度总量（metrics 里没有 show=true 的计量行）"
	}
	plan := stringOfC(packageRow["spec_code"])
	planName := firstNonEmptyC(
		stringOfC(packageRow["package_name_cn"]),
		stringOfC(packageRow["package_name_en"]),
	)
	return ShapedQuota{
		OK:            true,
		Available:     remaining != nil,
		Remaining:     remaining,
		Total:         total,
		Used:          used,
		Unit:          unit,
		ResetsAt:      ISODateToEpoch(body["end_date"]),
		PeriodStart:   ISODateToEpoch(body["start_date"]),
		PeriodEnd:     ISODateToEpoch(body["end_date"]),
		Plan:          plan,
		PlanName:      planName,
		PackageStatus: stringOfC(packageRow["status"]),
		Reason:        reason,
	}
}

func asFloatC(value any) (float64, bool) {
	switch typed := value.(type) {
	case nil:
		return 0, false
	case bool:
		return 0, false
	case float64:
		return typed, true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case string:
		return parseFloatC(typed)
	}
	return 0, false
}

func parseFloatC(text string) (float64, bool) {
	// Minimal decimal parser matching the legacy float() lenience.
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
	seen := false
	for index < len(text) && text[index] >= '0' && text[index] <= '9' {
		whole = whole*10 + float64(text[index]-'0')
		seen = true
		index++
	}
	if index < len(text) && text[index] == '.' {
		index++
		fraction := 0.0
		scale := 0.1
		for index < len(text) && text[index] >= '0' && text[index] <= '9' {
			fraction += float64(text[index]-'0') * scale
			scale *= 0.1
			seen = true
			index++
		}
		whole += fraction
	}
	if !seen || index != len(text) {
		return 0, false
	}
	return sign * whole, true
}

// ISODateToEpoch ports _iso_to_epoch: "2027-01-04" / an ISO datetime
// -> epoch seconds, or nil. A date-only value is taken at the END of
// that day: reading it as midnight UTC puts the reset 8 h early for a
// UTC+8 operator.
func ISODateToEpoch(value any) *float64 {
	text := stringOfC(value)
	if text == "" {
		return nil
	}
	if len(text) == 10 {
		day, err := time.Parse("2006-01-02", text)
		if err != nil {
			return nil
		}
		epoch := float64(day.Unix() + 86400 - 1)
		return &epoch
	}
	normalized := text
	if normalized != "" && normalized[len(normalized)-1] == 'Z' {
		normalized = normalized[:len(normalized)-1] + "+00:00"
	}
	parsed, err := time.Parse(time.RFC3339, normalized)
	if err != nil {
		return nil
	}
	epoch := float64(parsed.Unix())
	return &epoch
}

// ConsoleStatus ports the panel_snapshot row status: disabled beats all;
// an un-renewable account is an error; an expired STS key that can
// still renew is READY — the request path renews it before the first
// byte, so reading "expired" here made a healthy account look broken on
// every poll between renewals (an STS key lives an hour).
func ConsoleStatus(account *Account) string {
	if !account.Enabled {
		return "disabled"
	}
	if !account.Renewable() {
		return "error"
	}
	return "ready"
}

// ConsoleDetail rebuilds the row's detail line.
func ConsoleDetail(account *Account) string {
	parts := []string{}
	if account.UserName != "" {
		parts = append(parts, account.UserName)
	}
	if account.DomainID != "" {
		domain := account.DomainID
		if len(domain) > 8 {
			domain = domain[:8]
		}
		parts = append(parts, "domain "+domain)
	}
	if !account.HasDpop {
		parts = append(parts, "缺少 DPoP 私钥，无法续期")
	} else if account.RefreshRevoked {
		parts = append(parts, "refresh token 已被上游吊销，需重新添加账号")
	} else if account.Expired() {
		parts = append(parts, "STS 已过期，下次请求自动续期")
	} else {
		left := int(account.ExpiresAt - float64(time.Now().UnixNano())/1e9)
		if left < 0 {
			left = 0
		}
		parts = append(parts, "STS 剩余 "+itoaC(left/60)+" 分钟")
	}
	egress := "egress:"
	if account.EgressID != "" {
		egress += account.EgressID
	} else if account.Proxy != "" {
		egress += "inline"
	} else {
		egress += "direct"
	}
	parts = append(parts, egress)
	if account.Quota != nil {
		if account.Quota["available"] == true && account.Quota["remaining"] != nil {
			plan := stringOfC(account.Quota["plan_name"])
			if plan == "" {
				plan = "套餐"
			}
			parts = append(parts, plan+" 剩余 "+
				formatRemainingC(account.Quota["remaining"])+"/"+
				formatRemainingC(account.Quota["total"])+" "+stringOfC(account.Quota["unit"]))
		}
	}
	return joinAllC(parts, " · ")
}

func formatRemainingC(value any) string {
	number, ok := asFloatC(value)
	if !ok {
		return "0"
	}
	return formatIntC(int64(number))
}

func formatIntC(value int64) string {
	if value == 0 {
		return "0"
	}
	if value < 0 {
		return "-" + formatIntC(-value)
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	return digits
}

func joinAllC(parts []string, separator string) string {
	out := ""
	for index, part := range parts {
		if index > 0 {
			out += separator
		}
		out += part
	}
	return out
}
