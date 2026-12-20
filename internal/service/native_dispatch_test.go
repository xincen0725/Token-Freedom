package service

import (
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/providers"
)

func TestZcodeClientFromConfigLoadsAssetsAndToken(t *testing.T) {
	provider := providers.ProviderConfig{
		Platform: "zcode",
		Kind:     "zcode-native",
		BaseURL:  "https://zcode.z.ai",
		Models:   []string{"*"},
		// EnvAPIKeys reads api_key_env indirection at call time — the
		// only path through which the direct token arrives.
		APIKeyEnv: "TF_ZCODE_TOKEN",
	}
	t.Setenv("TF_ZCODE_TOKEN", "tok-direct")
	t.Setenv("TF_ZCODE_ASSET_DIR", "_internal/platform-assets")
	client := zcodeClientFromConfig(&provider)
	if client == nil {
		t.Fatal("no client")
	}
	if client.BaseURL != "https://zcode.z.ai" {
		t.Errorf("base url: %s", client.BaseURL)
	}
	if client.Account.Token != "tok-direct" {
		t.Errorf("token: %q", client.Account.Token)
	}
	if len(client.Sections) == 0 {
		t.Error("system sections did not load")
	}
	if len(client.Catalog) == 0 {
		t.Error("catalog did not load")
	}
}

// TestResolveKeepsZcodeNativeKind is the dispatch decision half: the
// registry must hand back the provider record with its kind intact so
// Forward can choose the direct path. The direct e2e itself lives in the
// zcode package's client_test (fake transport).
func TestResolveKeepsZcodeNativeKind(t *testing.T) {
	provider := providers.ProviderConfig{
		ID: "z1", Platform: "zcode", Kind: "zcode-native", Enabled: true, Models: []string{"*"},
	}
	provider.Normalise()
	registry := NewRegistry([]providers.ProviderConfig{provider}, nil, "")
	got, client := registry.Resolve("GLM-5.4")
	if got == nil {
		t.Fatal("no provider resolved")
	}
	if got.Kind != "zcode-native" {
		t.Errorf("kind: %s", got.Kind)
	}
	// No sidecar client is bootstrapped for native kinds — the direct
	// path does not need one; Start only wires enabled sidecars with
	// env keys. Resolve returning (provider, nil) is the signal to take
	// the direct branch.
	if client != nil {
		t.Errorf("native kinds must not fabricate a sidecar client: %v", client)
	}
}

// TestVibeCodeartsGrokResolveNativeKinds covers the three new native
// kinds: every one resolves to its provider record without a fabricated
// sidecar client.
func TestVibeCodeartsGrokResolveNativeKinds(t *testing.T) {
	for _, kind := range []string{"vibe-native", "codearts-native", "grok-native"} {
		provider := providers.ProviderConfig{
			ID: kind, Platform: kind[:len(kind)-len("-native")],
			Kind: kind, Enabled: true, Models: []string{"*"},
		}
		provider.Normalise()
		registry := NewRegistry([]providers.ProviderConfig{provider}, nil, "")
		got, client := registry.Resolve("any-model")
		if got == nil || got.Kind != kind {
			t.Errorf("%s: resolved %v", kind, got)
		}
		if client != nil {
			t.Errorf("%s must not fabricate a sidecar client", kind)
		}
	}
}

// TestVibeClientFromConfigLoadsTheBundlePins the TF_VIBE_BUNDLE path:
// id_token + tenant pair arrive as one JSON bundle.
func TestVibeClientFromConfigLoadsTheBundle(t *testing.T) {
	t.Setenv("TF_VIBE_BUNDLE", `{"id_token":"signed","org_id":"org-1","workspace_id":"ws-1"}`)
	provider := providers.ProviderConfig{Platform: "vibe", Kind: "vibe-native"}
	client := vibeClientFromConfig(&provider)
	if client == nil || client.Account.IDToken != "signed" ||
		client.Account.OrgID != "org-1" || client.Account.WorkspaceID != "ws-1" {
		t.Fatalf("account: %+v", client.Account)
	}
}

// TestCodeartsClientFromConfigLoadsTheAKSKBundle pins the
// TF_CODEARTS_BUNDLE path.
func TestCodeartsClientFromConfigLoadsTheAKSKBundle(t *testing.T) {
	t.Setenv("TF_CODEARTS_BUNDLE", `{"access_key":"ak","secret_key":"sk","security_token":"st"}`)
	provider := providers.ProviderConfig{Platform: "codearts", Kind: "codearts-native"}
	client := codeartsClientFromConfig(&provider)
	if client == nil || client.Account.AccessKey != "ak" ||
		client.Account.SecretKey != "sk" || client.Account.SecurityToken != "st" {
		t.Fatalf("account: %+v", client.Account)
	}
}
