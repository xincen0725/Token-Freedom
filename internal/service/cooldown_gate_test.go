package service

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/classify"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/core/scheduler"
	"github.com/xincen0725/token-freedom/internal/sidecar"
)

// statusTransport answers every request with one fixed status and body.
type statusTransport struct {
	status int
	body   []byte
	calls  int
}

func (s *statusTransport) Do(method, url string, headers map[string]string, body []byte) (*sidecar.Response, error) {
	s.calls++
	return &sidecar.Response{
		StatusCode: s.status,
		Headers:    map[string]string{},
		Body:       s.body,
	}, nil
}

// providerWithClient builds one enabled sidecar provider with a real client
// over the given transport and key count.
func providerWithClient(t *testing.T, registry *Registry, id, models string, keys []string, transport sidecar.Transport) {
	t.Helper()
	config := providers.ProviderConfig{
		ID: id, Platform: id, Realm: "intl", BaseURL: "http://127.0.0.1:9000/v1",
		Models: []string{models}, Enabled: true, MaxRPM: 30, TimeoutSeconds: 120,
		HealthPath: "/health",
	}
	config.Normalise()
	registry.Config = append(registry.Config, config)
	client := sidecar.New(sidecar.Config{
		ID: id, Platform: id, BaseURL: "http://127.0.0.1:9000/v1",
		TimeoutSeconds: 5 * time.Second, Models: []string{models}, MaxRPM: 30,
	}, keys, transport, nil, "")
	client.HTTP = transport
	registry.Clients[id] = client
}

func twoProviderRegistry(t *testing.T, firstTransport, secondTransport sidecar.Transport) *Registry {
	t.Helper()
	registry := NewRegistry(nil, nil, "")
	providerWithClient(t, registry, "p1", "glm-*", []string{"k1"}, firstTransport)
	providerWithClient(t, registry, "p2", "glm-*", []string{"k2"}, secondTransport)
	return registry
}

func rateDecision() scheduler.FailureDecision {
	seconds := 90.0
	return scheduler.FailureDecision{
		ErrorClass: "rate_limit", Action: "cooldown", Code: "rate_limited",
		CooldownSeconds: &seconds,
	}
}

func fiveXxDecision() scheduler.FailureDecision {
	seconds := 60.0
	return scheduler.FailureDecision{
		ErrorClass: "upstream_5xx", Action: "cooldown", Code: "upstream_error",
		CooldownSeconds: &seconds,
	}
}

func TestACoolingProviderIsSkippedForAnOpenSibling(t *testing.T) {
	first := &statusTransport{status: 200, body: []byte("data: [DONE]\n\n")}
	second := &statusTransport{status: 200, body: []byte("data: [DONE]\n\n")}
	registry := twoProviderRegistry(t, first, second)
	registry.Cooldowns.Mark("p1", rateDecision(), nil, "")
	registry.Cooldowns.NoteReason("p1", "rate_limited", strptr("rate_limit"))

	provider, _, refusal := registry.resolveForForward("glm-5.3")
	if refusal != nil {
		t.Fatalf("unexpected refusal: %+v", refusal)
	}
	if provider == nil || provider.ID != "p2" {
		t.Fatalf("resolved %+v, want p2", provider)
	}
}

func TestEveryCandidateCoolingAnswers429ProviderCooling(t *testing.T) {
	registry := twoProviderRegistry(t, &statusTransport{status: 200}, &statusTransport{status: 200})
	for _, id := range []string{"p1", "p2"} {
		registry.Cooldowns.Mark(id, rateDecision(), nil, "")
		registry.Cooldowns.NoteReason(id, "rate_limited", strptr("rate_limit"))
	}
	refusal := registry.Preflight("glm-5.3")
	if refusal == nil {
		t.Fatal("expected a refusal")
	}
	if refusal.Status != 429 || refusal.Code != "provider_cooling" {
		t.Fatalf("refusal = %d %s", refusal.Status, refusal.Code)
	}
	if refusal.RetryAfter == nil || *refusal.RetryAfter < 1 {
		t.Fatalf("Retry-After = %v, want at least one second", refusal.RetryAfter)
	}
}

