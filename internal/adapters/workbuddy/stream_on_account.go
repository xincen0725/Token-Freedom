// Package workbuddy — P8 stream-on-account slice: one account's attempt
// including the prompt-level rescue ladder and the one-refresh retry
// (legacy providers/workbuddy_native.py _stream_on_account lines
// 3249-3328).
//
// The rescue stages exist because the upstream's channel check reads the
// system prompt; they stay on the same account on purpose, since another
// account would reject the same text for the same reason.
package workbuddy

import (
	"github.com/xincen0725/token-freedom/internal/core/classify"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// StreamOnAccountOptions are the per-account inputs the ladder reads.
type StreamOnAccountOptions struct {
	Once StreamOnceOptions
	// PromptMode is the operator prompt mode: "replace" opts out of the
	// rescue (the operator has taken over the system prompt, and silently
	// rewriting it would defeat that).
	PromptMode string
	// Cache is the rescue stage cache; nil builds a throwaway one for this
	// call (the caller normally passes the client's long-lived cache).
	Cache *RescueStageCache
	// Refresh performs the one token refresh on the 401 branch; nil skips
	// the retry and fails as auth_expired.
	Refresh func(*AccountFields) bool
	// Now is the wall clock for the cache TTL and quota stamps.
	Now func() float64
	// Tools is the request's tool list, used only for the fingerprint.
	Tools any
	// System is the resolved system text, used only for the fingerprint.
	System string
	// Fingerprint is a precomputed rescue fingerprint; "" means compute one
	// from Once/Fingerprint inputs when the cache is non-empty.
	Fingerprint string
}

// StreamOnAccount runs one account's attempt through the rescue ladder.
//
// The ladder:
//
//  1. a cached stage (when the cache is non-empty) is tried first; a cached
//     stage that is blocked again is evicted immediately and the request
//     falls back to the original text — a stale entry must never be trusted
//     twice;
//  2. the original request is tried; success clears the cache entry for this
//     request shape;
//  3. on a channel block (and not in replace mode) the three stages are
//     tried in order; the one that gets through is remembered;
//  4. on a 401 the credential is refreshed once and the original request is
//     retried; a second 401 means the credential is gone, not stale.
func StreamOnAccount(
	request contracts.CanonicalRequest,
	account *AccountFields,
	opts StreamOnAccountOptions,
	transport ChatTransport,
) ([]contracts.CanonicalEvent, *StreamOnceError) {
	cache := opts.Cache
	if cache == nil {
		cache = NewRescueStageCache()
	}
	// Rescue cache: only consulted when it is non-empty, so a cold gateway
	// never pays to hash a long system prompt.
	cacheKey := ""
	cachedStage := ""
	if cache.NonEmpty() {
		cacheKey = opts.Fingerprint
		if cacheKey == "" {
			cacheKey = RescueFingerprint(opts.Once.Body.Realm, request.Model, opts.Once.Body.PromptMode, opts.System, opts.Tools)
		}
		cachedStage = cache.Get(cacheKey)
	}
	if cachedStage != "" {
		stageOpts := opts.Once
		stageOpts.Body.Stage = cachedStage
		events, err := StreamOnce(request, account, stageOpts, transport)
		if err == nil {
			return events, nil
		}
		if err.ChannelBlocked {
			// A cached stage that is blocked again is worthless: drop it and
			// fall back to the original text before trying others.
			cache.Invalidate(cacheKey)
		} else {
			return nil, err
		}
	}
	events, err := StreamOnce(request, account, opts.Once, transport)
	if err == nil {
		if cacheKey != "" {
			// Legacy set(key, "") — a no-op by Set's own early return; kept
			// verbatim so the intent ("clear the stage for this shape") stays
			// visible without pretending it does something it never did.
			cache.Set(cacheKey, "")
		}
		return events, nil
	}
	if err.ChannelBlocked {
		if opts.PromptMode == "replace" {
			decision := channelBlockedDecision()
			return nil, &StreamOnceError{
				Code:    "channel_blocked",
				Message: "上游判定渠道校验失败（11-128），replace 模式下不自动抢救",
				Status:  400, Decision: decision, ChannelBlocked: true,
			}
		}
		var last *StreamOnceError = err
		for _, stage := range RescueStages {
			stageOpts := opts.Once
			stageOpts.Body.Stage = stage
			events, stageErr := StreamOnce(request, account, stageOpts, transport)
			if stageErr == nil {
				if cacheKey != "" {
					cache.Set(cacheKey, stage)
				}
				return events, nil
			}
			if stageErr.ChannelBlocked {
				last = stageErr
				continue
			}
			// A non-channel failure ends the ladder on that stage.
			return nil, stageErr
		}
		_ = last
		return nil, &StreamOnceError{
			Code:    "channel_blocked",
			Message: "上游判定渠道校验失败（11-128），三阶抢救均未通过",
			Status:  400, Decision: channelBlockedDecision(), ChannelBlocked: true,
		}
	}
	if err.TokenExpired {
		// One refresh, one retry. A second 401 means the credential is gone,
		// not stale, and the account is parked with a reason.
		if opts.Refresh == nil || !opts.Refresh(account) {
			return nil, &StreamOnceError{
				Code: "auth_expired", Message: "workbuddy credential expired; sign in again",
				Status: 401, TokenExpired: true, Decision: err.Decision,
			}
		}
		events, retryErr := StreamOnce(request, account, opts.Once, transport)
		if retryErr != nil {
			return nil, retryErr
		}
		return events, nil
	}
	return nil, err
}

func channelBlockedDecision() *classify.FailureDecision {
	if decision := classify.DecisionForCode("channel_blocked"); decision != nil {
		return decision
	}
	return &classify.FailureDecision{
		ErrorClass:    classify.ClassClientError,
		HTTPStatus:    400,
		Code:          "channel_blocked",
		ErrorType:     "invalid_request_error",
		Retryable:     false,
		ContractError: true,
		Action:        classify.ActionNone,
	}
}
