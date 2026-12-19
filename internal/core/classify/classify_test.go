package classify_test

import (
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/classify"
)

// The tests below pin the behaviour recorded in the legacy platform-code
// batteries (test_qoder_codes.py / test_kiro_codes.py / test_minimax_codes.py
// / test_trae_codes.py / test_workbuddy_codes.py, all green at P2 baseline).

func TestQoderHasNo11140Code(t *testing.T) {
	if _, ok := classify.PlatformCodes["qoder"]["11140"]; ok {
		t.Error("qoder must not carry Trae's 11140")
	}
	d := classify.Decide(403, map[string]any{}, "qoder", nil)
	if d.ErrorClass != classify.ClassRiskControl {
		t.Errorf("class = %v", d.ErrorClass)
	}
	if d.PlatformCode != "" {
		t.Errorf("platform_code = %q, want empty", d.PlatformCode)
	}
}

func TestQoder403IsRiskControlAndDoesNotRotate(t *testing.T) {
	d := classify.Decide(403, map[string]any{}, "qoder", nil)
	if d.ErrorClass != classify.ClassRiskControl {
		t.Errorf("class = %v", d.ErrorClass)
	}
	if d.Code != "risk_control" || d.Retryable || d.Action != classify.ActionCooldown {
		t.Errorf("decision = %+v", d)
	}
	if d.CooldownSeconds == nil || *d.CooldownSeconds != 1800 {
		t.Errorf("cooldown = %v", d.CooldownSeconds)
	}
}

func TestQoder10605IsAQueueNotABan(t *testing.T) {
	d := classify.Decide(403, map[string]any{"code": "10605", "isQueued": true}, "qoder", nil)
	if d.ErrorClass != classify.ClassRateLimit || d.Code != "upstream_queued" || !d.Retryable {
		t.Errorf("decision = %+v", d)
	}
}

func TestQoderQuotaCodesAreQuota(t *testing.T) {
	for _, code := range []string{"110", "112", "114", "115", "116", "117", "118", "119", "122", "140", "141", "142"} {
		d := classify.Decide(402, map[string]any{"code": code}, "qoder", nil)
		if d.ErrorClass != classify.ClassQuota || d.Action != classify.ActionQuotaReset {
			t.Errorf("code %s: decision = %+v", code, d)
		}
	}
}

func TestQoderAuthCodesExpireTheCredential(t *testing.T) {
	for _, code := range []string{"105", "100401"} {
		d := classify.Decide(401, map[string]any{"code": code}, "qoder", nil)
		if d.ErrorClass != classify.ClassAuthExpired || d.Action != classify.ActionDisableAccount {
			t.Errorf("code %s: decision = %+v", code, d)
		}
	}
}

func TestQoderRequestAndModelCodesNeverCool(t *testing.T) {
	cases := map[string]string{
		"406":    "content_filtered",
		"430":    "not_supported",
		"80411":  "context_too_long",
		"80412":  "invalid_request",
		"100403": "model_not_found",
	}
	for code, want := range cases {
		d := classify.Decide(400, map[string]any{"code": code}, "qoder", nil)
		if d.ErrorClass != classify.ClassClientError || d.Code != want || d.Action != classify.ActionNone {
			t.Errorf("code %s: decision = %+v", code, d)
		}
	}
}

func TestQoderQueueFailedIsAStringCode(t *testing.T) {
	d := classify.Decide(429, map[string]any{"code": "queue_failed"}, "qoder", nil)
	if d.ErrorClass != classify.ClassRateLimit || d.Code != "upstream_queued" {
		t.Errorf("decision = %+v", d)
	}
}

func TestEveryPlatformCodeIsResolvableForCooldown(t *testing.T) {
	var missing []string
	for platform, rules := range classify.PlatformCodes {
		for raw, rule := range rules {
			if classify.DecisionForCode(rule.Code) == nil {
				missing = append(missing, platform+":"+raw+" -> "+rule.Code)
			}
		}
	}
	if len(missing) > 0 {
		t.Errorf("unresolvable codes (no cooldown would be armed): %v", missing)
	}
}

