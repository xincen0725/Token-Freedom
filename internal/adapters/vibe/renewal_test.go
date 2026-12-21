package vibe_test

import (
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/vibe"
)

// Legacy test_a_402_is_no_capacity_and_says_replacing_the_model_will_not_help.
func TestA402IsNoCapacityAndSaysReplacingTheModelWillNotHelp(t *testing.T) {
	failure := vibe.ClassifyError(402, map[string]any{
		"code": "model_billing_denied", "message": "insufficient_credits",
	}, nil)
	if failure.Kind != "no_capacity" {
		t.Fatalf("kind: %s", failure.Kind)
	}
	if !strings.Contains(failure.Message, "换号") || !strings.Contains(failure.Message, "改模型") {
		t.Errorf("message: %s", failure.Message)
	}
}

// Legacy test_a_429_always_carries_a_non_zero_retry_after: Retry-After:
// 0 made the client retry forever (4157 attempts measured). Missing and
// garbage headers are floored at 1 s too.
func TestA429AlwaysCarriesANonZeroRetryAfter(t *testing.T) {
	for _, raw := range []any{"0", "", nil, "abc", "-5"} {
		failure := vibe.ClassifyError(429, map[string]any{"code": "rate_limit"},
			map[string]string{"retry-after": stringOfRaw(raw)})
		if failure.Kind != "rate_limited" {
			t.Fatalf("%v: kind %s", raw, failure.Kind)
		}
		wait := vibe.RetryAfterSeconds(raw)
		if wait < 1.0 {
			t.Errorf("%v: wait %v", raw, wait)
		}
		if failure.Headers["Retry-After"] == "" {
			t.Errorf("%v: header missing", raw)
		}
	}
}

