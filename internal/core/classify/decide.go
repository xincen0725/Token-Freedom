package classify

import (
	"strconv"
	"strings"
	"time"
)

// decide implements the legacy classify.decide chain: platform business code
// -> status rule (with platform overrides) -> NVCF degraded -> quota hint ->
// queue gate -> HTML risk page -> generic fallback.
func decide(statusCode int, body any, platform string, headers map[string]string) FailureDecision {
	platformCode := ExtractCode(body)
	if platform != "" && platformCode != "" {
		// xAI answers a content-policy refusal with HTTP 403 and
		// {"code":"permission-denied","error":"I'm sorry, I can't help with
		// that request."}. It is a verdict on the prompt text: every account
		// and exit fails the same way, and the credential is still valid.
		if platform == "grok" && (platformCode == "permission-denied" || platformCode == "permission_denied") &&
			grokIsContentModeration(body) {
			return FailureDecision{
				ErrorClass:    ClassClientError,
				HTTPStatus:    400,
				Code:          "content_filtered",
				ErrorType:     "invalid_request_error",
				Retryable:     false,
				ContractError: true,
				Action:        ActionNone,
				PlatformCode:  platformCode,
			}
		}
		if rule, ok := PlatformCodes[platform][platformCode]; ok {
			// ZCode 3012 is two failures; wording separates the permanent ban.
			if platform == "zcode" && platformCode == "3012" && zcode3012IsBan(ExtractMessage(body)) {
				return FailureDecision{
					ErrorClass:      ClassRiskControl,
					HTTPStatus:      403,
					Code:            "account_banned",
					ErrorType:       "permission_error",
					Retryable:       false,
					Action:          ActionBanAccount,
					CooldownSeconds: iptr(1800),
					PlatformCode:    platformCode,
				}
			}
			var cooldown *int
			if rule.CooldownSeconds != nil {
				cooldown = rule.CooldownSeconds
			} else if c, ok := cooldownFor[rule.Class]; ok {
				cooldown = iptr(c)
			}
			action := ActionNone
			switch {
			case rule.Action != nil:
				action = *rule.Action
			case rule.Class == ClassAuthExpired:
				action = ActionDisableAccount
			case rule.Class == ClassQuota:
				action = ActionQuotaReset
			case cooldown != nil:
				action = ActionCooldown
			}
			if action == ActionNone {
				cooldown = nil
			}
			return FailureDecision{
				ErrorClass:      rule.Class,
				HTTPStatus:      rule.HTTPStatus,
				Code:            rule.Code,
				ErrorType:       errorTypeFor(rule.HTTPStatus),
				Retryable:       rule.Retryable,
				ContractError:   rule.Class == ClassClientError || rule.Class == ClassProtocol,
				Action:          action,
				CooldownSeconds: cooldown,
				PlatformCode:    platformCode,
			}
		}
	}

	class, httpStatus, code, errorType, retryable, action, cooldown := statusRule(statusCode, platform)

	// NVCF DEGRADED rejection wears 400 but is a transient server state.
	if class == ClassClientError && functionDegraded(body) {
		stale := degradedLongEnough(body)
		retry := !stale
		wait := DEGRADED_COOLDOWN_SECONDS
		if stale {
			wait = 900
		}
		return FailureDecision{
			ErrorClass: ClassUpstream5XX, HTTPStatus: 503, Code: "function_degraded",
			ErrorType: "upstream_error", Retryable: retry, Action: ActionCooldown,
			CooldownSeconds: iptr(wait), PlatformCode: platformCode,
		}
	}

	// A balance wall wearing a rate-limit status.
	if class == ClassRateLimit && quotaExhaustedHint(body) {
		return FailureDecision{
			ErrorClass: ClassQuota, HTTPStatus: 402, Code: "quota_exhausted",
			ErrorType: "quota_error", Retryable: true, Action: ActionQuotaReset,
			PlatformCode: platformCode, ResetAt: resetStampSeconds(headers),
		}
	}

	// ZCode's queue gate: throttling, never a credential wall.
	if wait := queueWaitSeconds(body, platform); wait != nil {
		return FailureDecision{
			ErrorClass: ClassRateLimit, HTTPStatus: 429, Code: "throttled_queued",
			ErrorType: "rate_limit_error", Retryable: true, Action: ActionCooldown,
			CooldownSeconds: wait, PlatformCode: platformCode,
		}
	}

	// Gateway HTML error page on a 4xx is risk control.
	if statusCode < 500 && LooksLikeHTML(body) {
		// CodeArts sits behind Huawei CloudWAF, which answers a blocked
		// request with its own 403 HTML page. That is the edge refusing this
		// request, not the account being risk-controlled: cooling the account
		// for ten minutes or rotating to another one only burns healthy
		// accounts. The client gets a 400 it can act on and nothing is cooled.
		if platform == "codearts" && statusCode == 403 {
			return FailureDecision{
				ErrorClass:    ClassClientError,
				HTTPStatus:    400,
				Code:          "waf_blocked",
				ErrorType:     "invalid_request_error",
				Retryable:     false,
				ContractError: true,
				Action:        ActionNone,
				PlatformCode:  platformCode,
			}
		}
		return FailureDecision{
			ErrorClass: ClassRiskControl, HTTPStatus: 403, Code: "risk_control",
			ErrorType: "permission_error", Retryable: true, Action: ActionCooldown,
			CooldownSeconds: iptr(600), PlatformCode: platformCode,
		}
	}

	var retryAfter *float64
	if class == ClassRateLimit {
		retryAfter = retryAfterSeconds(headers)
	}
	return FailureDecision{
		ErrorClass:      class,
		HTTPStatus:      httpStatus,
		Code:            code,
		ErrorType:       errorType,
		Retryable:       retryable,
		ContractError:   class == ClassClientError || class == ClassProtocol,
		Action:          action,
		CooldownSeconds: cooldown,
		PlatformCode:    platformCode,
		RetryAfter:      retryAfter,
	}
}

