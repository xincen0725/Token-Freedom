package service

import (
	"errors"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
	"github.com/xincen0725/token-freedom/internal/core/classify"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/render"
	"github.com/xincen0725/token-freedom/internal/sidecar"
)

// streamSink is the route-side chat renderer for one request. It ports the
// legacy pipeline around the upstream stream:
//
//	resilient_stream -> _raise_if_failed_before_stream -> render_chat_stream
//
// Nothing is written to out until a real (non-error) event arrives, so a
// turn that fails before producing output stays a plain HTTP error. The
// first non-error event flushes the announcement plus that event's frames
// (legacy _prefetch_first: headers are decided from the first real event,
// including the compaction report when a sidecar prepared one).
//
// An ERROR frame before anything was sent is remembered as the classified
// pre-stream failure (preErr); the caller surfaces it as a real HTTP error
// via finish. Once anything has been sent the writer turns an ERROR frame
// into the SSE error frame followed by [DONE], HTTP status already 200.
type streamSink struct {
	writer  *render.ChatStreamWriter
	out     func(string) error
	model   string
	sent    bool
	stopped bool
	preErr  *classify.APIError
}

func newStreamSink(model string, out func(string) error) *streamSink {
	return &streamSink{writer: render.NewChatStreamWriter(model), out: out, model: model}
}

// halted reports that the stream already reached its logical end (an error
// was raised or an error frame was rendered): the retry executor must not
// retry, cool, or keep feeding a later attempt.
func (s *streamSink) halted() bool { return s.stopped || s.preErr != nil }

func (s *streamSink) emit(event contracts.CanonicalEvent) error {
	if s.halted() {
		return nil
	}
	if event.Type == contracts.EventTypeError {
		if event.Error == nil {
			return nil
		}
		if !s.sent {
			s.preErr = classify.APIErrorForEvent(event.Error.Code, event.Error.Message)
			s.stopped = true
			return nil
		}
		// Already streaming: legacy render_chat_stream turns the in-band
		// error event into an SSE error frame and closes.
		frames := s.writer.Feed(event, s.model)
		s.stopped = true
		return s.out(joinFrames(frames))
	}
	frames := s.writer.Feed(event, s.model)
	if !s.sent {
		s.sent = true
		return s.out(joinFrames(s.writer.Frames()))
	}
	if len(frames) == 0 {
		return nil
	}
	return s.out(joinFrames(frames))
}

// finish ends the stream after the attempt loop returned err.
//
//   - a pre-stream error frame already won: answer its classified HTTP error;
//   - err == nil: success, close the stream (flushes announcement+final on
//     an empty turn, legacy's announce-then-close for zero events);
//   - err != nil and nothing was sent: the original failure, status untouched
//     (the httpd boundary classifies it with PresentError);
//   - err != nil and output already went out: the stream is already 200, so
//     the raised error becomes an in-band error frame carrying the typed
//     code/message and only the retryable flag the adapter attached.
func (s *streamSink) finish(err error) (int, error) {
	if s.preErr != nil {
		return s.preErr.Status, s.preErr
	}
	if err == nil {
		if s.stopped {
			return 0, nil
		}
		closing := s.writer.Close(s.model)
		if !s.sent {
			s.sent = true
			return 0, s.out(joinFrames(s.writer.Frames()))
		}
		return 0, s.out(joinFrames(closing))
	}
	if !s.sent {
		return statusForError(err), err
	}
	if s.stopped {
		return 0, nil
	}
	s.stopped = true
	event := contracts.CanonicalEvent{
		Type: contracts.EventTypeError,
		Error: &contracts.EventError{
			Code:      typedErrorCode(err),
			Message:   err.Error(),
			Retryable: attachedRetryable(err),
		},
	}
	frames := s.writer.Feed(event, s.model)
	if outErr := s.out(joinFrames(frames)); outErr != nil {
		return 0, outErr
	}
	return 0, nil
}

