// Package observability ports the usage-ledger reading and the metrics/SLO
// surface of legacy observability.py: load_rows, recent_requests,
// percentile, compute_metrics, error_budget, evaluate_alerts, snapshot.
// The ledger (data/usage/usage.jsonl) is the only source of truth; metrics
// are computed on read so there is no second counter to drift.
package observability

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// DefaultWindowSeconds is the console's default metrics window.
const DefaultWindowSeconds = 3600

// SLOWindowSeconds is the 7-day error-budget window.
const SLOWindowSeconds = 7 * 24 * 3600

// Field names below are the ledger's own spelling.

// LoadRows reads usage rows, skipping malformed lines. since non-nil keeps
// only rows whose at >= since. A leading NUL (a crash mid-write) is stripped
// before parsing, as the legacy reader did.
func LoadRows(usageDir string, since *float64) []map[string]any {
	path := filepath.Join(usageDir, "usage.jsonl")
	raw, err := os.ReadFile(path)
	if err != nil {
		return []map[string]any{}
	}
	rows := []map[string]any{}
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "\x00"))
		if line == "" {
			continue
		}
		var decoded any
		if json.Unmarshal([]byte(line), &decoded) != nil {
			continue
		}
		object, ok := decoded.(map[string]any)
		if !ok {
			continue
		}
		if since != nil && floatOf(object["at"]) < *since {
			continue
		}
		rows = append(rows, object)
	}
	return rows
}

// RecentRequests is newest usage rows first for the console request log.
// limit is clamped to 1..500 (a 0 or negative limit reads as 1). Each row
// gets at_local stamped in Beijing time.
func RecentRequests(usageDir string, limit int) []map[string]any {
	rows := LoadRows(usageDir, nil)
	sort.SliceStable(rows, func(i, j int) bool {
		return floatOf(rows[i]["at"]) < floatOf(rows[j]["at"])
	})
	if limit < 1 {
		limit = 1
	}
	if limit > 500 {
		limit = 500
	}
	start := len(rows) - limit
	if start < 0 {
		start = 0
	}
	picked := rows[start:]
	beijing := time.FixedZone("CST", 8*3600)
	out := make([]map[string]any, 0, len(picked))
	for index := len(picked) - 1; index >= 0; index-- {
		row := picked[index]
		copied := map[string]any{}
		for key, value := range row {
			copied[key] = value
		}
		if stamp, ok := numberOf(row["at"]); ok && stamp >= 0 {
			copied["at_local"] = time.Unix(int64(stamp), 0).In(beijing).Format("2006-01-02 15:04:05")
		} else {
			copied["at_local"] = ""
		}
		out = append(out, copied)
	}
	return out
}

// Percentile is the nearest-rank percentile: p95 of 100 samples is the
// 95th, not the 96th. Empty input answers nil.
func Percentile(values []float64, fraction float64) *int {
	if len(values) == 0 {
		return nil
	}
	ordered := append([]float64(nil), values...)
	sort.Float64s(ordered)
	index := int(math.Ceil(fraction*float64(len(ordered)))) - 1
	if index < 0 {
		index = 0
	}
	if index > len(ordered)-1 {
		index = len(ordered) - 1
	}
	answer := int(ordered[index])
	return &answer
}

// PlatformStats is one platform's slice of the metrics.
type PlatformStats struct {
	Platform     string
	Requests     int
	Completed    int
	Failed       int
	SuccessRate  float64
	P95LatencyMs *int
	P95TTFTMs    *int
}

// ToDict renders the platform row with rounded rate and nil-aware percentiles.
func (p PlatformStats) ToDict() map[string]any {
	return map[string]any{
		"platform":       p.Platform,
		"requests":       p.Requests,
		"completed":      p.Completed,
		"failed":         p.Failed,
		"success_rate":   roundTo(p.SuccessRate, 4),
		"p95_latency_ms": nullableInt(p.P95LatencyMs),
		"p95_ttft_ms":    nullableInt(p.P95TTFTMs),
	}
}

