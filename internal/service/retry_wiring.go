// Package service — P8 route-level retry slice: the legacy
// providers/retry.py resilient_stream executor wired into the request path
// (app.state.retry_policy = RetryPolicy()). Every forwarding path — the
// sidecar client and each native adapter — runs its attempts beneath this
// layer; the cooldown gate is armed from the verdict onTerminal hands back,
// never from a second guess after the error was already unwrapped.
package service

import (
	"errors"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
	"github.com/xincen0725/token-freedom/internal/core/classify"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/core/retry"
	"github.com/xincen0725/token-freedom/internal/sidecar"
)

// retryFailureOf translates a typed adapter error into the executor's
// Failure. The verdict rides along when the adapter recorded one; errors
// with no verdict (pool refusals, unknown codes) come back undecided and
// resilient_stream returns them without retrying or arming a cooldown.
func retryFailureOf(err error) *retry.Failure {
	var sidecarErr *sidecar.UpstreamError
	if errors.As(err, &sidecarErr) {
		return &retry.Failure{Code: sidecarErr.Code, Message: sidecarErr.Message, Decision: decisionOf(err)}
	}
	// qoder, grok, vibe and codearts alias zcode.UpstreamError.
	var nativeErr *zcode.UpstreamError
	if errors.As(err, &nativeErr) {
		return &retry.Failure{Code: nativeErr.Code, Message: nativeErr.Message, Decision: decisionOf(err)}
	}
	var streamFailure *workbuddy.StreamFailure
	if errors.As(err, &streamFailure) {
		return &retry.Failure{Code: streamFailure.Code, Message: streamFailure.Message, Decision: decisionOf(err)}
	}
	return &retry.Failure{Message: err.Error()}
}

// retryTerminal returns the onTerminal callback that arms the provider
// cooldown once retries are exhausted (legacy _mark_failure through
// resilient_stream's on_terminal). A nil client marks a native route.
func (r *Registry) retryTerminal(
	provider *providers.ProviderConfig,
	client *sidecar.Client,
	model string,
) func(*classify.FailureDecision) {
	return func(decision *classify.FailureDecision) {
		r.markTerminalFailureDecision(provider, client, model, decision)
	}
}

// resilientNative runs one native provider turn under the route-level retry
// executor. attempt performs one fresh upstream turn through the emit sink it
// is handed and returns the adapter's typed error (nil on success). The
// original error is what the caller gets back; the executor only decides
// whether another attempt is worth making and arms the cooldown when it is
// not.
func (r *Registry) resilientNative(
	provider *providers.ProviderConfig,
	model string,
	sink *streamSink,
	attempt func(attemptEmit func(contracts.CanonicalEvent) error) error,
) error {
	var last error
	factory := func(attemptEmit func(contracts.CanonicalEvent) error) *retry.Failure {
		var sinkErr error
		err := attempt(func(event contracts.CanonicalEvent) error {
			if sinkErr != nil {
				return sinkErr
			}
			if failure := sink.emit(event); failure != nil {
				sinkErr = failure
				return failure
			}
			return nil
		})
		if err == nil {
			last = nil
			return nil
		}
		last = err
		if sinkErr != nil {
			// The consumer's own sink failed while events were delivered.
			// Adapters wrap that as an upstream_error; it is neither an
			// upstream verdict to cool on nor something to replay.
			return &retry.Failure{Message: err.Error()}
		}
		// A pre-stream ERROR frame or an already-rendered in-band error
		// ends the turn logically; whatever the adapter reported after it
		// (if anything) is not a retryable upstream verdict.
		if sink.halted() {
			return &retry.Failure{Message: err.Error()}
		}
		return retryFailureOf(err)
	}
	failure := retry.ResilientStream(factory, provider.ID, r.retryPolicy(), sink.emit,
		r.retryTerminal(provider, nil, model), r.retrySleep())
	if failure == nil {
		return nil
	}
	if last != nil {
		return last
	}
	return errors.New(failure.Error())
}

// nativeStatusOf is the HTTP status the native adapter's own error carries.
func nativeStatusOf(err error) int {
	var upstream *zcode.UpstreamError
	if errors.As(err, &upstream) && upstream.Status != 0 {
		return upstream.Status
	}
	return 502
}
