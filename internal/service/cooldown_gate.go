package service

import (
	"errors"
	"fmt"
	"log"
	"math"
	"strings"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
	"github.com/xincen0725/token-freedom/internal/core/classify"
	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/core/scheduler"
	"github.com/xincen0725/token-freedom/internal/sidecar"
)

// RefusalError is the cooling refusal the route gate answers instead of
// forwarding (legacy _raise_cooling: PoolBusy / QuotaExhausted / NoCapacity).
// It carries the status, envelope words and optional Retry-After the HTTP
// layer renders.
type RefusalError struct {
	Status     int
	Code       string
	Type       string
	Message    string
	RetryAfter *float64
	ProviderID string
}

func (e *RefusalError) Error() string { return e.Message }

// throttleCodes is the legacy _THROTTLE_CODES fallback used when a cooldown
// was armed without an error class.
var throttleCodes = map[string]bool{
	"rate_limited":         true,
	"rate_limit_exceeded":  true,
	"throttled":            true,
	"throttled_queued":     true,
	"too_many_requests":    true,
	"rpm_exceeded":         true,
	"concurrency_exceeded": true,
}

// isSaturation mirrors legacy _is_saturation: only a rate cooldown means
// "pool full" (429); everything else is "provider broken" (503).
func isSaturation(errorClass *string, code string) bool {
	if errorClass != nil {
		return *errorClass == string(classify.ClassRateLimit)
	}
	return throttleCodes[strings.TrimSpace(code)]
}

// coolingRefusal renders the refusal for a currently cooling provider
// (legacy _raise_cooling). A model-scoped quota pause answers with its own
// stamp and the "other models still serve" wording.
func (r *Registry) coolingRefusal(providerID, model string) *RefusalError {
	gate := r.Cooldowns
	moment := gate.Now()
	if model != "" {
		if until := gate.ModelUntil(providerID, model); until != nil && until.After(moment) {
			return &RefusalError{
				Status: 429, Code: "model_quota_exhausted", Type: "rate_limit_error",
				Message: fmt.Sprintf(
					"model %q on provider %q is out of quota until %s; other models on this platform still serve",
					model, providerID, until.UTC().Format(time.RFC3339)),
				RetryAfter: positiveWait(until.Sub(moment).Seconds()),
				ProviderID: providerID,
			}
		}
	}
	until := gate.Until(providerID)
	reason := gate.Reason(providerID)
	class := gate.ErrorClass(providerID)
	untilText := "unknown"
	if until != nil {
		untilText = until.UTC().Format(time.RFC3339)
	}
	if isSaturation(class, reason) {
		wait := 1.0
		if until != nil {
			wait = math.Max(1.0, until.Sub(moment).Seconds())
		}
		return &RefusalError{
			Status: 429, Code: "provider_cooling", Type: "rate_limit_error",
			Message:    fmt.Sprintf("provider %q is cooling until %s", providerID, untilText),
			RetryAfter: &wait,
			ProviderID: providerID,
		}
	}
	if class != nil && *class == string(classify.ClassQuota) {
		suffix := ""
		if reason != "" {
			suffix = " (" + reason + ")"
		}
		var retry *float64
		if until != nil {
			retry = positiveWait(until.Sub(moment).Seconds())
		}
		return &RefusalError{
			Status: 429, Code: "quota_exhausted", Type: "rate_limit_error",
			Message:    fmt.Sprintf("provider %q is out of quota until %s%s", providerID, untilText, suffix),
			RetryAfter: retry,
			ProviderID: providerID,
		}
	}
	suffix := ""
	if reason != "" {
		suffix = " (" + reason + ")"
	}
	return &RefusalError{
		Status: 503, Code: "no_capacity", Type: "server_error",
		Message:    fmt.Sprintf("provider %q is unavailable until %s%s", providerID, untilText, suffix),
		ProviderID: providerID,
	}
}

func positiveWait(seconds float64) *float64 {
	wait := seconds
	if wait < 1.0 {
		wait = 1.0
	}
	return &wait
}

