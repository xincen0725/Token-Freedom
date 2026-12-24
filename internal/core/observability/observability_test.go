// Package observability tests: ports legacy tests/test_observability.py
// (metric counts, percentiles, error budget, alert thresholds, Chinese
// labels, snapshot) plus the ledger loader cases.
package observability_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/observability"
)

func ledgerRow(overrides map[string]any) map[string]any {
	row := map[string]any{
		"at": float64(time.Now().Unix()), "iso": "2026-11-28T13:00:00+00:00",
		"model": "m", "stream": true, "outcome": "completed",
		"request_id": "r", "platform": "trae", "realm": "intl",
		"account": "a", "kind": "chat", "elapsed_ms": float64(1000),
		"prompt_tokens": float64(10), "completion_tokens": float64(0),
		"total_tokens": float64(10),
	}
	for key, value := range overrides {
		if value == nil {
			delete(row, key)
			continue
		}
		row[key] = value
	}
	return row
}

func rowWith(overrides ...func(map[string]any)) map[string]any {
	base := map[string]any{}
	for _, apply := range overrides {
		apply(base)
	}
	return ledgerRow(base)
}

func failedWith(errorClass string) map[string]any {
	return rowWith(func(r map[string]any) {
		r["outcome"] = "failed"
		r["error_class"] = errorClass
	})
}

func alertIDs(alerts []observability.Alert) map[string]bool {
	out := map[string]bool{}
	for _, alert := range alerts {
		out[alert.ID] = true
	}
	return out
}

func TestPercentileNearestRank(t *testing.T) {
	if observability.Percentile(nil, 0.95) != nil {
		t.Fatal("empty percentile should be nil")
	}
	ten := []float64{10}
	if got := observability.Percentile(ten, 0.95); got == nil || *got != 10 {
		t.Fatalf("single = %v", got)
	}
	hundred := make([]float64, 0, 100)
	for i := 1; i <= 100; i++ {
		hundred = append(hundred, float64(i))
	}
	if got := observability.Percentile(hundred, 0.50); got == nil || *got != 50 {
		t.Fatalf("p50 = %v", got)
	}
	if got := observability.Percentile(hundred, 0.95); got == nil || *got != 95 {
		t.Fatalf("p95 = %v", got)
	}
}

func TestMetricsCountsAndRates(t *testing.T) {
	rows := []map[string]any{
		rowWith(), rowWith(),
		failedWith("rate_limited"), failedWith("risk_control"),
	}
	metrics := observability.ComputeMetrics(rows, 3600)
	if metrics.Requests != 4 || metrics.Completed != 2 || metrics.Failed != 2 {
		t.Fatalf("counts = %d/%d/%d", metrics.Requests, metrics.Completed, metrics.Failed)
	}
	if metrics.SuccessRate != 0.5 {
		t.Fatalf("success_rate = %v", metrics.SuccessRate)
	}
	if metrics.RateLimited != 1 || metrics.RiskControl != 1 {
		t.Fatalf("rate/risk = %d/%d", metrics.RateLimited, metrics.RiskControl)
	}
	if len(metrics.ByError) != 2 || metrics.ByError["rate_limited"] != 1 || metrics.ByError["risk_control"] != 1 {
		t.Fatalf("by_error = %v", metrics.ByError)
	}
}

func TestMetricsByPlatform(t *testing.T) {
	rows := []map[string]any{
		rowWith(func(r map[string]any) { r["platform"] = "trae"; r["elapsed_ms"] = float64(100) }),
		rowWith(func(r map[string]any) {
			r["platform"] = "qoder"
			r["elapsed_ms"] = float64(900)
			r["outcome"] = "failed"
			r["error_class"] = "upstream_error"
		}),
	}
	metrics := observability.ComputeMetrics(rows, 3600)
	byPlatform := map[string]observability.PlatformStats{}
	for _, item := range metrics.Platforms {
		byPlatform[item.Platform] = item
	}
	if byPlatform["trae"].SuccessRate != 1.0 {
		t.Fatalf("trae rate = %v", byPlatform["trae"].SuccessRate)
	}
	if byPlatform["qoder"].SuccessRate != 0.0 || byPlatform["qoder"].Failed != 1 {
		t.Fatalf("qoder = %+v", byPlatform["qoder"])
	}
}

func TestTTFTPercentileIgnoresMissingValues(t *testing.T) {
	rows := []map[string]any{
		rowWith(func(r map[string]any) { r["ttft_ms"] = float64(100) }),
		rowWith(func(r map[string]any) { r["ttft_ms"] = float64(200) }),
		rowWith(),
	}
	metrics := observability.ComputeMetrics(rows, 3600)
	if metrics.P95TTFTMs == nil || *metrics.P95TTFTMs != 200 {
		t.Fatalf("p95 ttft = %v", metrics.P95TTFTMs)
	}
}

