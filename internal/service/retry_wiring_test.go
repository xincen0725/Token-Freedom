package service

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
	"github.com/xincen0725/token-freedom/internal/core/classify"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/core/retry"
	"github.com/xincen0725/token-freedom/internal/sidecar"
)

// scriptedTransport answers successive sidecar calls from a fixed reply
// list, repeating the last entry once it is reached.
type scriptedTransport struct {
	mu      sync.Mutex
	replies []*sidecar.Response
	calls   int
}

func (s *scriptedTransport) Do(method, url string, headers map[string]string, body []byte) (*sidecar.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	index := s.calls
	s.calls++
	if index >= len(s.replies) {
		index = len(s.replies) - 1
	}
	return s.replies[index], nil
}

func (s *scriptedTransport) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func sseReply(content string) *sidecar.Response {
	body := fmt.Sprintf("data: {\"choices\":[{\"delta\":{\"content\":%q},\"finish_reason\":null}]}\n\n"+
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"+
		"data: [DONE]\n\n", content)
	return &sidecar.Response{
		StatusCode: 200,
		Headers:    map[string]string{"content-type": "text/event-stream"},
		Body:       []byte(body),
	}
}

func jsonReply(status int, body string) *sidecar.Response {
	return &sidecar.Response{StatusCode: status, Headers: map[string]string{}, Body: []byte(body)}
}

func retryRequest(model string) contracts.CanonicalRequest {
	return contracts.CanonicalRequest{
		Model:    model,
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strptr("hi")}},
		Stream:   true,
	}
}

func recordRetrySleeps(registry *Registry) *[]float64 {
	sleeps := []float64{}
	registry.RetrySleep = func(seconds float64) { sleeps = append(sleeps, seconds) }
	return &sleeps
}

func TestNewRegistryCarriesTheLegacyRetryPolicy(t *testing.T) {
	registry := NewRegistry(nil, nil, "")
	policy := registry.RetryPolicy
	if policy.MaxAttempts != retry.DefaultMaxAttempts {
		t.Fatalf("max attempts = %d, want the legacy default", policy.MaxAttempts)
	}
	if policy.MaxAttempts != 2 {
		t.Fatalf("max attempts = %d, want 2", policy.MaxAttempts)
	}
	if policy.MaxDelay != retry.DefaultMaxDelay {
		t.Fatalf("max delay = %v, want the legacy default", policy.MaxDelay)
	}
	if policy.MaxDelay != 2.0 {
		t.Fatalf("max delay = %v, want 2.0", policy.MaxDelay)
	}
	for class := range retry.TransientClasses {
		if !policy.TransientClasses[class] {
			t.Fatalf("default policy is not transient for %s", class)
		}
	}
	for _, action := range []classify.Action{classify.ActionQuotaReset, classify.ActionDisableAccount, classify.ActionBanAccount} {
		if !retry.NoRetryActions[action] {
			t.Fatalf("action %s must never be retried", action)
		}
	}
	if registry.retrySleep() == nil {
		t.Fatal("default registry has no sleeper")
	}
	// A Registry built as a bare struct literal still gets the legacy
	// defaults rather than a zero-attempt policy.
	bare := &Registry{}
	if bare.retryPolicy().MaxAttempts != retry.DefaultMaxAttempts || bare.retryPolicy().MaxDelay != retry.DefaultMaxDelay {
		t.Fatalf("bare registry policy = %+v", bare.retryPolicy())
	}
	slept := 0
	registry.RetrySleep = func(float64) { slept++ }
	registry.retrySleep()(1.5)
	if slept != 1 {
		t.Fatalf("injected sleeper calls = %d, want 1", slept)
	}
}

