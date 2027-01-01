// Package service is the P4-c service layer: one registry of provider
// clients built from the *new* gateway's own config, and the direct
// forwarding path that resolves a canonical request to exactly one sidecar
// client and streams the reply. It never touches the legacy gateway.
package service

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/codearts"
	"github.com/xincen0725/token-freedom/internal/adapters/grok"
	"github.com/xincen0725/token-freedom/internal/adapters/qoder"
	"github.com/xincen0725/token-freedom/internal/adapters/vibe"
	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
	"github.com/xincen0725/token-freedom/internal/core/commitguard"
	"github.com/xincen0725/token-freedom/internal/core/compactionreport"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/guards"
	coreprotocol "github.com/xincen0725/token-freedom/internal/core/protocol"
	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/core/retry"
	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
	"github.com/xincen0725/token-freedom/internal/core/scheduler"
	"github.com/xincen0725/token-freedom/internal/sidecar"
)

// Registry holds one Sidecar per configured provider, resolved from the
// provider list the operators file declares.
type Registry struct {
	mu       sync.RWMutex
	Config   []providers.ProviderConfig
	Clients  map[string]*sidecar.Client
	Settings *runtimesettings.Settings
	StateDir string
	// Cooldowns is the provider-level cooldown gate (legacy
	// ProviderCooldowns, default auth_seconds 300 / auth_confirm_seconds
	// 1800). The console metrics endpoint reads its snapshot; the request
	// path arms it on retryable failures.
	Cooldowns *scheduler.ProviderCooldowns
	// RetryPolicy is the route-level retry executor policy (legacy
	// app.state.retry_policy = RetryPolicy(): two attempts, 2 s cap,
	// transient 5xx/network only).
	RetryPolicy retry.Policy
	// InjectionPath is the operator-injected prompt blocks file (legacy
	// data/injection.json); empty falls back to StateDir/injection.json.
	InjectionPath string
	// RetrySleep is the retry executor's sleeper; nil sleeps the real clock.
	// Tests inject a recorder to avoid wall-clock waits.
	RetrySleep func(float64)
	// PrefetchSearch overrides the search backend used by search prefetch;
	// nil calls the Tavily backend. Tests inject a stub.
	PrefetchSearch PrefetchSearchFunc
	// AccountLimits is the shared guard table legacy app.state.account_limits
	// and providers.guards.install_limits expose to the console and pools.
	AccountLimits *guards.AccountLimits
}

// ErrNoRoute is the resolution failure when no enabled provider's
// allow-list matches the model — the legacy "model nothing serves".
var ErrNoRoute = errors.New("no provider serves this model")

// NewRegistry builds the record; Start wires the sidecar clients once
// the config is loaded.
func NewRegistry(config []providers.ProviderConfig, settings *runtimesettings.Settings, stateDir string) *Registry {
	limitsPath := ""
	if stateDir != "" {
		limitsPath = filepath.Join(stateDir, "account_limits.json")
	}
	return &Registry{
		Config: config, Clients: map[string]*sidecar.Client{},
		Settings: settings, StateDir: stateDir,
		// The provider-level cooldown gate is always present: the console
		// metrics endpoint reads its snapshot even on a freshly booted
		// process. Defaults are the legacy ProviderCooldowns() ones.
		Cooldowns:   scheduler.NewProviderCooldowns(nil, scheduler.DefaultCooldownPolicy(), 300, 1800),
		RetryPolicy: retry.DefaultPolicy(),
		// An empty stateDir keeps the table memory-only (path ""), matching
		// the registry's no-disk convention in tests.
		AccountLimits: guards.NewAccountLimits(limitsPath),
	}
}

// retryPolicy returns the route-level retry policy. A Registry built as a
// bare struct literal has the zero Policy; it still gets the legacy
// RetryPolicy() defaults rather than a zero-delay retry.
func (r *Registry) retryPolicy() retry.Policy {
	if r.RetryPolicy.MaxAttempts < 1 {
		return retry.DefaultPolicy()
	}
	return r.RetryPolicy
}

