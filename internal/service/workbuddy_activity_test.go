package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"context"
	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
)

func TestWorkbuddyTestModelFromSettings(t *testing.T) {
	writeWorkbuddyStore(t)
	ResetWorkbuddyPools()
	transport := &fakeChatTransport{body: []byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n")}
	WorkbuddyChatTransport["wb-test"] = transport
	t.Cleanup(func() { delete(WorkbuddyChatTransport, "wb-test"); ResetWorkbuddyPools() })

	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	settings.UpdateFrom(map[string]any{"workbuddy_test_model": "hy3-test"})
	provider := workbuddyProvider("wb-test")
	provider.Models = []string{"glm-5.3"}
	registry := NewRegistry([]providers.ProviderConfig{provider}, settings, t.TempDir())

	// Unknown account.
	missing := registry.TestWorkbuddyAccount("wb-test", "nobody", "")
	if ok, _ := missing["ok"].(bool); ok {
		t.Fatalf("missing account should not pass: %+v", missing)
	}

	// workbuddy_test_model used when payload model empty.
	result := registry.TestWorkbuddyAccount("wb-test", "acct-1", "")
	if ok, _ := result["ok"].(bool); !ok {
		t.Fatalf("probe failed: %+v", result)
	}
	if result["model"] != "hy3-test" || result["preview"] != "ok" || result["message"] != "出词正常" {
		t.Fatalf("result = %+v", result)
	}
	if !strings.Contains(transport.last, `"model":"hy3-test"`) {
		t.Fatalf("upstream model = %s, want hy3-test", transport.last)
	}
}

func TestWorkbuddyActivityRunnerIntegratesWithSettingsAndLog(t *testing.T) {
	dir := writeWorkbuddyStore(t)
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	settings.UpdateFrom(map[string]any{"daily_activity_enabled": true})
	provider := workbuddyProvider("wb-act")
	registry := NewRegistry([]providers.ProviderConfig{provider}, settings, t.TempDir())

	runner := registry.WorkbuddyActivityRunner("wb-act")
	if !runner.PlatformEnabled() {
		t.Fatal("workbuddy platform should be enabled")
	}
	runner.Now = func() time.Time { return time.Date(2026, 12, 31, 2, 0, 0, 0, time.Local) }
	called := 0
	runner.RunAccount = func(account workbuddy.ActivityAccount, prompt, model string, wait float64) map[string]any {
		called++
		return map[string]any{"ok": true, "status": "completed", "chunks": 1}
	}
	runner.ActivityTick(t.Context())
	if called == 0 {
		t.Fatal("tick did not run ready intl accounts from the store")
	}
	_ = dir
	_ = os.ErrNotExist
}

func TestStartWorkbuddyActivityIsIdempotent(t *testing.T) {
	writeWorkbuddyStore(t)
	provider := workbuddyProvider("wb-start")
	registry := NewRegistry([]providers.ProviderConfig{provider}, runtimesettings.New(filepath.Join(t.TempDir(), "s.json")), t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	registry.StartWorkbuddyActivity(ctx, "wb-start")
	registry.StartWorkbuddyActivity(ctx, "wb-start")
	registry.StopWorkbuddyActivity("wb-start")
	wbActivityRunnersMu.Lock()
	_, running := wbActivityStarted["wb-start"]
	wbActivityRunnersMu.Unlock()
	if running {
		t.Fatal("StopWorkbuddyActivity did not clear the loop handle")
	}
}
