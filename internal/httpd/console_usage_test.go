package httpd

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/usagestats"
)

// writeUsageLedger seeds <state_dir>/usage/usage.jsonl with three valid rows
// (two completed turns — one paid, one free-tier — and one failed) plus a
// malformed line that must be skipped.
func writeUsageLedger(t *testing.T, stateDir string, now time.Time) {
	t.Helper()
	dir := filepath.Join(stateDir, "usage")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	base := now.Unix()
	rows := []map[string]any{
		{"at": base - 60, "model": "grok/grok-4.7", "account": "u1", "account_label": "用户一", "outcome": "completed",
			"prompt_tokens": 100, "completion_tokens": 50, "total_tokens": 150, "cached_tokens": 0, "credit": 0.5, "elapsed_ms": 1000, "ttft_ms": 100},
		{"at": base - 30, "model": "glm-5.3-flash", "account": "u2", "account_label": "用户二", "outcome": "completed",
			"prompt_tokens": 200, "completion_tokens": 100, "total_tokens": 300, "cached_tokens": 0, "credit": 0, "elapsed_ms": 2000, "ttft_ms": 200},
		{"at": base - 10, "model": "grok/grok-4.7", "account": "u1", "outcome": "failed"},
	}
	var builder strings.Builder
	for _, row := range rows {
		raw, _ := json.Marshal(row)
		builder.Write(raw)
		builder.WriteString("\n")
	}
	builder.WriteString("{not json\n")
	if err := os.WriteFile(filepath.Join(dir, "usage.jsonl"), []byte(builder.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestConsoleUsageBuildsEverySectionFromTheLedger: GET /api/console/usage
// answers the usage_stats payload over <state_dir>/usage/usage.jsonl plus the
// quota block from the same rows; malformed lines are skipped and the range
// alias is normalised exactly like the legacy route.
func TestConsoleUsageBuildsEverySectionFromTheLedger(t *testing.T) {
	now := time.Now()
	srv, _ := newSettingsServer(t)
	srv.Config.StateDir = t.TempDir()
	writeUsageLedger(t, srv.Config.StateDir, now)

	rec := do(t, srv, "GET", "/api/console/usage?range=all", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("content-type = %q", ct)
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("not JSON: %v", err)
	}
	if payload["range"] != "all" || payload["since"] == "" || payload["updated_at"] == "" {
		t.Fatalf("envelope = range %v since %v updated %v", payload["range"], payload["since"], payload["updated_at"])
	}
	totals := payload["totals"].(map[string]any)
	if totals["requests"].(float64) != 3 || totals["completed"].(float64) != 2 || totals["failed"].(float64) != 1 || totals["upstream_aborted"].(float64) != 0 {
		t.Fatalf("totals counters = %#v", totals)
	}
	if totals["total_tokens"].(float64) != 450 || totals["credits"].(float64) != 0.5 || totals["success_rate"].(float64) != 0.6667 {
		t.Fatalf("totals amounts = %#v", totals)
	}
	byModel := payload["by_model"].([]any)
	if len(byModel) != 2 {
		t.Fatalf("by_model = %#v", byModel)
	}
	firstModel := byModel[0].(map[string]any)
	if firstModel["model"] != "glm-5.3-flash" || firstModel["total_tokens"].(float64) != 300 || firstModel["cache_hit_rate"].(float64) != 0 || firstModel["credits"].(float64) != 0 {
		t.Fatalf("first model = %#v", firstModel)
	}
	byAccount := payload["by_account"].([]any)
	if len(byAccount) != 2 {
		t.Fatalf("by_account = %#v", byAccount)
	}
	creditRows := payload["credit_rows"].([]any)
	if len(creditRows) != 2 { // the paid turn and the free-tier turn; failures carry no credit
		t.Fatalf("credit_rows = %#v", creditRows)
	}
	if free := creditRows[0].(map[string]any); free["model"] != "glm-5.3-flash" || free["free"] != true || free["credit"].(float64) != 0 {
		t.Fatalf("newest credit row = %#v", free)
	}
	if heat := payload["heatmap"].([]any); len(heat) != 365 {
		t.Fatalf("heatmap = %d entries", len(heat))
	}
	if series := payload["series"].([]any); len(series) == 0 {
		t.Fatal("series empty")
	}
	percentiles := payload["percentiles"].(map[string]any)
	for _, key := range []string{"ttft", "generation", "elapsed", "speed", "cache_hit"} {
		block, ok := percentiles[key].(map[string]any)
		if !ok || len(block) != 5 {
			t.Errorf("percentiles[%s] = %#v", key, percentiles[key])
		}
	}

	// The quota block comes from the same ledger rows: glm-5.3-flash is a
	// reported model with a pinned budget, no pool is attached so only the
	// ledger account (300 tokens) counts against it.
	quota, ok := payload["quota"].(map[string]any)
	if !ok {
		t.Fatalf("quota missing: %#v", payload["quota"])
	}
	if quota["window_hours"].(float64) != 24 || quota["generated_at"] == "" {
		t.Fatalf("quota envelope = %#v", quota)
	}
	models := quota["models"].([]any)
	if len(models) != 1 {
		t.Fatalf("quota models = %#v", models)
	}
	glm := models[0].(map[string]any)
	if glm["model"] != "glm-5.3-flash" || glm["budget"].(float64) != 50000000 || glm["budget_source"] != "known" ||
		glm["active"] != true || glm["estimated"] != false || glm["remaining"].(float64) != 49999700 {
		t.Fatalf("glm quota row = %#v", glm)
	}
	accounts := glm["accounts"].([]any)
	if len(accounts) != 1 {
		t.Fatalf("glm accounts = %#v", accounts)
	}
	// quota_stats keys ledger rows by account_id or account_label (the
	// operator-visible handle), not by the usage page's "account" column; with
	// no pool attached the label doubles as the shown account name.
	u2 := accounts[0].(map[string]any)
	if u2["account"] != "用户二" || u2["label"] != "用户二" || u2["tokens"].(float64) != 300 || u2["percent"] != nil || u2["usable"] != true {
		t.Fatalf("glm account row = %#v", u2)
	}
	if quota["total_remaining"].(float64) != 49999700 {
		t.Fatalf("total_remaining = %v", quota["total_remaining"])
	}

	// Default range is today, with hourly buckets; unknown keys fall back to
	// today as well.
	for _, path := range []string{"/api/console/usage", "/api/console/usage?range=bogus"} {
		rec = do(t, srv, "GET", path, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d", path, rec.Code)
		}
		var daily map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &daily)
		if daily["range"] != "today" {
			t.Errorf("%s: range = %v, want today", path, daily["range"])
		}
		series := daily["series"].([]any)
		if len(series) == 0 || len(series) > 24 {
			t.Errorf("%s: today series = %d entries", path, len(series))
		}
		label, _ := series[0].(map[string]any)["label"].(string)
		if !strings.HasSuffix(label, ":00") {
			t.Errorf("%s: today bucket label = %q, want hourly", path, label)
		}
		if _, present := daily["quota"]; !present {
			t.Errorf("%s: quota missing", path)
		}
	}
	// Weekly buckets are daily, labelled MM-DD.
	rec = do(t, srv, "GET", "/api/console/usage?range=week", "")
	var weekly map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &weekly)
	if weekly["range"] != "week" {
		t.Fatalf("week range = %v", weekly["range"])
	}
	weekSeries := weekly["series"].([]any)
	if len(weekSeries) == 0 || len(weekSeries[0].(map[string]any)["label"].(string)) != 5 {
		t.Fatalf("week series = %#v", weekSeries)
	}
	if weekTotals := weekly["totals"].(map[string]any); weekTotals["requests"].(float64) != 3 {
		t.Fatalf("week totals = %#v", weekTotals)
	}
}

// TestConsoleUsageGuardsAndEmptyState: the route is loopback-only and a
// server without a state directory answers a zeroed payload, not an error.
func TestConsoleUsageGuardsAndEmptyState(t *testing.T) {
	srv, _ := newSettingsServer(t)
	rec := do(t, srv, "GET", "/api/console/usage", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("empty state status = %d body = %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("not JSON: %v", err)
	}
	totals := payload["totals"].(map[string]any)
	if totals["requests"].(float64) != 0 || totals["success_rate"] != nil {
		t.Fatalf("empty totals = %#v", totals)
	}
	quota := payload["quota"].(map[string]any)
	if models := quota["models"].([]any); len(models) != 0 || quota["total_remaining"].(float64) != 0 {
		t.Fatalf("empty quota = %#v", quota)
	}
	if code := nonLoopback(t, srv, "GET", "/api/console/usage", ""); code != http.StatusForbidden {
		t.Fatalf("non-loopback = %d", code)
	}

	// The builder behind the route accepts an explicit clock; sanity-check
	// that the route's default range really is today in Beijing.
	if got := usagestats.RangeStart("today", time.Now()); got.Hour() != 0 || got.Minute() != 0 {
		t.Fatalf("today start = %s", got.Format(time.RFC3339))
	}
}