// retrySleep returns the sleeper the route-level retry executor uses: the
// injected recorder in tests, the real clock otherwise.
func (r *Registry) retrySleep() func(float64) {
	if r.RetrySleep != nil {
		return r.RetrySleep
	}
	return func(seconds float64) {
		if seconds > 0 {
			time.Sleep(time.Duration(seconds * float64(time.Second)))
		}
	}
}

// Start materialises a sidecar client per enabled provider. Keys come from
// EnvAPIKeys (api_key_env indirection resolved here), the settings source
// re-reads each request so console flips are effective next request.
func (r *Registry) Start() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, provider := range r.Config {
		if !provider.Enabled {
			continue
		}
		keys := provider.EnvAPIKeys()
		if len(keys) == 0 || keys[0] == "" {
			continue
		}
		cfg := sidecar.Config{
			ID:             provider.ID,
			Platform:       provider.Platform,
			BaseURL:        provider.BaseURL,
			TimeoutSeconds: time.Duration(provider.TimeoutSeconds * float64(time.Second)),
			MaxRPM:         provider.MaxRPM,
			Origin:         "config",
			HealthPath:     provider.HealthPath,
			Models:         provider.Models,
		}
		client := sidecar.New(cfg, keys, &sidecar.HTTPTransport{
			Timeout: cfg.TimeoutSeconds,
		}, nil, r.statePath(provider.ID))
		if r.StateDir != "" {
			// Pre-compaction snapshots live under the data dir, the same
			// place legacy install_archive_dir put them.
			client.ArchiveDir = filepath.Join(r.StateDir, "tool_archive")
		}
		if r.Settings != nil {
			source := func() sidecar.RuntimeSettings {
				compressEnabled, compressMode, triggerPercent, toolsNameCase := r.Settings.Sidecar()
				return sidecar.RuntimeSettings{
					CompressEnabled: compressEnabled,
					CompressMode:    compressMode,
					CompressTrigger: triggerPercent,
					ToolsNameCase:   toolsNameCase,
				}
			}
			client.SettingsSource = source
		}
		r.Clients[provider.ID] = client
	}
}

func (r *Registry) statePath(id string) string {
	if r.StateDir == "" {
		return ""
	}
	return r.StateDir + "/" + id + ".state.json"
}

// Resolve finds the enabled provider whose allow-list matches the model
// and returns that provider's client. Second source of truth vs the config
// scan, exercised per request.
func (r *Registry) Resolve(model string) (*providers.ProviderConfig, *sidecar.Client) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for index := range r.Config {
		provider := r.Config[index]
		if !provider.Enabled || !r.PlatformEnabled(provider.Platform) || !provider.MatchesModel(model) {
			continue
		}
		client, ok := r.Clients[provider.ID]
		if !ok {
			return &provider, nil
		}
		return &provider, client
	}
	return nil, nil
}

// PlatformEnabled reports whether a provider platform may serve: the runtime
// deny-list (legacy ProviderRegistry.platform_is_on -> runtime_settings
// .is_platform_enabled). nil Settings means every platform is on.
func (r *Registry) PlatformEnabled(platform string) bool {
	if r == nil || r.Settings == nil {
		return true
	}
	return r.Settings.IsPlatformEnabled(platform)
}

// ProviderIDs returns every configured provider id in config order (enabled
// or not), the legacy `[provider.id for provider in registry.all()]` the
// metrics endpoint hands EvaluateAlerts.
func (r *Registry) ProviderIDs() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ids := make([]string, 0, len(r.Config))
	for _, provider := range r.Config {
		ids = append(ids, provider.ID)
	}
	return ids
}

// CoolingSnapshot is the provider-level cooldown snapshot the console reads:
// {provider_id: iso_until} for every provider still cooling.
func (r *Registry) CoolingSnapshot() map[string]string {
	if r.Cooldowns == nil {
		return map[string]string{}
	}
	return r.Cooldowns.Snapshot()
}

