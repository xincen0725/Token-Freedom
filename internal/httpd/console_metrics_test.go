package httpd

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/core/scheduler"
	"github.com/xincen0725/token-freedom/internal/service"
)

// registryWithProviders builds a registry carrying just the provider ids the
// alert rules compare the cooling map against (no clients needed).
func registryWithProviders(t *testing.T, ids []string) *service.Registry {
	t.Helper()
	configs := make([]providers.ProviderConfig, 0, len(ids))
	for _, id := range ids {
		configs = append(configs, providers.ProviderConfig{
			ID: id, Platform: id, Realm: "intl", Enabled: true,
		})
	}
	return service.NewRegistry(configs, nil, "")
}

func writeUsage(t *testing.T, dir string, lines ...string) {
	t.Helper()
	usage := filepath.Join(dir, "usage")
	if err := os.MkdirAll(usage, 0o755); err != nil {
		t.Fatalf("mkdir usage: %v", err)
	}
	if err := os.WriteFile(filepath.Join(usage, "usage.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write usage: %v", err)
	}
}

func TestConsoleMetricsAnswersTheSnapshotShape(t *testing.T) {
	dir := t.TempDir()
	server := &Server{Config: Config{StateDir: dir}}
	req := httptest.NewRequest("GET", "/api/console/metrics?window=3600", nil)
	req.RemoteAddr = "127.0.0.1:9999"
	rec := httptest.NewRecorder()
	server.handleConsoleMetrics(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status = %d", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, key := range []string{"generated_at", "metrics", "error_budget", "alerts", "not_wired"} {
		if _, ok := body[key]; !ok {
			t.Fatalf("missing key %q in %v", key, body)
		}
	}
	if len(body) != 5 {
		t.Fatalf("top-level keys = %d, want exactly the 5 legacy keys", len(body))
	}
	metrics, _ := body["metrics"].(map[string]any)
	if metrics["requests"] != float64(0) {
		t.Fatalf("requests = %v on an empty ledger", metrics["requests"])
	}
}

func TestConsoleMetricsCountsOnlyRowsInsideTheWindow(t *testing.T) {
	dir := t.TempDir()
	now := float64(time.Now().Unix())
	writeUsage(t, dir,
		fmt.Sprintf(`{"at": %f, "model": "a", "platform": "trae", "outcome": "completed"}`, now-10),
		fmt.Sprintf(`{"at": %f, "model": "b", "platform": "trae", "outcome": "completed"}`, now-7200),
	)
	server := &Server{Config: Config{StateDir: dir}}
	req := httptest.NewRequest("GET", "/api/console/metrics?window=3600", nil)
	req.RemoteAddr = "127.0.0.1:9999"
	rec := httptest.NewRecorder()
	server.handleConsoleMetrics(rec, req)
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	metrics, _ := body["metrics"].(map[string]any)
	budget, _ := body["error_budget"].(map[string]any)
	if metrics["requests"] != float64(1) {
		t.Fatalf("windowed requests = %v, want 1", metrics["requests"])
	}
	// The error budget uses the 7-day SLO window, so both rows count.
	if budget["requests"] != float64(2) {
		t.Fatalf("budget requests = %v, want 2", budget["requests"])
	}
}

func TestConsoleMetricsClampsTheWindow(t *testing.T) {
	server := &Server{Config: Config{StateDir: t.TempDir()}}
	for query, want := range map[string]float64{"window=1": 60, "window=999999999": 7 * 24 * 3600} {
		req := httptest.NewRequest("GET", "/api/console/metrics?"+query, nil)
		req.RemoteAddr = "127.0.0.1:9999"
		rec := httptest.NewRecorder()
		server.handleConsoleMetrics(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%s status = %d", query, rec.Code)
		}
		var body map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		metrics, _ := body["metrics"].(map[string]any)
		if metrics["window_seconds"] != want {
			t.Fatalf("%s window_seconds = %v, want %v", query, metrics["window_seconds"], want)
		}
	}
}

