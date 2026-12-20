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