func TestABrokenProviderCoolingAnswers503NoCapacity(t *testing.T) {
	registry := NewRegistry(nil, nil, "")
	providerWithClient(t, registry, "p1", "glm-*", []string{"k1"}, &statusTransport{status: 200})
	registry.Cooldowns.Mark("p1", fiveXxDecision(), nil, "")
	registry.Cooldowns.NoteReason("p1", "upstream_error", strptr("upstream_5xx"))
	refusal := registry.Preflight("glm-5.3")
	if refusal == nil {
		t.Fatal("expected a refusal")
	}
	if refusal.Status != 503 || refusal.Code != "no_capacity" {
		t.Fatalf("refusal = %d %s, want 503 no_capacity", refusal.Status, refusal.Code)
	}
	if refusal.RetryAfter != nil {
		t.Fatalf("503 refusal must not carry Retry-After: %v", *refusal.RetryAfter)
	}
}

func TestAQuotaCoolingAnswers429QuotaExhausted(t *testing.T) {
	registry := NewRegistry(nil, nil, "")
	providerWithClient(t, registry, "p1", "glm-*", []string{"k1"}, &statusTransport{status: 200})
	seconds := 1800.0
	registry.Cooldowns.Mark("p1", scheduler.FailureDecision{
		ErrorClass: "quota_exhausted", Action: "cooldown", Code: "quota_exhausted",
		CooldownSeconds: &seconds,
	}, nil, "")
	registry.Cooldowns.NoteReason("p1", "quota_exhausted", strptr("quota_exhausted"))
	refusal := registry.Preflight("glm-5.3")
	if refusal == nil || refusal.Status != 429 || refusal.Code != "quota_exhausted" {
		t.Fatalf("refusal = %+v", refusal)
	}
	if refusal.RetryAfter == nil || *refusal.RetryAfter < 1 {
		t.Fatalf("Retry-After = %v", refusal.RetryAfter)
	}
}

func TestAModelScopedQuotaLeavesSiblingsOpen(t *testing.T) {
	registry := NewRegistry(nil, nil, "")
	providerWithClient(t, registry, "p1", "glm-*", []string{"k1"}, &statusTransport{status: 200})
	seconds := 60.0
	registry.Cooldowns.Mark("p1", scheduler.FailureDecision{
		ErrorClass: "quota_exhausted", Action: "quota_reset", Code: "quota_exhausted",
		CooldownSeconds: &seconds,
	}, nil, "glm-5.3")
	registry.Cooldowns.NoteReason("p1", "quota_exhausted", strptr("quota_exhausted"))
	// The other model on the same provider is still served by p1.
	provider, _, refusal := registry.resolveForForward("glm-5.4")
	if refusal != nil || provider == nil || provider.ID != "p1" {
		t.Fatalf("p1 glm-5.4 = %+v %+v", provider, refusal)
	}
	// The paused model answers the model-scoped refusal with its stamp.
	refusal = registry.Preflight("glm-5.3")
	if refusal == nil || refusal.Code != "model_quota_exhausted" || refusal.Status != 429 {
		t.Fatalf("glm-5.3 refusal = %+v", refusal)
	}
	if !strings.Contains(refusal.Message, "other models") {
		t.Fatalf("message lost the sibling hint: %q", refusal.Message)
	}
}

// A cooling provider is skipped when a sibling still serves the model, so a
// broken-but-cooling p1 never blocks p2.
func TestABrokenProviderCoolingIsSkippedForAnOpenSibling(t *testing.T) {
	registry := twoProviderRegistry(t, &statusTransport{status: 200}, &statusTransport{status: 200})
	registry.Cooldowns.Mark("p1", fiveXxDecision(), nil, "")
	registry.Cooldowns.NoteReason("p1", "upstream_error", strptr("upstream_5xx"))
	if refusal := registry.Preflight("glm-5.3"); refusal != nil {
		t.Fatalf("preflight = %+v, want nil while p2 serves", refusal)
	}
}