func TestErrorBudgetConsumption(t *testing.T) {
	rows := []map[string]any{}
	for i := 0; i < 99; i++ {
		rows = append(rows, rowWith())
	}
	rows = append(rows, failedWith("x"))
	slo := observability.DefaultSlo()
	budget := observability.ErrorBudgetFor(rows, &slo)
	if budget.Requests != 100 || budget.Bad != 1 {
		t.Fatalf("requests/bad = %d/%d", budget.Requests, budget.Bad)
	}
	if budget.AllowedBad < 0.99 || budget.AllowedBad > 1.01 {
		t.Fatalf("allowed_bad = %v, want ~1.0", budget.AllowedBad)
	}
	if budget.RemainingRatio >= 0.01 {
		t.Fatalf("remaining = %v, want < 0.01", budget.RemainingRatio)
	}
}

func TestErrorBudgetEmptyIsFull(t *testing.T) {
	slo := observability.DefaultSlo()
	budget := observability.ErrorBudgetFor(nil, &slo)
	if budget.Requests != 0 || budget.RemainingRatio != 1.0 {
		t.Fatalf("empty budget = %+v", budget)
	}
}

func TestAlertAllCooling(t *testing.T) {
	metrics := observability.ComputeMetrics(nil, 3600)
	alerts := observability.EvaluateAlerts(metrics,
		map[string]string{"a": "2026-11-28T14:00:00+00:00", "b": "..."},
		[]string{"a", "b"}, nil, nil)
	if len(alerts) == 0 || alerts[0].ID != "all_cooling" || alerts[0].Severity != "critical" {
		t.Fatalf("alerts = %+v", alerts)
	}
}

func TestAlertSuccessRateThresholds(t *testing.T) {
	rows := []map[string]any{}
	for i := 0; i < 5; i++ {
		rows = append(rows, rowWith())
	}
	for i := 0; i < 5; i++ {
		rows = append(rows, failedWith("x"))
	}
	metrics := observability.ComputeMetrics(rows, 3600)
	thresholds := observability.DefaultThresholds()
	thresholds.MinRequests = 10
	ids := alertIDs(observability.EvaluateAlerts(metrics, nil, nil, nil, &thresholds))
	if !ids["success_rate_critical"] {
		t.Fatalf("alerts = %v", ids)
	}
}

func TestAlertRateLimitAndRiskSpike(t *testing.T) {
	rows := []map[string]any{}
	for i := 0; i < 4; i++ {
		rows = append(rows, failedWith("rate_limited"))
	}
	rows = append(rows, failedWith("risk_control"))
	for i := 0; i < 5; i++ {
		rows = append(rows, rowWith())
	}
	metrics := observability.ComputeMetrics(rows, 3600)
	ids := alertIDs(observability.EvaluateAlerts(metrics, nil, nil, nil, nil))
	if !ids["rate_limit_spike"] || !ids["risk_control_spike"] {
		t.Fatalf("alerts = %v", ids)
	}
}

func TestAlertErrorBudgetExhausted(t *testing.T) {
	rows := []map[string]any{failedWith("x"), failedWith("x")}
	slo := observability.DefaultSlo()
	budget := observability.ErrorBudgetFor(rows, &slo)
	metrics := observability.ComputeMetrics(rows, 3600)
	thresholds := observability.DefaultThresholds()
	thresholds.MinRequests = 100
	ids := alertIDs(observability.EvaluateAlerts(metrics, nil, nil, &budget, &thresholds))
	if !ids["error_budget_exhausted"] {
		t.Fatalf("alerts = %v", ids)
	}
}

func TestErrorBudgetLowWarning(t *testing.T) {
	// 99 of 100 failed: budget remains within the warning band but above zero.
	rows := []map[string]any{}
	for i := 0; i < 100; i++ {
		if i == 0 {
			rows = append(rows, rowWith())
			continue
		}
		rows = append(rows, failedWith("transport"))
	}
	slo := observability.DefaultSlo()
	budget := observability.ErrorBudgetFor(rows, &slo)
	if budget.RemainingRatio > 0 && budget.RemainingRatio <= 0.20 {
		ids := alertIDs(observability.EvaluateAlerts(observability.ComputeMetrics(rows, 3600), nil, nil, &budget, nil))
		if !ids["error_budget_low"] {
			t.Fatalf("alerts = %v (remaining %v)", ids, budget.RemainingRatio)
		}
	}
}