// Forward parses the request (same canonical parse as the passthrough
// shell), resolves the provider, streams the canonical events through the
// sidecar client (or, for zcode-native, its direct client), and renders
// chat.completions SSE frames. It returns:
//
//	status = 0        — response already written to out.
//	err == nil        — stream completed and closed.
//	status + err      — the typed HTTP failure to surface.
func (r *Registry) Forward(
	parsed contracts.CanonicalRequest,
	model string,
	out func(string) error,
) (int, error) {
	return r.ForwardWithReport(parsed, model, out, nil)
}

// ForwardWithReport is Forward with the request's own compaction report slot
// (legacy compaction_report contextvar): concurrent requests get distinct
// headers. nil falls back to the process-level slot.
func (r *Registry) ForwardWithReport(
	parsed contracts.CanonicalRequest,
	model string,
	out func(string) error,
	report *compactionreport.State,
) (int, error) {
	return r.ForwardWithOptions(parsed, model, out, report, ProtocolChat, true)
}

// SinkProtocol selects which client protocol a forwarded turn is rendered
// to: the OpenAI chat.completions SSE stream (default) or Anthropic
// Messages (/v1/messages). Non-streaming callers pass stream=false and get
// one buffered JSON document through out instead of SSE frames.
type SinkProtocol int

const (
	// ProtocolChat is the OpenAI chat.completions wire.
	ProtocolChat SinkProtocol = iota
	// ProtocolMessages is the Anthropic Messages wire (/v1/messages).
	ProtocolMessages
	// ProtocolResponses is the OpenAI Responses wire (/v1/responses).
	ProtocolResponses
)

// ForwardWithOptions is ForwardWithReport with the client protocol and the
// streaming/buffered choice made explicit. stream=false collects the turn
// and hands one rendered JSON document to out (legacy collect +
// messages_response / chat_completion_response).
func (r *Registry) ForwardWithOptions(
	parsed contracts.CanonicalRequest,
	model string,
	out func(string) error,
	report *compactionreport.State,
	protocol SinkProtocol,
	stream bool,
	keyIDs ...string,
) (int, error) {
	provider, client, refusal := r.resolveForForward(model)
	if refusal != nil {
		return refusal.Status, refusal
	}
	if provider == nil {
		// No enabled provider serves the model: answer the legacy
		// _resolve_runtime refusal (400 model_not_served, 503
		// provider_disabled, 501 not_implemented) instead of a bare route miss.
		reason := r.ResolutionError(model)
		return reason.Status, reason
	}
	// Legacy _maybe_prefetch_search runs before _resolve_runtime: it appends
	// the search result as a trailing user message, then the route-time
	// transforms below see it (image history, memory, agent rules, loop guard).
	parsed = r.applyPrefetchSearch(parsed)
	// Legacy _resolve_runtime runs _apply_image_history, then _apply_injection
	// (memory prompt + operator blocks), agent rules, then _apply_loop_guard:
	// after routing, before the body is built. Runs for every protocol and
	// every provider kind.
	keyID := ""
	if len(keyIDs) > 0 {
		keyID = keyIDs[0]
	}
	parsed = r.applyImageHistory(parsed)
	parsed = r.applyOperatorInjection(parsed, provider.Platform, providerIsExternal(provider), keyID)
	parsed = r.applyAgentRules(parsed, provider.Platform)
	parsed = r.applyLoopGuard(parsed)
	// Legacy adapters run tool_output.prepare_history on the body rows after
	// the loop guard; Go does it once here on canonical tool messages.
	parsed = r.applyToolOutput(parsed)
	// Every forwarding path renders through streamSink, never straight to
	// out: the legacy route holds the response back until the first real
	// event (_prefetch_first), so a failure that happens before any output
	// can still be answered with a real HTTP status through PresentError.
	// The old native-only early announcement is gone for the same reason: an
	// announcement written before the turn started made every pre-stream
	// error look like a mid-stream one.
	sink := newRouteSink(model, out, protocol, stream)
	// Legacy _commit_guard_wrapped: observe the first leg; a clean text-only
	// turn whose tail reads as a forward commitment is re-issued once with a
	// nudge appended (same provider, same retry/cooldown path). The
	// continuation is not guarded again, matching the legacy single re-issue.
	sink.guard = commitguard.NewStreamGuard(r.Settings.CommitGuardLimit())
	err := r.forwardOnce(parsed, provider, client, model, report, sink)
	if err == nil && !sink.halted() {
		if followUp, ok := sink.guard.FollowUp(parsed); ok {
			logCommitGuardFollowUp(provider, parsed.Model, sink.guard.Text())
			err = r.forwardOnce(followUp, provider, client, model, report, sink)
		}
	}
	return sink.finish(err)
}

