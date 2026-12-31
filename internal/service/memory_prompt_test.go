package service

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
)

func memoryPromptRequest() contracts.CanonicalRequest {
	system := "You are X."
	user := "hello"
	return contracts.CanonicalRequest{
		Model: "glm-5.3",
		Messages: []contracts.Message{
			{Role: contracts.RoleSystem, Content: &system},
			{Role: contracts.RoleUser, Content: &user},
		},
	}
}

func TestMemoryPromptOffByDefault(t *testing.T) {
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	registry := NewRegistry(nil, settings, "")
	updated := registry.applyMemoryPrompt(memoryPromptRequest(), "workbuddy", false)
	if len(updated.Messages) != 2 || updated.Messages[0].Text() != "You are X." {
		t.Fatalf("memory prompt injected while off: %+v", updated.Messages)
	}
}

func TestMemoryPromptAppendsByPlatformAndIsIdempotent(t *testing.T) {
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	settings.UpdateFrom(map[string]any{"memory_prompt_enabled": true})
	registry := NewRegistry(nil, settings, "")
	request := memoryPromptRequest()

	updated := registry.applyMemoryPrompt(request, "workbuddy", false)
	if len(updated.Messages) != 2 || updated.Messages[0].Role != contracts.RoleSystem {
		t.Fatalf("messages = %+v", updated.Messages)
	}
	content := updated.Messages[0].Text()
	if !strings.HasPrefix(content, "You are X.\n\n## 记忆维护\n") {
		t.Fatalf("system content prefix = %q", content[:40])
	}
	if !strings.Contains(content, ".workbuddy/memory") {
		t.Fatal("workbuddy block missing its paths")
	}
	if updated.Messages[1].Text() != "hello" {
		t.Fatalf("user message changed: %q", updated.Messages[1].Text())
	}
	if request.Messages[0].Text() != "You are X." {
		t.Fatal("input request was mutated")
	}

	twice := registry.applyMemoryPrompt(updated, "workbuddy", false)
	if twice.Messages[0].Text() != content {
		t.Fatal("second pass stacked a duplicate block")
	}
	if strings.Count(twice.Messages[0].Text(), "## 记忆维护") != 1 {
		t.Fatalf("memory heading count = %d", strings.Count(twice.Messages[0].Text(), "## 记忆维护"))
	}

	zcode := registry.applyMemoryPrompt(memoryPromptRequest(), "zcode", false)
	if !strings.Contains(zcode.Messages[0].Text(), "~/.zcode/AGENTS.md") {
		t.Fatalf("zcode block missing its path: %q", zcode.Messages[0].Text())
	}
	grok := registry.applyMemoryPrompt(memoryPromptRequest(), "grok", false)
	if grok.Messages[0].Text() != "You are X." {
		t.Fatalf("client without memory got a block: %q", grok.Messages[0].Text())
	}
}

func TestMemoryPromptHonoursSelectionAndSystemOverride(t *testing.T) {
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	settings.UpdateFrom(map[string]any{
		"memory_prompt_enabled":   true,
		"memory_prompt_platforms": "trae,zcode,cursor,qoder",
	})
	registry := NewRegistry(nil, settings, "")
	if got := registry.applyMemoryPrompt(memoryPromptRequest(), "workbuddy", false); got.Messages[0].Text() != "You are X." {
		t.Fatalf("unselected workbuddy got a block: %q", got.Messages[0].Text())
	}
	if got := registry.applyMemoryPrompt(memoryPromptRequest(), "zcode", false); !strings.Contains(got.Messages[0].Text(), "记忆维护") {
		t.Fatal("selected zcode got no block")
	}

	settings.UpdateFrom(map[string]any{"memory_system_file": "/opt/mem/PROFILE.md"})
	got := registry.applyMemoryPrompt(memoryPromptRequest(), "qoder", false)
	if !strings.Contains(got.Messages[0].Text(), "`/opt/mem/PROFILE.md`") {
		t.Fatalf("system override not rendered: %q", got.Messages[0].Text())
	}
}