func TestATransientSidecarFailureIsRetriedBeforeTheFirstEvent(t *testing.T) {
	transport := &scriptedTransport{replies: []*sidecar.Response{
		jsonReply(503, `{"error":{"message":"busy"}}`),
		sseReply("recovered"),
	}}
	registry := NewRegistry(nil, nil, "")
	providerWithClient(t, registry, "p1", "glm-*", []string{"k1"}, transport)
	sleeps := recordRetrySleeps(registry)
	var frames strings.Builder
	status, err := registry.Forward(retryRequest("glm-5.3"), "glm-5.3", func(frame string) error {
		frames.WriteString(frame)
		return nil
	})
	if err != nil || status != 0 {
		t.Fatalf("Forward = %d %v, want a recovered stream", status, err)
	}
	if transport.count() != 2 {
		t.Fatalf("upstream calls = %d, want 2 (one retry)", transport.count())
	}
	if len(*sleeps) != 1 || (*sleeps)[0] <= 0 || (*sleeps)[0] > retry.DefaultMaxDelay {
		t.Fatalf("retry sleeps = %v, want one capped positive wait", *sleeps)
	}
	if !strings.Contains(frames.String(), "recovered") || !strings.Contains(frames.String(), "data: [DONE]") {
		t.Fatalf("recovered stream incomplete: %s", frames.String())
	}
	if snapshot := registry.CoolingSnapshot(); len(snapshot) != 0 {
		t.Fatalf("a recovered request armed a cooldown: %v", snapshot)
	}
}

func TestAnExhaustedSidecarRetryReturnsTheTypedErrorAndCoolsTheProvider(t *testing.T) {
	transport := &scriptedTransport{replies: []*sidecar.Response{
		jsonReply(503, `{"error":{"message":"still busy"}}`),
	}}
	registry := NewRegistry(nil, nil, "")
	providerWithClient(t, registry, "p1", "glm-*", []string{"k1"}, transport)
	sleeps := recordRetrySleeps(registry)
	status, err := registry.Forward(retryRequest("glm-5.3"), "glm-5.3", func(string) error { return nil })
	var upstream *sidecar.UpstreamError
	if !errors.As(err, &upstream) || status != 502 {
		t.Fatalf("Forward = %d %v, want the typed 502 upstream error", status, err)
	}
	if upstream.Code != "upstream_error" {
		t.Fatalf("error code = %s, want upstream_error", upstream.Code)
	}
	if transport.count() != 2 {
		t.Fatalf("upstream calls = %d, want 2 attempts", transport.count())
	}
	if len(*sleeps) != 1 || (*sleeps)[0] <= 0 || (*sleeps)[0] > retry.DefaultMaxDelay {
		t.Fatalf("retry sleeps = %v, want one capped positive wait", *sleeps)
	}
	snapshot := registry.CoolingSnapshot()
	if snapshot["p1"] == "" {
		t.Fatalf("provider not cooling after the exhausted retry: %v", snapshot)
	}
	if class := registry.Cooldowns.ErrorClass("p1"); class == nil || *class != "upstream_5xx" {
		t.Fatalf("error class = %v, want upstream_5xx", class)
	}
	if reason := registry.Cooldowns.Reason("p1"); reason != "upstream_error" {
		t.Fatalf("reason = %q, want upstream_error", reason)
	}
	// The next request is refused before ever reaching the upstream.
	status, err = registry.Forward(retryRequest("glm-5.3"), "glm-5.3", func(string) error { return nil })
	var refusal *RefusalError
	if !errors.As(err, &refusal) || status != 503 || refusal.Code != "no_capacity" {
		t.Fatalf("second Forward = %d %v, want 503 no_capacity", status, err)
	}
	if refusal.RetryAfter != nil {
		t.Fatalf("503 refusal must not carry Retry-After: %v", *refusal.RetryAfter)
	}
	if transport.count() != 2 {
		t.Fatalf("upstream calls = %d, want 2 (the refused request never reaches it)", transport.count())
	}
}

func TestSidecarFailuresTheExecutorDoesNotRetry(t *testing.T) {
	cases := []struct {
		name        string
		status      int
		body        string
		wantStatus  int
		wantCode    string
		wantCooling bool
		wantRefusal string
	}{
		{"rate limit is left to the key pool", 429, `{"error":{"message":"slow down"}}`, 429, "rate_limited", true, "provider_cooling"},
		{"quota wall", 402, `{"error":{"message":"no balance"}}`, 402, "quota_exhausted", true, "quota_exhausted"},
		{"client error is a contract error", 400, `{"error":{"message":"bad request"}}`, 400, "invalid_request", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			transport := &scriptedTransport{replies: []*sidecar.Response{jsonReply(tc.status, tc.body)}}
			registry := NewRegistry(nil, nil, "")
			providerWithClient(t, registry, "p1", "glm-*", []string{"k1"}, transport)
			sleeps := recordRetrySleeps(registry)
			status, err := registry.Forward(retryRequest("glm-5.3"), "glm-5.3", func(string) error { return nil })
			var upstream *sidecar.UpstreamError
			if !errors.As(err, &upstream) || status != tc.wantStatus || upstream.Code != tc.wantCode {
				t.Fatalf("Forward = %d %v, want %d %s", status, err, tc.wantStatus, tc.wantCode)
			}
			if transport.count() != 1 {
				t.Fatalf("upstream calls = %d, want 1 (no route-level retry)", transport.count())
			}
			if len(*sleeps) != 0 {
				t.Fatalf("retry slept %v, want none", *sleeps)
			}
			snapshot := registry.CoolingSnapshot()
			if tc.wantCooling != (snapshot["p1"] != "") {
				t.Fatalf("cooling = %v, want %v", snapshot, tc.wantCooling)
			}
			if tc.wantRefusal != "" {
				refusal := registry.Preflight("glm-5.3")
				if refusal == nil || refusal.Code != tc.wantRefusal {
					t.Fatalf("preflight = %+v, want %s", refusal, tc.wantRefusal)
				}
			}
		})
	}
}