// forwardOnce runs one upstream leg -- the original turn or its commit-guard
// continuation -- through the provider-kind-specific forwarder. The caller
// owns sink.finish so a continuation can keep feeding the same renderer.
func (r *Registry) forwardOnce(
	parsed contracts.CanonicalRequest,
	provider *providers.ProviderConfig,
	client *sidecar.Client,
	model string,
	report *compactionreport.State,
	sink *streamSink,
) error {
	switch provider.Kind {
	case "zcode-native":
		return r.forwardZcode(parsed, provider, model, sink)
	case "qoder-native":
		return r.forwardQoder(parsed, provider, model, sink)
	case "vibe-native":
		return r.forwardVibe(parsed, provider, model, sink)
	case "codearts-native":
		return r.forwardCodearts(parsed, provider, model, sink)
	case "grok-native":
		return r.forwardGrok(parsed, provider, model, sink)
	case "workbuddy-native":
		return r.forwardWorkbuddy(parsed, provider, model, sink)
	}
	if client == nil {
		return ErrNoRoute
	}
	// The route-level retry executor (legacy resilient_stream) wraps one
	// fresh client stream per attempt: transient 5xx/network failures before
	// the first event are tried once more; when the executor gives up its
	// onTerminal callback arms the provider cooldown from the verdict that
	// stopped the request.
	var last *sidecar.UpstreamError
	factory := func(attemptEmit func(contracts.CanonicalEvent) error) *retry.Failure {
		upstreamErr := client.StreamWithReport(parsed, attemptEmit, report)
		if upstreamErr == nil {
			last = nil
			return nil
		}
		last = upstreamErr
		if sink.halted() {
			// The stream already ended in-band (a pre-stream ERROR frame or
			// an error frame rendered mid-stream): not a retry verdict.
			return &retry.Failure{Message: upstreamErr.Message}
		}
		return retryFailureOf(upstreamErr)
	}
	if failure := retry.ResilientStream(factory, provider.ID, r.retryPolicy(), sink.emit,
		r.retryTerminal(provider, client, model), r.retrySleep()); failure != nil {
		if last != nil {
			return last
		}
		return errors.New(failure.Error())
	}
	return nil
}

// forwardZcode rebuilds the direct client from the provider config and
// streams the canonical events. Account file parsing and the key pool are
// the next slice; this first cut derives the credential from the provider
// env keys (TF_ZCODE_TOKEN via api_key_env) so the direct path is
// runnable today.
func (r *Registry) forwardZcode(
	parsed contracts.CanonicalRequest,
	provider *providers.ProviderConfig,
	model string,
	sink *streamSink,
) error {
	client := zcodeClientFromConfig(provider)
	err := r.resilientNative(provider, model, sink, func(attemptEmit func(contracts.CanonicalEvent) error) error {
		if upstreamErr := client.Stream(parsed, attemptEmit); upstreamErr != nil {
			return upstreamErr
		}
		return nil
	})
	return err
}

// forwardQoder rebuilds the direct qoder client from the provider
// config: account comes from the provider env keys, the catalogue from
// the local asset. Account-scoped fields (organizations, tokens) are the
// account-pool slice; this cut runs with the env credential only.
func (r *Registry) forwardQoder(
	parsed contracts.CanonicalRequest,
	provider *providers.ProviderConfig,
	model string,
	sink *streamSink,
) error {
	client := qoderClientFromConfig(provider)
	err := r.resilientNative(provider, model, sink, func(attemptEmit func(contracts.CanonicalEvent) error) error {
		if upstreamErr := client.Stream(parsed, attemptEmit); upstreamErr != nil {
			return upstreamErr
		}
		return nil
	})
	return err
}