func TestThePreviouslySilentRulesNowArmACooldown(t *testing.T) {
	kiro := classify.DecisionForCode("upstream_unavailable")
	if kiro == nil || kiro.CooldownSeconds == nil || *kiro.CooldownSeconds != 60 {
		t.Errorf("kiro rebuild = %+v", kiro)
	}
	net := classify.DecisionForCode("network_error")
	if net == nil || net.Action != classify.ActionCooldown {
		t.Errorf("network rebuild = %+v", net)
	}
	daily := classify.DecisionForCode("daily_limit")
	if daily == nil || daily.Action != classify.ActionQuotaReset {
		t.Errorf("daily rebuild = %+v", daily)
	}
	for _, name := range []string{"content_filtered", "context_too_long", "model_not_found"} {
		d := classify.DecisionForCode(name)
		if d == nil || d.Action != classify.ActionNone || d.Retryable {
			t.Errorf("%s rebuild = %+v", name, d)
		}
	}
}

func TestTheRebuiltDecisionKeepsThePermanentDisable(t *testing.T) {
	d := classify.DecisionForCode("account_suspended")
	if d == nil || d.Action != classify.ActionBanAccount || d.Retryable ||
		d.CooldownSeconds == nil || *d.CooldownSeconds != 1800 {
		t.Errorf("rebuild = %+v", d)
	}
}

// --- kiro -----------------------------------------------------------------

func TestKiroTableIsRegistered(t *testing.T) {
	if len(classify.PlatformCodes["kiro"]) < 10 {
		t.Errorf("kiro table too small")
	}
}

func TestKiroCodesDoNotLeakIntoOtherPlatforms(t *testing.T) {
	for name := range classify.PlatformCodes["kiro"] {
		if _, ok := classify.PlatformCodes["workbuddy"][name]; ok {
			t.Errorf("%s leaked into workbuddy", name)
		}
		if _, ok := classify.PlatformCodes["zcode"][name]; ok {
			t.Errorf("%s leaked into zcode", name)
		}
	}
}

func TestKiroSessionExpiredDoesNotPunishTheAccount(t *testing.T) {
	d := classify.Decide(401, map[string]any{"code": "idp-session-expired"}, "kiro", nil)
	if d.ErrorClass != classify.ClassAuthExpired || d.Action != classify.ActionNone || d.Retryable {
		t.Errorf("decision = %+v", d)
	}
}

func TestKiroThrottlingWaits(t *testing.T) {
	svc := classify.Decide(429, map[string]any{"code": "ServiceThrottleError"}, "kiro", nil)
	if svc.ErrorClass != classify.ClassRateLimit || svc.Action != classify.ActionCooldown ||
		!svc.Retryable || svc.CooldownSeconds == nil || *svc.CooldownSeconds != 120 {
		t.Errorf("service throttle = %+v", svc)
	}
	client := classify.Decide(429, map[string]any{"code": "ClientThrottleError"}, "kiro", nil)
	if client.CooldownSeconds == nil || *client.CooldownSeconds != 60 {
		t.Errorf("client throttle = %+v", client)
	}
}

func TestKiroQuotaIsNotRisk(t *testing.T) {
	d := classify.Decide(402, map[string]any{"code": "ServiceQuotaExceededException"}, "kiro", nil)
	if d.ErrorClass != classify.ClassQuota || d.Action == classify.ActionBanAccount {
		t.Errorf("decision = %+v", d)
	}
}

func TestKiroContextOverflowIsAClientError(t *testing.T) {
	d := classify.Decide(400, map[string]any{"code": "ContextWindowExceededError"}, "kiro", nil)
	if d.ErrorClass != classify.ClassClientError || d.Retryable || d.Action != classify.ActionNone {
		t.Errorf("decision = %+v", d)
	}
}

func TestKiroServiceUnavailableRetriesElsewhere(t *testing.T) {
	d := classify.Decide(503, map[string]any{"code": "ServiceUnavailableException"}, "kiro", nil)
	if d.ErrorClass != classify.ClassUpstream5XX || !d.Retryable {
		t.Errorf("decision = %+v", d)
	}
}

func TestUnknownKiroCodeFallsBackToStatus(t *testing.T) {
	d := classify.Decide(429, map[string]any{"code": "SomeFutureException"}, "kiro", nil)
	if d.ErrorClass != classify.ClassRateLimit {
		t.Errorf("decision = %+v", d)
	}
}