// Metrics is the per-window aggregate.
type Metrics struct {
	WindowSeconds int
	Requests      int
	Completed     int
	Failed        int
	SuccessRate   float64
	P50LatencyMs  *int
	P95LatencyMs  *int
	P95TTFTMs     *int
	RateLimited   int
	RiskControl   int
	TotalTokens   int
	ByError       map[string]int
	Platforms     []PlatformStats
}

// ComputeMetrics ports compute_metrics: outcome counts, error classes,
// latency and TTFT percentiles (missing TTFT samples are ignored), total
// tokens and per-platform rows in sorted platform order.
func ComputeMetrics(rows []map[string]any, windowSeconds int) Metrics {
	completed := 0
	failed := 0
	byError := map[string]int{}
	elapsed := []float64{}
	ttft := []float64{}
	platforms := map[string][]map[string]any{}
	totalTokens := 0
	for _, row := range rows {
		outcome, _ := row["outcome"].(string)
		switch outcome {
		case "completed":
			completed++
		case "failed":
			failed++
		}
		if errorClass := stringOf(row["error_class"]); errorClass != "" {
			byError[errorClass]++
		}
		elapsed = append(elapsed, floatOf(row["elapsed_ms"]))
		if isTruthy(row["ttft_ms"]) {
			ttft = append(ttft, floatOf(row["ttft_ms"]))
		}
		platform := stringOf(row["platform"])
		platforms[platform] = append(platforms[platform], row)
		totalTokens += int(floatOf(row["total_tokens"]))
	}
	names := make([]string, 0, len(platforms))
	for name := range platforms {
		names = append(names, name)
	}
	sort.Strings(names)
	stats := make([]PlatformStats, 0, len(names))
	for _, name := range names {
		subset := platforms[name]
		done := 0
		bad := 0
		latencies := []float64{}
		ttfts := []float64{}
		for _, row := range subset {
			if outcome, _ := row["outcome"].(string); outcome == "completed" {
				done++
			} else if outcome == "failed" {
				bad++
			}
			latencies = append(latencies, floatOf(row["elapsed_ms"]))
			if isTruthy(row["ttft_ms"]) {
				ttfts = append(ttfts, floatOf(row["ttft_ms"]))
			}
		}
		stats = append(stats, PlatformStats{
			Platform:     name,
			Requests:     len(subset),
			Completed:    done,
			Failed:       bad,
			SuccessRate:  successRate(done, len(subset)),
			P95LatencyMs: Percentile(latencies, 0.95),
			P95TTFTMs:    Percentile(ttfts, 0.95),
		})
	}
	return Metrics{
		WindowSeconds: windowSeconds,
		Requests:      len(rows),
		Completed:     completed,
		Failed:        failed,
		SuccessRate:   successRate(completed, len(rows)),
		P50LatencyMs:  Percentile(elapsed, 0.50),
		P95LatencyMs:  Percentile(elapsed, 0.95),
		P95TTFTMs:     Percentile(ttft, 0.95),
		RateLimited:   byError["rate_limited"],
		RiskControl:   byError["risk_control"],
		TotalTokens:   totalTokens,
		ByError:       byError,
		Platforms:     stats,
	}
}

// ToDict renders the metrics payload the console consumes.
func (m Metrics) ToDict() map[string]any {
	byError := map[string]int{}
	for key, value := range m.ByError {
		byError[key] = value
	}
	platforms := make([]map[string]any, 0, len(m.Platforms))
	for _, item := range m.Platforms {
		platforms = append(platforms, item.ToDict())
	}
	return map[string]any{
		"window_seconds": m.WindowSeconds,
		"requests":       m.Requests,
		"completed":      m.Completed,
		"failed":         m.Failed,
		"success_rate":   roundTo(m.SuccessRate, 4),
		"p50_latency_ms": nullableInt(m.P50LatencyMs),
		"p95_latency_ms": nullableInt(m.P95LatencyMs),
		"p95_ttft_ms":    nullableInt(m.P95TTFTMs),
		"rate_limited":   m.RateLimited,
		"risk_control":   m.RiskControl,
		"total_tokens":   m.TotalTokens,
		"by_error":       byError,
		"platforms":      platforms,
	}
}

