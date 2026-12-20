// Package apikeys ports the minimal require_api_key surface
// (legacy api/deps.py) the P4-a passthrough shell enforces before it
// forwards anything: the same three 401 refusals with the same wording and
// codes, so a client refused by the shell reads exactly what the legacy
// gateway would have answered. Scoped key policies land with the P4-c
// routing surface; the shell only needs pass/refuse parity.
package apikeys

import (
	"crypto/subtle"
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