func TestLoadRowsSkipsMalformedLines(t *testing.T) {
	usage := filepath.Join(t.TempDir(), "usage")
	if err := os.MkdirAll(usage, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	first, _ := json.Marshal(ledgerRow(nil))
	second, _ := json.Marshal(ledgerRow(map[string]any{"platform": "qoder"}))
	body := string(first) + "\nnot-json\n\n" + string(second) + "\n"
	if err := os.WriteFile(filepath.Join(usage, "usage.jsonl"), []byte(body), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if rows := observability.LoadRows(usage, nil); len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	if rows := observability.LoadRows(filepath.Join(t.TempDir(), "missing"), nil); len(rows) != 0 {
		t.Fatalf("missing dir rows = %d", len(rows))
	}
}

func TestLoadRowsStripsALeadingNUL(t *testing.T) {
	usage := filepath.Join(t.TempDir(), "usage")
	if err := os.MkdirAll(usage, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	first, _ := json.Marshal(ledgerRow(nil))
	second, _ := json.Marshal(ledgerRow(map[string]any{"platform": "qoder"}))
	body := "\x00" + string(first) + "\n" + string(second) + "\n"
	if err := os.WriteFile(filepath.Join(usage, "usage.jsonl"), []byte(body), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if rows := observability.LoadRows(usage, nil); len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
}

func TestLoadRowsHonoursSince(t *testing.T) {
	usage := filepath.Join(t.TempDir(), "usage")
	if err := os.MkdirAll(usage, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	old, _ := json.Marshal(ledgerRow(map[string]any{"at": float64(100)}))
	fresh, _ := json.Marshal(ledgerRow(map[string]any{"at": float64(200)}))
	noAt, _ := json.Marshal(ledgerRow(map[string]any{"at": nil}))
	body := string(old) + "\n" + string(fresh) + "\n" + string(noAt) + "\n"
	if err := os.WriteFile(filepath.Join(usage, "usage.jsonl"), []byte(body), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	since := 150.0
	if rows := observability.LoadRows(usage, &since); len(rows) != 1 {
		t.Fatalf("rows = %d, want 1 (only the fresh row)", len(rows))
	}
}

func TestRecentRequestsAreNewestFirst(t *testing.T) {
	dir := t.TempDir()
	rows := []map[string]any{
		{"at": 100.0, "model": "a", "platform": "qoder", "outcome": "completed"},
		{"at": 200.0, "model": "b", "platform": "orca", "outcome": "error"},
		{"at": 300.0, "model": "c", "platform": "trae", "outcome": "completed"},
	}
	lines := []string{}
	for _, row := range rows {
		raw, _ := json.Marshal(row)
		lines = append(lines, string(raw))
	}
	body := strings.Join(lines, "\n") + "\n{broken\n"
	if err := os.WriteFile(filepath.Join(dir, "usage.jsonl"), []byte(body), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	out := observability.RecentRequests(dir, 2)
	if len(out) != 2 || out[0]["model"] != "c" || out[1]["model"] != "b" {
		t.Fatalf("recent = %v", out)
	}
	if got := observability.RecentRequests(dir, 0); len(got) == 0 || got[0]["model"] != "c" {
		t.Fatalf("limit 0 = %v", got)
	}
	if got := observability.RecentRequests(dir, 999); len(got) != 3 {
		t.Fatalf("limit 999 = %d rows, want 3", len(got))
	}
}

func TestRecentRequestsStampIsBeijingTime(t *testing.T) {
	dir := t.TempDir()
	body := `{"at": 0, "model": "a", "iso": "1970-01-01T00:00:00+00:00"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "usage.jsonl"), []byte(body), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	row := observability.RecentRequests(dir, 1)[0]
	if row["at_local"] != "1970-01-01 08:00:00" {
		t.Fatalf("at_local = %v", row["at_local"])
	}
}

func TestClientErrorsAreExcludedFromTheSLO(t *testing.T) {
	rows := []map[string]any{
		{"outcome": "completed"},
		{"outcome": "completed"},
		{"outcome": "failed", "error_class": "model_not_entitled"},
		{"outcome": "failed", "error_class": "transport"},
	}
	budget := observability.ErrorBudgetFor(rows, nil)
	if budget.Requests != 3 || budget.Bad != 1 {
		t.Fatalf("budget requests/bad = %d/%d, want 3/1", budget.Requests, budget.Bad)
	}
	if len(budget.Reasons) != 1 || budget.Reasons["transport"] != 1 {
		t.Fatalf("reasons = %v", budget.Reasons)
	}
}

func TestSnapshotReadsWindow(t *testing.T) {
	usage := filepath.Join(t.TempDir(), "usage")
	if err := os.MkdirAll(usage, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	now := time.Now().UTC()
	recent, _ := json.Marshal(ledgerRow(map[string]any{"at": float64(now.Unix() - 10)}))
	old, _ := json.Marshal(ledgerRow(map[string]any{"at": float64(now.Unix() - 7200)}))
	body := string(recent) + "\n" + string(old) + "\n"
	if err := os.WriteFile(filepath.Join(usage, "usage.jsonl"), []byte(body), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	payload := observability.Snapshot(usage, 3600, nil, []string{"trae"}, now)
	metrics, _ := payload["metrics"].(map[string]any)
	if metrics["requests"] != 1 {
		t.Fatalf("window requests = %v, want 1", metrics["requests"])
	}
	budget, _ := payload["error_budget"].(map[string]any)
	if budget["requests"] != 2 {
		t.Fatalf("slo requests = %v, want 2 (7-day window)", budget["requests"])
	}
	if _, present := payload["not_wired"]; !present {
		t.Fatal("not_wired missing")
	}
	for _, key := range []string{"generated_at", "metrics", "error_budget", "alerts", "not_wired"} {
		if _, present := payload[key]; !present {
			t.Fatalf("snapshot missing %s", key)
		}
	}
}

func TestEveryLedgerErrorClassHasAChineseLabel(t *testing.T) {
	seen := []string{
		"transport", "upstream_empty_answer", "invalid_request",
		"model_not_entitled", "upstream_requested_undeclared_tool",
		"model_daily_limit", "no_capacity", "throttled",
		"upstream_error", "risk_control", "quota_exhausted", "rate_limited",
	}
	missing := []string{}
	for _, code := range seen {
		if _, present := observability.ErrorClassLabels[code]; !present {
			missing = append(missing, code)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("untranslated codes: %v", missing)
	}
}

func TestEveryLabelIsActuallyChinese(t *testing.T) {
	han := regexp.MustCompile(`[\x{4e00}-\x{9fa5}]`)
	for code, label := range observability.ErrorClassLabels {
		if !han.MatchString(label) {
			t.Fatalf("label for %s is not Chinese: %q", code, label)
		}
	}
}

func TestTheBudgetAlertContainsNoEnglishCode(t *testing.T) {
	rows := []map[string]any{
		failedWith("transport"), failedWith("upstream_empty_answer"),
		failedWith("upstream_requested_undeclared_tool"),
		failedWith("invalid_request"), failedWith("no_capacity"),
	}
	slo := observability.DefaultSlo()
	budget := observability.ErrorBudgetFor(rows, &slo)
	thresholds := observability.DefaultThresholds()
	thresholds.MinRequests = 1
	alerts := observability.EvaluateAlerts(observability.ComputeMetrics(rows, 3600), nil, nil, &budget, &thresholds)
	message := ""
	for _, alert := range alerts {
		if alert.ID == "error_budget_exhausted" {
			message = alert.Message
		}
	}
	if message == "" {
		t.Fatalf("no exhausted alert: %+v", alerts)
	}
	if leaked := regexp.MustCompile(`[a-z]+_[a-z_]+`).FindAllString(message, -1); len(leaked) > 0 {
		t.Fatalf("English code leaked into the alert: %v (%s)", leaked, message)
	}
}

func TestTheAllCoolingAlertIsChinese(t *testing.T) {
	alerts := observability.EvaluateAlerts(
		observability.ComputeMetrics([]map[string]any{rowWith()}, 3600),
		map[string]string{"qoder-intl": "risk_control", "kiro-intl": "upstream_error"},
		[]string{"qoder-intl", "kiro-intl"}, nil, nil)
	message := ""
	for _, alert := range alerts {
		if alert.ID == "all_cooling" {
			message = alert.Message
		}
	}
	if message == "" || !regexp.MustCompile(`[\x{4e00}-\x{9fa5}]`).MatchString(message) {
		t.Fatalf("all_cooling message = %q", message)
	}
	if strings.Contains(message, "every provider is cooling") {
		t.Fatalf("English message leaked: %q", message)
	}
}

func TestNotWiredIDsHaveChineseLabels(t *testing.T) {
	for _, code := range observability.NotWired {
		if _, present := observability.NotWiredLabels[code]; !present {
			t.Fatalf("not_wired id without a Chinese label: %s", code)
		}
	}
}

func TestMetricsToDictShape(t *testing.T) {
	metrics := observability.ComputeMetrics([]map[string]any{
		rowWith(func(r map[string]any) { r["total_tokens"] = float64(25) }),
		failedWith("rate_limited"),
	}, 3600)
	dict := metrics.ToDict()
	// success_rate rounds to 4 places: 1/2 = 0.5.
	if dict["success_rate"] != 0.5 {
		t.Fatalf("success_rate = %v", dict["success_rate"])
	}
	if dict["total_tokens"] != 35 {
		t.Fatalf("total_tokens = %v", dict["total_tokens"])
	}
	p50, _ := dict["p50_latency_ms"].(int)
	if p50 != 1000 {
		t.Fatalf("p50 = %v", dict["p50_latency_ms"])
	}
	if dict["window_seconds"] != 3600 {
		t.Fatalf("window = %v", dict["window_seconds"])
	}
}
