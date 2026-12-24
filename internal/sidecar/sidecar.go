// Package sidecar ports the legacy providers/client.py gateway: canonical
// request -> OpenAI-compatible upstream, one streaming code path for both
// streaming and non-streaming callers (P2 module #7, part 3). The HTTP
// transport is an interface so tests run against an in-process fake; the
// production net/http round-trip lives in http.go.
package sidecar

import (
	"errors"
	"fmt"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/classify"
)

// ErrorClass is the classified reason an upstream failure carries.
type ErrorClass struct {
	Class      classify.ErrorClass
	HTTPStatus int
	Code       string
	ErrorType  string
	Platform   string
}

// UpstreamError is the classified upstream failure the caller sees, with
// its own envelope rendering rules.
type UpstreamError struct {
	Status  int
	Code    string
	Type    string
	Message string
	// Retryable mirrors the verdict that produced it.
	Retryable bool
	// Cause keeps the Go-side transport error for logging and tests.
	Cause error
	// Decision is the classified verdict behind this error (legacy
	// ApiError.decision): the route gate arms its cooldown from it after
	// retries are exhausted, without re-classifying from the code alone.
	Decision *classify.FailureDecision
}

func (e *UpstreamError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Cause != nil {
		return e.Cause.Error()
	}
	return fmt.Sprintf("HTTP %d %s", e.Status, e.Code)
}

// Unwrap lets errors.Is test the underlying transport failure.
func (e *UpstreamError) Unwrap() error { return e.Cause }

// KeyPool is the interface of core/keypool.KeyPool the client needs;
// lanes travel as ints, the pool's own reservation index.
type KeyPool interface {
	Acquire(now *float64) (int, *float64, bool)
	Release(lane int)
	NoteQuota(lane int, headers map[string]string)
	Penalize(lane int, reason string, seconds *float64, detail string)
	NoteSuccess()
	NoteFailure(now *float64) bool
	CoolingSummary() string
	Len() int
	KeyAt(index int) string
	CooldownSeconds() float64
	// SetQuotaReading writes one lane's balance-derived quota state.
	SetQuotaReading(lane int, remaining, resetAt *float64, unit, label string, limit *float64) bool
}

// BalanceReader feeds cached per-key quota readings back into the pool.
type BalanceReader interface {
	// ParkSpentReadings returns the quota updates for every key of the
	// provider with a balance API; a provider without one yields none.
	ParkSpentReadings(providerID string, count int) []QuotaUpdate
	// QuotaWait is the fallback park length for a quota wall whose response
	// carries no stamp; 0 keeps the caller's default.
	QuotaWait(providerID string) float64
	// Forget drops the provider's cached readings after a spend.
	Forget(providerID string)
}

// QuotaUpdate is one lane's balance-derived quota change.
type QuotaUpdate struct {
	Lane      int
	Remaining *float64
	ResetAt   *float64
	Unit      string
	Label     string
	Limit     *float64
}

// RuntimeSettings carries the operator's switches the client reads:
// compression mode and tool-name casing. The trigger math lives in
// core/runtimesettings (PolicyFor) so the console and the forwarder share
// one implementation.
type RuntimeSettings struct {
	CompressEnabled bool
	CompressMode    string // "summary" (default) or "truncate"
	CompressTrigger int
	ToolsNameCase   string // "client" (default) or "lower"
}

// ModelSpec is one declared model fact; the fields the body encoder reads.
type ModelSpec struct {
	ID             string
	ContextWindow  int
	ReasoningPairs [][2]string // canonical level -> wire spelling
}

// WireEffort answers the value to send for a level, or "" when nothing
// must be sent: the level is not declared, or it is "off".
func (m ModelSpec) WireEffort(level string) (string, bool) {
	if m.ReasoningPairs == nil {
		return "", false
	}
	for _, pair := range m.ReasoningPairs {
		if pair[0] == level {
			if pair[1] == "" {
				return "", true
			}
			return pair[1], true
		}
	}
	return "", false
}

// Config is the provider descriptor the client was built from. The full
// runtime config surface stays out of this package; these are the fields
// the forwarding path reads.
type Config struct {
	ID             string
	Platform       string
	BaseURL        string
	TimeoutSeconds time.Duration
	MaxRPM         int
	Origin         string // "config" | "runtime"
	HealthPath     string // "/health" when empty
	Models         []string
	ModelSpecs     []ModelSpec
	KeySettings    map[string]KeySpec
}

// KeySpec is per-key runtime overrides. Enabled uses a tri-state so
// "absent in config" and "explicitly false" stay distinguishable.
type KeySpec struct {
	Enabled  *bool
	RPM      int
	EgressID string
}

// SpecFor finds the declared spec for a model id, nil when not declared.
func (c Config) SpecFor(model string) *ModelSpec {
	for index := range c.ModelSpecs {
		if c.ModelSpecs[index].ID == model {
			return &c.ModelSpecs[index]
		}
	}
	return nil
}

// ProviderHealth is the probe answer.
type ProviderHealth struct {
	ProviderID string
	OK         bool
	StatusCode int
	LatencyMS  int
	Error      string
}

// Transport is the HTTP seam: one round trip, byte bodies in and out.
// Header keys are canonicalized by the production adapter (http.Header).
type Transport interface {
	Do(method, url string, headers map[string]string, body []byte) (*Response, error)
}

// Response is a complete buffered upstream answer.
type Response struct {
	StatusCode int
	Headers    map[string]string
	Body       []byte
}

// HealthStatus answers whether a status is unambiguously healthy.
func HealthStatus(status int) bool { return status < 400 }

// ErrEveryKeyExhausted is the terminal refusal when every key was spent.
var ErrEveryKeyExhausted = errors.New("sidecar exhausted every key")
