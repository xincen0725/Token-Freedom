package service

import (
	"errors"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/vibe"
	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
	"github.com/xincen0725/token-freedom/internal/core/classify"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

func textEvent(text string) contracts.CanonicalEvent {
	return contracts.CanonicalEvent{Type: contracts.EventTypeTextDelta, Delta: &text}
}

func doneEvent(reason string) contracts.CanonicalEvent {
	return contracts.CanonicalEvent{Type: contracts.EventTypeDone, FinishReason: reason}
}

func newTestSink() (*streamSink, *strings.Builder, *[]string) {
	var frames strings.Builder
	calls := []string{}
	out := func(frame string) error {
		calls = append(calls, frame)
		frames.WriteString(frame)
		return nil
	}
	return newStreamSink("m1", out), &frames, &calls
}

// TestSinkHoldsTheAnnouncementUntilTheFirstRealEvent pins _prefetch_first:
// nothing reaches out() before a non-error event; the first such event
// flushes the announcement plus its own frame in one write.
func TestSinkHoldsTheAnnouncementUntilTheFirstRealEvent(t *testing.T) {
	sink, frames, calls := newTestSink()
	if len(*calls) != 0 || sink.sent {
		t.Fatalf("sink wrote before any event: %v", *calls)
	}
	if err := sink.emit(textEvent("hi")); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 {
		t.Fatalf("first real event must flush one combined write, got %d calls", len(*calls))
	}
	if !strings.Contains(frames.String(), `"role":"assistant"`) || !strings.Contains(frames.String(), `"content":"hi"`) {
		t.Fatalf("announcement + text missing: %s", frames.String())
	}
	if err := sink.emit(textEvent(" there")); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 2 || !strings.Contains((*calls)[1], `"content":" there"`) || strings.Contains((*calls)[1], `"role":"assistant"`) {
		t.Fatalf("second delta must be only its own frame: %v", *calls)
	}
}

// TestSinkPreStreamErrorFrameIsRememberedNotWritten pins the in-band error
// before any output: emit is silent, the sink halts, and finish reports the
// classified APIError instead of closing the stream.
func TestSinkPreStreamErrorFrameIsRememberedNotWritten(t *testing.T) {
	sink, frames, calls := newTestSink()
	errEvent := contracts.CanonicalEvent{Type: contracts.EventTypeError, Error: &contracts.EventError{Code: "rate_limited", Message: "slow", Retryable: true}}
	if err := sink.emit(errEvent); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 0 || frames.Len() != 0 {
		t.Fatalf("pre-stream error frame must not be written: %v", *calls)
	}
	if !sink.halted() || sink.preErr == nil {
		t.Fatal("sink must be halted with the classified pre-stream error")
	}
	// Further events after the error are ignored.
	if err := sink.emit(textEvent("late")); err != nil {
		t.Fatal(err)
	}
	if frames.Len() != 0 {
		t.Fatalf("events after an error frame must be dropped: %q", frames.String())
	}
	status, err := sink.finish(nil)
	if status != 429 {
		t.Fatalf("finish status = %d, want 429", status)
	}
	apiErr, ok := err.(*classify.APIError)
	if !ok || apiErr.Code != "rate_limited" || apiErr.Type != "rate_limit_error" || apiErr.Message != "slow" {
		t.Fatalf("finish err = %#v", err)
	}
	// The event's own retryable flag is not carried onto the HTTP error.
	if apiErr.Retryable || apiErr.Decision != nil || len(apiErr.Headers) != 0 {
		t.Fatalf("apiError must be stateless: %+v", apiErr)
	}
}

// TestSinkInBandErrorAfterOutputBecomesAnErrorFrame pins the already
// streaming path for a canonical ERROR event: the writer renders the error
// JSON frame + [DONE], HTTP stays 200 and finish(nil) is clean.
func TestSinkInBandErrorAfterOutputBecomesAnErrorFrame(t *testing.T) {
	sink, frames, _ := newTestSink()
	if err := sink.emit(textEvent("partial")); err != nil {
		t.Fatal(err)
	}
	errEvent := contracts.CanonicalEvent{Type: contracts.EventTypeError, Error: &contracts.EventError{Code: "X.429", Message: "slow", Retryable: true}}
	if err := sink.emit(errEvent); err != nil {
		t.Fatal(err)
	}
	if !sink.stopped || sink.preErr != nil {
		t.Fatalf("in-band error after output must stop, not preErr: stopped=%v preErr=%v", sink.stopped, sink.preErr)
	}
	if !strings.Contains(frames.String(), `"error":{"code":"X.429"`) || !strings.Contains(frames.String(), `"retryable":true`) {
		t.Fatalf("error frame missing: %s", frames.String())
	}
	if strings.Count(frames.String(), "data: [DONE]") != 1 {
		t.Fatalf("exactly one [DONE]: %s", frames.String())
	}
	status, err := sink.finish(nil)
	if status != 0 || err != nil {
		t.Fatalf("finish after stopped: %d %v", status, err)
	}
	if strings.Count(frames.String(), "data: [DONE]") != 1 {
		t.Fatalf("finish must not append anything after an in-band error: %s", frames.String())
	}
}

// TestSinkFinishNilClosesAnEmptyTurn pins success with no renderable
// events: announcement + final stop chunk + [DONE] flushed at close.
func TestSinkFinishNilClosesAnEmptyTurn(t *testing.T) {
	sink, frames, _ := newTestSink()
	status, err := sink.finish(nil)
	if status != 0 || err != nil {
		t.Fatalf("finish(nil) = %d %v", status, err)
	}
	got := frames.String()
	for _, needle := range []string{`"role":"assistant"`, `"delta":{}`, `"finish_reason":"stop"`, "data: [DONE]"} {
		if !strings.Contains(got, needle) {
			t.Fatalf("empty turn frames missing %q: %s", needle, got)
		}
	}
	if strings.Count(got, "data: [DONE]") != 1 {
		t.Fatalf("one terminator: %s", got)
	}
}

// TestSinkFinishWithErrorBeforeOutputReturnsTheOriginalError pins that a
// failure raised before any output leaves status and error untouched for
// the HTTP boundary to classify with PresentError.
func TestSinkFinishWithErrorBeforeOutputReturnsTheOriginalError(t *testing.T) {
	sink, frames, _ := newTestSink()
	raw := &zcode.UpstreamError{Status: 503, Code: "no_capacity", Type: "server_error", Message: "vibe 402 额度墙"}
	status, err := sink.finish(raw)
	if status != 503 || err != raw {
		t.Fatalf("finish = %d %v, want the original typed error and its status", status, err)
	}
	if frames.Len() != 0 {
		t.Fatalf("nothing may be written for a pre-stream failure: %q", frames.String())
	}
	presented := PresentError(err)
	if presented.Status != 502 || presented.Code != "no_capacity" || presented.Type != "upstream_error" {
		t.Fatalf("presented: %+v", presented)
	}
}

// TestSinkFinishWithRaisedErrorAfterOutputRendersTheInBandFrame pins the
// mid-stream raised-error path: typed code/message from the error object,
// retryable only from the decision the adapter attached (none for the
// stateless classified errors), followed by a single [DONE].
func TestSinkFinishWithRaisedErrorAfterOutputRendersTheInBandFrame(t *testing.T) {
	sink, frames, _ := newTestSink()
	if err := sink.emit(textEvent("hello")); err != nil {
		t.Fatal(err)
	}
	raw := &zcode.UpstreamError{Status: 502, Code: "upstream_error", Type: "upstream_error", Message: "vibe 500：late"}
	status, err := sink.finish(raw)
	if status != 0 || err != nil {
		t.Fatalf("finish after output = %d %v, want a clean in-band ending", status, err)
	}
	got := frames.String()
	if !strings.Contains(got, `"content":"hello"`) {
		t.Fatalf("text lost: %s", got)
	}
	if !strings.Contains(got, `"error":{"code":"upstream_error","message":"vibe 500：late","retryable":false}`) {
		t.Fatalf("in-band error frame missing/wrong: %s", got)
	}
	if strings.Count(got, "data: [DONE]") != 1 {
		t.Fatalf("exactly one [DONE]: %s", got)
	}
	if !strings.HasSuffix(got, "data: [DONE]\n\n") {
		t.Fatalf("stream must end with [DONE]: %q", got)
	}
}

// TestSinkFinishWithRaisedErrorAfterOutputUsesAttachedVerdictOnly pins the
// retryable flag: only an attached decision feeds it; the code is never
// rebuilt into a verdict for the in-band frame.
func TestSinkFinishWithRaisedErrorAfterOutputUsesAttachedVerdictOnly(t *testing.T) {
	decision := classify.Decide(503, nil, "zcode", nil)
	if decision.Retryable != true {
		t.Fatalf("zcode 503 verdict: %+v", decision)
	}
	raw := &zcode.UpstreamError{Status: 502, Code: "upstream_error", Message: "boom", Decision: &decision}
	if got := AttachedRetryable(raw); !got {
		t.Fatal("an attached retryable verdict must surface as retryable=true")
	}
	// A sidecar-shaped error with no decision stays false even for transient code.
	if AttachedRetryable(&zcode.UpstreamError{Status: 502, Code: "upstream_error"}) {
		t.Fatal("no attached verdict means retryable=false")
	}
}

// TestSinkOutErrorPropagatesFromFinish pins that a consumer failure while
// writing the in-band error frame is surfaced (not swallowed).
func TestSinkOutErrorPropagatesFromFinish(t *testing.T) {
	var frames strings.Builder
	failAfter := 2
	calls := 0
	sink := newStreamSink("m1", func(frame string) error {
		calls++
		if calls >= failAfter {
			return errors.New("client went away")
		}
		frames.WriteString(frame)
		return nil
	})
	if err := sink.emit(textEvent("a")); err != nil {
		t.Fatal(err)
	}
	_, err := sink.finish(&zcode.UpstreamError{Status: 502, Code: "upstream_error", Message: "late"})
	if err == nil || err.Error() != "client went away" {
		t.Fatalf("finish err = %v, want the consumer failure", err)
	}
}

// TestAttachedRetryableReadsVibeForbiddenDecision pins that a typed
// UpstreamFailure converted with a decision still reports it.
func TestTypedErrorAccessorsCoverClassifiedErrors(t *testing.T) {
	raw := &vibe.UpstreamError{Status: 401, Code: "invalid_api_key", Message: "vibe 401：..."}
	if TypedErrorCode(raw) != "invalid_api_key" || TypedErrorMessage(raw) != "vibe 401：..." || AttachedRetryable(raw) {
		t.Fatalf("vibe accessors: %s / %s / %v", TypedErrorCode(raw), TypedErrorMessage(raw), AttachedRetryable(raw))
	}
	if TypedErrorCode(errors.New("x")) != "upstream_error" {
		t.Fatalf("untyped code: %s", TypedErrorCode(errors.New("x")))
	}
}