// typedErrorCode is the code the legacy exception object carries (exc.code),
// before any event mapping. An untyped failure reads as upstream_error.
func typedErrorCode(err error) string {
	var sidecarErr *sidecar.UpstreamError
	if errors.As(err, &sidecarErr) {
		return orDefault(sidecarErr.Code, "upstream_error")
	}
	var nativeErr *zcode.UpstreamError
	if errors.As(err, &nativeErr) {
		return orDefault(nativeErr.Code, "upstream_error")
	}
	var streamFailure *workbuddy.StreamFailure
	if errors.As(err, &streamFailure) {
		return orDefault(streamFailure.Code, "upstream_error")
	}
	var apiErr *classify.APIError
	if errors.As(err, &apiErr) {
		return orDefault(apiErr.Code, "upstream_error")
	}
	return "upstream_error"
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func typedErrorMessage(err error) string {
	var sidecarErr *sidecar.UpstreamError
	if errors.As(err, &sidecarErr) && sidecarErr.Message != "" {
		return sidecarErr.Message
	}
	var nativeErr *zcode.UpstreamError
	if errors.As(err, &nativeErr) && nativeErr.Message != "" {
		return nativeErr.Message
	}
	var streamFailure *workbuddy.StreamFailure
	if errors.As(err, &streamFailure) && streamFailure.Message != "" {
		return streamFailure.Message
	}
	return err.Error()
}

// attachedRetryable reads only the verdict the adapter attached to the
// error (exc.decision.retryable). It deliberately does not rebuild one from
// the code: a classified APIError from the stateless edge has no decision,
// so its in-band event is retryable=false even when the code is transient
// (oracle: vibe 500 late -> retryable false, yet the on_terminal cooldown
// still fired from its rebuilt verdict).
func attachedRetryable(err error) bool {
	var sidecarErr *sidecar.UpstreamError
	if errors.As(err, &sidecarErr) {
		return sidecarErr.Decision != nil && sidecarErr.Decision.Retryable
	}
	var nativeErr *zcode.UpstreamError
	if errors.As(err, &nativeErr) {
		return nativeErr.Decision != nil && nativeErr.Decision.Retryable
	}
	var streamFailure *workbuddy.StreamFailure
	if errors.As(err, &streamFailure) {
		return streamFailure.Decision != nil && streamFailure.Decision.Retryable
	}
	return false
}

// statusForError is the HTTP status the adapter's own error object carries
// when it is raised with no output yet. It mirrors workbuddyStatusOf /
// nativeStatusOf for the typed families.
func statusForError(err error) int {
	var refusal *RefusalError
	if errors.As(err, &refusal) {
		return refusal.Status
	}
	var sidecarErr *sidecar.UpstreamError
	if errors.As(err, &sidecarErr) {
		return sidecarErr.Status
	}
	var apiErr *classify.APIError
	if errors.As(err, &apiErr) {
		return apiErr.Status
	}
	var workErr *workbuddy.StreamFailure
	if errors.As(err, &workErr) {
		return workbuddyStatusOf(err)
	}
	// Pool refusals are identified by type, not by text: StatusForError
	// must report 429/503 the way the workbuddy route always did.
	var busy *workbuddy.ErrPoolBusy
	if errors.As(err, &busy) {
		return 429
	}
	var noCapacity *workbuddy.ErrNoCapacity
	if errors.As(err, &noCapacity) {
		return 503
	}
	var nativeErr *zcode.UpstreamError
	if errors.As(err, &nativeErr) {
		return nativeStatusOf(err)
	}
	return 502
}

// TypedErrorCode exposes the error object's own code (legacy exc.code) for
// the HTTP boundary's in-band error frame.
func TypedErrorCode(err error) string { return typedErrorCode(err) }

// TypedErrorMessage exposes the error object's own message (str(exc)).
func TypedErrorMessage(err error) string { return typedErrorMessage(err) }

// AttachedRetryable exposes only the retryable flag carried by the
// adapter-attached verdict.
func AttachedRetryable(err error) bool { return attachedRetryable(err) }

// PresentError is what the HTTP boundary answers for an error that reached
// it with no bytes sent: legacy routes catch every ApiError after
// resilient_stream and hand its code/message to api_error_for_event. The
// adapter's own envelope (upstream status, type, Retry-After) is not passed
// through; only the code and message survive, remapped through the event
// code table (unknown codes -> 502 upstream_error with the code preserved).
func PresentError(err error) *classify.APIError {
	var apiErr *classify.APIError
	if errors.As(err, &apiErr) {
		return apiErr
	}
	code := typedErrorCode(err)
	message := typedErrorMessage(err)
	classified := classify.APIErrorForEvent(code, message)
	// Keep the true message on the Go error when the typed one was empty.
	if classified.Message == "" && err != nil {
		classified.Message = err.Error()
	}
	return classified
}
