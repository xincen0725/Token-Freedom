// Package apikeys ports the minimal require_api_key surface
// (legacy api/deps.py) the P4-a passthrough shell enforces before it
// forwards anything: the same three 401 refusals with the same wording and
// codes, so a client refused by the shell reads exactly what the legacy
// gateway would have answered. Scoped key policies land with the P4-c
// routing surface; the shell only needs pass/refuse parity.
package apikeys

import (
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"strings"
)

// Failure is one refusal, rendered as the legacy error envelope.
type Failure struct {
	Status  int
	Message string
	Typ     string
	Code    string
}

// Check applies the legacy decision ladder:
//
//   - require off: pass — the legacy config's own require_api_key=false
//     returns before any token is read, keys present or not;
//   - require on, no keys: loopback clients pass (development mode), any
//     other address is refused with api_key_required;
//   - require on, keys present: a missing/wrong bearer token is refused
//     with the invalid_api_key envelopes below.
//
// keys are compared in constant time, one per provided credential; a
// match against any key passes.
// Candidate resolves the credential a request presented the way legacy
// require_api_key reads it: a bearer Authorization header wins; otherwise the
// Anthropic SDK headers x-api-key / api-key are consulted (Claude SDKs and
// Claude Code send those instead of Authorization). header looks up one
// header by name; nil skips the fallback. The result is shaped for Check, so
// a present fallback token goes through the same constant-time comparison
// and the same 401 envelopes.
func Candidate(authorization string, header func(name string) string) string {
	scheme, token, ok := strings.Cut(strings.TrimSpace(authorization), " ")
	if ok && strings.EqualFold(scheme, "bearer") && strings.TrimSpace(token) != "" {
		return authorization
	}
	if header != nil {
		for _, name := range []string{"x-api-key", "api-key"} {
			if value := strings.TrimSpace(header(name)); value != "" {
				return "Bearer " + value
			}
		}
	}
	return authorization
}

func Check(authorization string, keys []string, require bool, loopback bool) *Failure {
	if !require {
		return nil
	}
	if len(keys) == 0 {
		if loopback {
			return nil
		}
		return &Failure{
			Status:  401,
			Message: "api key required for non-loopback clients",
			Typ:     "authentication_error",
			Code:    "api_key_required",
		}
	}
	header := strings.TrimSpace(authorization)
	scheme, token, hasToken := strings.Cut(header, " ")
	if !hasToken || !strings.EqualFold(scheme, "bearer") || strings.TrimSpace(token) == "" {
		return &Failure{
			Status:  401,
			Message: "missing bearer token",
			Typ:     "authentication_error",
			Code:    "invalid_api_key",
		}
	}
	candidate := strings.TrimSpace(token)
	for _, key := range keys {
		if subtle.ConstantTimeCompare([]byte(candidate), []byte(key)) == 1 {
			return nil
		}
	}
	return &Failure{
		Status:  401,
		Message: "invalid api key",
		Typ:     "authentication_error",
		Code:    "invalid_api_key",
	}
}

// ScopeIDFor returns ApiKeyPolicy(key=key).scope_id when key is in keys, else "".
func ScopeIDFor(candidate string, keys []string) string {
	for _, key := range keys {
		if subtle.ConstantTimeCompare([]byte(candidate), []byte(key)) == 1 {
			return ScopeID(key)
		}
	}
	return ""
}

// ScopeID is legacy ApiKeyPolicy.scope_id for an id-less config key: cfg-<sha256[:8]>.
func ScopeID(key string) string {
	sum := sha256.Sum256([]byte(key))
	return fmt.Sprintf("cfg-%x", sum[:4])
}
