package service

import (
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/xincen0725/token-freedom/internal/adapters/codearts"
	"github.com/xincen0725/token-freedom/internal/adapters/grok"
	"github.com/xincen0725/token-freedom/internal/adapters/vibe"
	"github.com/xincen0725/token-freedom/internal/core/guards"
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

// grokLive is the gateway-live grok pool: the state pool loaded once per
// provider id and the dispatcher that rotates over its live rows (renewals
// mutate a row in place under its refresh lock and write the rotation back
// through the pool; a quota wall parks the row on disk and in the shared
// guard store).
type grokLive struct {
	dispatcher *grok.PoolDispatcher
	quota      *guards.QuotaState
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
	// GrokPoolWait replaces the per-account RPM gate sleeper on every grok
	// dispatcher built afterwards; nil sleeps the real interval. Tests inject
	// a recorder so pacing costs no wall time.
	GrokPoolWait func(seconds float64)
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

// grokDispatcher returns the gateway-live dispatcher for a grok provider, or
// nil when no state file exists at all (the TF_GROK_BUNDLE smoke credential
// is then a single-shot sender). A state file that exists but holds no
// usable row still yields a dispatcher: every turn answers the pool refusal
// (503 no_capacity, or 429 quota_exhausted while every row is walled)
// instead of silently falling back to the bundle.
func (r *Registry) grokDispatcher(provider *providers.ProviderConfig) *grok.PoolDispatcher {
	live := r.grokLive(provider)
	if live == nil {
		return nil
	}
	return live.dispatcher
}

// grokGuardsPath resolves the shared guard store: the registry's own state
// dir (TF_STATE_DIR in main), else APIHUB_STATE_DIR/guards.json, else
// APIHUB_DATA_DIR/state/guards.json. Empty means no owned directory: the
// store then lives in memory only and never writes into the checkout.
func grokGuardsPath(stateDir string) string {
	if stateDir != "" {
		return filepath.Join(stateDir, "guards.json")
	}
	if dir := os.Getenv("APIHUB_STATE_DIR"); dir != "" {
		return filepath.Join(dir, "guards.json")
	}
	if dir := os.Getenv("APIHUB_DATA_DIR"); dir != "" {
		return filepath.Join(dir, "state", "guards.json")
	}
	return ""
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
	platform := provider.Platform
	if platform == "" {
		platform = "grok"
	}
	ttl := map[string]float64{}
	if provider.QuotaTTLSeconds > 0 {
		ttl[platform] = provider.QuotaTTLSeconds
	}
	quota := guards.NewQuotaState(grokGuardsPath(r.StateDir), ttl)
	dispatcher := grok.NewPoolDispatcher(pool)
	dispatcher.Policy = grok.PoolPolicy{Platform: provider.Platform, Realm: provider.Realm, MaxRPM: provider.MaxRPM}
	dispatcher.Quota = quota
	if GrokPoolWait != nil {
		dispatcher.Wait = GrokPoolWait
	}
	if injected, ok := GrokRenewExchanger[provider.ID]; ok && injected != nil {
		dispatcher.Exchange = injected
	} else {
		// Production refresh exits through the picked account's own proxy
		// (legacy _exit_for: the account's proxy, else a sibling's, else the
		// provider's).
		dispatcher.ExchangerFor = func(account *grok.Account) grok.TokenExchanger {
			return grokExchangerFunc(func(form map[string]string) (*grok.ExchangeResult, error) {
				return (&grok.HTTPExchanger{Proxy: account.Snapshot().Proxy}).Exchange(form)
			})
		}
	}
	live := &grokLive{dispatcher: dispatcher, quota: quota}
	pools.grok[provider.ID] = live
	return live
}

// grokPoolRefusal turns the dispatcher's pool refusals into the route-level
// refusal the HTTP layer renders with their own status, envelope words and
// Retry-After (legacy GrokNativeClient._pick raising errors.QuotaExhausted /
// errors.NoCapacity straight through resilient_stream, which never retries
// or cools a provider on them):
//   - every ready account walled: 429 quota_exhausted rate_limit_error with
//     Retry-After = seconds until the earliest park lapses;
//   - no ready account at all: 503 no_capacity server_error, no Retry-After.
//
// Any other error passes through untouched.
func grokPoolRefusal(providerID string, err error) error {
	var wall *grok.QuotaExhausted
	if errors.As(err, &wall) {
		refusal := &RefusalError{
			Status: 429, Code: "quota_exhausted", Type: "rate_limit_error",
			Message: wall.Error(), ProviderID: providerID,
		}
		if wall.RetryAfter > 0 {
			wait := wall.RetryAfter
			refusal.RetryAfter = &wait
		}
		return refusal
	}
	var noCapacity *grok.NoCapacityError
	if errors.As(err, &noCapacity) {
		return &RefusalError{
			Status: 503, Code: "no_capacity", Type: "server_error",
			Message: noCapacity.Error(), ProviderID: providerID,
		}
	}
	return err
}