func successRate(completed, total int) float64 {
	if total == 0 {
		return 1.0
	}
	return float64(completed) / float64(total)
}

// Slo names the success-rate objective.
type Slo struct {
	Name          string
	Target        float64
	WindowSeconds int
}

// DefaultSlo is the legacy Slo() default: success_rate 0.99 over 7 days.
func DefaultSlo() Slo {
	return Slo{Name: "success_rate", Target: 0.99, WindowSeconds: SLOWindowSeconds}
}

// ErrorBudget is the SLO budget consumption over the input rows.
type ErrorBudget struct {
	Target         float64
	WindowSeconds  int
	Requests       int
	Bad            int
	AllowedBad     float64
	ConsumedRatio  float64
	RemainingRatio float64
	Reasons        map[string]int
}

// ToDict renders the budget with the legacy rounding (2 for allowed, 4 for
// the ratios).
func (b ErrorBudget) ToDict() map[string]any {
	reasons := map[string]int{}
	for key, value := range b.Reasons {
		reasons[key] = value
	}
	return map[string]any{
		"target":          b.Target,
		"window_seconds":  b.WindowSeconds,
		"requests":        b.Requests,
		"bad":             b.Bad,
		"allowed_bad":     roundTo(b.AllowedBad, 2),
		"consumed_ratio":  roundTo(b.ConsumedRatio, 4),
		"remaining_ratio": roundTo(b.RemainingRatio, 4),
		"reasons":         reasons,
	}
}

// SLOExcluded are failures that are the caller's fault, not the gateway's:
// counting them makes a healthy gateway look broken, so they are excluded
// from both the numerator and the denominator.
var SLOExcluded = map[string]bool{"model_not_entitled": true}

// ErrorClassLabels maps every ledger error class that reached production to
// its Chinese label (display only; statistics keep the raw code).
var ErrorClassLabels = map[string]string{
	"transport":                          "传输中断",
	"timeout":                            "超时",
	"upstream_error":                     "上游错误",
	"upstream_empty_answer":              "上游空回答",
	"upstream_requested_undeclared_tool": "上游索要未声明工具",
	"protocol":                           "协议错误",
	"rate_limited":                       "上游限流",
	"throttled":                          "被上游限速",
	"risk_control":                       "触发风控",
	"quota_exhausted":                    "额度耗尽",
	"model_daily_limit":                  "模型日限",
	"model_not_entitled":                 "模型无权限",
	"no_capacity":                        "无可用账号",
	"auth_expired":                       "凭据失效",
	"invalid_request":                    "请求无效",
	"unknown":                            "未知",
}

// ErrorBudgetFor ports error_budget: completed = success; every other
// outcome is bad; a model_not_entitled row is dropped entirely. With a zero
// allowed budget the consumed ratio is 1 when anything failed, 0 otherwise.
func ErrorBudgetFor(rows []map[string]any, slo *Slo) ErrorBudget {
	active := DefaultSlo()
	if slo != nil {
		active = *slo
	}
	kept := []map[string]any{}
	for _, row := range rows {
		if SLOExcluded[stringOf(row["error_class"])] {
			continue
		}
		kept = append(kept, row)
	}
	total := len(kept)
	bad := 0
	reasons := map[string]int{}
	for _, row := range kept {
		if outcome, _ := row["outcome"].(string); outcome == "completed" {
			continue
		}
		bad++
		key := stringOf(row["error_class"])
		if key == "" {
			key = "unknown"
		}
		reasons[key]++
	}
	allowed := float64(total) * (1.0 - active.Target)
	consumed := 0.0
	if allowed > 0 {
		consumed = float64(bad) / allowed
	} else if bad > 0 {
		consumed = 1.0
	}
	remaining := 1.0 - consumed
	if remaining < 0 {
		remaining = 0
	}
	return ErrorBudget{
		Target: active.Target, WindowSeconds: active.WindowSeconds,
		Requests: total, Bad: bad, AllowedBad: allowed,
		ConsumedRatio: consumed, RemainingRatio: remaining, Reasons: reasons,
	}
}