// qoderClientFromConfig builds the direct client: token for the account
// (api_key_env), the merged catalogue from the local asset (the shipped
// snapshot only — the account-pool dynamic layers land with the pool).
func qoderClientFromConfig(provider *providers.ProviderConfig) *qoder.Client {
	token := ""
	if keys := provider.EnvAPIKeys(); len(keys) > 0 {
		token = keys[0]
	}
	return &qoder.Client{
		BaseURL: provider.BaseURL,
		Account: qoder.CosyAccount{AccessToken: token, RefreshToken: token},
		Catalog: qoder.LoadCatalog(""),
	}
}

// forwardVibe streams through the direct vibe client. The Account's
// tenant pair and id_token arrive from the provider env keys bundled as
// TF_VIBE_BUNDLE (json: {"id_token","org_id","workspace_id"}); a bare
// api key fallback keeps the smoke path runnable.
func (r *Registry) forwardVibe(
	parsed contracts.CanonicalRequest,
	provider *providers.ProviderConfig,
	model string,
	sink *streamSink,
) error {
	client := vibeClientFromConfig(provider)
	r.attachVibeRenewal(client, provider)
	err := r.resilientNative(provider, model, sink, func(attemptEmit func(contracts.CanonicalEvent) error) error {
		if upstreamErr := client.Stream(parsed, attemptEmit); upstreamErr != nil {
			return upstreamErr
		}
		return nil
	})
	return err
}

func vibeClientFromConfig(provider *providers.ProviderConfig) *vibe.Client {
	account := vibe.Account{}
	if bundle := os.Getenv("TF_VIBE_BUNDLE"); bundle != "" {
		var doc map[string]any
		if json.Unmarshal([]byte(bundle), &doc) == nil {
			fields := vibe.AccountFromBundle(doc)
			account = vibe.Account{
				AccessToken: fields.AccessToken, RefreshToken: fields.RefreshToken,
				IDToken: fields.IDToken, OrgID: fields.OrgID, WorkspaceID: fields.WorkspaceID,
				Subject: fields.Subject, Email: fields.Email, Label: fields.Label,
				ExpiresAt: fields.ExpiresAt, EgressID: fields.EgressID, Proxy: fields.Proxy,
				RefreshRevoked: fields.RefreshRevoked, RefreshRevokedAt: fields.RefreshRevokedAt,
				Enabled: true,
			}
			if text, ok := doc["uid"].(string); ok {
				account.UID = text
			}
			if account.IDToken == "" {
				account.IDToken = account.AccessToken
			}
		}
	}
	if account.IDToken == "" {
		if keys := provider.EnvAPIKeys(); len(keys) > 0 {
			account.IDToken = keys[0]
		}
	}
	account.Enabled = true
	client := &vibe.Client{BaseURL: provider.BaseURL, Account: account}
	if provider.TimeoutSeconds > 0 {
		client.Transport = &zcode.HTTPTransport{Timeout: time.Duration(provider.TimeoutSeconds * float64(time.Second))}
	}
	return client
}

