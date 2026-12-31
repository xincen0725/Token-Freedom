package service

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
)

func imageTurnRequest(turns int) contracts.CanonicalRequest {
	messages := make([]contracts.Message, 0, turns*2)
	for index := 0; index < turns; index++ {
		text := fmt.Sprintf("turn %d", index)
		reply := fmt.Sprintf("ok %d", index)
		messages = append(messages,
			contracts.Message{
				Role:    contracts.RoleUser,
				Content: &text,
				Images:  []contracts.ImageRef{{URL: fmt.Sprintf("data:image/png;base64,AAAA%d", index)}},
			},
			contracts.Message{Role: contracts.RoleAssistant, Content: &reply},
		)
	}
	return contracts.CanonicalRequest{Model: "glm-5.3", Messages: messages}
}

func TestImageHistoryDropsImagesOutsideRetainedWindow(t *testing.T) {
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	if settings.ImageRetainLimit() != 2 {
		t.Fatalf("default retain limit = %d, want 2", settings.ImageRetainLimit())
	}
	registry := NewRegistry(nil, settings, "")
	request := imageTurnRequest(3)

	updated := registry.applyImageHistory(request)

	if len(updated.Messages[0].Images) != 0 || updated.Messages[0].Images != nil {
		t.Fatalf("first turn images = %#v, want nil", updated.Messages[0].Images)
	}
	if !strings.Contains(updated.Messages[0].Text(), "已按历史上文保留轮次省略") {
		t.Fatalf("first turn content = %q", updated.Messages[0].Text())
	}
	if len(updated.Messages[2].Images) != 1 || len(updated.Messages[4].Images) != 1 {
		t.Fatalf("retained turns lost images: %d %d", len(updated.Messages[2].Images), len(updated.Messages[4].Images))
	}
	if len(request.Messages[0].Images) != 1 || strings.Contains(request.Messages[0].Text(), "省略") {
		t.Fatal("input request was mutated")
	}
}

func TestImageHistoryDisabledOnZero(t *testing.T) {
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	settings.UpdateFrom(map[string]any{"image_retain_rounds": 0})
	registry := NewRegistry(nil, settings, "")
	updated := registry.applyImageHistory(imageTurnRequest(4))
	for index, message := range updated.Messages {
		if message.Role == contracts.RoleUser && len(message.Images) != 1 {
			t.Fatalf("user message %d lost image with switch off", index)
		}
		if strings.Contains(message.Text(), "已按历史上文保留轮次省略") {
			t.Fatalf("user message %d got dropped note", index)
		}
	}
}

func TestImageHistoryUsesConfiguredWindow(t *testing.T) {
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	settings.UpdateFrom(map[string]any{"image_retain_rounds": 1})
	registry := NewRegistry(nil, settings, "")
	updated := registry.applyImageHistory(imageTurnRequest(3))
	flags := []bool{
		len(updated.Messages[0].Images) > 0,
		len(updated.Messages[2].Images) > 0,
		len(updated.Messages[4].Images) > 0,
	}
	if flags[0] || flags[1] || !flags[2] {
		t.Fatalf("image flags = %v, want [false false true]", flags)
	}
}

func TestImageHistoryWithoutSettingsLeavesRequestAlone(t *testing.T) {
	registry := NewRegistry(nil, nil, "")
	request := imageTurnRequest(3)
	updated := registry.applyImageHistory(request)
	if len(updated.Messages[0].Images) != 1 {
		t.Fatal("nil settings must leave images untouched")
	}
}
