// Package classify turns an upstream failure into one of the eight frozen
// error classes plus the kernel's next move. Mirrors legacy core/classify.py
// (P2 module #2): the mapping rules are behaviour-pinned by the legacy
// platform-code test batteries.
package classify

// ErrorClass is the eight-class frozen taxonomy (legacy core/adapter.py).
type ErrorClass string

const (
	ClassRateLimit   ErrorClass = "rate_limit"
	ClassRiskControl ErrorClass = "risk_control"
	ClassAuthExpired ErrorClass = "auth_expired"
	ClassQuota       ErrorClass = "quota_exhausted"
	ClassProtocol    ErrorClass = "protocol"
	ClassUpstream5XX ErrorClass = "upstream_5xx"
	ClassNetwork     ErrorClass = "network"
	ClassClientError ErrorClass = "client_error"
)

// Action decides what the kernel may do with the failing account.
type Action string

const (
	ActionNone           Action = "none"
	ActionCooldown       Action = "cooldown"
	ActionDisableAccount Action = "disable_account"
	ActionBanAccount     Action = "ban_account"
	ActionQuotaReset     Action = "quota_reset"
)

// PlatformRule is one recorded upstream business code.
type PlatformRule struct {
	Class           ErrorClass
	HTTPStatus      int
	Code            string
	Retryable       bool
	CooldownSeconds *int
	Action          *Action
}

// FailureDecision is one classified failure + the kernel's next move.
type FailureDecision struct {
	ErrorClass      ErrorClass
	HTTPStatus      int
	Code            string
	ErrorType       string
	Retryable       bool
	ContractError   bool
	Action          Action
	CooldownSeconds *int
	PlatformCode    string
	ResetAt         *float64
	RetryAfter      *float64
}

func iptr(v int) *int         { return &v }
func fptr(v float64) *float64 { return &v }
func aptr(v Action) *Action   { return &v }

// cooldownFor is the legacy class-default ladder inside decide.
var cooldownFor = map[ErrorClass]int{
	ClassRateLimit:   90,
	ClassRiskControl: 600,
	ClassProtocol:    60,
	ClassUpstream5XX: 60,
	ClassNetwork:     30,
}

// PlatformCodes is the recorded platform business-code table. Each platform
// file adds its own entry in init(), and the gobuildcheck below guarantees
// every rule's code appears in eventClasses (legacy test_qoder_codes.py
// test_every_platform_code_is_resolvable_for_cooldown).
var PlatformCodes = map[string]map[string]PlatformRule{}

// statusRules applies the platform-agnostic HTTP fallback.
var statusRules = map[int]struct {
	Class      ErrorClass
	HTTPStatus int
	Code       string
	ErrorType  string
	Retryable  bool
	Action     Action
	Cooldown   *int
}{
	400: {ClassClientError, 400, "invalid_request", "invalid_request_error", false, ActionNone, nil},
	401: {ClassAuthExpired, 401, "auth_expired", "authentication_error", true, ActionDisableAccount, nil},
	402: {ClassQuota, 402, "quota_exhausted", "quota_error", true, ActionQuotaReset, nil},
	// 403 is *permission*, not risk control; four vendors document it that way.
	403: {ClassClientError, 403, "permission_denied", "permission_error", false, ActionNone, nil},
	404: {ClassProtocol, 502, "protocol_error", "upstream_error", false, ActionCooldown, iptr(60)},
	409: {ClassProtocol, 502, "protocol_error", "upstream_error", false, ActionCooldown, iptr(60)},
	422: {ClassClientError, 400, "invalid_request", "invalid_request_error", false, ActionNone, nil},
	429: {ClassRateLimit, 429, "rate_limited", "rate_limit_error", true, ActionCooldown, iptr(90)},
}

// platformStatusRules overrides the generic fallback for platforms whose
// documented meaning differs (Qoder/WorkBuddy 403 -> risk control, Qoder 402
// quota / 413 prompt / 404 model).
var platformStatusRules = map[string]map[int]PlatformRule{
	"workbuddy": {
		403: {Class: ClassRiskControl, HTTPStatus: 403, Code: "risk_control", Retryable: false, CooldownSeconds: iptr(1800), Action: aptr(ActionBanAccount)},
	},
	"qoder": {
		403: {Class: ClassRiskControl, HTTPStatus: 403, Code: "risk_control", Retryable: false, CooldownSeconds: iptr(1800), Action: aptr(ActionCooldown)},
		402: {Class: ClassQuota, HTTPStatus: 402, Code: "quota_exhausted", Retryable: true, CooldownSeconds: iptr(1800), Action: aptr(ActionCooldown)},
		413: {Class: ClassClientError, HTTPStatus: 413, Code: "context_too_long", Retryable: false, CooldownSeconds: nil, Action: aptr(ActionNone)},
		404: {Class: ClassClientError, HTTPStatus: 404, Code: "model_not_found", Retryable: false, CooldownSeconds: nil, Action: aptr(ActionNone)},
	},
}

// platformStatusErrorType is the legacy per-platform error_type captured in
// _PLATFORM_STATUS_RULES; a platform-specific status rule carries its own type.
var platformStatusErrorType = map[string]map[int]string{
	"workbuddy": {403: "permission_error"},
	"qoder": {
		403: "permission_error",
		402: "quota_exhausted",
		413: "invalid_request_error",
		404: "not_found_error",
	},
}

// statusFallback returns the generic rule for an unmapped status.
func statusFallback(status int) (ErrorClass, int, string, string, bool, Action, *int) {
	if r, ok := statusRules[status]; ok {
		return r.Class, r.HTTPStatus, r.Code, r.ErrorType, r.Retryable, r.Action, r.Cooldown
	}
	if status >= 500 {
		return ClassUpstream5XX, 502, "upstream_error", "upstream_error", true, ActionCooldown, iptr(60)
	}
	return ClassClientError, 400, "invalid_request", "invalid_request_error", false, ActionNone, nil
}