func TestMemoryPromptExternalRoutesGetNeutralBlock(t *testing.T) {
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	settings.UpdateFrom(map[string]any{"memory_prompt_enabled": true})
	registry := NewRegistry(nil, settings, "")

	external := registry.applyMemoryPrompt(memoryPromptRequest(), "agnes", true)
	content := external.Messages[0].Text()
	if !strings.Contains(content, "## 记忆维护") || !strings.Contains(content, "AGENTS.md") {
		t.Fatalf("external route missing neutral block: %q", content)
	}
	if strings.Contains(content, ".workbuddy/memory") {
		t.Fatalf("neutral block named a concrete directory: %q", content)
	}

	// Explicit selection narrowed to agnes: nvidia is not selected.
	settings.UpdateFrom(map[string]any{"memory_prompt_platforms": "agnes"})
	if got := registry.applyMemoryPrompt(memoryPromptRequest(), "agnes", true); !strings.Contains(got.Messages[0].Text(), "记忆维护") {
		t.Fatal("selected external agnes got no block")
	}
	if got := registry.applyMemoryPrompt(memoryPromptRequest(), "nvidia", true); got.Messages[0].Text() != "You are X." {
		t.Fatalf("unselected external nvidia got a block: %q", got.Messages[0].Text())
	}
}

func TestMemoryBlocksSelectionOrder(t *testing.T) {
	now := time.Now()
	blocks := memoryBlocks(true, []string{"trae", "zcode", "cursor", "qoder"}, "", nil, now)
	got := []string{}
	for _, block := range blocks {
		got = append(got, strings.Join(block.platforms, "+"))
	}
	if strings.Join(got, ",") != "zcode,qoder" {
		t.Fatalf("platforms = %v", got)
	}

	limited := memoryBlocks(true, []string{"agnes"}, "", []string{"agnes", "nvidia"}, now)
	if len(limited) != 1 || strings.Join(limited[0].platforms, ",") != "agnes" {
		t.Fatalf("external selection = %+v", limited)
	}
	all := memoryBlocks(true, nil, "", []string{"agnes", "nvidia"}, now)
	if len(all) != 4 || strings.Join(all[3].platforms, ",") != "agnes,nvidia" {
		t.Fatalf("all blocks = %+v", all)
	}
	if memoryBlocks(false, nil, "", []string{"agnes"}, now) != nil {
		t.Fatal("disabled memory must yield no blocks")
	}
}

func TestMemoryPromptCollapsesSystemRows(t *testing.T) {
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	settings.UpdateFrom(map[string]any{"memory_prompt_enabled": true})
	registry := NewRegistry(nil, settings, "")
	sys1, sys2, user := "sys1", "sys2", "hi"
	request := contracts.CanonicalRequest{Model: "glm-5.3", Messages: []contracts.Message{
		{Role: contracts.RoleSystem, Content: &sys1},
		{Role: contracts.RoleSystem, Content: &sys2},
		{Role: contracts.RoleUser, Content: &user},
	}}
	updated := registry.applyMemoryPrompt(request, "workbuddy", false)
	systems := 0
	for _, message := range updated.Messages {
		if message.Role == contracts.RoleSystem {
			systems++
		}
	}
	if systems != 1 || len(updated.Messages) != 2 {
		t.Fatalf("system rows = %d, messages = %d", systems, len(updated.Messages))
	}
	if !strings.HasPrefix(updated.Messages[0].Text(), "sys1\n\nsys2\n\n## 记忆维护") {
		t.Fatalf("merged system = %q", updated.Messages[0].Text()[:60])
	}
}

func TestMemoryPromptWithoutSettingsLeavesRequestAlone(t *testing.T) {
	registry := NewRegistry(nil, nil, "")
	updated := registry.applyMemoryPrompt(memoryPromptRequest(), "workbuddy", false)
	if updated.Messages[0].Text() != "You are X." {
		t.Fatal("nil settings injected memory prompt")
	}
}
