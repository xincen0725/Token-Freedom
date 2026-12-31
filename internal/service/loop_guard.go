package service

import (
	"log"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/loopguard"
)

// applyLoopGuard is the legacy routes._apply_loop_guard gate: after the
// runtime is resolved and before the body is forwarded, nudge a model that
// keeps repeating the same tool call by appending one diagnostic to the last
// tool result (legacy core/loop_guard.py). It runs for every protocol through
// ForwardWithOptions and never breaks a request: missing settings or a
// disabled guard leave the canonical request untouched.
func (r *Registry) applyLoopGuard(request contracts.CanonicalRequest) contracts.CanonicalRequest {
	if r == nil || r.Settings == nil {
		return request
	}
	repeat, window := r.Settings.LoopGuard()
	if repeat <= 0 || window <= 0 {
		return request
	}
	updated, verdict := loopguard.Apply(request, window, repeat, loopguard.DefaultExempt)
	if !verdict.Detected() || len(updated.Messages) == 0 || len(request.Messages) == 0 {
		return request
	}
	lastUpdated := updated.Messages[len(updated.Messages)-1].Text()
	lastOriginal := request.Messages[len(request.Messages)-1].Text()
	if lastUpdated == lastOriginal {
		return request
	}
	tool := verdict.Tool
	if tool == "" {
		tool = "tool"
	}
	log.Printf("loop guard: %s repeated %d times in the last %d rounds (%s); nudge appended to the last tool result",
		tool, verdict.Count, verdict.Window, verdict.Kind)
	return updated
}