func TestTheRouteHonoursAnInjectedPolicyAndDelay(t *testing.T) {
	transport := &scriptedTransport{replies: []*sidecar.Response{
		jsonReply(503, `{"error":{"message":"still busy"}}`),
	}}
	registry := NewRegistry(nil, nil, "")
	providerWithClient(t, registry, "p1", "glm-*", []string{"k1"}, transport)
	sleeps := recordRetrySleeps(registry)
	keys := []string{}
	registry.RetryPolicy = retry.Policy{
		MaxAttempts: 3, MaxDelay: 0.25,
		DelayFn: func(key string) float64 { keys = append(keys, key); return 5.0 },
	}
	status, err := registry.Forward(retryRequest("glm-5.3"), "glm-5.3", func(string) error { return nil })
	if err == nil || status != 502 {
		t.Fatalf("Forward = %d %v, want 502 after three failed attempts", status, err)
	}
	if transport.count() != 3 {
		t.Fatalf("upstream calls = %d, want 3", transport.count())
	}
	if len(*sleeps) != 2 || (*sleeps)[0] != 0.25 || (*sleeps)[1] != 0.25 {
		t.Fatalf("retry sleeps = %v, want [0.25 0.25] capped at MaxDelay", *sleeps)
	}
	if len(keys) != 2 || keys[0] != "p1" || keys[1] != "p1" {
		t.Fatalf("delay keys = %v, want [p1 p1]", keys)
	}
	if registry.CoolingSnapshot()["p1"] == "" {
		t.Fatal("exhausting the injected policy did not arm the cooldown")
	}
}

func TestDecisionOfReadsTheVerdictEachAdapterRecorded(t *testing.T) {
	marked := classify.Decide(503, nil, "zcode", nil)
	if got := decisionOf(&sidecar.UpstreamError{Status: 502, Code: "upstream_error", Decision: &marked}); got != &marked {
		t.Fatalf("sidecar verdict not preferred: %+v", got)
	}
	if got := decisionOf(&zcode.UpstreamError{Status: 502, Code: "upstream_error", Decision: &marked}); got != &marked {
		t.Fatalf("native verdict not preferred: %+v", got)
	}
	if got := decisionOf(&workbuddy.StreamFailure{Code: "upstream_error", Decision: &marked}); got != &marked {
		t.Fatalf("workbuddy verdict not preferred: %+v", got)
	}
}

