package service

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/codearts"
	"github.com/xincen0725/token-freedom/internal/adapters/grok"
	"github.com/xincen0725/token-freedom/internal/adapters/vibe"
	"github.com/xincen0725/token-freedom/internal/core/egress"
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
	// codeartSeats is the per-account concurrency table for the bundle
	// (state-file-less) codearts sender: the legacy client owns one _seats
	// table whether or not a state file exists, so the bundle path shares a
	// per-provider table too. Pool seats live on the PoolDispatcher.
	codeartSeats map[string]*codearts.Seats
}

type vibeLive struct {
	account  vibe.Account
	renewer  *vibe.Renewer
	storeDir string // "" = no on-disk owner: rotation stays in memory
}

// codeartsLive is the gateway-live codearts pool: the account rows loaded
// once per provider id from the owned state file and the dispatcher that
// rotates over them. A credit wall parks a row on its doubling ladder (in
// memory and on disk) and the same turn rotates to a sibling; a served turn
// clears the ladder.
type codeartsLive struct {
	dispatcher *codearts.PoolDispatcher
	quota      *guards.QuotaState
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

// GrokEgress is the process-wide exit pool every grok client resolves its
// accounts' exits through (legacy app.py's single EgressPool: config
// [[egress]] tables first, then the runtime slots of egress_slots.json).
// main builds it once from the providers file and the state dir; nil means
// no pool is wired and an account leaves through its inline proxy only.
var GrokEgress *egress.Pool

// attachGrokExits fills the provider-level exit declaration and the process
// exit pool on a grok client (chat or renewal).
func attachGrokExits(client *grok.Client, provider *providers.ProviderConfig) {
	if provider != nil {
		client.ProviderProxy = provider.Proxy
		client.ProviderEgressID = provider.EgressID
	}
	client.Egress = GrokEgress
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
	// to OIDCTokenURL through the account's exit (_exit_for: own proxy, a
	// sibling's, then the provider's inline/slot/first-live-slot).
	GrokRenewExchanger = map[string]grok.TokenExchanger{}
	// GrokPoolWait replaces the per-account RPM gate sleeper on every grok
	// dispatcher built afterwards; nil sleeps the real interval. Tests inject
	// a recorder so pacing costs no wall time.
	GrokPoolWait func(seconds float64)
	// CodeartsSeatWait overrides the per-account concurrency seat wait on
	// every codearts sender built afterwards (both the state-file pool and
	// the bundle sender); zero keeps SeatWaitSeconds. Tests shrink it so a
	// saturated account answers PoolBusy without waiting five real seconds.
	CodeartsSeatWait time.Duration
)

// codeartsSeatWait is the seat wait a newly built codearts sender gets.
func codeartsSeatWait() time.Duration {
	if CodeartsSeatWait > 0 {
		return CodeartsSeatWait
	}
	return time.Duration(codearts.SeatWaitSeconds * float64(time.Second))
}

// codeartsBundleSeats returns the shared seat table for one provider's
// bundle credential, creating it once.
func (r *Registry) codeartsBundleSeats(providerID string) *codearts.Seats {
	pools := r.renewalPools()
	pools.mu.Lock()
	defer pools.mu.Unlock()
	seats, ok := pools.codeartSeats[providerID]
	if !ok {
		seats = codearts.NewSeats()
		pools.codeartSeats[providerID] = seats
	}
	return seats
}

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
		pools = &nativeRenewalPools{vibe: map[string]*vibeLive{}, codeart: map[string]*codeartsLive{}, grok: map[string]*grokLive{}, codeartSeats: map[string]*codearts.Seats{}}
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

// CodeartsDispatcherForTest exposes the pool dispatcher (or nil) for
// external-package tests; production callers go through codeartsDispatcher.
func (r *Registry) CodeartsDispatcherForTest(provider *providers.ProviderConfig) *codearts.PoolDispatcher {
	return r.codeartsDispatcher(provider)
}

// CodeartsBundleSeatsForTest exposes the bundle seat table for
// external-package tests.
func (r *Registry) CodeartsBundleSeatsForTest(providerID string) *codearts.Seats {
	return r.codeartsBundleSeats(providerID)
}

// codeartsDispatcher returns the gateway-live pool dispatcher for a codearts
// provider, or nil when no owned state file exists at all (the
// TF_CODEARTS_BUNDLE smoke credential is then a single-shot sender with no
// renewal and no rotation). A state file that exists but holds no usable row
// still yields a dispatcher: every turn answers the pool refusal
// (503 no_capacity) instead of silently falling back to the bundle.
func (r *Registry) codeartsDispatcher(provider *providers.ProviderConfig) *codearts.PoolDispatcher {
	live := r.codeartsLive(provider)
	if live == nil {
		return nil
	}
	return live.dispatcher
}

// codeartsLive builds (once per provider id) the codearts pool: every row of
// the state file is adopted as a live account, sharing one Renewer whose
// per-account lock serialises token rotation, credit parking and reads. Both
// renewal and credit parking persist through PersistAccount (atomic upsert of
// one row, siblings and their credit stamps intact).
func (r *Registry) codeartsLive(provider *providers.ProviderConfig) *codeartsLive {
	pools := r.renewalPools()
	pools.mu.Lock()
	defer pools.mu.Unlock()
	if live, ok := pools.codeart[provider.ID]; ok {
		return live
	}
	source := codeartsAccountSource(provider)
	if source == "" {
		return nil
	}
	path := codearts.StatePath(source)
	if _, err := os.Stat(path); err != nil {
		return nil
	}
	platform := provider.Platform
	if platform == "" {
		platform = "codearts"
	}
	ttl := map[string]float64{}
	if provider.QuotaTTLSeconds > 0 {
		ttl[platform] = provider.QuotaTTLSeconds
	}
	quota := guards.NewQuotaState(guardsPath(r.StateDir), ttl)
	renewer := &codearts.Renewer{Transport: CodeartsRenewTransport[provider.ID]}
	renewer.Persist = func(account *codearts.Account) {
		_ = codearts.PersistAccount(path, account)
	}
	pool := &codearts.Pool{Accounts: codearts.LoadState(path)}
	dispatcher := codearts.NewPoolDispatcher(pool, renewer)
	dispatcher.BaseURL = provider.BaseURL
	dispatcher.TimeoutSeconds = provider.TimeoutSeconds
	dispatcher.Platform = platform
	dispatcher.Realm = provider.Realm
	dispatcher.Quota = quota
	dispatcher.SeatWait = codeartsSeatWait()
	dispatcher.Persist = func(account *codearts.Account) {
		_ = codearts.PersistAccount(path, account)
	}
	live := &codeartsLive{dispatcher: dispatcher, quota: quota}
	pools.codeart[provider.ID] = live
	return live
}

// Pool refusals stay the adapter's own typed errors: legacy
// CodeartsNativeClient.stream raises errors.RateLimited(code=
// "credit_exhausted") / errors.NoCapacity (NoCapacity is not an ApiError
// subclass), resilient_stream neither retries nor cools them (their codes
// have no classified decision), the route's _errors_as_events turns the
// raise into an ERROR event and _raise_if_failed_before_stream presents it
// through api_error_for_event. Both codes are unknown to that table, so the
// client sees 502 upstream_error with code/message preserved and no
// Retry-After; the 429/503 + Retry-After only exists on the error object
// inside the adapter. Deliberately not wrapped in RefusalError.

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

// guardsPath resolves the shared guard store: the registry's own state dir
// (TF_STATE_DIR in main), else APIHUB_STATE_DIR/guards.json, else
// APIHUB_DATA_DIR/state/guards.json. Empty means no owned directory: the
// store then lives in memory only and never writes into the checkout.
// Shared by the grok (quota parking) and codearts (spent-plan filter) pools.
func guardsPath(stateDir string) string {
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
	quota := guards.NewQuotaState(guardsPath(r.StateDir), ttl)
	dispatcher := grok.NewPoolDispatcher(pool)
	dispatcher.Policy = grok.PoolPolicy{Platform: provider.Platform, Realm: provider.Realm, MaxRPM: provider.MaxRPM}
	dispatcher.Quota = quota
	dispatcher.ProviderProxy = provider.Proxy
	dispatcher.ProviderEgressID = provider.EgressID
	dispatcher.Egress = GrokEgress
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
			exit := dispatcher.ExitFor(account)
			return grokExchangerFunc(func(form map[string]string) (*grok.ExchangeResult, error) {
				return (&grok.HTTPExchanger{Proxy: exit.Proxy}).Exchange(form)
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