// forwardCodearts streams through the direct codearts client. The
// AKSK arrive from TF_CODEARTS_BUNDLE (json access_key/secret_key/
// security_token).
func (r *Registry) forwardCodearts(
	parsed contracts.CanonicalRequest,
	provider *providers.ProviderConfig,
	model string,
	sink *streamSink,
) error {
	if dispatcher := r.codeartsDispatcher(provider); dispatcher != nil {
		// File-backed pool: every turn takes the next usable seat; a
		// credit-exhausted answer parks that account on its doubling ladder
		// and the same turn rotates to a sibling, up to the probe cap.
		err := r.resilientNative(provider, model, sink, func(attemptEmit func(contracts.CanonicalEvent) error) error {
			return dispatcher.Stream(parsed, attemptEmit)
		})
		return err
	}
	// No state file: the bundle/env credential is a single-shot sender. It
	// still shares one per-account seat table per provider across turns
	// (legacy self._seats), and a saturated seat answers PoolBusy.
	client := codeartsClientFromConfig(provider)
	client.Seats = r.codeartsBundleSeats(provider.ID)
	client.SeatWait = codeartsSeatWait()
	err := r.resilientNative(provider, model, sink, func(attemptEmit func(contracts.CanonicalEvent) error) error {
		if upstreamErr := client.Stream(parsed, attemptEmit); upstreamErr != nil {
			return upstreamErr
		}
		return nil
	})
	return err
}

func codeartsClientFromConfig(provider *providers.ProviderConfig) *codearts.Client {
	account := codearts.Account{}
	if bundle := os.Getenv("TF_CODEARTS_BUNDLE"); bundle != "" {
		var doc map[string]any
		if json.Unmarshal([]byte(bundle), &doc) == nil {
			if text, ok := doc["access_key"].(string); ok {
				account.AccessKey = text
			}
			if text, ok := doc["secret_key"].(string); ok {
				account.SecretKey = text
			}
			if text, ok := doc["security_token"].(string); ok {
				account.SecurityToken = text
			}
			if text, ok := doc["refresh_token"].(string); ok {
				account.RefreshToken = text
			}
			if text, ok := doc["account_id"].(string); ok {
				account.AccountID = text
			}
			if text, ok := doc["pkce_verifier"].(string); ok {
				account.PKCEVerifier = text
			}
			if raw, ok := doc["expires_at"].(float64); ok {
				account.ExpiresAt = raw
			}
			if raw, ok := doc["dpop"].(map[string]any); ok {
				private, _ := raw["private_jwk"].(map[string]any)
				public, _ := raw["public_jwk"].(map[string]any)
				if len(private) > 0 {
					account.DPoP = &codearts.DPoPKeyPair{PrivateJWK: private, PublicJWK: public}
					account.HasDpop = true
				}
			}
		}
	}
	account.Enabled = true
	client := &codearts.Client{BaseURL: provider.BaseURL, Account: account}
	if provider.TimeoutSeconds > 0 {
		client.Transport = &zcode.HTTPTransport{Timeout: time.Duration(provider.TimeoutSeconds * float64(time.Second))}
	}
	return client
}

// forwardGrok streams through the direct grok client. The account rails
// on TF_GROK_BUNDLE (json {"access_token","user_id","team_id","agent_id"}).
func (r *Registry) forwardGrok(
	parsed contracts.CanonicalRequest,
	provider *providers.ProviderConfig,
	model string,
	sink *streamSink,
) error {
	var err error
	if dispatcher := r.grokDispatcher(provider); dispatcher != nil {
		// File-backed pool: every turn takes the next usable seat, paces it,
		// parks a free-usage wall and rotates within the turn.
		err = r.resilientNative(provider, model, sink, func(attemptEmit func(contracts.CanonicalEvent) error) error {
			return dispatcher.Stream(parsed, attemptEmit)
		})
		err = grokPoolRefusal(provider.ID, err)
		return err
	}
	// No state file: the bundle/env credential is a single-shot sender.
	client := grokClientFromConfig(provider)
	attachGrokExits(client, provider)
	err = r.resilientNative(provider, model, sink, func(attemptEmit func(contracts.CanonicalEvent) error) error {
		if upstreamErr := client.Stream(parsed, attemptEmit); upstreamErr != nil {
			return upstreamErr
		}
		return nil
	})
	return err
}

