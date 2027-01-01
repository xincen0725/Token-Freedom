package service

import (
	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/core/quotastats"
)

// WorkbuddyQuotaAccounts is the read-only account pool the console usage
// page's remaining-quota block reads (legacy console routes._workbuddy_pool:
// every workbuddy provider's live accounts, failure-tolerant). A provider
// that is switched off or platform-disabled contributes nothing, exactly like
// a missing client in the legacy clients map. The pool is built on demand
// through the same loader the forwarding path uses, so the accounts are the
// ones the next request would pick from.
func (r *Registry) WorkbuddyQuotaAccounts() []quotastats.Account {
	out := []quotastats.Account{}
	if r == nil {
		return out
	}
	r.mu.RLock()
	config := append([]providers.ProviderConfig{}, r.Config...)
	r.mu.RUnlock()
	for _, provider := range config {
		if provider.Platform != "workbuddy" || !provider.Enabled {
			continue
		}
		if !r.PlatformEnabled(provider.Platform) {
			continue
		}
		pool := poolFor(r, provider)
		if pool == nil {
			continue
		}
		pool.mu.Lock()
		accounts := append([]workbuddy.AccountFields{}, pool.accounts...)
		pool.mu.Unlock()
		for _, account := range accounts {
			out = append(out, quotastats.Account{
				UID:            account.UID,
				Label:          account.Label,
				Nickname:       account.Nickname,
				DisabledReason: account.DisabledReason,
				CooldownUntil:  account.CooldownUntil,
				RefreshRevoked: account.RefreshRevoked,
				ModelQuota:     account.ModelQuota,
			})
		}
	}
	return out
}
