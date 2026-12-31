package service

import (
	"log"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// applyImageHistory is the legacy routes._apply_image_history gate: drop
// images older than the operator's retained-turn window before the request
// reaches any adapter. Runs in ForwardWithOptions after routing and before
// the loop guard, so every protocol and every platform share one rule and
// stale oversized images are gone before an adapter's image size check sees
// them. Never fails a request: a nil store or a zero window leaves the
// canonical request untouched.
func (r *Registry) applyImageHistory(request contracts.CanonicalRequest) contracts.CanonicalRequest {
	if r == nil || r.Settings == nil {
		return request
	}
	rounds := r.Settings.ImageRetainLimit()
	if rounds <= 0 {
		return request
	}
	messages, stats := contracts.TrimHistoryImages(request.Messages, rounds)
	if stats.Dropped == 0 {
		return request
	}
	log.Printf("image history trimmed: retain=%d cutoff=%d dropped=%d retained=%d",
		rounds, stats.Cutoff, stats.Dropped, stats.Retained)
	request.Messages = messages
	return request
}