// Classify returns just the ErrorClass (adapter-facing helper).
func Classify(statusCode int, body any, platform string) ErrorClass {
	return decide(statusCode, body, platform, nil).ErrorClass
}

// Decide is the exported entry point: status + body + platform + headers.
func Decide(statusCode int, body any, platform string, headers map[string]string) FailureDecision {
	return decide(statusCode, body, platform, headers)
}

// NetworkFailure is the decision for a connection failure or timeout.
func NetworkFailure() FailureDecision {
	return FailureDecision{
		ErrorClass: ClassNetwork, HTTPStatus: 504, Code: "upstream_timeout",
		ErrorType: "upstream_error", Retryable: true, Action: ActionCooldown,
		CooldownSeconds: iptr(30),
	}
}

func errorTypeFor(status int) string {
	switch status {
	case 401:
		return "authentication_error"
	case 402:
		return "quota_error"
	case 403:
		return "permission_error"
	case 429:
		return "rate_limit_error"
	case 400:
		return "invalid_request_error"
	default:
		return "upstream_error"
	}
}

func statusRule(status int, platform string) (ErrorClass, int, string, string, bool, Action, *int) {
	if platform != "" {
		if rule, ok := platformStatusRules[platform][status]; ok {
			errorType := platformStatusErrorType[platform][status]
			return rule.Class, rule.HTTPStatus, rule.Code, errorType, rule.Retryable, *rule.Action, rule.CooldownSeconds
		}
	}
	return statusFallback(status)
}

func retryAfterSeconds(headers map[string]string) *float64 {
	if headers == nil {
		return nil
	}
	raw := strings.TrimSpace(headers["retry-after"])
	if raw == "" {
		return nil
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil || value <= 0 {
		return nil
	}
	return &value
}

func resetStampSeconds(headers map[string]string) *float64 {
	if headers == nil {
		return nil
	}
	var latest *float64
	for _, name := range []string{
		"x-ratelimit-reset-user-budget-usd",
		"x-ratelimit-reset-user-daily-usd",
		"x-ratelimit-reset-user-monthly-usd",
		"x-ratelimit-reset-credits",
	} {
		raw := strings.TrimSpace(headers[name])
		if raw == "" {
			continue
		}
		stamp, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			continue
		}
		if stamp > 1e11 {
			stamp /= 1000.0
		}
		if stamp <= float64(time.Now().Unix()) {
			continue
		}
		if latest == nil || stamp > *latest {
			latest = fptr(stamp)
		}
	}
	return latest
}
