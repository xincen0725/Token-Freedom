package kiro_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/kiro"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// TestDiffAgainstLegacy replays the frozen kiro inputs the legacy gateway
// rendered (fixtures/module6_expected_kiro.json) and compares catalogue rows,
// headers, body and helpers. Skips when the local-only fixture is absent.
func TestDiffAgainstLegacy(t *testing.T) {
	fixture := filepath.Join(kiroRepoRoot(), "fixtures", "module6_expected_kiro.json")
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Skipf("legacy kiro fixture not present (local-only): %v", err)
	}
	var expected struct {
		Catalog     []map[string]any  `json:"catalog"`
		Headers     map[string]string `json:"headers"`
		Refreshable []bool            `json:"refreshable"`
		SignInKind  []string          `json:"sign_in_kind"`
		Body        map[string]any    `json:"body"`
		Region      []string          `json:"region"`
	}
	if err := json.Unmarshal(raw, &expected); err != nil {
		t.Fatalf("fixture decode: %v", err)
	}

	payload := map[string]any{
		"models": []any{
			map[string]any{
				"modelId": "deepseek-3.2", "modelName": "DeepSeek 3.2",
				"tokenLimits":         map[string]any{"maxInputTokens": 128000.0, "maxOutputTokens": 32000.0},
				"supportedInputTypes": []any{"TEXT"},
				"promptCaching":       map[string]any{"supportsPromptCaching": false},
				"rateMultiplier":      0.25, "rateUnit": "credits",
			},
			map[string]any{
				"modelId":             "claude-sonnet-4.5",
				"tokenLimits":         map[string]any{"maxInputTokens": 200000.0, "maxOutputTokens": 64000.0},
				"supportedInputTypes": []any{"TEXT", "IMAGE"},
				"promptCaching":       map[string]any{"supportsPromptCaching": true, "maximumCacheCheckpointsPerRequest": 4.0},
				"rateMultiplier":      1.3, "rateUnit": "credits",
			},
		},
		"defaultModel": map[string]any{"modelId": "deepseek-3.2"},
	}

	rows := kiro.ParseCatalog(payload)
	if len(rows) != len(expected.Catalog) {
		t.Fatalf("catalog rows = %d, want %d", len(rows), len(expected.Catalog))
	}
	for i, want := range expected.Catalog {
		got := rows[i]
		for _, key := range []string{"id", "display_name", "context_window",
			"max_output_tokens", "supportsImages", "supportsPromptCaching",
			"price_factor", "availability", "rate_unit"} {
			if !jsonEqual(got[key], want[key]) {
				t.Errorf("catalog[%d].%s: got %v, want %v", i, key, got[key], want[key])
			}
		}
		if _, ok := want["default"]; ok != (got["default"] == true) {
			t.Errorf("catalog[%d].default mismatch", i)
		}
	}

	account := testAccount(nil)
	headers := kiro.Headers(account, "machine-1")
	for _, key := range []string{"Authorization", "Content-Type", "Accept",
		"x-amzn-kiro-agent-mode", "x-kiro-profile-arn", "x-kiro-token-type"} {
		if _, ok := headers[key]; ok != (expected.Headers[key] != "") {
			t.Errorf("header presence %s: got %v want %v", key, ok, expected.Headers[key])
		}
	}

	req := &contracts.CanonicalRequest{
		Model: "claude-haiku-4.5",
		Messages: []contracts.Message{
			{Role: contracts.RoleSystem, Content: strPtr("be terse")},
			{Role: contracts.RoleUser, Content: strPtr("hi")},
		},
	}
	body := kiro.BuildBody(req, account, "conv-9")
	state := body["conversationState"].(map[string]any)
	if state["conversationId"] != "conv-9" || state["chatTriggerType"] != "MANUAL" {
		t.Errorf("state = %v", state)
	}
	current := state["currentMessage"].(map[string]any)["userInputMessage"].(map[string]any)
	wantCurrent := expected.Body["conversationState"].(map[string]any)["currentMessage"].(map[string]any)["userInputMessage"].(map[string]any)
	if current["content"] != wantCurrent["content"] || current["modelId"] != wantCurrent["modelId"] {
		t.Errorf("current = %v", current)
	}
	if !strings.HasPrefix(body["profileArn"].(string), "arn:aws:") {
		t.Errorf("profileArn = %v", body["profileArn"])
	}

	if got := kiro.RegionFromARN("arn:aws:profile:eu-central-1:123456789012:p"); got != expected.Region[0] {
		t.Errorf("region = %q, want %q", got, expected.Region[0])
	}
	if got := kiro.AWSAccountFromARN("arn:aws:profile:eu-central-1:123456789012:p"); got != expected.Region[1] {
		t.Errorf("aws account = %q, want %q", got, expected.Region[1])
	}
}

func jsonEqual(a, b any) bool {
	ar, _ := json.Marshal(a)
	br, _ := json.Marshal(b)
	return string(ar) == string(br)
}

func kiroRepoRoot() string {
	wd, _ := os.Getwd()
	for {
		if _, err := os.Stat(filepath.Join(wd, "go.mod")); err == nil {
			return wd
		}
		parent := filepath.Dir(wd)
		if parent == wd {
			return "."
		}
		wd = parent
	}
}