func TestDecisionOfRebuildsVerdictsForUnmarkedErrors(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		wantNil  bool
		wantCls  classify.ErrorClass
		wantCode string
	}{
		{"sidecar transport timeout", &sidecar.UpstreamError{Status: 504, Code: "upstream_timeout"}, false, classify.ClassNetwork, "upstream_timeout"},
		{"sidecar unknown code on 504", &sidecar.UpstreamError{Status: 504, Code: "mystery"}, false, classify.ClassNetwork, "upstream_timeout"},
		{"sidecar every key exhausted", &sidecar.UpstreamError{Status: 502, Code: "upstream_error"}, false, classify.ClassUpstream5XX, "upstream_error"},
		{"sidecar keys cooling refusal", &sidecar.UpstreamError{Status: 429, Code: "keys_cooling"}, true, "", ""},
		{"zcode transport failure", &zcode.UpstreamError{Status: 502, Code: "upstream_error"}, false, classify.ClassUpstream5XX, "upstream_error"},
		{"zcode unknown code on 504", &zcode.UpstreamError{Status: 504, Code: "mystery"}, false, classify.ClassNetwork, "upstream_timeout"},
		// Vibe/codearts now arrive with the legacy classified codes
		// (gateway vocabulary). Rebuild from the code only: pool, quota and
		// contract codes carry no retry and no cooldown.
		{"vibe 402 budget wall", &zcode.UpstreamError{Status: 503, Code: "no_capacity"}, true, "", ""},
		{"codearts pool busy", &zcode.UpstreamError{Status: 429, Code: "pool_busy"}, true, "", ""},
		{"codearts forbidden", &zcode.UpstreamError{Status: 403, Code: "forbidden"}, true, "", ""},
		{"vibe invalid request", &zcode.UpstreamError{Status: 400, Code: "invalid_request"}, false, classify.ClassClientError, "invalid_request"},
		{"vibe rate limited", &zcode.UpstreamError{Status: 429, Code: "rate_limited"}, false, classify.ClassRateLimit, "rate_limited"},
		{"raw codearts 500", &zcode.UpstreamError{Status: 500, Code: "upstream_error"}, false, classify.ClassUpstream5XX, "upstream_error"},
		{"workbuddy disconnected without verdict", &workbuddy.StreamFailure{Code: "upstream_disconnected", Status: 502}, false, classify.ClassNetwork, "upstream_disconnected"},
		{"workbuddy sink error", &workbuddy.StreamFailure{Code: "sink_error", Message: "broken pipe"}, true, "", ""},
		{"workbuddy no capacity", &workbuddy.ErrNoCapacity{Message: "none"}, true, "", ""},
		{"workbuddy pool busy", &workbuddy.ErrPoolBusy{Message: "busy", RetryAfter: 5}, true, "", ""},
		{"plain error", errors.New("plain"), true, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := decisionOf(tc.err)
			if tc.wantNil {
				if got != nil {
					t.Fatalf("decisionOf = %+v, want nil", got)
				}
				return
			}
			if got == nil {
				t.Fatal("decisionOf = nil, want a rebuilt verdict")
			}
			if got.ErrorClass != tc.wantCls || got.Code != tc.wantCode {
				t.Fatalf("decisionOf = %s/%s, want %s/%s", got.ErrorClass, got.Code, tc.wantCls, tc.wantCode)
			}
		})
	}
}

func TestRetryFailureOfCarriesCodeMessageAndVerdict(t *testing.T) {
	verdict := classify.Decide(503, nil, "zcode", nil)
	zcodeErr := &zcode.UpstreamError{Status: 502, Code: "upstream_error", Message: "zcode returned HTTP 503: busy", Decision: &verdict}
	failure := retryFailureOf(zcodeErr)
	if failure.Code != "upstream_error" || failure.Message != zcodeErr.Message || failure.Decision != &verdict {
		t.Fatalf("zcode failure = %+v", failure)
	}
	sidecarErr := &sidecar.UpstreamError{Status: 502, Code: "upstream_error", Message: "sidecar returned HTTP 503: busy", Decision: &verdict}
	failure = retryFailureOf(sidecarErr)
	if failure.Code != "upstream_error" || failure.Message != sidecarErr.Message || failure.Decision != &verdict {
		t.Fatalf("sidecar failure = %+v", failure)
	}
	wbErr := &workbuddy.StreamFailure{Code: "upstream_error", Message: "workbuddy HTTP 500: boom", Decision: &verdict}
	failure = retryFailureOf(wbErr)
	if failure.Code != "upstream_error" || failure.Message != wbErr.Message || failure.Decision != &verdict {
		t.Fatalf("workbuddy failure = %+v", failure)
	}
	undecided := retryFailureOf(&workbuddy.ErrNoCapacity{Message: "provider has no ready workbuddy account"})
	if undecided.Decision != nil || undecided.Code != "" || undecided.Message != "provider has no ready workbuddy account" {
		t.Fatalf("pool refusal failure = %+v", undecided)
	}
	plain := retryFailureOf(errors.New("plain"))
	if plain.Decision != nil || plain.Message != "plain" {
		t.Fatalf("plain failure = %+v", plain)
	}
}

const zcodeSSETurnForRetryTest = `event: message_start
data: {"type":"message_start","message":{"usage":{"input_tokens":10,"output_tokens":0}}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"通了"}}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":10,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"output_tokens":12}}
`

type zcodeReply struct {
	status      int
	contentType string
	body        string
}