func TestExtractEventstreamCode(t *testing.T) {
	if got := classify.ExtractEventstreamCode(map[string]string{":exception-type": "ThrottlingException"}); got != "ThrottlingException" {
		t.Errorf("exception-type = %q", got)
	}
	if got := classify.ExtractEventstreamCode(map[string]string{":error-code": "X"}); got != "X" {
		t.Errorf("error-code = %q", got)
	}
	if got := classify.ExtractEventstreamCode(map[string]string{":error-message": "something went wrong"}); got != "" {
		t.Errorf("prose message = %q, want empty", got)
	}
	if got := classify.ExtractEventstreamCode(nil); got != "" {
		t.Errorf("nil headers = %q", got)
	}
	if got := classify.ExtractEventstreamCode(map[string]string{"unrelated": "x"}); got != "" {
		t.Errorf("unrelated = %q", got)
	}
	if got := classify.ExtractEventstreamCode(map[string]string{":exception-type": "  X  "}); got != "X" {
		t.Errorf("stripped = %q", got)
	}
}

// --- minimax --------------------------------------------------------------

func TestMinimaxDeadTokenDisablesTheAccount(t *testing.T) {
	for _, code := range []string{"1000048", "50112"} {
		d := classify.Decide(401, map[string]any{"statusInfo": map[string]any{"code": code}}, "minimax", nil)
		if d.ErrorClass != classify.ClassAuthExpired || d.Action != classify.ActionDisableAccount || d.Retryable {
			t.Errorf("code %s: decision = %+v", code, d)
		}
	}
}

func TestMinimaxCreditExhaustionWaitsForReset(t *testing.T) {
	for _, code := range []string{"50110", "42212"} {
		d := classify.Decide(402, map[string]any{"statusInfo": map[string]any{"code": code}}, "minimax", nil)
		if d.ErrorClass != classify.ClassQuota || d.Action != classify.ActionQuotaReset {
			t.Errorf("code %s: decision = %+v", code, d)
		}
	}
}

func TestMinimaxRateLimitAndRegion(t *testing.T) {
	perAccount := classify.Decide(429, map[string]any{"statusInfo": map[string]any{"code": 50111}}, "minimax", nil)
	if perAccount.ErrorClass != classify.ClassRateLimit || perAccount.Action != classify.ActionCooldown ||
		perAccount.CooldownSeconds == nil || *perAccount.CooldownSeconds != 60 {
		t.Errorf("per-account = %+v", perAccount)
	}
	edge := classify.Decide(429, map[string]any{"statusInfo": map[string]any{"code": 50150}}, "minimax", nil)
	if edge.CooldownSeconds == nil || *edge.CooldownSeconds != 120 {
		t.Errorf("edge = %+v", edge)
	}
	region := classify.Decide(403, map[string]any{"statusInfo": map[string]any{"code": 30700}}, "minimax", nil)
	if region.Action != classify.ActionNone {
		t.Errorf("region = %+v", region)
	}
}

func TestMinimaxBusySessionAndPolicies(t *testing.T) {
	busy := classify.Decide(409, map[string]any{"statusInfo": map[string]any{"code": 40908}}, "minimax", nil)
	if busy.Action != classify.ActionNone || !busy.Retryable {
		t.Errorf("busy = %+v", busy)
	}
	for _, code := range []string{"40301", "40320"} {
		d := classify.Decide(403, map[string]any{"statusInfo": map[string]any{"code": code}}, "minimax", nil)
		if d.Action != classify.ActionNone {
			t.Errorf("code %s: decision = %+v", code, d)
		}
	}
	sat := classify.Decide(503, map[string]any{"statusInfo": map[string]any{"code": 50301}}, "minimax", nil)
	if sat.ErrorClass != classify.ClassUpstream5XX || !sat.Retryable {
		t.Errorf("saturation = %+v", sat)
	}
}

func TestMinimaxUnknownCodeFallsBack(t *testing.T) {
	d := classify.Decide(500, map[string]any{"statusInfo": map[string]any{"code": 99999}}, "minimax", nil)
	if d.ErrorClass != classify.ClassUpstream5XX {
		t.Errorf("decision = %+v", d)
	}
}