// ResolutionError is the legacy _resolve_runtime refusal for a model that
// resolves to no runnable provider: 400 model_not_served, 503
// provider_disabled when only switched-off providers serve it, 400
// platform_disabled when the serving platform is off in the console, 501
// not_implemented when no platform is configured at all.
func (r *Registry) ResolutionError(model string) *RefusalError {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if len(r.Config) == 0 {
		return &RefusalError{
			Status: 501, Code: "not_implemented", Type: "server_error",
			Message: "no platform is configured, so nothing can serve this request; " +
				"add a provider to config.toml (mock mode is for protocol smoke)",
		}
	}
	disabled := []string{}
	platformOff := []string{}
	seenPlatform := map[string]bool{}
	for _, provider := range r.Config {
		if !provider.MatchesModel(model) {
			continue
		}
		if !provider.Enabled {
			disabled = append(disabled, provider.ID)
			continue
		}
		if !r.PlatformEnabled(provider.Platform) && !seenPlatform[provider.Platform] {
			seenPlatform[provider.Platform] = true
			platformOff = append(platformOff, provider.Platform)
		}
	}
	if len(disabled) > 0 {
		return &RefusalError{
			Status: 503, Code: "provider_disabled", Type: "server_error",
			Message: fmt.Sprintf(
				"model %q is served by a provider that is switched off (%s); enable it in the console or pick another model",
				model, strings.Join(disabled, ", ")),
		}
	}
	if len(platformOff) > 0 {
		// Legacy routes.py: a platform the operator switched off in the console
		// answers 400 platform_disabled naming the switch, not "no provider".
		return &RefusalError{
			Status: 400, Code: "platform_disabled", Type: "invalid_request_error",
			Message: fmt.Sprintf(
				"平台 %q 已在控制台关闭；如需使用请在 设置 → 平台开关 里重新开启",
				platformOff[0]),
		}
	}
	return &RefusalError{
		Status: 400, Code: "model_not_served", Type: "invalid_request_error",
		Message: fmt.Sprintf(
			"no provider serves model %q. Check the name against GET /v1/models; a platform-qualified id looks like 'grok/grok-4.7'.",
			model),
	}
}

// Preflight is the full pre-route decision the HTTP layer asks before
// committing a streaming response: resolution (400/503/501) first, then the
// cooldown gate (429/503). nil means the request may be forwarded. Legacy
// _resolve_runtime raises all of these before StreamingResponse is built, so
// they answer real HTTP status codes, never an in-stream error frame.
func (r *Registry) Preflight(model string) *RefusalError {
	r.mu.RLock()
	served := false
	for _, provider := range r.Config {
		if provider.Enabled && r.PlatformEnabled(provider.Platform) && provider.MatchesModel(model) {
			served = true
			break
		}
	}
	r.mu.RUnlock()
	if !served {
		return r.ResolutionError(model)
	}
	_, _, refusal := r.resolveForForward(model)
	return refusal
}

// CooldownRefusal is the pre-route check: a provider (or one model on it)
// that is paused answers the refusal instead of forwarding (legacy
// _runtime_for_provider -> cooldowns.is_cooling -> _raise_cooling).
func (r *Registry) CooldownRefusal(provider *providers.ProviderConfig, model string) *RefusalError {
	if r == nil || r.Cooldowns == nil || provider == nil {
		return nil
	}
	if !r.Cooldowns.IsCooling(provider.ID, model, nil) {
		return nil
	}
	return r.coolingRefusal(provider.ID, model)
}

// resolveForForward is Resolve with the cooldown gate applied the way the
// legacy bare-model sweep did it: skip a cooling provider while any enabled
// provider serving this model is still open; when every candidate is cooling,
// answer the refusal (429 for a rate/quota pause, 503 for a broken provider).
func (r *Registry) resolveForForward(model string) (
	*providers.ProviderConfig, *sidecar.Client, *RefusalError,
) {
	r.mu.RLock()
	candidates := make([]providers.ProviderConfig, 0, len(r.Config))
	for _, provider := range r.Config {
		if provider.Enabled && r.PlatformEnabled(provider.Platform) && provider.MatchesModel(model) {
			candidates = append(candidates, provider)
		}
	}
	clients := make(map[string]*sidecar.Client, len(r.Clients))
	for id, client := range r.Clients {
		clients[id] = client
	}
	r.mu.RUnlock()
	if len(candidates) == 0 {
		return nil, nil, nil
	}
	if r.Cooldowns == nil {
		provider := candidates[0]
		return &provider, clients[provider.ID], nil
	}
	cooling := []providers.ProviderConfig{}
	for _, provider := range candidates {
		if r.Cooldowns.IsCooling(provider.ID, model, nil) {
			cooling = append(cooling, provider)
			continue
		}
		return &provider, clients[provider.ID], nil
	}
	if len(cooling) == len(candidates) {
		for _, provider := range cooling {
			if isSaturation(r.Cooldowns.ErrorClass(provider.ID), r.Cooldowns.Reason(provider.ID)) {
				return nil, nil, r.coolingRefusal(provider.ID, model)
			}
		}
		return nil, nil, r.coolingRefusal(cooling[0].ID, model)
	}
	return nil, nil, nil
}