func TestATerminal429ArmsTheProviderCooldown(t *testing.T) {
	transport := &statusTransport{status: 429, body: []byte(`{"error":{"message":"slow down"}}`)}
	registry := NewRegistry(nil, nil, "")
	providerWithClient(t, registry, "p1", "glm-*", []string{"k1"}, transport)
	parsed := contracts.CanonicalRequest{
		Model:    "glm-5.3",
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strptr("hi")}},
		Stream:   true,
	}
	status, err := registry.Forward(parsed, "glm-5.3", func(string) error { return nil })
	if err == nil || status != 429 {
		t.Fatalf("first forward = %d %v, want the upstream 429", status, err)
	}
	snapshot := registry.CoolingSnapshot()
	if snapshot["p1"] == "" {
		t.Fatalf("provider not cooling after the 429: %v", snapshot)
	}
	// The second request is refused before ever reaching the upstream.
	second := &RefusalError{}
	status, err = registry.Forward(parsed, "glm-5.3", func(string) error { return nil })
	if !errors.As(err, &second) {
		t.Fatalf("second forward err = %v, want a refusal", err)
	}
	if status != 429 || second.Code != "provider_cooling" {
		t.Fatalf("second forward = %d %s", status, second.Code)
	}
	if transport.calls != 1 {
		t.Fatalf("upstream calls = %d, want 1 (the cooling request never reaches it)", transport.calls)
	}
}

func TestAContractErrorNeverArmsACooldown(t *testing.T) {
	transport := &statusTransport{status: 400, body: []byte(`{"error":{"message":"bad request"}}`)}
	registry := NewRegistry(nil, nil, "")
	providerWithClient(t, registry, "p1", "glm-*", []string{"k1"}, transport)
	parsed := contracts.CanonicalRequest{
		Model:    "glm-5.3",
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strptr("hi")}},
		Stream:   true,
	}
	status, err := registry.Forward(parsed, "glm-5.3", func(string) error { return nil })
	if err == nil || status != 400 {
		t.Fatalf("forward = %d %v, want 400", status, err)
	}
	if snapshot := registry.CoolingSnapshot(); len(snapshot) != 0 {
		t.Fatalf("contract error armed a cooldown: %v", snapshot)
	}
}

func TestAMultiKeyRouteStaysOpenAfterA429(t *testing.T) {
	transport := &statusTransport{status: 429, body: []byte(`{"error":{"message":"slow down"}}`)}
	registry := NewRegistry(nil, nil, "")
	providerWithClient(t, registry, "p1", "glm-*", []string{"k1", "k2", "k3"}, transport)
	parsed := contracts.CanonicalRequest{
		Model:    "glm-5.3",
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strptr("hi")}},
		Stream:   true,
	}
	status, err := registry.Forward(parsed, "glm-5.3", func(string) error { return nil })
	if err == nil || status != 429 {
		t.Fatalf("forward = %d %v, want 429", status, err)
	}
	if snapshot := registry.CoolingSnapshot(); len(snapshot) != 0 {
		t.Fatalf("multi-key route parked at provider level: %v", snapshot)
	}
	if transport.calls != 3 {
		t.Fatalf("upstream calls = %d, want 3 (every lane tried)", transport.calls)
	}
	// A second request still reaches the pool instead of being refused.
	seconds := &RefusalError{}
	_, err = registry.Forward(parsed, "glm-5.3", func(string) error { return nil })
	if errors.As(err, &seconds) && seconds.Code == "provider_cooling" {
		t.Fatalf("second request refused by the route gate: %v", err)
	}
}

func TestAPausedProviderRecoversWhenItsWindowExpires(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	registry := NewRegistry(nil, nil, "")
	gate := scheduler.NewProviderCooldowns(clock, scheduler.DefaultCooldownPolicy(), 300, 1800)
	registry.Cooldowns = gate
	providerWithClient(t, registry, "p1", "glm-*", []string{"k1"}, &statusTransport{status: 200})
	gate.Mark("p1", rateDecision(), nil, "")
	gate.NoteReason("p1", "rate_limited", strptr("rate_limit"))
	if refusal := registry.Preflight("glm-5.3"); refusal == nil {
		t.Fatal("expected cooling refusal")
	}
	now = now.Add(91 * time.Second)
	if refusal := registry.Preflight("glm-5.3"); refusal != nil {
		t.Fatalf("still cooling after the window: %+v", refusal)
	}
}

