// Package workbuddy — P8 capture-block tests: ports the legacy
// test_workbuddy_stability.py 11-128 capture case and pins the keep-50
// pruning, the redaction and the opt-in switch.
package workbuddy_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
)

func captureInput(dir string) workbuddy.CaptureInput {
	return workbuddy.CaptureInput{
		ProviderID:   "workbuddy-intl",
		Account:      &workbuddy.AccountFields{UID: "a1", Domain: "example.invalid"},
		Model:        "glm-5.3",
		Body:         map[string]any{"model": "m", "messages": []any{}},
		Headers:      map[string]string{"Authorization": "Bearer secret", "X-User-Id": "a"},
		Status:       400,
		ResponseText: "11128",
		AccountsDir:  dir,
	}
}

func TestTheCaptureIsWrittenOnlyWhenEnabled(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "data", "workbuddy", "accounts")
	t.Setenv(workbuddy.CaptureEnv, "")
	if path, err := workbuddy.CaptureBlock(captureInput(dir)); path != "" || err != nil {
		t.Fatalf("disabled capture wrote %q (err %v)", path, err)
	}
	if _, err := os.Stat(workbuddy.CaptureDir(dir)); err == nil {
		t.Fatal("disabled capture created the dump directory")
	}
	for _, value := range []string{"1", "true", "yes", "on", " TRUE "} {
		t.Setenv(workbuddy.CaptureEnv, value)
		if !workbuddy.CaptureEnabled() {
			t.Fatalf("%q should enable capture", value)
		}
	}
	for _, value := range []string{"0", "false", "off", "no", "enabled"} {
		t.Setenv(workbuddy.CaptureEnv, value)
		if workbuddy.CaptureEnabled() {
			t.Fatalf("%q should not enable capture", value)
		}
	}
}

func TestTheCaptureReplacesTheAuthorizationAndKeepsTheBody(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "accounts")
	t.Setenv(workbuddy.CaptureEnv, "1")
	input := captureInput(dir)
	input.Now = time.Date(2026, 12, 23, 10, 11, 12, 123456000, time.UTC)
	path, err := workbuddy.CaptureBlock(input)
	if err != nil || path == "" {
		t.Fatalf("capture failed: %q %v", path, err)
	}
	if filepath.Dir(path) != workbuddy.CaptureDir(dir) {
		t.Fatalf("capture dir = %s, want %s", filepath.Dir(path), workbuddy.CaptureDir(dir))
	}
	if !strings.HasSuffix(filepath.Base(path), "-original.json") {
		t.Fatalf("capture name = %s, want -original.json suffix", filepath.Base(path))
	}
	if !strings.HasPrefix(filepath.Base(path), "20261223-101112-") {
		t.Fatalf("capture name = %s, want the timestamp prefix", filepath.Base(path))
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read dump: %v", err)
	}
	var saved map[string]any
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatalf("decode dump: %v", err)
	}
	headers, _ := saved["request_headers"].(map[string]any)
	if headers["Authorization"] != "Bearer ***" {
		t.Fatalf("Authorization = %v, want redacted", headers["Authorization"])
	}
	if headers["X-User-Id"] != "a" {
		t.Fatalf("other headers changed: %v", headers)
	}
	body, _ := saved["request_body"].(map[string]any)
	if body["model"] != "m" {
		t.Fatalf("request_body = %v", saved["request_body"])
	}
	if saved["account"] != "a1" || saved["domain"] != "example.invalid" || saved["model"] != "glm-5.3" {
		t.Fatalf("identity fields = %v %v %v", saved["account"], saved["domain"], saved["model"])
	}
	if saved["stage"] != "original" || saved["status"] != float64(400) || saved["provider"] != "workbuddy-intl" {
		t.Fatalf("stage/status/provider = %v %v %v", saved["stage"], saved["status"], saved["provider"])
	}
	if saved["response"] != "11128" {
		t.Fatalf("response = %v", saved["response"])
	}
	if _, present := saved["captured_at"]; !present {
		t.Fatal("captured_at missing")
	}
}

