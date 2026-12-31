package service

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
)

func outputListing(count int) string {
	rows := []string{fmt.Sprintf("total %d", count*4096)}
	rows = append(rows,
		"drwxr-xr-x  2 u u  4096 Jan  5 10:00 src",
		"drwxr-xr-x  9 u u  4096 Jan  5 10:00 .git",
	)
	for index := 0; index < count; index++ {
		rows = append(rows, fmt.Sprintf("-rw-r--r--  1 u u  4096 Jan  5 10:00 file%02d.py", index))
	}
	return strings.Join(rows, "\n")
}

func toolOutputRequest(toolContents ...string) contracts.CanonicalRequest {
	user := "hi"
	messages := []contracts.Message{{Role: contracts.RoleUser, Content: &user}}
	for index, content := range toolContents {
		text := content
		messages = append(messages, contracts.Message{
			Role: contracts.RoleTool, Content: &text, ToolCallID: fmt.Sprintf("c%d", index),
		})
	}
	return contracts.CanonicalRequest{Model: "glm-5.3", Messages: messages}
}

func TestToolOutputCompressesOldListingHistory(t *testing.T) {
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	registry := NewRegistry(nil, settings, "")
	listing := outputListing(60)
	request := toolOutputRequest(listing, listing)

	updated := registry.applyToolOutput(request)

	for _, index := range []int{1, 2} {
		content := updated.Messages[index].Text()
		if !strings.Contains(content, "Summary:") {
			t.Fatalf("tool result %d not compressed: %q", index, content[:80])
		}
	}
	if !strings.Contains(request.Messages[1].Text(), "file00.py") || strings.Contains(request.Messages[1].Text(), "Summary:") {
		t.Fatal("input request was mutated")
	}
}

func TestToolOutputCompressSwitchOffLeavesContentsAlone(t *testing.T) {
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	settings.UpdateFrom(map[string]any{"tool_output_compress_enabled": false})
	registry := NewRegistry(nil, settings, "")
	listing := outputListing(60)
	updated := registry.applyToolOutput(toolOutputRequest(listing))
	if updated.Messages[1].Text() != listing {
		t.Fatal("compress switch off but content changed")
	}
}

func TestToolOutputArchiveMovesOldestLargeResult(t *testing.T) {
	stateDir := t.TempDir()
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	registry := NewRegistry(nil, settings, stateDir)
	big := strings.Repeat("x", 50000)
	request := toolOutputRequest(big, big, big, big, big, big)

	updated := registry.applyToolOutput(request)

	first := updated.Messages[1].Text()
	if !strings.HasPrefix(first, "[archived]") || !strings.Contains(first, "tool_archive") {
		t.Fatalf("oldest result not archived: %q", first[:80])
	}
	for index := 2; index <= 6; index++ {
		if len(updated.Messages[index].Text()) != 50000 {
			t.Fatalf("recent result %d changed", index)
		}
	}
	dir := filepath.Join(stateDir, "tool_archive", time.Now().Format("2006-01-02"))
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("archive files = %d err=%v", len(entries), err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	if err != nil || string(raw) != big {
		t.Fatal("archived bytes not readable")
	}
}

func TestToolOutputArchiveSwitchOffWritesNothing(t *testing.T) {
	stateDir := t.TempDir()
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	settings.UpdateFrom(map[string]any{"tool_output_archive_enabled": false})
	registry := NewRegistry(nil, settings, stateDir)
	big := strings.Repeat("x", 50000)
	updated := registry.applyToolOutput(toolOutputRequest(big, big, big, big, big, big))
	if strings.Contains(updated.Messages[1].Text(), "[archived]") {
		t.Fatal("archive switch off but result archived")
	}
	if _, err := os.Stat(filepath.Join(stateDir, "tool_archive")); !os.IsNotExist(err) {
		t.Fatal("archive directory created with switch off")
	}
}

func TestToolOutputWithoutSettingsLeavesRequestAlone(t *testing.T) {
	registry := NewRegistry(nil, nil, "")
	listing := outputListing(60)
	updated := registry.applyToolOutput(toolOutputRequest(listing))
	if updated.Messages[1].Text() != listing {
		t.Fatal("nil settings changed tool output")
	}
}
