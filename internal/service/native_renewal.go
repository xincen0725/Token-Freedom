package service

import (
	"os"
	"path/filepath"
	"sync"

	"github.com/xincen0725/token-freedom/internal/adapters/codearts"
	"github.com/xincen0725/token-freedom/internal/adapters/grok"
	"github.com/xincen0725/token-freedom/internal/adapters/vibe"
	"github.com/xincen0725/token-freedom/internal/core/providers"
)

// nativeRenewalPools holds the gateway-live credential state for the direct
// adapters whose tokens rotate: vibe (OIDC refresh) and codearts (STS DPoP
// refresh). One live account per provider id is kept in memory across turns
// so a rotation made by one turn is what the next turn sends; the renewer
// lives here too, so its per-account single-flight lock and discovery cache
// span the short-lived per-turn Client values.
type nativeRenewalPools struct {
	mu      sync.Mutex
	vibe    map[string]*vibeLive
	codeart map[string]*codeartsLive
	grok    map[string]*grokLive
}

type vibeLive struct {
	account  vibe.Account
	renewer  *vibe.Renewer
	storeDir string // "" = no on-disk owner: rotation stays in memory
}

type codeartsLive struct {
	account   codearts.Account
	renewer   *codearts.Renewer
	stateFile string // "" = no on-disk owner
}

// grokLive is the gateway-live grok login: one Account mutated in place by
// renewals under its own refresh lock, plus the shared state pool that
// adoption reloads and rotations are written back to.
type grokLive struct {
	account  *grok.Account
	pool     *grok.Pool
	exchange grok.TokenExchanger
}

var (
	nativePoolsMu sync.Mutex
	nativePools   = map[*Registry]*nativeRenewalPools{}

	// VibeRenewTransport overrides the production OIDC transport for one
	// provider id (tests and an in-process issuer). Nil keeps real HTTP.
	VibeRenewTransport = map[string]vibe.Transport{}
	// CodeartsRenewTransport overrides the production STS transport for one
	// provider id. Nil keeps real HTTP.
	CodeartsRenewTransport = map[string]codearts.Transport{}
	// GrokRenewExchanger overrides the production OAuth refresh exchange for
	// one provider id (tests and an in-process issuer). Nil keeps real HTTP
	// to OIDCTokenURL through the account's own exit.
	GrokRenewExchanger = map[string]grok.TokenExchanger{}
)

// grokExchangerFunc adapts a closure to grok.TokenExchanger.
type grokExchangerFunc func(form map[string]string) (*grok.ExchangeResult, error)

func (f grokExchangerFunc) Exchange(form map[string]string) (*grok.ExchangeResult, error) {
	return f(form)
}

func (r *Registry) renewalPools() *nativeRenewalPools {
	nativePoolsMu.Lock()
	defer nativePoolsMu.Unlock()
	pools := nativePools[r]
	if pools == nil {
		pools = &nativeRenewalPools{vibe: map[string]*vibeLive{}, codeart: map[string]*codeartsLive{}, grok: map[string]*grokLive{}}
		nativePools[r] = pools
	}
	return pools
}

// ResetNativeRenewalPools drops the per-registry live accounts and renewers.
func ResetNativeRenewalPools() {
	nativePoolsMu.Lock()
	nativePools = map[*Registry]*nativeRenewalPools{}
	nativePoolsMu.Unlock()
}

// vibeAccountSource resolves where a vibe pool can be loaded from:
// TF_VIBE_ACCOUNTS (file or directory), else provider.account_file. Empty
// means only the TF_VIBE_BUNDLE credential exists and there is no store.
func vibeAccountSource(provider *providers.ProviderConfig) string {
	if path := os.Getenv("TF_VIBE_ACCOUNTS"); path != "" {
		return path
	}
	return provider.AccountFile
}

// codeartsAccountSource resolves the codearts state file: TF_CODEARTS_STATE,
// else provider.account_file. Empty means bundle-only credentials.
func codeartsAccountSource(provider *providers.ProviderConfig) string {
	if path := os.Getenv("TF_CODEARTS_STATE"); path != "" {
		return path
	}
	return provider.AccountFile
}

// attachVibeRenewal wires the shared live account and renewer onto a
// per-turn client. The bundle credential (TF_VIBE_BUNDLE) is used when no
// account file is configured or the file holds nothing usable; a file-backed
// account persists every rotation back to its directory atomically.
func (r *Registry) attachVibeRenewal(client *vibe.Client, provider *providers.ProviderConfig) {
	live := r.vibeLive(provider)
	if live == nil {
		return
	}
	client.Live = &live.account
	client.Renewer = live.renewer
}

