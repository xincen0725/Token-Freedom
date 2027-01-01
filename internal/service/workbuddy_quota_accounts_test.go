package service

import (
	"path/filepath"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
)

// WorkbuddyQuotaAccounts reads the enabled workbuddy providers' pools through
// the same loader the forwarding path uses; a switched-off provider, a
// platform off the deny-list and non-workbuddy providers contribute nothing.
func TestWorkbuddyQuotaAccountsExposeEnabledPoolsOnly(t *testing.T) {
	writeWorkbuddyStore(t)
	provider := workbuddyProvider("wb-intl")
	registry := NewRegistry([]providers.ProviderConfig{provider}, nil, "")

	// Before any forward, the pool is built on demand and the seeded account
	// store is read: acct-1 comes back.
	initial := registry.WorkbuddyQuotaAccounts()
	if len(initial) != 1 || initial[0].UID != "acct-1" {
		t.Fatalf("initial accounts = %#v", initial)
	}

	now := float64(1798776000)
	pool := poolFor(registry, provider)
	pool.mu.Lock()
	pool.accounts = []workbuddy.AccountFields{
		{UID: "uid-a", Nickname: "alice@example.com", Label: "", CooldownUntil: now + 60,
			ModelQuota: map[string]map[string]any{"glm-5.3-flash": {"percent": float64(100), "reset_at": now + 3600}}},
		{UID: "uid-b", Label: "bob@example.com", RefreshRevoked: true},
		{UID: "", Nickname: "no-uid"},
	}
	pool.mu.Unlock()

	accounts := registry.WorkbuddyQuotaAccounts()
	if len(accounts) != 3 {
		t.Fatalf("accounts = %d, want 3 (the reader copies the pool as-is; empty uids are build_quota's to skip)", len(accounts))
	}
	first := accounts[0]
	if first.UID != "uid-a" || first.Nickname != "alice@example.com" || first.CooldownUntil != now+60 {
		t.Fatalf("first account = %#v", first)
	}
	if first.ModelQuota["glm-5.3-flash"]["percent"] != float64(100) || first.ModelQuota["glm-5.3-flash"]["reset_at"] != now+3600 {
		t.Fatalf("model quota = %#v", first.ModelQuota)
	}
	if second := accounts[1]; second.UID != "uid-b" || second.Label != "bob@example.com" || !second.RefreshRevoked {
		t.Fatalf("second account = %#v", second)
	}
	// The returned rows are copies: mutating them does not touch the pool.
	accounts[0].UID = "changed"
	if again := registry.WorkbuddyQuotaAccounts(); again[0].UID != "uid-a" {
		t.Fatalf("pool was mutated through the returned slice: %#v", again[0])
	}

	// A provider switched off contributes nothing.
	disabled := provider
	disabled.Enabled = false
	if got := NewRegistry([]providers.ProviderConfig{disabled}, nil, "").WorkbuddyQuotaAccounts(); len(got) != 0 {
		t.Fatalf("disabled provider accounts = %#v", got)
	}
	// A non-workbuddy platform is ignored even when enabled.
	other := provider
	other.ID = "grok-main"
	other.Platform = "grok"
	if got := NewRegistry([]providers.ProviderConfig{other}, nil, "").WorkbuddyQuotaAccounts(); len(got) != 0 {
		t.Fatalf("non-workbuddy provider accounts = %#v", got)
	}
	// The platform deny-list hides the whole pool without touching the config.
	registry.Settings = runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	registry.Settings.SetPlatformEnabled("workbuddy", false)
	if got := registry.WorkbuddyQuotaAccounts(); len(got) != 0 {
		t.Fatalf("platform-disabled accounts = %#v", got)
	}
	registry.Settings.SetPlatformEnabled("workbuddy", true)
	if got := registry.WorkbuddyQuotaAccounts(); len(got) != 3 {
		t.Fatalf("re-enabled accounts = %d, want 3", len(got))
	}
	// A nil registry is an empty pool, never a panic.
	var nilRegistry *Registry
	if got := nilRegistry.WorkbuddyQuotaAccounts(); got == nil || len(got) != 0 {
		t.Fatalf("nil registry accounts = %#v", got)
	}
}
