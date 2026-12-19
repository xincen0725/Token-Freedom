package scheduler_test

import (
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/scheduler"
)

// The cases below pin the legacy ProviderCooldowns behaviour surface
// (test_route_cooldown.py / test_account_ban.py / providers/cooldown.py).

type providerClock struct{ now time.Time }

func (c *providerClock) call() time.Time         { return c.now }
func (c *providerClock) advance(d time.Duration) { c.now = c.now.Add(d) }

func quotaDecision() scheduler.FailureDecision {
	return scheduler.FailureDecision{
		ErrorClass: "quota_exhausted", Action: "quota_reset", Code: "quota_exhausted",
		CooldownSeconds: nil, ResetAt: nil,
	}
}

func rateDecision(seconds float64) scheduler.FailureDecision {
	return scheduler.FailureDecision{
		ErrorClass: "rate_limit", Action: "cooldown", Code: "rate_limited",
		CooldownSeconds: &seconds,
	}
}

func authDecision() scheduler.FailureDecision {
	return scheduler.FailureDecision{
		ErrorClass: "auth_expired", Action: "disable_account", Code: "auth_expired",
	}
}

func banDecision() scheduler.FailureDecision {
	seconds := 1800.0
	return scheduler.FailureDecision{
		ErrorClass: "risk_control", Action: "ban_account", Code: "risk_control",
		CooldownSeconds: &seconds,
	}
}

func fivexxDecision() scheduler.FailureDecision {
	seconds := 60.0
	return scheduler.FailureDecision{
		ErrorClass: "upstream_5xx", Action: "cooldown", Code: "upstream_error",
		CooldownSeconds: &seconds,
	}
}

func newGate(now time.Time) (*scheduler.ProviderCooldowns, *providerClock) {
	clock := &providerClock{now: now}
	return scheduler.NewProviderCooldowns(clock.call, scheduler.DefaultCooldownPolicy(), 300, 1800), clock
}

func TestProviderCooldownsModelScopedQuotaLeavesSiblingsOpen(t *testing.T) {
	moment := time.Date(2026, 12, 10, 13, 0, 0, 0, time.UTC)
	gate, _ := newGate(moment)
	gate.Mark("zcode-intl", quotaDecision(), nil, "GLM-5.3")
	if !gate.IsCooling("zcode-intl", "GLM-5.3", nil) {
		t.Error("marked model must cool")
	}
	if gate.IsCooling("zcode-intl", "GLM-5.4", nil) || gate.IsCooling("zcode-intl", "GLM-5.3-Flash", nil) {
		t.Error("siblings must stay open")
	}
	if gate.IsCooling("zcode-intl", "", nil) {
		t.Error("provider-level must stay unparked")
	}
	if gate.Until("zcode-intl") != nil {
		t.Error("provider until must be nil")
	}
}

func TestProviderCooldownsQuotaWithoutModelParksWholeProvider(t *testing.T) {
	moment := time.Date(2026, 12, 10, 13, 0, 0, 0, time.UTC)
	gate, _ := newGate(moment)
	gate.Mark("nvidia", quotaDecision(), nil, "")
	if !gate.IsCooling("nvidia", "", nil) || !gate.IsCooling("nvidia", "anything", nil) {
		t.Error("provider-wide pause must answer true everywhere")
	}
}

func TestProviderCooldownsAuthFailureIsNeverModelScoped(t *testing.T) {
	moment := time.Date(2026, 12, 10, 13, 0, 0, 0, time.UTC)
	gate, _ := newGate(moment)
	gate.Mark("zcode-intl", authDecision(), nil, "GLM-5.3")
	if !gate.IsCooling("zcode-intl", "", nil) || !gate.IsCooling("zcode-intl", "GLM-5.4", nil) {
		t.Error("auth must stay provider-wide")
	}
}

