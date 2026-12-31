package service

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
)

func agentRulesRequest() contracts.CanonicalRequest {
	text := "hello"
	return contracts.CanonicalRequest{
		Model:    "glm-5.3",
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: &text}},
	}
}

func TestAgentRulesOffByDefault(t *testing.T) {
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	registry := NewRegistry(nil, settings, "")
	updated := registry.applyAgentRules(agentRulesRequest(), "orca")
	if len(updated.Messages) != 1 || updated.Messages[0].Role != contracts.RoleUser {
		t.Fatalf("rules injected while off: %+v", updated.Messages)
	}
}

func TestAgentRulesScopeAndSwitch(t *testing.T) {
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	registry := NewRegistry(nil, settings, "")
	settings.UpdateFrom(map[string]any{"agent_rules_enabled": true, "agent_rules_platforms": "orca,qoder"})

	hit := registry.applyAgentRules(agentRulesRequest(), "orca")
	if len(hit.Messages) != 2 || hit.Messages[0].Role != contracts.RoleSystem || !strings.HasPrefix(hit.Messages[0].Text(), "# Using tools") {
		t.Fatalf("orca request missing rules: %+v", hit.Messages)
	}
	if got := registry.applyAgentRules(agentRulesRequest(), "qoder"); len(got.Messages) != 2 || got.Messages[0].Role != contracts.RoleSystem {
		t.Fatalf("qoder request missing rules: %+v", got.Messages)
	}
	miss := registry.applyAgentRules(agentRulesRequest(), "zcode")
	if len(miss.Messages) != 1 || miss.Messages[0].Role != contracts.RoleUser {
		t.Fatalf("unlisted platform got rules: %+v", miss.Messages)
	}

	// Clearing the selection means every platform again.
	settings.UpdateFrom(map[string]any{"agent_rules_platforms": ""})
	all := registry.applyAgentRules(agentRulesRequest(), "zcode")
	if len(all.Messages) != 2 || all.Messages[0].Role != contracts.RoleSystem {
		t.Fatalf("empty selection did not cover every platform: %+v", all.Messages)
	}

	settings.UpdateFrom(map[string]any{"agent_rules_enabled": false})
	off := registry.applyAgentRules(agentRulesRequest(), "orca")
	if len(off.Messages) != 1 {
		t.Fatalf("rules injected after switch off: %+v", off.Messages)
	}
}

func TestAgentRulesWithoutSettingsLeavesRequestAlone(t *testing.T) {
	registry := NewRegistry(nil, nil, "")
	updated := registry.applyAgentRules(agentRulesRequest(), "orca")
	if len(updated.Messages) != 1 || updated.Messages[0].Role != contracts.RoleUser {
		t.Fatalf("nil settings injected rules: %+v", updated.Messages)
	}
}
