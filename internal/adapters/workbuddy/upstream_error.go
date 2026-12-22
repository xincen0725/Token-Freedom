// Package workbuddy — P8 upstream-error slice: turning one failed HTTP
// response into the classified failure the caller acts on (legacy
// providers/workbuddy_native.py _upstream_error).
//
// WorkBuddy reports balance and model ceilings as HTTP 429 and a ban as
// 403/11140, so classifying by status alone either cools an exhausted
// account for 90 s or retries a ban. Decide reads the business code out of
// the body first and only then falls back to the status table; the decision
// rides on the error so the adapter can act on it (cool the account, disable
// it, rotate) without re-parsing anything.
package workbuddy

import (
	"encoding/json"
	"strconv"

	"github.com/xincen0725/token-freedom/internal/core/classify"
)

// UpstreamError is one classified failed response, with the fields the
// adapter acts on.
type UpstreamError struct {
	// Status is the HTTP status the caller would see if this were the final
	// answer (still 429 for a 6004 ceiling, still 400 for a malformed body).
	Status  int
	Code    string
	Message string
	// Decision is the classifier's verdict and the kernel's next move.
	Decision classify.FailureDecision
	// RetryAfter is the upstream's own stated wait, when it gave one.
	RetryAfter *float64
	// ResetAt is the instant the window reopens, read from the body (0 when
	// the body has none).
	ResetAt float64
}

func (e *UpstreamError) Error() string { return e.Message }

// UpstreamErrorOf ports _upstream_error.
//
// status is the HTTP status; raw is the reply body; retryAfter the wait the
// response stated (nil when none); now is the wall clock used by ResetEpoch.
func UpstreamErrorOf(status int, raw []byte, retryAfter *float64, now float64) *UpstreamError {
	var parsed any
	var text string
	if len(raw) > 0 {
		text = string(raw)
		_ = json.Unmarshal(raw, &parsed)
	}
	decision := classify.Decide(status, parsed, "workbuddy", nil)
	if status == 400 && decision.ErrorClass != classify.ClassClientError {
		// A 400 means the caller's body was wrong, whatever business code the
		// upstream attached. Cooling accounts for it is pure loss: the same
		// body fails the same way on every account, and a bad image or an
		// oversized prompt would walk the whole pool. Keep the code visible
		// in the message, but do not rotate and do not cool.
		decision = classify.FailureDecision{
			ErrorClass:    classify.ClassClientError,
			HTTPStatus:    400,
			Code:          "invalid_request",
			ErrorType:     "invalid_request_error",
			Retryable:     false,
			ContractError: true,
			Action:        classify.ActionNone,
			PlatformCode:  decision.PlatformCode,
		}
	}
	excerpt := text
	if len(excerpt) > 600 {
		excerpt = excerpt[:600]
	}
	return &UpstreamError{
		Status:     status,
		Code:       decision.Code,
		Message:    "workbuddy HTTP " + strconv.Itoa(status) + ": " + excerpt,
		Decision:   decision,
		RetryAfter: retryAfter,
		ResetAt:    ResetEpoch(raw, now),
	}
}

// DecisionView is the slice NoteFailure reads out of the classified error.
func (e *UpstreamError) DecisionView() FailureDecisionView {
	view := FailureDecisionView{
		Action:       string(e.Decision.Action),
		Code:         e.Decision.Code,
		PlatformCode: e.Decision.PlatformCode,
	}
	if e.Decision.CooldownSeconds != nil {
		view.CooldownSeconds = *e.Decision.CooldownSeconds
	}
	return view
}
