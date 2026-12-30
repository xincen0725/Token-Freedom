package apikeys

import "testing"

func TestRequireOffAlwaysPasses(t *testing.T) {
	if failure := Check("", []string{"k"}, false, false); failure != nil {
		t.Fatalf("require off refused: %+v", failure)
	}
	if failure := Check("Bearer wrong", nil, false, true); failure != nil {
		t.Fatalf("require off refused again: %+v", failure)
	}
}

func TestDevModeLoopbackPass(t *testing.T) {
	// require on, no keys configured: loopback passes, remote refused.
	if failure := Check("", nil, true, true); failure != nil {
		t.Fatalf("loopback dev refused: %+v", failure)
	}
	failure := Check("", nil, true, false)
	if failure == nil || failure.Code != "api_key_required" || failure.Status != 401 {
		t.Fatalf("remote dev mode should refuse: %+v", failure)
	}
}

func TestMissingBearerEnvelope(t *testing.T) {
	cases := []string{"", "Basic abc", "Bearer", "bearer   "}
	for _, header := range cases {
		failure := Check(header, []string{"sk-1"}, true, false)
		if failure == nil || failure.Code != "invalid_api_key" || failure.Message != "missing bearer token" {
			t.Fatalf("%q -> %+v", header, failure)
		}
	}
}

func TestSchemeCaseInsensitiveAndWhitespaceTrimmed(t *testing.T) {
	if failure := Check("  bEaReR   sk-1  ", []string{"sk-1"}, true, false); failure != nil {
		t.Fatalf("well-formed token refused: %+v", failure)
	}
}

func TestWrongTokenStandardEnvelope(t *testing.T) {
	failure := Check("Bearer nope", []string{"sk-1"}, true, false)
	if failure == nil || failure.Message != "invalid api key" || failure.Typ != "authentication_error" {
		t.Fatalf("wrong token: %+v", failure)
	}
}

func TestAnyConfiguredKeyPasses(t *testing.T) {
	failure := Check("Bearer sk-2", []string{"sk-1", "sk-2", "sk-3"}, true, false)
	if failure != nil {
		t.Fatalf("second key refused: %+v", failure)
	}
}

// TestCandidateReadsAnthropicSDKHeadersWhenBearerIsAbsent pins the legacy
// require_api_key fallback: x-api-key / api-key carry the token for Claude
// SDKs and Claude Code; a well-formed bearer always wins; a malformed
// Authorization header with an empty scheme does not block the fallback.
func TestCandidateReadsAnthropicSDKHeadersWhenBearerIsAbsent(t *testing.T) {
	header := func(values map[string]string) func(string) string {
		return func(name string) string { return values[name] }
	}
	cases := []struct {
		name          string
		authorization string
		headers       map[string]string
		want          string
	}{
		{"bearer wins over x-api-key", "Bearer good", map[string]string{"x-api-key": "other"}, "Bearer good"},
		{"x-api-key when no bearer", "", map[string]string{"x-api-key": "sk-x"}, "Bearer sk-x"},
		{"x-api-key when non-bearer scheme", "Basic abc", map[string]string{"x-api-key": "sk-x"}, "Bearer sk-x"},
		{"api-key is the second fallback", "", map[string]string{"api-key": "sk-y"}, "Bearer sk-y"},
		{"x-api-key wins over api-key", "", map[string]string{"x-api-key": "sk-x", "api-key": "sk-y"}, "Bearer sk-x"},
		{"whitespace is trimmed", "", map[string]string{"x-api-key": "  sk-x  "}, "Bearer sk-x"},
		{"blank fallback headers keep the original", "Basic abc", map[string]string{"x-api-key": "  ", "api-key": ""}, "Basic abc"},
		{"nothing presented stays empty", "", nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Candidate(tc.authorization, header(tc.headers)); got != tc.want {
				t.Fatalf("Candidate(%q, %v) = %q, want %q", tc.authorization, tc.headers, got, tc.want)
			}
		})
	}
	if got := Candidate("Bearer abc", nil); got != "Bearer abc" {
		t.Fatalf("nil lookup must keep the authorization header: %q", got)
	}
	if got := Candidate("", nil); got != "" {
		t.Fatalf("nil lookup with no header = %q", got)
	}
	// The resolved candidate feeds the same ladder: a valid x-api-key passes,
	// a wrong one gets the standard invalid_api_key envelope.
	if failure := Check(Candidate("", header(map[string]string{"x-api-key": "sk-1"})), []string{"sk-1"}, true, false); failure != nil {
		t.Fatalf("x-api-key refused: %+v", failure)
	}
	if failure := Check(Candidate("", header(map[string]string{"api-key": "nope"})), []string{"sk-1"}, true, false); failure == nil || failure.Code != "invalid_api_key" || failure.Message != "invalid api key" {
		t.Fatalf("wrong api-key envelope: %+v", failure)
	}
}