func grokClientFromConfig(provider *providers.ProviderConfig) *grok.Client {
	account := grok.Account{}
	if bundle := os.Getenv("TF_GROK_BUNDLE"); bundle != "" {
		var doc map[string]string
		if json.Unmarshal([]byte(bundle), &doc) == nil {
			account.AccessToken = doc["access_token"]
			account.UserID = doc["user_id"]
			account.TeamID = doc["team_id"]
			account.AgentID = doc["agent_id"]
		}
	}
	if account.AccessToken == "" {
		if keys := provider.EnvAPIKeys(); len(keys) > 0 {
			account.AccessToken = keys[0]
		}
	}
	return &grok.Client{Account: account}
}

// zcodeClientFromConfig builds a direct zcode client from the resolved
// provider: the account token from the provider's env keys, and the local
// platform assets (system prompt + catalogue) from TF_ZCODE_ASSET_DIR or
// the default _internal/platform-assets. Sections/Catalog stay nil when
// the assets are absent, so a body build without the official prefix can
// still be exercised; the direct path logs the miss rather than crash.
func zcodeClientFromConfig(provider *providers.ProviderConfig) *zcode.Client {
	token := ""
	if keys := provider.EnvAPIKeys(); len(keys) > 0 {
		token = keys[0]
	}
	client := &zcode.Client{
		BaseURL:   provider.BaseURL,
		Account:   zcode.Account{Token: token},
		Transport: &zcode.HTTPTransport{Timeout: time.Duration(provider.TimeoutSeconds * float64(time.Second))},
	}
	assetDir := os.Getenv("TF_ZCODE_ASSET_DIR")
	if assetDir == "" {
		assetDir = repoRootAsset("_internal/platform-assets")
	} else if !filepath.IsAbs(assetDir) {
		assetDir = repoRootAsset(assetDir)
	}
	if sections, prefix, err := zcode.LoadSystemSections(filepath.Join(assetDir, "zcode_system.json")); err == nil {
		client.Sections = sections
		client.PrefixSource = prefix
	}
	if catalog, err := zcode.LoadCatalog(filepath.Join(assetDir, "zcode_catalog.json")); err == nil {
		client.Catalog = catalog
	}
	return client
}

// repoRootAsset anchors a relative asset path at the repository root so
// the gateway process can start from any working directory.
func repoRootAsset(relative string) string {
	dir, err := os.Getwd()
	if err != nil {
		return relative
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return filepath.Join(dir, relative)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return relative
		}
		dir = parent
	}
}

func joinFrames(frames []string) string {
	out := ""
	for _, frame := range frames {
		out += frame
	}
	return out
}

// ParseChat de-duplicates the shell's canonical parse: json-in, canonical
// request-out so the two entry paths cannot drift.
// StreamRequiredMessage is the legacy _require_stream refusal: the operator
// switched the gateway to stream-only and a non-streaming request arrived.
const StreamRequiredMessage = "本网关已开启「仅流式」：请把 stream 设为 true 再请求（服务端不缓冲长响应，非流式容易超时）"

// StreamRequired reports that the runtime setting require_stream is on and
// this request did not ask for streaming: the route answers 400
// stream_required before any provider is resolved (legacy _require_stream).
func (r *Registry) StreamRequired(parsed contracts.CanonicalRequest) bool {
	return r != nil && r.Settings != nil && r.Settings.StreamingRequired() && !parsed.Stream
}

// ParseMessages maps an Anthropic /v1/messages body onto the canonical
// request (legacy parse_messages_request), session key from the same headers
// the chat parser reads.
func ParseMessages(data map[string]any, headers map[string]string) (contracts.CanonicalRequest, error) {
	return coreprotocol.ParseMessagesRequest(data, coreprotocol.SessionKeyFromHeaders(headers))
}

func ParseChat(data map[string]any, headers map[string]string) (contracts.CanonicalRequest, error) {
	return coreprotocol.ParseChatRequest(data, coreprotocol.SessionKeyFromHeaders(headers))
}

// ParseResponses maps an OpenAI /v1/responses body onto the canonical request
// (legacy parse_responses_request), session key from the same request headers.
func ParseResponses(data map[string]any, headers map[string]string) (contracts.CanonicalRequest, error) {
	return coreprotocol.ParseResponsesRequest(data, coreprotocol.SessionKeyFromHeaders(headers))
}
