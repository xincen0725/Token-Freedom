package bridge_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/bridge"
)

// TestDiffAgainstLegacy replays the frozen link set the legacy gateway
// parsed (fixtures/module5_expected_bridge.json) and compares node fields
// and the generated config. Skips when the local-only fixture is absent.
func TestDiffAgainstLegacy(t *testing.T) {
	fixture := filepath.Join(bridgeRepoRoot(), "fixtures", "module5_expected_bridge.json")
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Skipf("legacy bridge fixture not present (local-only): %v", err)
	}
	var expected struct {
		ParseShareLink map[string]*struct {
			Type    string `json:"type"`
			Server  string `json:"server"`
			Port    int    `json:"port"`
			Name    string `json:"name"`
			UUID    string `json:"uuid"`
			Network string `json:"network"`
			TLS     bool   `json:"tls"`
			WSPath  string `json:"ws_path"`
		} `json:"parse_share_link"`
		Config  string `json:"config"`
		Secret  string `json:"secret"`
		Native  []bool `json:"native"`
		Include []bool `json:"include"`
	}
	if err := json.Unmarshal(raw, &expected); err != nil {
		t.Fatalf("fixture decode: %v", err)
	}

	links := []string{
		"vless://1234-5678@example.com:443?type=ws&security=tls&sni=cdn.example.com&path=%2Fchat#vless-ws",
		"ss://YWVzLTEyOC1nY206cGFzcw==@9.9.9.9:443#ss-sip002",
		"trojan://pass@h:443#t",
		"vmess://eyJhZGQiOiIxLjEuMS4xIiwicG9ydCI6NDQzLCJpZCI6InUifQ==#vmess",
	}
	spec := testSpec(17901, nil)
	var nodes []map[string]any
	for _, link := range links {
		node := bridge.ParseShareLink(link)
		if node != nil {
			nodes = append(nodes, node)
		}
		if want, ok := expected.ParseShareLink[link]; ok {
			if node == nil {
				if want != nil {
					t.Errorf("%s: expected node, got nil", link)
				}
				continue
			}
			if want == nil {
				t.Errorf("%s: expected refusal, got %v", link, node)
				continue
			}
			if node["type"] != want.Type || node["server"] != want.Server ||
				asIntVal(node["port"]) != want.Port || node["name"] != want.Name {
				t.Errorf("%s: node mismatch %v", link, node)
			}
		}
	}
	cfg := bridge.BuildConfig(spec, nodes, nil)
	if stripSecret(cfg) != stripSecret(expected.Config) {
		// Secret lines and each node row must match modulo the generator's
		// own secret (per-slot, deterministic but slot-id dependent).
		t.Errorf("config mismatch:\n--- go ---\n%s\n--- legacy ---\n%s", cfg, expected.Config)
	}
	if bridge.SlotSecret("diff-slot") != expected.Secret {
		t.Errorf("secret mismatch")
	}
	nativeInputs := []string{"原生地址-01", "NATIVE-02", "CF front"}
	for i, input := range nativeInputs {
		if bridge.IsNative(input) != expected.Native[i] {
			t.Errorf("native %q mismatch", input)
		}
	}
	if bridge.MatchesInclude("SG 01", []string{"SG"}) != expected.Include[0] ||
		bridge.MatchesInclude("HK 02", []string{"SG"}) != expected.Include[1] {
		t.Error("include mismatch")
	}
}

func asIntVal(v any) int {
	switch t := v.(type) {
	case int:
		return t
	case float64:
		return int(t)
	default:
		return 0
	}
}

// stripSecret removes the per-slot secret line: the legacy fixture used a
// different slot id, so the sha-derived value differs while everything else
// must match.
func stripSecret(cfg string) string {
	lines := strings.Split(cfg, "\n")
	out := []string{}
	for _, line := range lines {
		if strings.HasPrefix(line, "secret: ") {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func bridgeRepoRoot() string {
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