func TestProviderDisabledIs503AndUnknownModelIs400(t *testing.T) {
	disabledConfig := providers.ProviderConfig{
		ID: "off-1", Platform: "off", Realm: "intl", Models: []string{"model-off"}, Enabled: false,
	}
	disabledConfig.Normalise()
	registry := NewRegistry([]providers.ProviderConfig{disabledConfig}, nil, "")
	disabled := registry.Preflight("model-off")
	if disabled == nil || disabled.Status != 503 || disabled.Code != "provider_disabled" {
		t.Fatalf("disabled = %+v", disabled)
	}
	if !strings.Contains(disabled.Message, "off-1") {
		t.Fatalf("disabled message = %q", disabled.Message)
	}
	unknown := registry.Preflight("no-such-model")
	if unknown == nil || unknown.Status != 400 || unknown.Code != "model_not_served" {
		t.Fatalf("unknown = %+v", unknown)
	}
	empty := NewRegistry(nil, nil, "").Preflight("anything")
	if empty == nil || empty.Status != 501 || empty.Code != "not_implemented" {
		t.Fatalf("empty config = %+v", empty)
	}
}

func TestAHealthyProviderPreflightIsNil(t *testing.T) {
	registry := twoProviderRegistry(t, &statusTransport{status: 200}, &statusTransport{status: 200})
	if refusal := registry.Preflight("glm-5.3"); refusal != nil {
		t.Fatalf("healthy preflight = %+v", refusal)
	}
}

func TestKeyLevelCoolingPredicate(t *testing.T) {
	rate := &classify.FailureDecision{ErrorClass: classify.ClassRateLimit, Action: classify.ActionCooldown}
	quota := &classify.FailureDecision{ErrorClass: classify.ClassQuota, Action: classify.ActionQuotaReset}
	ban := &classify.FailureDecision{ErrorClass: classify.ClassRateLimit, Action: classify.ActionBanAccount}
	single := sidecar.New(sidecar.Config{
		ID: "p", Platform: "p", BaseURL: "http://127.0.0.1:1/v1", MaxRPM: 30,
	}, []string{"k1"}, nil, nil, "")
	multi := sidecar.New(sidecar.Config{
		ID: "p", Platform: "p", BaseURL: "http://127.0.0.1:1/v1", MaxRPM: 30,
	}, []string{"k1", "k2"}, nil, nil, "")
	if keyLevelCooling(rate, single) {
		t.Fatal("a single-key route is the route")
	}
	if !keyLevelCooling(rate, multi) {
		t.Fatal("a multi-key route must stay open on one key's 429")
	}
	if keyLevelCooling(ban, multi) {
		t.Fatal("a ban applies to the whole route")
	}
	// A native route (no sidecar client): a quota wall stays the pool's own
	// business, a rate limit is real route saturation.
	if keyLevelCooling(quota, nil) != true {
		t.Fatal("a native quota wall must not park the route")
	}
	if keyLevelCooling(rate, nil) {
		t.Fatal("a native rate limit must park the route")
	}
}

func TestResolutionErrorNoRouteIsLegacyWording(t *testing.T) {
	registry := testRegistry(t)
	status, err := registry.Forward(contracts.CanonicalRequest{
		Model:    "nope-1",
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strptr("hi")}},
		Stream:   true,
	}, "nope-1", func(string) error { return nil })
	if status != 400 {
		t.Fatalf("status = %d", status)
	}
	if !strings.Contains(err.Error(), "model_not_served") && !strings.Contains(err.Error(), "Check the name against") {
		t.Fatalf("error = %v", err)
	}
}

func strptr(s string) *string { return &s }