// zcodeScriptedUpstream is a local HTTP server answering successive zcode
// calls from a fixed reply list, repeating the last entry.
type zcodeScriptedUpstream struct {
	mu      sync.Mutex
	replies []zcodeReply
	calls   int
}

func (u *zcodeScriptedUpstream) handler(w http.ResponseWriter, r *http.Request) {
	u.mu.Lock()
	index := u.calls
	u.calls++
	u.mu.Unlock()
	if index >= len(u.replies) {
		index = len(u.replies) - 1
	}
	reply := u.replies[index]
	if reply.contentType != "" {
		w.Header().Set("Content-Type", reply.contentType)
	}
	w.WriteHeader(reply.status)
	_, _ = io.WriteString(w, reply.body)
}

func (u *zcodeScriptedUpstream) count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.calls
}

func zcodeRetryRegistry(t *testing.T, upstream *zcodeScriptedUpstream) *Registry {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(upstream.handler))
	t.Cleanup(server.Close)
	config := providers.ProviderConfig{
		ID: "z1", Platform: "zcode", Kind: "zcode-native", Realm: "intl",
		BaseURL: server.URL, Models: []string{"*"}, Enabled: true,
		MaxRPM: 30, TimeoutSeconds: 120, APIKeys: []string{"tok-1"},
	}
	config.Normalise()
	return NewRegistry([]providers.ProviderConfig{config}, nil, "")
}

func TestAZcodeTransientFailureIsRetriedThroughTheRealHTTPClient(t *testing.T) {
	upstream := &zcodeScriptedUpstream{replies: []zcodeReply{
		{status: 503, contentType: "application/json", body: `{"error":{"message":"busy"}}`},
		{status: 200, contentType: "text/event-stream", body: zcodeSSETurnForRetryTest},
	}}
	registry := zcodeRetryRegistry(t, upstream)
	sleeps := recordRetrySleeps(registry)
	var frames strings.Builder
	status, err := registry.Forward(retryRequest("GLM-5.4"), "GLM-5.4", func(frame string) error {
		frames.WriteString(frame)
		return nil
	})
	if err != nil || status != 0 {
		t.Fatalf("Forward = %d %v, want a recovered native stream", status, err)
	}
	if upstream.count() != 2 {
		t.Fatalf("upstream calls = %d, want 2 (one retry)", upstream.count())
	}
	if len(*sleeps) != 1 || (*sleeps)[0] <= 0 || (*sleeps)[0] > retry.DefaultMaxDelay {
		t.Fatalf("retry sleeps = %v, want one capped positive wait", *sleeps)
	}
	out := frames.String()
	if !strings.Contains(out, "chat.completion.chunk") || !strings.Contains(out, "data: [DONE]") {
		t.Fatalf("native stream incomplete: %s", out)
	}
	if !strings.Contains(out, "通了") {
		t.Fatalf("text delta missing after the retry: %s", out)
	}
	if snapshot := registry.CoolingSnapshot(); len(snapshot) != 0 {
		t.Fatalf("a recovered native request armed a cooldown: %v", snapshot)
	}
}

func TestAnExhaustedZcodeRetryReturnsTheTypedErrorAndCoolsTheProvider(t *testing.T) {
	upstream := &zcodeScriptedUpstream{replies: []zcodeReply{
		{status: 503, contentType: "application/json", body: `{"error":{"message":"still busy"}}`},
	}}
	registry := zcodeRetryRegistry(t, upstream)
	sleeps := recordRetrySleeps(registry)
	status, err := registry.Forward(retryRequest("GLM-5.4"), "GLM-5.4", func(string) error { return nil })
	var typed *zcode.UpstreamError
	if !errors.As(err, &typed) || status != 502 || typed.Code != "upstream_error" {
		t.Fatalf("Forward = %d %v, want the typed 502 upstream_error", status, err)
	}
	if upstream.count() != 2 {
		t.Fatalf("upstream calls = %d, want 2 attempts", upstream.count())
	}
	if len(*sleeps) != 1 {
		t.Fatalf("retry sleeps = %v, want one wait", *sleeps)
	}
	if registry.CoolingSnapshot()["z1"] == "" {
		t.Fatal("exhausted native retry did not cool the provider")
	}
	if class := registry.Cooldowns.ErrorClass("z1"); class == nil || *class != "upstream_5xx" {
		t.Fatalf("error class = %v, want upstream_5xx", class)
	}
	if reason := registry.Cooldowns.Reason("z1"); reason != "upstream_error" {
		t.Fatalf("reason = %q, want upstream_error", reason)
	}
	status, err = registry.Forward(retryRequest("GLM-5.4"), "GLM-5.4", func(string) error { return nil })
	var refusal *RefusalError
	if !errors.As(err, &refusal) || status != 503 || refusal.Code != "no_capacity" || refusal.RetryAfter != nil {
		t.Fatalf("second Forward = %d %v, want 503 no_capacity without Retry-After", status, err)
	}
	if upstream.count() != 2 {
		t.Fatalf("upstream calls = %d, want 2 (the refused request never reaches it)", upstream.count())
	}
}