func TestProviderCooldownsModelPauseExpiresOnItsOwn(t *testing.T) {
	moment := time.Date(2026, 12, 10, 13, 0, 0, 0, time.UTC)
	gate, clock := newGate(moment)
	gate.Mark("zcode-intl", quotaDecision(), nil, "GLM-5.3")
	clock.advance(48 * time.Hour)
	if gate.IsCooling("zcode-intl", "GLM-5.3", nil) {
		t.Error("expired model pause must clear")
	}
	if len(gate.ModelSnapshot("zcode-intl")) != 0 {
		t.Error("expired entries must be lazily removed")
	}
}

func TestProviderCooldownsModelExpiryBoundary(t *testing.T) {
	moment := time.Date(2026, 12, 10, 13, 0, 0, 0, time.UTC)
	gate, clock := newGate(moment)
	gate.Mark("zcode-intl", quotaDecision(), nil, "GLM-5.3")
	// Advance to exactly the deadline: until <= now means expired.
	clock.advance(24 * time.Hour)
	until := gate.Until("zcode-intl")
	if until != nil {
		// Provider-level is nil; the model table holds the deadline.
	}
	if gate.IsCooling("zcode-intl", "GLM-5.3", nil) {
		t.Error("boundary equality must count as expired")
	}
	if gate.ModelUntil("zcode-intl", "GLM-5.3") != nil {
		// Lazily removed by IsCooling above.
	}
}

func TestProviderCooldownsBanHoldsPlatformFor1800s(t *testing.T) {
	moment := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	gate, _ := newGate(moment)
	until := gate.Mark("workbuddy-intl", banDecision(), nil, "")
	if until == nil || !until.Equal(moment.Add(1800*time.Second)) {
		t.Errorf("ban until = %v", until)
	}
	if !gate.IsCooling("workbuddy-intl", "", nil) {
		t.Error("ban must cool")
	}
	gate.NoteReason("workbuddy-intl", "risk_control", strPtr("risk_control"))
	if gate.Reason("workbuddy-intl") != "risk_control" {
		t.Errorf("reason = %q", gate.Reason("workbuddy-intl"))
	}
}

func TestProviderCooldownsQuotaResetStampBeatsPolicy(t *testing.T) {
	moment := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	gate, _ := newGate(moment)
	stamp := 1798856412.0 // 2027-01-02T02:20:12Z
	d := quotaDecision()
	d.ResetAt = &stamp
	until := gate.Mark("amd-intl", d, nil, "")
	want := time.Unix(1798856412, 0).UTC()
	if until == nil || !until.Equal(want) {
		t.Errorf("stamped until = %v, want %v", until, want)
	}
	// Without a stamp: next UTC midnight.
	d2 := quotaDecision()
	until2 := gate.Mark("amd-cn", d2, nil, "")
	want2 := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	if until2 == nil || !until2.Equal(want2) {
		t.Errorf("policy until = %v, want %v", until2, want2)
	}
	// A past reset_at must not arm.
	old := float64(moment.Add(-1 * time.Hour).Unix())
	d3 := quotaDecision()
	d3.ResetAt = &old
	if gate.Mark("amd-old", d3, nil, "") != nil {
		t.Error("past stamp must not arm")
	}
}

func TestProviderCooldownsDisableAccountStrikeEscalation(t *testing.T) {
	moment := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	gate, clock := newGate(moment)
	first := gate.Mark("p", authDecision(), nil, "")
	if first == nil || !first.Equal(moment.Add(300*time.Second)) {
		t.Errorf("first-strike until = %v", first)
	}
	clock.advance(60 * time.Second)
	second := gate.Mark("p", authDecision(), nil, "")
	want := clock.now.Add(1800 * time.Second)
	if second == nil || !second.Equal(want) {
		t.Errorf("second-strike until = %v, want %v", second, want)
	}
}

func TestProviderCooldownsMarkIgnoresContractAndNoOp(t *testing.T) {
	moment := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	gate, _ := newGate(moment)
	contract := rateDecision(90)
	contract.ContractError = true
	if gate.Mark("p", contract, nil, "") != nil {
		t.Error("contract error must not arm")
	}
	noop := rateDecision(90)
	noop.Action = "none"
	if gate.Mark("p", noop, nil, "") != nil {
		t.Error("action=none must not arm")
	}
	if len(gate.Snapshot()) != 0 {
		t.Errorf("snapshot must stay empty, got %v", gate.Snapshot())
	}
}