func (r *Registry) vibeLive(provider *providers.ProviderConfig) *vibeLive {
	pools := r.renewalPools()
	pools.mu.Lock()
	defer pools.mu.Unlock()
	if live, ok := pools.vibe[provider.ID]; ok {
		return live
	}
	live := &vibeLive{}
	source := vibeAccountSource(provider)
	if source != "" {
		for _, loaded := range vibe.LoadAccounts(source) {
			if loaded.Enabled {
				live.account = loaded
				if info, err := os.Stat(source); err == nil {
					if info.IsDir() {
						live.storeDir = source
					} else {
						live.storeDir = filepath.Dir(source)
					}
				}
				break
			}
		}
	}
	if live.storeDir == "" {
		// Bundle-only credential: no owned store to renew against, so the
		// client stays a single-shot sender (the bundle is a smoke path).
		return nil
	}
	live.renewer = &vibe.Renewer{Transport: VibeRenewTransport[provider.ID]}
	dir := live.storeDir
	live.renewer.Persist = func(account vibe.Account) error {
		return vibe.SaveAccount(dir, account)
	}
	pools.vibe[provider.ID] = live
	return live
}

// attachCodeartsRenewal wires the shared live account and STS renewer onto
// a per-turn client. A file-backed account persists each successful
// rotation (new AK/SK/ST, expiry, rotated refresh token, cleared verdict)
// into the state file, leaving sibling rows intact.
func (r *Registry) attachCodeartsRenewal(client *codearts.Client, provider *providers.ProviderConfig) {
	live := r.codeartsLive(provider)
	if live == nil {
		return
	}
	client.Live = &live.account
	client.Renewer = live.renewer
}

func (r *Registry) codeartsLive(provider *providers.ProviderConfig) *codeartsLive {
	pools := r.renewalPools()
	pools.mu.Lock()
	defer pools.mu.Unlock()
	if live, ok := pools.codeart[provider.ID]; ok {
		return live
	}
	live := &codeartsLive{}
	source := codeartsAccountSource(provider)
	if source != "" {
		path := codearts.StatePath(source)
		if _, err := os.Stat(path); err == nil {
			for _, loaded := range codearts.LoadState(source) {
				if loaded.Enabled {
					live.account = *loaded
					live.stateFile = path
					break
				}
			}
		}
	}
	if live.stateFile == "" {
		// Bundle-only credential: no owned state file, single-shot sender.
		return nil
	}
	live.renewer = &codearts.Renewer{Transport: CodeartsRenewTransport[provider.ID]}
	path := live.stateFile
	live.renewer.Persist = func(account *codearts.Account) {
		_ = codearts.PersistAccount(path, account)
	}
	pools.codeart[provider.ID] = live
	return live
}

// attachGrokRenewal wires the shared live login, pool and exchanger onto a
// per-turn grok client. Only a login loaded from an owned state file is
// renewable; the TF_GROK_BUNDLE smoke credential (and an absent/empty
// state file) stays a single-shot sender.
func (r *Registry) attachGrokRenewal(client *grok.Client, provider *providers.ProviderConfig) {
	live := r.grokLive(provider)
	if live == nil {
		return
	}
	client.Live = live.account
	client.Pool = live.pool
	client.Exchange = live.exchange
}

func (r *Registry) grokLive(provider *providers.ProviderConfig) *grokLive {
	pools := r.renewalPools()
	pools.mu.Lock()
	defer pools.mu.Unlock()
	if live, ok := pools.grok[provider.ID]; ok {
		return live
	}
	statePath := grok.StatePath(provider.AccountFile)
	if _, err := os.Stat(statePath); err != nil {
		return nil
	}
	pool := grok.NewPool(statePath)
	rows := pool.Accounts()
	chosen := -1
	for index := range rows {
		status := grok.StatusOf(&rows[index])
		if status == "ready" || status == "quota" {
			chosen = index
			break
		}
	}
	if chosen < 0 {
		return nil
	}
	live := &grokLive{pool: pool}
	account := rows[chosen]
	live.account = &account
	if injected, ok := GrokRenewExchanger[provider.ID]; ok && injected != nil {
		live.exchange = injected
	} else {
		live.exchange = grokExchangerFunc(func(form map[string]string) (*grok.ExchangeResult, error) {
			proxy := live.account.Snapshot().Proxy
			return (&grok.HTTPExchanger{Proxy: proxy}).Exchange(form)
		})
	}
	pools.grok[provider.ID] = live
	return live
}
