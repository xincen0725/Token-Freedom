package service

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/loopguard"
	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
)

func loopingChatRequest(rounds int) contracts.CanonicalRequest {
	user := "审查这个项目并写报告"
	alpha := "alpha"
	messages := []contracts.Message{{Role: contracts.RoleUser, Content: &user}}
	for index := 0; index < rounds; index++ {
		callID := fmt.Sprintf("call_%d", index)
		arguments := `{"file_path":"a.ts"}`
		content := alpha
		messages = append(messages,
			contracts.Message{
				Role: contracts.RoleAssistant,
				ToolCalls: []contracts.ToolCall{{
					ID: callID, Type: "function",
					Function: contracts.FunctionCall{Name: "read", Arguments: arguments},
				}},
			},
			contracts.Message{Role: contracts.RoleTool, Content: &content, ToolCallID: callID},
		)
	}
	return contracts.CanonicalRequest{Model: "glm-5.3", Messages: messages}
}

func TestLoopGuardAppendsNudgeToLastToolResult(t *testing.T) {
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	registry := NewRegistry(nil, settings, "")
	request := loopingChatRequest(3)

	updated := registry.applyLoopGuard(request)

	last := updated.Messages[len(updated.Messages)-1]
	if !strings.Contains(last.Text(), loopguard.Marker) {
		t.Fatalf("last message = %q, want nudge", last.Text())
	}
	if !strings.HasPrefix(last.Text(), "alpha") {
		t.Fatalf("last message lost its original content: %q", last.Text())
	}
	if updated.Messages[2].Text() != "alpha" || updated.Messages[4].Text() != "alpha" {
		t.Fatal("earlier tool results were rewritten")
	}
	if request.Messages[len(request.Messages)-1].Text() != "alpha" {
		t.Fatal("input canonical request was mutated")
	}
}

func TestLoopGuardDisablesOnZeroRepeat(t *testing.T) {
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	registry := NewRegistry(nil, settings, "")
	settings.UpdateFrom(map[string]any{"loop_guard_repeat": 0})

	updated := registry.applyLoopGuard(loopingChatRequest(3))
	if got := updated.Messages[len(updated.Messages)-1].Text(); got != "alpha" {
		t.Fatalf("last message = %q, guard should be off", got)
	}
}

func TestLoopGuardUsesConfiguredRepeatThreshold(t *testing.T) {
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	registry := NewRegistry(nil, settings, "")
	settings.UpdateFrom(map[string]any{"loop_guard_repeat": 4})

	untouched := registry.applyLoopGuard(loopingChatRequest(3))
	if got := untouched.Messages[len(untouched.Messages)-1].Text(); got != "alpha" {
		t.Fatalf("three rounds at repeat=4 were nudged: %q", got)
	}
	nudged := registry.applyLoopGuard(loopingChatRequest(4))
	if got := nudged.Messages[len(nudged.Messages)-1].Text(); !strings.Contains(got, loopguard.Marker) {
		t.Fatalf("four rounds at repeat=4 were not nudged: %q", got)
	}
}

func TestLoopGuardWithoutSettingsLeavesRequestAlone(t *testing.T) {
	registry := NewRegistry(nil, nil, "")
	request := loopingChatRequest(3)
	updated := registry.applyLoopGuard(request)
	if updated.Messages[len(updated.Messages)-1].Text() != "alpha" {
		t.Fatal("nil settings must leave the request untouched")
	}
	if loopguard.DefaultWindow != 20 || loopguard.DefaultRepeat != 3 {
		t.Fatalf("defaults drifted: window=%d repeat=%d", loopguard.DefaultWindow, loopguard.DefaultRepeat)
	}
}