func TestTheCaptureTruncatesALongResponseAndNamesTheStage(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "accounts")
	t.Setenv(workbuddy.CaptureEnv, "1")
	input := captureInput(dir)
	input.ResponseText = strings.Repeat("x", 5000)
	input.Stage = "strip_system"
	path, err := workbuddy.CaptureBlock(input)
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	if !strings.HasSuffix(filepath.Base(path), "-strip_system.json") {
		t.Fatalf("capture name = %s", filepath.Base(path))
	}
	raw, _ := os.ReadFile(path)
	var saved map[string]any
	_ = json.Unmarshal(raw, &saved)
	response, _ := saved["response"].(string)
	if len([]rune(response)) != 4000 {
		t.Fatalf("response runes = %d, want 4000", len([]rune(response)))
	}
	if saved["stage"] != "strip_system" {
		t.Fatalf("stage = %v", saved["stage"])
	}
}

func TestTheCaptureKeepsOnlyTheNewestFifty(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "accounts")
	t.Setenv(workbuddy.CaptureEnv, "1")
	base := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	for i := 0; i < workbuddy.CaptureKeep+7; i++ {
		input := captureInput(dir)
		input.Now = base.Add(time.Duration(i) * time.Second)
		if _, err := workbuddy.CaptureBlock(input); err != nil {
			t.Fatalf("capture %d: %v", i, err)
		}
	}
	entries, err := os.ReadDir(workbuddy.CaptureDir(dir))
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != workbuddy.CaptureKeep {
		t.Fatalf("kept %d dumps, want %d", len(entries), workbuddy.CaptureKeep)
	}
	first := entries[0].Name()
	if !strings.HasPrefix(first, "20261223-000007-") {
		t.Fatalf("oldest kept = %s, want the 8th dump", first)
	}
	last := entries[len(entries)-1].Name()
	if !strings.HasPrefix(last, "20261223-000056-") {
		t.Fatalf("newest kept = %s", last)
	}
}

func TestCaptureDirSitsUnderDataLogs(t *testing.T) {
	dir := filepath.Join("data", "workbuddy", "accounts")
	if got := workbuddy.CaptureDir(dir); got != filepath.Join("data", "logs", "workbuddy-capture") {
		t.Fatalf("capture dir = %s", got)
	}
}

func TestStreamOnceCapturesAChannelBlockWhenEnabled(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "accounts")
	t.Setenv(workbuddy.AccountsDirEnv, dir)
	t.Setenv(workbuddy.LegacyAccountsDirEnv, "")
	t.Setenv(workbuddy.CaptureEnv, "1")
	transport := roundTripFunc(func(method, url string, headers map[string]string, body []byte) (*workbuddy.ChatResponse, error) {
		return &workbuddy.ChatResponse{StatusCode: 400, Body: []byte(`{"code":11128,"message":"channel"}`)}, nil
	})
	opts := streamOnceOpts()
	opts.ProviderID = "workbuddy-intl"
	if _, err := workbuddy.StreamOnce(bodyRequest(), chatAccount(), opts, transport); err == nil || !err.ChannelBlocked {
		t.Fatalf("expected a channel block, got %v", err)
	}
	entries, readErr := os.ReadDir(workbuddy.CaptureDir(dir))
	if readErr != nil || len(entries) != 1 {
		t.Fatalf("capture files = %v (err %v), want 1", entries, readErr)
	}
	raw, _ := os.ReadFile(filepath.Join(workbuddy.CaptureDir(dir), entries[0].Name()))
	var saved map[string]any
	_ = json.Unmarshal(raw, &saved)
	headers, _ := saved["request_headers"].(map[string]any)
	if headers["Authorization"] != "Bearer ***" {
		t.Fatalf("Authorization = %v", headers["Authorization"])
	}
	if saved["provider"] != "workbuddy-intl" || saved["model"] != "deepseek-v4.1-flash" {
		t.Fatalf("provider/model = %v/%v", saved["provider"], saved["model"])
	}
	if saved["status"] != float64(400) {
		t.Fatalf("status = %v", saved["status"])
	}
}