func TestConsoleMetricsIsLoopbackOnly(t *testing.T) {
	server := &Server{Config: Config{StateDir: t.TempDir()}}
	req := httptest.NewRequest("GET", "/api/console/metrics", nil)
	req.RemoteAddr = "203.0.113.7:9999"
	rec := httptest.NewRecorder()
	server.handleConsoleMetrics(rec, req)
	if rec.Code != 403 {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestConsoleMetricsRaisesAllCoolingWhenEveryProviderIsPaused(t *testing.T) {
	dir := t.TempDir()
	server := &Server{Config: Config{StateDir: dir}}
	server.Registry = registryWithProviders(t, []string{"p1", "p2"})
	gate := scheduler.NewProviderCooldowns(nil, scheduler.DefaultCooldownPolicy(), 300, 1800)
	seconds := 120.0
	for _, id := range []string{"p1", "p2"} {
		decision := scheduler.FailureDecision{Action: "cooldown", Code: "rate_limited", CooldownSeconds: &seconds}
		gate.Mark(id, decision, nil, "")
		gate.NoteReason(id, "rate_limited", nil)
	}
	server.Registry.Cooldowns = gate
	req := httptest.NewRequest("GET", "/api/console/metrics", nil)
	req.RemoteAddr = "127.0.0.1:9999"
	rec := httptest.NewRecorder()
	server.handleConsoleMetrics(rec, req)
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	alerts, _ := body["alerts"].([]any)
	found := false
	for _, raw := range alerts {
		alert, _ := raw.(map[string]any)
		if alert["id"] == "all_cooling" {
			found = true
		}
	}
	if !found {
		t.Fatalf("all_cooling alert missing: %v", alerts)
	}
}

func TestConsoleMetricsOmitsAllCoolingWhileOneProviderServes(t *testing.T) {
	dir := t.TempDir()
	server := &Server{Config: Config{StateDir: dir}}
	server.Registry = registryWithProviders(t, []string{"p1", "p2"})
	gate := scheduler.NewProviderCooldowns(nil, scheduler.DefaultCooldownPolicy(), 300, 1800)
	seconds := 120.0
	decision := scheduler.FailureDecision{Action: "cooldown", Code: "rate_limited", CooldownSeconds: &seconds}
	gate.Mark("p1", decision, nil, "")
	server.Registry.Cooldowns = gate
	req := httptest.NewRequest("GET", "/api/console/metrics", nil)
	req.RemoteAddr = "127.0.0.1:9999"
	rec := httptest.NewRecorder()
	server.handleConsoleMetrics(rec, req)
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	alerts, _ := body["alerts"].([]any)
	for _, raw := range alerts {
		alert, _ := raw.(map[string]any)
		if alert["id"] == "all_cooling" {
			t.Fatalf("all_cooling raised with one provider serving: %v", alerts)
		}
	}
}

func TestConsoleRequestsNewestFirstWithBeijingStamp(t *testing.T) {
	dir := t.TempDir()
	writeUsage(t, dir,
		`{"at": 100.0, "model": "a", "platform": "qoder", "outcome": "completed"}`,
		`{"at": 200.0, "model": "b", "platform": "orca", "outcome": "error"}`,
		`{"at": 300.0, "model": "c", "platform": "trae", "outcome": "completed"}`,
		`{broken`,
	)
	server := &Server{Config: Config{StateDir: dir}}
	req := httptest.NewRequest("GET", "/api/console/requests?limit=2", nil)
	req.RemoteAddr = "127.0.0.1:9999"
	rec := httptest.NewRecorder()
	server.handleConsoleRequests(rec, req)
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["count"] != float64(2) {
		t.Fatalf("count = %v", body["count"])
	}
	rows, _ := body["requests"].([]any)
	first, _ := rows[0].(map[string]any)
	if first["model"] != "c" || first["at_local"] != "1970-01-01 08:05:00" {
		t.Fatalf("first row = %v", first)
	}
	second, _ := rows[1].(map[string]any)
	if second["model"] != "b" {
		t.Fatalf("second row = %v", second)
	}
}

func TestConsoleRequestsLimitClamped(t *testing.T) {
	dir := t.TempDir()
	var lines []string
	for index := 0; index < 5; index++ {
		lines = append(lines, `{"at": 1.0, "model": "m", "outcome": "completed"}`)
	}
	writeUsage(t, dir, lines...)
	server := &Server{Config: Config{StateDir: dir}}
	req := httptest.NewRequest("GET", "/api/console/requests?limit=0", nil)
	req.RemoteAddr = "127.0.0.1:9999"
	rec := httptest.NewRecorder()
	server.handleConsoleRequests(rec, req)
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["count"] != float64(1) {
		t.Fatalf("limit=0 count = %v, want 1", body["count"])
	}
}

func TestConsoleRequestsIsLoopbackOnly(t *testing.T) {
	server := &Server{Config: Config{StateDir: t.TempDir()}}
	req := httptest.NewRequest("GET", "/api/console/requests", nil)
	req.RemoteAddr = "203.0.113.7:9999"
	rec := httptest.NewRecorder()
	server.handleConsoleRequests(rec, req)
	if rec.Code != 403 {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}