// Thresholds are the alert rule knobs.
type Thresholds struct {
	MinRequests      int
	SuccessWarning   float64
	SuccessCritical  float64
	RateLimitRatio   float64
	RiskControlRatio float64
	BudgetWarning    float64
}

// DefaultThresholds is the legacy Thresholds() default.
func DefaultThresholds() Thresholds {
	return Thresholds{
		MinRequests: 10, SuccessWarning: 0.95, SuccessCritical: 0.90,
		RateLimitRatio: 0.30, RiskControlRatio: 0.05, BudgetWarning: 0.20,
	}
}

// Alert is one evaluated rule.
type Alert struct {
	ID       string
	Severity string
	Message  string
}

// ToDict renders the alert payload.
func (a Alert) ToDict() map[string]string {
	return map[string]string{"id": a.ID, "severity": a.Severity, "message": a.Message}
}

// EvaluateAlerts ports evaluate_alerts: the rules that have a real data
// source (per-platform cooling, success-rate thresholds, rate-limit and
// risk spikes, error-budget exhaustion/low).
func EvaluateAlerts(
	metrics Metrics,
	cooling map[string]string,
	providerIDs []string,
	budget *ErrorBudget,
	thresholds *Thresholds,
) []Alert {
	rules := DefaultThresholds()
	if thresholds != nil {
		rules = *thresholds
	}
	alerts := []Alert{}
	if len(providerIDs) > 0 && len(cooling) > 0 {
		all := true
		for _, id := range providerIDs {
			if _, present := cooling[id]; !present {
				all = false
				break
			}
		}
		if all {
			names := make([]string, 0, len(cooling))
			for name := range cooling {
				names = append(names, name)
			}
			sort.Strings(names)
			alerts = append(alerts, Alert{
				ID: "all_cooling", Severity: "critical",
				Message: "所有平台都在冷却中：" + strings.Join(names, "、"),
			})
		}
	}
	if metrics.Requests >= rules.MinRequests {
		if metrics.SuccessRate < rules.SuccessCritical {
			alerts = append(alerts, Alert{
				ID: "success_rate_critical", Severity: "critical",
				Message: "成功率 " + formatPercent(metrics.SuccessRate, 1) + " 低于临界线 " + formatPercent(rules.SuccessCritical, 0),
			})
		} else if metrics.SuccessRate < rules.SuccessWarning {
			alerts = append(alerts, Alert{
				ID: "success_rate_warning", Severity: "warning",
				Message: "成功率 " + formatPercent(metrics.SuccessRate, 1) + " 低于告警线 " + formatPercent(rules.SuccessWarning, 0),
			})
		}
		rateLimitRatio := float64(metrics.RateLimited) / float64(metrics.Requests)
		if rateLimitRatio > rules.RateLimitRatio {
			alerts = append(alerts, Alert{
				ID: "rate_limit_spike", Severity: "warning",
				Message: "限流占比 " + formatPercent(rateLimitRatio, 1) + " 超过阈值 " + formatPercent(rules.RateLimitRatio, 0),
			})
		}
		riskRatio := float64(metrics.RiskControl) / float64(metrics.Requests)
		if riskRatio > rules.RiskControlRatio {
			alerts = append(alerts, Alert{
				ID: "risk_control_spike", Severity: "critical",
				Message: "风控占比 " + formatPercent(riskRatio, 1) + " 超过阈值 " + formatPercent(rules.RiskControlRatio, 0),
			})
		}
	}
	if budget != nil {
		if budget.RemainingRatio <= 0 {
			message := "错误预算已耗尽：" + itoa(budget.Requests) + " 次请求中 " + itoa(budget.Bad) + " 次失败"
			if len(budget.Reasons) > 0 {
				keys := make([]string, 0, len(budget.Reasons))
				for key := range budget.Reasons {
					keys = append(keys, key)
				}
				sort.SliceStable(keys, func(i, j int) bool {
					if budget.Reasons[keys[i]] != budget.Reasons[keys[j]] {
						return budget.Reasons[keys[i]] > budget.Reasons[keys[j]]
					}
					return keys[i] < keys[j]
				})
				parts := make([]string, 0, len(keys))
				for _, key := range keys {
					label := ErrorClassLabels[key]
					if label == "" {
						label = key
					}
					parts = append(parts, label+" "+itoa(budget.Reasons[key]))
				}
				message += "（" + strings.Join(parts, "、") + "）"
			}
			alerts = append(alerts, Alert{ID: "error_budget_exhausted", Severity: "critical", Message: message})
		} else if budget.RemainingRatio <= rules.BudgetWarning {
			alerts = append(alerts, Alert{
				ID: "error_budget_low", Severity: "warning",
				Message: "错误预算剩余 " + formatPercent(budget.RemainingRatio, 0),
			})
		}
	}
	return alerts
}