func TestZcodeNonTransientFailuresAreNotRetried(t *testing.T) {
	cases := []struct {
		name        string
		status      int
		body        string
		wantStatus  int
		wantCode    string
		wantClass   string
		wantCooling bool
		wantRefusal string
	}{
		{"rate limit", 429, `{"error":{"message":"slow down"}}`, 429, "rate_limited", "rate_limit", true, "provider_cooling"},
		{"client error", 400, `{"error":{"message":"bad request"}}`, 400, "invalid_request", "", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &zcodeScriptedUpstream{replies: []zcodeReply{
				{status: tc.status, contentType: "application/json", body: tc.body},
			}}
			registry := zcodeRetryRegistry(t, upstream)
			sleeps := recordRetrySleeps(registry)
			status, err := registry.Forward(retryRequest("GLM-5.4"), "GLM-5.4", func(string) error { return nil })
			var typed *zcode.UpstreamError
			if !errors.As(err, &typed) || status != tc.wantStatus || typed.Code != tc.wantCode {
				t.Fatalf("Forward = %d %v, want %d %s", status, err, tc.wantStatus, tc.wantCode)
			}
			if upstream.count() != 1 {
				t.Fatalf("upstream calls = %d, want 1 (no route-level retry)", upstream.count())
			}
			if len(*sleeps) != 0 {
				t.Fatalf("retry slept %v, want none", *sleeps)
			}
			snapshot := registry.CoolingSnapshot()
			if tc.wantCooling != (snapshot["z1"] != "") {
				t.Fatalf("cooling = %v, want %v", snapshot, tc.wantCooling)
			}
			if tc.wantCooling {
				if class := registry.Cooldowns.ErrorClass("z1"); class == nil || *class != tc.wantClass {
					t.Fatalf("error class = %v, want %s", class, tc.wantClass)
				}
			}
			if tc.wantRefusal != "" {
				refusal := registry.Preflight("GLM-5.4")
				if refusal == nil || refusal.Code != tc.wantRefusal {
					t.Fatalf("preflight = %+v, want %s", refusal, tc.wantRefusal)
				}
			}
		})
	}
}

func TestAZcodeSinkFailureIsNotRetriedOrCooled(t *testing.T) {
	upstream := &zcodeScriptedUpstream{replies: []zcodeReply{
		{status: 200, contentType: "text/event-stream", body: zcodeSSETurnForRetryTest},
	}}
	registry := zcodeRetryRegistry(t, upstream)
	sleeps := recordRetrySleeps(registry)
	calls := 0
	status, err := registry.Forward(retryRequest("GLM-5.4"), "GLM-5.4", func(frame string) error {
		calls++
		if calls == 1 {
			// The announcement is held back until the first real event; the
			// first out() call already carries announcement + first frame.
			return nil
		}
		return errors.New("client went away")
	})
	// The turn produced three renderable events (usage, text, usage). With
	// the announcement held until the first real event, out() is called once
	// per emitted frame: the first flush carries announcement + usage, the
	// second carries the text delta and fails, the third carries the last
	// usage frame. The consumer failure must surface as that plain error.
	if err == nil || status != 0 || err.Error() != "client went away" {
		t.Fatalf("Forward = %d %v, want the consumer failure surfaced with status 0 (already streaming)", status, err)
	}
	if upstream.count() != 1 {
		t.Fatalf("upstream calls = %d, want 1 (a consumer failure is never replayed)", upstream.count())
	}
	if len(*sleeps) != 0 {
		t.Fatalf("retry slept %v, want none", *sleeps)
	}
	if snapshot := registry.CoolingSnapshot(); len(snapshot) != 0 {
		t.Fatalf("a consumer failure cooled the provider: %v", snapshot)
	}
	if calls != 3 {
		t.Fatalf("consumer calls = %d, want 3 (announcement+first event flush, the failed delta, the last usage flush)", calls)
	}
}