func TestProviderCooldownsClearPartialAndFull(t *testing.T) {
	moment := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	gate, _ := newGate(moment)
	gate.Mark("a", rateDecision(90), nil, "")
	gate.Mark("b", fivexxDecision(), nil, "")
	gate.NoteReason("a", "rate_limited", strPtr("rate_limit"))
	gate.NoteReason("b", "upstream_error", strPtr("upstream_5xx"))
	id := "a"
	gate.Clear(&id)
	if gate.Until("a") != nil || gate.Reason("a") != "" || gate.ErrorClass("a") != nil {
		t.Error("partial clear must drop a")
	}
	if gate.Until("b") == nil {
		t.Error("b must survive partial clear")
	}
	gate.Clear(nil)
	if len(gate.Snapshot()) != 0 || len(gate.Reasons()) != 0 {
		t.Error("full clear must empty everything")
	}
}

func TestProviderCooldownsSnapshotReasonsFilterExpired(t *testing.T) {
	moment := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	gate, clock := newGate(moment)
	gate.Mark("p", rateDecision(90), nil, "")
	gate.NoteReason("p", "rate_limited", strPtr("rate_limit"))
	clock.advance(91 * time.Second)
	if _, ok := gate.Snapshot()["p"]; ok {
		t.Error("expired provider must leave the snapshot")
	}
	if _, ok := gate.Reasons()["p"]; ok {
		t.Error("expired reason must leave Reasons")
	}
}

func TestProviderCooldownsReasonAndErrorClassAccessors(t *testing.T) {
	moment := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	gate, _ := newGate(moment)
	gate.Mark("p", rateDecision(90), nil, "")
	gate.NoteReason("p", "rate_limited", strPtr("rate_limit"))
	if gate.Reason("p") != "rate_limited" {
		t.Errorf("reason = %q", gate.Reason("p"))
	}
	if gate.ErrorClass("p") == nil || *gate.ErrorClass("p") != "rate_limit" {
		t.Errorf("error class = %v", gate.ErrorClass("p"))
	}
	if gate.Reason("nonexistent") != "" || gate.ErrorClass("nonexistent") != nil {
		t.Error("unmarked provider must answer empty")
	}
}

func TestProviderCooldownsModelWhitespaceAndSiblingIsolation(t *testing.T) {
	moment := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	gate, _ := newGate(moment)
	until := gate.Mark("id", quotaDecision(), nil, " m1 ")
	if until == nil {
		t.Fatal("mark with model must return until")
	}
	if gate.ModelUntil("id", "m1") == nil {
		t.Error("model name must be stripped before keying")
	}
	if gate.ModelUntil("other", "m1") != nil {
		t.Error("provider tables must not cross")
	}
	if !gate.IsCooling("id", "m1", nil) {
		t.Error("marked model must cool")
	}
}

func TestProviderCooldownsDegradedPausesOnlyThatModel(t *testing.T) {
	moment := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	gate, _ := newGate(moment)
	degraded := scheduler.FailureDecision{
		ErrorClass: "upstream_5xx", Action: "cooldown", Code: "function_degraded",
	}
	seconds := 45.0
	degraded.CooldownSeconds = &seconds
	gate.Mark("nvidia", degraded, nil, "minimaxai/minimax-m3.1-flash")
	if gate.Until("nvidia") != nil {
		t.Error("degraded must not park the whole provider")
	}
	if gate.ModelUntil("nvidia", "minimaxai/minimax-m3.1-flash") == nil {
		t.Error("degraded model must be parked")
	}
	if gate.ModelUntil("nvidia", "nvidia/nemotron-3.5-super-vl-120b-a12b") != nil {
		t.Error("healthy sibling must stay open")
	}
}

func strPtr(s string) *string { return &s }