// NotWired are the rules with no feed in the ledger yet: reported as
// not_wired rather than faked with a placeholder value.
var NotWired = []string{"quota_below_threshold", "upstream_version_change", "reconciliation_drift"}

// NotWiredLabels are the NOT_WIRED ids in Chinese (display only).
var NotWiredLabels = map[string]string{
	"quota_below_threshold":   "额度低于阈值",
	"upstream_version_change": "上游版本变更",
	"reconciliation_drift":    "对账偏差",
}

// Snapshot builds the payload served to the console and to operators:
// window metrics, the 7-day SLO budget, alerts and the not-wired list.
func Snapshot(
	usageDir string,
	windowSeconds int,
	cooling map[string]string,
	providerIDs []string,
	now time.Time,
) map[string]any {
	if windowSeconds <= 0 {
		windowSeconds = DefaultWindowSeconds
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	sinceWindow := float64(now.Unix()) - float64(windowSeconds)
	windowRows := LoadRows(usageDir, &sinceWindow)
	sinceSlo := float64(now.Unix()) - float64(SLOWindowSeconds)
	sloRows := LoadRows(usageDir, &sinceSlo)
	metrics := ComputeMetrics(windowRows, windowSeconds)
	budget := ErrorBudgetFor(sloRows, nil)
	alerts := EvaluateAlerts(metrics, cooling, providerIDs, &budget, nil)
	alertDicts := make([]map[string]string, 0, len(alerts))
	for _, alert := range alerts {
		alertDicts = append(alertDicts, alert.ToDict())
	}
	return map[string]any{
		"generated_at": now.Format("2006-01-02T15:04:05+00:00"),
		"metrics":      metrics.ToDict(),
		"error_budget": budget.ToDict(),
		"alerts":       alertDicts,
		"not_wired":    append([]string(nil), NotWired...),
	}
}

func floatOf(value any) float64 {
	number, _ := numberOf(value)
	return number
}

func numberOf(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case int:
		return float64(typed), true
	case json.Number:
		parsed, err := typed.Float64()
		return parsed, err == nil
	}
	return 0, false
}

func stringOf(value any) string {
	text, _ := value.(string)
	return text
}

func isTruthy(value any) bool {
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
	}
	return true
}

func nullableInt(value *int) any {
	if value == nil {
		return nil
	}
	return *value
}

func roundTo(value float64, places int) float64 {
	factor := math.Pow(10, float64(places))
	return math.Round(value*factor) / factor
}

// formatPercent renders a fraction the way Python's f"{x:.1%}" does.
func formatPercent(value float64, places int) string {
	factor := math.Pow(10, float64(places))
	scaled := value * 100 * factor
	rounded := math.Round(scaled) / factor
	return formatFloatFixed(rounded, places) + "%"
}

func formatFloatFixed(value float64, places int) string {
	if places <= 0 {
		return itoa(int(math.Round(value)))
	}
	whole := int(value)
	frac := math.Abs(value-float64(whole)) * math.Pow(10, float64(places))
	fracInt := int(math.Round(frac))
	if fracInt >= int(math.Pow(10, float64(places))) {
		whole++
		fracInt -= int(math.Pow(10, float64(places)))
	}
	digits := itoa(fracInt)
	for len(digits) < places {
		digits = "0" + digits
	}
	return itoa(whole) + "." + digits
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	negative := value < 0
	if negative {
		value = -value
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	if negative {
		return "-" + digits
	}
	return digits
}
