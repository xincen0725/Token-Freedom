// Package service — P8 workbuddy-native dispatch: the direct workbuddy path
// behind the same Forward call every other native kind uses. The pool state
// (picker cursor, share counter, slots, credit hold, rescue cache, refresh
// gate, limits table, day rollup and estimate cache) lives per provider id
// on the registry so it survives across turns; accounts are loaded from the
// workbuddy account store with the at-rest decoder and merged back after
// each turn.
package service

import (
	"errors"
	"path/filepath"
	"sync"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/guards"
	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/core/render"
)

// workbuddyPool is the per-provider pool state.
type workbuddyPool struct {
	mu       sync.Mutex
	provider string
	platform string
	realm    string

	accounts  []workbuddy.AccountFields
	picker    *workbuddy.Picker
	slots     *workbuddy.SlotTable
	held      *workbuddy.HeldCredits
	rescue    *workbuddy.RescueStageCache
	gate      *workbuddy.RefreshGate
	rollup    *workbuddy.DayRollupCache
	estimates *workbuddy.EstimateCache
	limits    *guards.AccountLimits

	loginTransport workbuddy.LoginTransport
	// chatTransport overrides the production HTTP transport (tests).
	chatTransport workbuddy.ChatTransport
	reload        func() []workbuddy.AccountFields
}

// workbuddyPools is the registry-side pool table, keyed by registry pointer
// then provider id. It sits beside Registry so the P4-c type keeps its shape.
var (
	workbuddyPoolsMu sync.Mutex
	workbuddyPools   = map[*Registry]map[string]*workbuddyPool{}
	// WorkbuddyChatTransport overrides the production transport for one
	// provider id (tests, and an in-process upstream). Nil keeps HTTP.
	WorkbuddyChatTransport = map[string]workbuddy.ChatTransport{}
)

// ResetWorkbuddyPools drops every cached pool (tests that build fresh
// registries over a shared state directory).
func ResetWorkbuddyPools() {
	workbuddyPoolsMu.Lock()
	defer workbuddyPoolsMu.Unlock()
	workbuddyPools = map[*Registry]map[string]*workbuddyPool{}
}

func poolFor(r *Registry, provider providers.ProviderConfig) *workbuddyPool {
	workbuddyPoolsMu.Lock()
	defer workbuddyPoolsMu.Unlock()
	byID := workbuddyPools[r]
	if byID == nil {
		byID = map[string]*workbuddyPool{}
		workbuddyPools[r] = byID
	}
	if pool := byID[provider.ID]; pool != nil {
		return pool
	}
	accountsDir := workbuddy.AccountsDir()
	pool := &workbuddyPool{
		provider:       provider.ID,
		platform:       provider.Platform,
		realm:          provider.Realm,
		picker:         workbuddy.NewPicker(),
		slots:          workbuddy.NewSlotTable(provider.MaxConcurrent),
		held:           &workbuddy.HeldCredits{},
		rescue:         workbuddy.NewRescueStageCache(),
		gate:           workbuddy.NewRefreshGate(),
		rollup:         workbuddy.NewDayRollupCache(usageDirFor(accountsDir), provider.Platform),
		estimates:      workbuddy.NewEstimateCache(usageDirFor(accountsDir), provider.Platform),
		loginTransport: workbuddy.HTTPLoginTransport(workbuddy.DefaultLoginTimeout),
		reload: func() []workbuddy.AccountFields {
			return workbuddy.LoadPoolAccounts(accountsDir, provider.LegacyAccountFile)
		},
	}
	if r.StateDir != "" {
		pool.limits = guards.NewAccountLimits(filepath.Join(r.StateDir, "account_limits.json"))
	}
	if transport, present := WorkbuddyChatTransport[provider.ID]; present {
		pool.chatTransport = transport
	}
	pool.accounts = pool.reload()
	byID[provider.ID] = pool
	return pool
}

// usageDirFor resolves the ledger directory the way the legacy app did:
// accounts_dir().parent.parent / "usage" (data/workbuddy/accounts ->
// data/usage).
func usageDirFor(accountsDir string) string {
	cleaned := filepath.Clean(accountsDir)
	return filepath.Join(filepath.Dir(filepath.Dir(cleaned)), "usage")
}

