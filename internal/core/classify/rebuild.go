package classify

// eventClasses mirrors legacy _EVENT_CLASSES: every PlatformRule.code must
// resolve here, or decision_for_code returns nil and no cooldown is armed.
var eventClasses = map[string]ErrorClass{
	"auth_expired":               ClassAuthExpired,
	"quota_exhausted":            ClassQuota,
	"risk_control":               ClassRiskControl,
	"permission_denied":          ClassClientError,
	"model_not_entitled":         ClassClientError,
	"rate_limited":               ClassRateLimit,
	"request_rate_limited":       ClassRateLimit,
	"model_daily_limit":          ClassQuota,
	"too_many_sessions":          ClassClientError,
	"plan_not_activated":         ClassClientError,
	"seat_not_assigned":          ClassClientError,
	"model_error":                ClassUpstream5XX,
	"model_unavailable":          ClassClientError,
	"invalid_request":            ClassClientError,
	"protocol_error":             ClassProtocol,
	"upstream_timeout":           ClassNetwork,
	"upstream_disconnected":      ClassNetwork,
	"upstream_error":             ClassUpstream5XX,
	"daily_limit":                ClassQuota,
	"upstream_queued":            ClassRateLimit,
	"upstream_unavailable":       ClassUpstream5XX,
	"network_error":              ClassNetwork,
	"content_filtered":           ClassClientError,
	"context_too_long":           ClassClientError,
	"not_supported":              ClassClientError,
	"model_not_found":            ClassClientError,
	"model_not_allowed":          ClassClientError,
	"unsupported_client_version": ClassClientError,
	"access_denied":              ClassClientError,
	"feature_restricted":         ClassClientError,
	"region_restricted":          ClassClientError,
	"session_busy":               ClassClientError,
	"session_not_found":          ClassClientError,
	"harness_saturated":          ClassUpstream5XX,
	"account_suspended":          ClassRiskControl,
	"daily_limit_reached":        ClassQuota,
	"sensitive_content":          ClassRiskControl,
	"prompt_too_long":            ClassClientError,
	"sandbox_failed":             ClassUpstream5XX,
}

// classDefaults mirrors legacy _CLASS_DEFAULTS.
var classDefaults = map[ErrorClass]struct {
	Status    int
	Code      string
	ErrorType string
	Retryable bool
	Action    Action
	Cooldown  *int
}{
	ClassRateLimit:   {429, "rate_limited", "rate_limit_error", true, ActionCooldown, iptr(90)},
	ClassRiskControl: {403, "risk_control", "permission_error", true, ActionCooldown, iptr(600)},
	ClassAuthExpired: {401, "auth_expired", "authentication_error", true, ActionDisableAccount, nil},
	ClassQuota:       {402, "quota_exhausted", "quota_error", true, ActionQuotaReset, nil},
	ClassProtocol:    {502, "protocol_error", "upstream_error", false, ActionCooldown, iptr(60)},
	ClassUpstream5XX: {502, "upstream_error", "upstream_error", true, ActionCooldown, iptr(60)},
	ClassNetwork:     {504, "upstream_timeout", "upstream_error", true, ActionCooldown, iptr(30)},
	ClassClientError: {400, "invalid_request", "invalid_request_error", false, ActionNone, nil},
}

// codeActions carries the rebuild overrides (legacy _CODE_ACTIONS).
var codeActions = map[string]struct {
	Action    Action
	Retryable bool
	Cooldown  *int
}{
	"account_suspended": {ActionBanAccount, false, iptr(1800)},
	"sensitive_content": {ActionNone, false, nil},
}

// DecisionForCode rebuilds a decision from an ApiError code (the runtime
// cooldown path, legacy decision_for_code). Returns nil for unknown codes.
func DecisionForCode(code string) *FailureDecision {
	class, ok := eventClasses[code]
	if !ok {
		return nil
	}
	def := classDefaults[class]
	status, errorType := def.Status, def.ErrorType
	if code == "model_not_entitled" {
		status, errorType = 403, "permission_error"
	}
	action, retryable, cooldown := def.Action, def.Retryable, def.Cooldown
	if override, ok := codeActions[code]; ok {
		action, retryable, cooldown = override.Action, override.Retryable, override.Cooldown
	}
	decision := &FailureDecision{
		ErrorClass:      class,
		HTTPStatus:      status,
		Code:            code,
		ErrorType:       errorType,
		Retryable:       retryable,
		ContractError:   class == ClassClientError || class == ClassProtocol,
		Action:          action,
		CooldownSeconds: cooldown,
	}
	if decision.Code == "" {
		decision.Code = def.Code
	}
	return decision
}
