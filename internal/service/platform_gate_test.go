package service

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
)

// platformRegistry builds a registry whose single provider answers for one
// platform, with the shared Settings store the operator switches through.
func platformRegistry(t *testing.T, platform string) (*Registry, *runtimesettings.Settings) {
	t.Helper()
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	registry := NewRegistry(nil, settings, "")
	providerWithClient(t, registry, platform+"-1", platform+"-*", []string{"k1"},
		&statusTransport{status: 200, body: []byte("data: [DONE]\n\n")})
	registry.Config[0].Platform = platform
	return registry, settings
}

func TestDisabledPlatformGatesResolutionAndPreflight(t *testing.T) {
	registry, settings := platformRegistry(t, "workbuddy")

	if provider, _ := registry.Resolve("workbuddy-1"); provider == nil {
		t.Fatal("enabled platform did not resolve")
	}
	if refusal := registry.Preflight("workbuddy-1"); refusal != nil {
		t.Fatalf("enabled platform preflight = %+v", refusal)
	}

	settings.SetPlatformEnabled("workbuddy", false)

	if provider, _ := registry.Resolve("workbuddy-1"); provider != nil {
		t.Fatalf("disabled platform still resolved: %+v", provider)
	}
	refusal := registry.Preflight("workbuddy-1")
	if refusal == nil || refusal.Status != 400 || refusal.Code != "platform_disabled" {
		t.Fatalf("preflight = %+v, want 400 platform_disabled", refusal)
	}
	if !strings.Contains(refusal.Message, "workbuddy") || !strings.Contains(refusal.Message, "设置 → 平台开关") {
		t.Fatalf("message = %q", refusal.Message)
	}
	resolution := registry.ResolutionError("workbuddy-1")
	if resolution == nil || resolution.Status != 400 || resolution.Code != "platform_disabled" {
		t.Fatalf("resolution = %+v", resolution)
	}
	if provider, _, forwardRefusal := registry.resolveForForward("workbuddy-1"); provider != nil || forwardRefusal != nil {
		t.Fatalf("resolveForForward = %+v %+v", provider, forwardRefusal)
	}

	settings.SetPlatformEnabled("workbuddy", true)
	if provider, _ := registry.Resolve("workbuddy-1"); provider == nil {
		t.Fatal("platform did not resolve after switching back on")
	}
	if refusal := registry.Preflight("workbuddy-1"); refusal != nil {
		t.Fatalf("preflight after re-enable = %+v", refusal)
	}
}

func TestDisabledPlatformDoesNotShadowAnEnabledSibling(t *testing.T) {
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	registry := NewRegistry(nil, settings, "")
	providerWithClient(t, registry, "grok-1", "shared-*", []string{"k1"},
		&statusTransport{status: 200, body: []byte("data: [DONE]\n\n")})
	providerWithClient(t, registry, "workbuddy-1", "shared-*", []string{"k2"},
		&statusTransport{status: 200, body: []byte("data: [DONE]\n\n")})
	registry.Config[0].Platform = "grok"
	registry.Config[1].Platform = "workbuddy"

	settings.SetPlatformEnabled("grok", false)

	provider, _ := registry.Resolve("shared-1")
	if provider == nil || provider.Platform != "workbuddy" {
		t.Fatalf("resolved %+v, want workbuddy", provider)
	}
	if refusal := registry.Preflight("shared-1"); refusal != nil {
		t.Fatalf("preflight = %+v, want nil", refusal)
	}

	settings.SetPlatformEnabled("workbuddy", false)
	refusal := registry.Preflight("shared-1")
	if refusal == nil || refusal.Status != 400 || refusal.Code != "platform_disabled" {
		t.Fatalf("all platforms off = %+v", refusal)
	}
	if !strings.Contains(refusal.Message, "workbuddy") && !strings.Contains(refusal.Message, "grok") {
		t.Fatalf("platform name missing from message: %q", refusal.Message)
	}
}

func TestNilSettingsKeepsEveryPlatformOn(t *testing.T) {
	config := providers.ProviderConfig{
		ID: "wb-1", Platform: "workbuddy", Realm: "intl", Models: []string{"wb-*"}, Enabled: true,
	}
	config.Normalise()
	registry := NewRegistry([]providers.ProviderConfig{config}, nil, "")
	if !registry.PlatformEnabled("workbuddy") {
		t.Fatal("nil settings must keep platforms on")
	}
	if refusal := registry.Preflight("wb-1"); refusal != nil && refusal.Code == "platform_disabled" {
		t.Fatalf("nil settings refused: %+v", refusal)
	}
}
