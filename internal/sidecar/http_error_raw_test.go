package sidecar

import (
	"testing"
)

func TestHTTPErrorClassifiesRawBodySoGatewayHTMLPagesAreRecognised(t *testing.T) {
	newClient := func(platform string) *Client {
		return New(Config{ID: "p1", Platform: platform, BaseURL: "http://127.0.0.1:1", TimeoutSeconds: 1, MaxRPM: 30}, []string{"k1"}, &fakeTransport{handler: func(string, string, map[string]string, []byte) (*Response, error) { return nil, nil }}, nil, "")
	}
	html := []byte("<html><body>403 Forbidden: Request blocked by CloudWAF</body></html>")

	// Sidecar 4xx HTML on a normal platform is risk control (legacy
	// _http_error hands the raw bytes to decide; a decoded map would never
	// satisfy LooksLikeHTML).
	c := newClient("zcode")
	err := c.HTTPError(403, html, nil)
	if err.Code != "risk_control" || err.Status != 403 || err.Type != "permission_error" {
		t.Fatalf("html 403: %+v", err)
	}
	if err.Decision == nil || err.Decision.ErrorClass != "risk_control" || err.Decision.CooldownSeconds == nil {
		t.Fatalf("html 403 verdict missing: %+v", err.Decision)
	}

	// JSON stays classified from its parsed contents.
	jsonErr := c.HTTPError(403, []byte(`{"code":"permission_denied","message":"no access"}`), nil)
	if jsonErr.Code != "permission_denied" || jsonErr.Decision == nil || jsonErr.Decision.ErrorClass != "client_error" {
		t.Fatalf("json 403: %+v / %+v", jsonErr, jsonErr.Decision)
	}

	// A plain text 500 is still upstream_5xx.
	upErr := c.HTTPError(500, []byte("boom"), nil)
	if upErr.Code != "upstream_error" || upErr.Decision == nil || upErr.Decision.ErrorClass != "upstream_5xx" {
		t.Fatalf("500: %+v / %+v", upErr, upErr.Decision)
	}

	// Function-degraded keeps its special operator hint.
	degraded := c.HTTPError(424, []byte(`{"message":"DEGRADED function cannot be invoked for model nvidia/llama-3.1-nemotron"}`), nil)
	if degraded.Code != "function_degraded" || degraded.Status != 503 || degraded.Type != "upstream_error" {
		t.Fatalf("degraded: %+v", degraded)
	}
}
