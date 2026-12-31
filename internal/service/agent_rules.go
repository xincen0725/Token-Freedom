package service

import (
	"github.com/xincen0725/token-freedom/internal/core/agentrules"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// applyAgentRules is the legacy routes._apply_agent_rules half that injects
// the distilled agent rules: opt-in, scoped to the provider's platform (empty
// scope = every platform), merged into the existing system text (never a
// second system row), and idempotent. The legacy _apply_injection step (the
// operator's own stored blocks) is not ported yet; the rules still run at the
// same position after image-history trimming and before the loop guard.
func (r *Registry) applyAgentRules(request contracts.CanonicalRequest, platform string) contracts.CanonicalRequest {
	if r == nil || r.Settings == nil {
		return request
	}
	enabled, platforms := r.Settings.AgentRulesPolicy()
	if !agentrules.Applies(enabled, platforms, platform) {
		return request
	}
	return agentrules.Inject(request, agentrules.DefaultText())
}