// statusChatTransport answers every workbuddy chat call with one fixed
// status and body and counts the calls.
type statusChatTransport struct {
	status int
	body   []byte
	calls  int
}

func (s *statusChatTransport) Do(method, url string, headers map[string]string, body []byte) (*workbuddy.ChatResponse, error) {
	s.calls++
	return &workbuddy.ChatResponse{StatusCode: s.status, Body: s.body}, nil
}

func workbuddyRetryRegistry(t *testing.T, id string, transport workbuddy.ChatTransport) *Registry {
	t.Helper()
	writeWorkbuddyStore(t)
	ResetWorkbuddyPools()
	WorkbuddyChatTransport[id] = transport
	t.Cleanup(func() {
		delete(WorkbuddyChatTransport, id)
		ResetWorkbuddyPools()
	})
	provider := workbuddyProvider(id)
	return NewRegistry([]providers.ProviderConfig{provider}, nil, t.TempDir())
}

func TestAWorkbuddyTransientFailureIsRetriedOnceAndTheCooledAccountIsNotReused(t *testing.T) {
	transport := &statusChatTransport{status: 500, body: []byte(`{"message":"bad gateway"}`)}
	registry := workbuddyRetryRegistry(t, "wb-retry", transport)
	sleeps := recordRetrySleeps(registry)
	status, err := registry.Forward(retryRequest("deepseek-v4.1-flash"), "deepseek-v4.1-flash", func(string) error { return nil })
	var noCapacity *workbuddy.ErrNoCapacity
	if !errors.As(err, &noCapacity) || status != 503 {
		t.Fatalf("Forward = %d %v, want 503 no capacity on the second attempt", status, err)
	}
	// The 5xx cooled the only account inside the first attempt, so the
	// route-level retry finds the pool empty instead of sending again.
	if transport.calls != 1 {
		t.Fatalf("transport calls = %d, want 1", transport.calls)
	}
	if len(*sleeps) != 1 || (*sleeps)[0] <= 0 || (*sleeps)[0] > retry.DefaultMaxDelay {
		t.Fatalf("retry sleeps = %v, want one capped positive wait", *sleeps)
	}
	if snapshot := registry.CoolingSnapshot(); len(snapshot) != 0 {
		t.Fatalf("the pool refusal carries no verdict and must not cool the provider: %v", snapshot)
	}
}

func TestAWorkbuddyBanCoolsTheProviderWithoutRetry(t *testing.T) {
	transport := &statusChatTransport{status: 403, body: []byte(`{"code":11140,"message":"banned"}`)}
	registry := workbuddyRetryRegistry(t, "wb-ban-retry", transport)
	sleeps := recordRetrySleeps(registry)
	status, err := registry.Forward(retryRequest("deepseek-v4.1-flash"), "deepseek-v4.1-flash", func(string) error { return nil })
	var failure *workbuddy.StreamFailure
	if !errors.As(err, &failure) || status != 403 || failure.Code != "risk_control" {
		t.Fatalf("Forward = %d %v, want the typed 403 risk_control", status, err)
	}
	if transport.calls != 1 {
		t.Fatalf("transport calls = %d, want 1 (a ban is never retried)", transport.calls)
	}
	if len(*sleeps) != 0 {
		t.Fatalf("retry slept %v, want none", *sleeps)
	}
	if registry.CoolingSnapshot()["wb-ban-retry"] == "" {
		t.Fatal("the ban verdict did not cool the provider")
	}
	if class := registry.Cooldowns.ErrorClass("wb-ban-retry"); class == nil || *class != "risk_control" {
		t.Fatalf("error class = %v, want risk_control", class)
	}
	if reason := registry.Cooldowns.Reason("wb-ban-retry"); reason != "risk_control" {
		t.Fatalf("reason = %q, want risk_control", reason)
	}
	status, err = registry.Forward(retryRequest("deepseek-v4.1-flash"), "deepseek-v4.1-flash", func(string) error { return nil })
	var refusal *RefusalError
	if !errors.As(err, &refusal) || status != 503 || refusal.Code != "no_capacity" {
		t.Fatalf("second Forward = %d %v, want 503 no_capacity", status, err)
	}
	if transport.calls != 1 {
		t.Fatalf("transport calls = %d, want 1 (the refused request never reaches it)", transport.calls)
	}
}