// decisionOf extracts the classified verdict an error carries, when it has
// one. The sidecar and zcode-family adapters record their decision on
// UpstreamError; workbuddy records it on StreamFailure. An error without a
// riding verdict (transport failure, mapped code) is rebuilt from its code
// the way legacy retry did, with a 504 falling back to NetworkFailure.
func decisionOf(err error) *classify.FailureDecision {
	var upstream *sidecar.UpstreamError
	if errors.As(err, &upstream) {
		if upstream.Decision != nil {
			return upstream.Decision
		}
		if rebuilt := classify.DecisionForCode(upstream.Code); rebuilt != nil {
			return rebuilt
		}
		if upstream.Status == 504 {
			network := classify.NetworkFailure()
			return &network
		}
		return nil
	}
	// qoder, grok, vibe and codearts alias zcode.UpstreamError.
	var native *zcode.UpstreamError
	if errors.As(err, &native) {
		if native.Decision != nil {
			return native.Decision
		}
		// Vibe and codearts direct errors now arrive classified (gateway
		// vocabulary codes), and the stateless classifier attaches no
		// verdict. Rebuild one from the code exactly like legacy
		// decision_for_code(exc.code or "upstream_error"): transient codes
		// retry/cool, contract and pool codes do neither.
		if rebuilt := classify.DecisionForCode(native.Code); rebuilt != nil {
			return rebuilt
		}
		if native.Status == 504 {
			network := classify.NetworkFailure()
			return &network
		}
		return nil
	}
	var streamFailure *workbuddy.StreamFailure
	if errors.As(err, &streamFailure) {
		if streamFailure.Decision != nil {
			return streamFailure.Decision
		}
		return classify.DecisionForCode(streamFailure.Code)
	}
	return nil
}

// markTerminalFailure arms the provider cooldown from an error after retries
// are exhausted (legacy _mark_failure). Contract errors never arm one; a
// multi-key external route's per-key 429/quota is the pool's own business
// and leaves the route open.
func (r *Registry) markTerminalFailure(
	provider *providers.ProviderConfig,
	client *sidecar.Client,
	model string,
	err error,
) {
	r.markTerminalFailureDecision(provider, client, model, decisionOf(err))
}

// markTerminalFailureDecision is _mark_failure for a verdict the retry
// executor already resolved: its onTerminal callback hands back the exact
// decision that stopped the request, reset instant included.
func (r *Registry) markTerminalFailureDecision(
	provider *providers.ProviderConfig,
	client *sidecar.Client,
	model string,
	decision *classify.FailureDecision,
) {
	gate := r.Cooldowns
	if gate == nil || provider == nil {
		return
	}
	if decision == nil {
		return
	}
	if decision.ContractError || decision.Action == classify.ActionNone {
		return
	}
	if keyLevelCooling(decision, client) {
		log.Printf("provider %s kept open after a key-level %s (other keys still usable)",
			provider.ID, decision.Code)
		return
	}
	scopeModel := ""
	if (decision.Action == classify.ActionQuotaReset && provider.Platform == "zcode") ||
		decision.Code == "function_degraded" {
		scopeModel = model
	}
	until := gate.Mark(provider.ID, schedulerDecision(decision), nil, scopeModel)
	if until == nil {
		return
	}
	errorClass := string(decision.ErrorClass)
	gate.NoteReason(provider.ID, decision.Code, &errorClass)
	if scopeModel != "" {
		log.Printf("provider %s model %s cooling until %s after %s (other models keep serving)",
			provider.ID, scopeModel, until.UTC().Format(time.RFC3339), decision.Code)
		return
	}
	log.Printf("provider %s cooling until %s after %s",
		provider.ID, until.UTC().Format(time.RFC3339), decision.Code)
}

// keyLevelCooling mirrors legacy _key_level_cooling: only an external route
// with more than one key has somewhere else to go, so one key's 429/quota
// wall is not the route's.
func keyLevelCooling(decision *classify.FailureDecision, client *sidecar.Client) bool {
	if decision.ErrorClass != classify.ClassRateLimit && decision.ErrorClass != classify.ClassQuota {
		return false
	}
	if decision.Action == classify.ActionBanAccount {
		return false
	}
	if client == nil || client.Pool == nil {
		// A native route: only a quota wall that parks a model-side window
		// qualifies; a native rate limit is genuine route saturation.
		return decision.ErrorClass == classify.ClassQuota && decision.Action == classify.ActionQuotaReset
	}
	return client.Pool.Len() > 1
}

// schedulerDecision adapts the classified verdict to the cooldown gate's
// decision record.
func schedulerDecision(decision *classify.FailureDecision) scheduler.FailureDecision {
	out := scheduler.FailureDecision{
		ErrorClass:    string(decision.ErrorClass),
		Action:        string(decision.Action),
		Code:          decision.Code,
		ContractError: decision.ContractError,
		ResetAt:       decision.ResetAt,
	}
	if decision.CooldownSeconds != nil {
		seconds := float64(*decision.CooldownSeconds)
		out.CooldownSeconds = &seconds
	}
	return out
}