func stringOfRaw(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

// 401 names the tenant headers before the token, because the upstream
// misreports their absence as "Invalid API Key".
func TestA401NamesTheTenantHeadersFirst(t *testing.T) {
	failure := vibe.ClassifyError(401, map[string]any{"message": "Invalid API Key"}, nil)
	if failure.Kind != "unauthorized" {
		t.Fatalf("kind: %s", failure.Kind)
	}
	if !strings.Contains(failure.Message, "x-external-organization-id") ||
		!strings.Contains(failure.Message, "x-external-workspace-id") {
		t.Errorf("message: %s", failure.Message)
	}
}

// 422 says compress context, do not swap accounts.
func TestA422AdvisesCompressionNotSwapping(t *testing.T) {
	failure := vibe.ClassifyError(422, map[string]any{
		"code": "completion_context_too_large", "message": "too large",
	}, nil)
	if failure.Kind != "invalid_request" {
		t.Fatalf("kind: %s", failure.Kind)
	}
	if !strings.Contains(failure.Message, "压缩上下文") || !strings.Contains(failure.Message, "不要换号") {
		t.Errorf("message: %s", failure.Message)
	}
}

// Legacy shape_quota tests: the upstream names initial_budget and
// usage_percentage; used is derived, not guessed.
func TestShapeQuotaReadsBothPools(t *testing.T) {
	shaped := vibe.ShapeQuota(map[string]any{
		"vibe_budget": map[string]any{
			"initial_budget": 10.0, "usage_percentage": 21.5, "currency": "USD",
			"reset_at": "2026-12-01T00:00:00Z", "payg_enabled": false,
		},
		"api_budget": map[string]any{
			"initial_budget": 0.0, "usage_percentage": 0.0, "currency": "USD",
		},
	})
	if !shaped.OK || !shaped.Available {
		t.Fatalf("shaped: %+v", shaped)
	}
	vibePool := shaped.Pools["vibe"]
	if vibePool.Limit != 10.0 {
		t.Errorf("limit: %v", vibePool.Limit)
	}
	if vibePool.Used != 2.15 {
		t.Errorf("used derived: %v", vibePool.Used)
	}
	if vibePool.Currency != "USD" {
		t.Errorf("currency: %v", vibePool.Currency)
	}
	apiPool := shaped.Pools["api"]
	if apiPool.Limit != 0.0 {
		t.Errorf("api limit: %v", apiPool.Limit)
	}
}

// A missing vibe_budget (the pool the adapter spends) blocks the card.
func TestShapeQuotaWithoutVibeBudgetSaysSo(t *testing.T) {
	shaped := vibe.ShapeQuota(map[string]any{
		"api_budget": map[string]any{"initial_budget": 5.0},
	})
	if shaped.Available {
		t.Error("missing vibe_budget must read unavailable")
	}
	if !strings.Contains(shaped.Reason, "vibe_budget") {
		t.Errorf("reason: %s", shaped.Reason)
	}
}

// Non-object payloads read "not an object", never a crash.
func TestShapeQuotaNonObject(t *testing.T) {
	shaped := vibe.ShapeQuota("nope")
	if shaped.Available {
		t.Error("non-object must be unavailable")
	}
	if shaped.Reason != "额度响应不是对象" {
		t.Errorf("reason: %s", shaped.Reason)
	}
}

// Legacy quota idling: an expired non-renewable account reports the
// terminal reason; an expired renewable-but-idle account waits for use.
func TestQuotaDecisionPaths(t *testing.T) {
	if blocked, reason := vibe.QuotaDecision(true, false, false, false); !blocked ||
		!strings.Contains(reason, "重新登录") {
		t.Errorf("terminal verdict: %v %s", blocked, reason)
	}
	if blocked, reason := vibe.QuotaDecision(true, true, true, false); !blocked ||
		!strings.Contains(reason, "下次使用时自动续期") {
		t.Errorf("idle: %v %s", blocked, reason)
	}
	if blocked, _ := vibe.QuotaDecision(true, true, true, true); blocked {
		t.Error("recently used accounts renew on the spot")
	}
	if blocked, _ := vibe.QuotaDecision(false, true, true, false); blocked {
		t.Error("fresh tokens read the budget directly")
	}
}

// Legacy test_a_second_process_neither_renews_nor_writes_the_store:
// a non-owner may read the pool but never spends the token.
func TestANonOwnerNeverSpendsTheToken(t *testing.T) {
	calls := 0
	decision := vibe.RenewTree(false, []string{"direct"}, "cli", true,
		func(refreshToken, clientID, proxy string) map[string]any {
			calls++
			return map[string]any{"access_token": "new"}
		})
	if decision.Renewed {
		t.Error("non-owner must not renew")
	}
	if calls != 0 {
		t.Errorf("calls: %d", calls)
	}
}

// A verdict with a known client id convicts; a guessed id does not.
func TestRenewTreeVerdicts(t *testing.T) {
	known := vibe.RenewTree(true, []string{"direct"}, "aud-1", true,
		func(refreshToken, clientID, proxy string) map[string]any {
			return map[string]any{"error": "invalid_grant"}
		})
	if known.Verdict != "invalid_grant" {
		t.Errorf("known verdict: %+v", known)
	}
	guessed := vibe.RenewTree(true, []string{"direct"}, "desktop-id", false,
		func(refreshToken, clientID, proxy string) map[string]any {
			return map[string]any{"error": "invalid_grant"}
		})
	if guessed.Verdict != "" || len(guessed.SeenVerdicts) != 1 {
		t.Errorf("guessed verdict must not convict: %+v", guessed)
	}
}

// Each exit sees the token at most once: a non-verdict moves to the next
// circuit. http_ refusals stop the rotation.
func TestRenewTreeRotatesOncePerExit(t *testing.T) {
	order := []string{}
	decision := vibe.RenewTree(true, []string{"e1", "e2"}, "aud", true,
		func(refreshToken, clientID, proxy string) map[string]any {
			order = append(order, proxy)
			if proxy == "e1" {
				return nil // fate unknown: next circuit
			}
			return map[string]any{"error": "http_404"}
		})
	if decision.Renewed {
		t.Error("not renewed")
	}
	if len(order) != 2 || order[0] != "e1" || order[1] != "e2" {
		t.Errorf("order: %v", order)
	}
	if decision.HTTPRefusal != "http_404" {
		t.Errorf("refusal: %+v", decision)
	}
}