// forwardWorkbuddy serves one turn through the workbuddy pool.
func (r *Registry) forwardWorkbuddy(
	parsed contracts.CanonicalRequest,
	provider *providers.ProviderConfig,
	model string,
	writer *render.ChatStreamWriter,
	out func(string) error,
) (int, error) {
	pool := poolFor(r, *provider)
	emit := func(event contracts.CanonicalEvent) error {
		frames := writer.Feed(event, model)
		return out(joinFrames(frames))
	}
	prompt, promptMode := "", "passthrough"
	if r.Settings != nil {
		prompt, promptMode = r.Settings.Prompt()
	}
	now := float64(time.Now().Unix())
	free := workbuddy.ModelIsFree(model, provider.Realm)
	entry := workbuddy.CatalogEntry(model, provider.Realm)
	if entry == nil {
		entry = map[string]any{}
	}
	tokenLimit, creditLimit := 0, 0
	minEstimate := 0.0
	if pool.limits != nil {
		tokenLimit = pool.limits.Value("daily_token_limit", provider.Platform)
		creditLimit = pool.limits.Value("daily_credit_limit", provider.Platform)
		minEstimate = float64(pool.limits.MinEstimateCredits(provider.Platform))
	}
	cost := 0.0
	if !free {
		cost = pool.estimates.Estimate(model, parsed.MaxTokens, minEstimate, now)
	}
	clock := func() float64 { return float64(time.Now().Unix()) }
	timeout := workbuddy.DefaultTimeout
	if provider.TimeoutSeconds > 0 {
		timeout = provider.TimeoutSeconds
	}
	opts := workbuddy.StreamPublicOptions{
		Platform: provider.Platform, Realm: provider.Realm,
		Model: model, Free: free, TokenLimit: tokenLimit, CreditLimit: creditLimit,
		StateDir: workbuddy.AccountsDir(), Held: pool.held,
		Now: clock, Picker: pool.picker,
		SlotTable: pool.slots, QueueTimeout: provider.QueueTimeoutSeconds,
		Rollup: pool.rollup, Cost: cost,
		Once: workbuddy.StreamOnceOptions{
			Body: workbuddy.BodyOptions{
				Realm: provider.Realm, Prompt: prompt, PromptMode: promptMode,
				CatalogEntry: entry,
			},
			TimeoutBudget: timeout,
			ProviderID:    provider.ID,
		},
		PromptMode: promptMode,
		Cache:      pool.rescue,
		Refresh:    workbuddy.PoolRefresh(pool.gate, pool.loginTransport, clock),
	}
	if pool.limits != nil {
		// A typed-nil pointer in an interface is non-nil: only assign when
		// the table really exists.
		opts.Limits = pool.limits
	}
	// Each route-level retry attempt gets a fresh clone of the pool's
	// accounts (the turn notes failures into them) and folds the result back
	// before the next attempt or the final error is returned.
	err := r.resilientNative(provider, model, emit, func(attemptEmit func(contracts.CanonicalEvent) error) error {
		pool.mu.Lock()
		accounts := cloneAccounts(pool.accounts)
		pool.mu.Unlock()
		err := workbuddy.StreamTurn(accounts, parsed, opts, attemptEmit, pool.chatTransport)
		pool.mu.Lock()
		pool.accounts = mergeAccounts(pool.accounts, accounts)
		pool.mu.Unlock()
		return err
	})
	if err != nil {
		return workbuddyStatusOf(err), err
	}
	return 0, out(joinFrames(writer.Close(model)))
}

func cloneAccounts(accounts []workbuddy.AccountFields) []workbuddy.AccountFields {
	out := make([]workbuddy.AccountFields, len(accounts))
	for index := range accounts {
		out[index] = accounts[index]
		if accounts[index].ModelQuota != nil {
			quota := make(map[string]map[string]any, len(accounts[index].ModelQuota))
			for model, entry := range accounts[index].ModelQuota {
				copied := map[string]any{}
				for key, value := range entry {
					copied[key] = value
				}
				quota[model] = copied
			}
			out[index].ModelQuota = quota
		}
	}
	return out
}

// mergeAccounts folds the per-turn account mutations back into the pool
// table by uid, keeping pool order.
func mergeAccounts(pool, updated []workbuddy.AccountFields) []workbuddy.AccountFields {
	byUID := map[string]workbuddy.AccountFields{}
	for _, account := range updated {
		byUID[account.UID] = account
	}
	for index := range pool {
		if fresh, present := byUID[pool[index].UID]; present {
			pool[index] = fresh
		}
	}
	return pool
}

// workbuddyStatusOf maps the adapter's error types onto the HTTP status the
// legacy error envelopes carry.
func workbuddyStatusOf(err error) int {
	var failure *workbuddy.StreamFailure
	if errors.As(err, &failure) {
		if failure.Status != 0 {
			return failure.Status
		}
		if failure.Decision != nil && failure.Decision.HTTPStatus != 0 {
			return failure.Decision.HTTPStatus
		}
		return 502
	}
	var noCapacity *workbuddy.ErrNoCapacity
	if errors.As(err, &noCapacity) {
		return 503
	}
	var poolBusy *workbuddy.ErrPoolBusy
	if errors.As(err, &poolBusy) {
		return 429
	}
	return 502
}
