package qoder_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/qoder"
)

// Legacy test_exchange_pat_posts_the_pat_and_parses_the_pair.
func TestExchangePATPostsAndParses(t *testing.T) {
	seenURL := ""
	seenBody := map[string]any{}
	post := func(path string, body map[string]any) (int, map[string]any, error) {
		seenURL = path
		seenBody = body
		return 200, map[string]any{
			"token":                     "jt-abc",
			"refresh_token":             "jrt-def",
			"expire_time":               float64(1798819200000),
			"refresh_token_expire_time": float64(1798992000000),
		}, nil
	}
	result, err := qoder.ExchangePAT("pt-secret", post)
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	if seenURL != "https://openapi.qoder.sh/api/v1/jobToken/exchange" {
		t.Errorf("url: %s", seenURL)
	}
	if seenBody["personal_token"] != "pt-secret" {
		t.Errorf("body: %v", seenBody)
	}
	if result["access_token"] != "jt-abc" || result["refresh_token"] != "jrt-def" {
		t.Errorf("pair: %v", result)
	}
	// Epoch milliseconds become seconds; the account file stores seconds.
	if result["expires_at"] != int64(1798819200) || result["refresh_expires_at"] != int64(1798992000) {
		t.Errorf("expiries: %v", result)
	}
}

// Legacy test_exchange_pat_refuses_a_token_that_is_not_a_pat: dt- is a
// device token; sending it would only burn a round trip.
func TestExchangePATRefusesANonPAT(t *testing.T) {
	calls := 0
	post := func(path string, body map[string]any) (int, map[string]any, error) {
		calls++
		return 200, map[string]any{}, nil
	}
	if _, err := qoder.ExchangePAT("dt-abc", post); err == nil || !strings.Contains(err.Error(), "pt-") {
		t.Errorf("refusal: %v", err)
	}
	if calls != 0 {
		t.Error("must not reach the network")
	}
}

// Legacy test_exchange_pat_says_the_pat_is_invalid_on_401.
func TestExchangePATSaysInvalidOn401(t *testing.T) {
	post := func(path string, body map[string]any) (int, map[string]any, error) {
		return 401, map[string]any{"errorCode": "Unauthorized"}, nil
	}
	_, err := qoder.ExchangePAT("pt-dead", post)
	if err == nil || !strings.Contains(err.Error(), "重新生成") {
		t.Errorf("401: %v", err)
	}
	// Terminal: a 401 is a dead credential, so it sets the terminal
	// flag for the renewal module.
	if refusal, ok := err.(*qoder.AuthRefusal); !ok || !refusal.Terminal {
		t.Errorf("terminal: %v", err)
	}
}

// Legacy test_refresh_job_token_uses_the_job_endpoint.
func TestRefreshJobTokenUsesTheJobEndpoint(t *testing.T) {
	seenURL := ""
	post := func(path string, body map[string]any) (int, map[string]any, error) {
		seenURL = path
		return 200, map[string]any{"token": "jt-new", "refresh_token": "jrt-new"}, nil
	}
	result, err := qoder.RefreshJobToken("jrt-old", post)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if seenURL != "https://openapi.qoder.sh/api/v1/jobToken/refresh" {
		t.Errorf("url: %s", seenURL)
	}
	if result["access_token"] != "jt-new" || result["refresh_token"] != "jrt-new" {
		t.Errorf("pair: %v", result)
	}
}

// Legacy test_missing_absolute_expiry_falls_back_to_expires_in: some
// answers carry only a relative lifetime.
func TestMissingAbsoluteExpiryFallsBack(t *testing.T) {
	post := func(path string, body map[string]any) (int, map[string]any, error) {
		return 200, map[string]any{
			"token":                    "jt-abc",
			"refresh_token":            "jrt-def",
			"expires_in":               float64(86400),
			"refresh_token_expires_in": float64(172800),
		}, nil
	}
	result, err := qoder.ExchangePAT("pt-secret", post)
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	expires := result["expires_at"].(int64)
	refreshExpires := result["refresh_expires_at"].(int64)
	if expires <= 0 || refreshExpires-expires != 86400 {
		t.Errorf("expiries: %v / %v", expires, refreshExpires)
	}
}

// Legacy test_answer_without_a_token_is_not_treated_as_success.
func TestAnswerWithoutATokenIsNotSuccess(t *testing.T) {
	post := func(path string, body map[string]any) (int, map[string]any, error) {
		return 200, map[string]any{"refresh_token": "jrt-def"}, nil
	}
	if _, err := qoder.ExchangePAT("pt-secret", post); err == nil {
		t.Fatal("a tokenless 200 must refuse")
	}
}

// Legacy test_epoch_reads_every_shape_the_upstream_sends: number,
// numeric string and ISO all mean the same instant.
func TestEpochReadsEveryShape(t *testing.T) {
	if got := qoder.EpochSeconds(1798819200000.0); got != 1798819200 {
		t.Errorf("ms number: %d", got)
	}
	if got := qoder.EpochSeconds("1798819200000"); got != 1798819200 {
		t.Errorf("ms string: %d", got)
	}
	if got := qoder.EpochSeconds(1798819200.0); got != 1798819200 {
		t.Errorf("seconds: %d", got)
	}
	if got := qoder.EpochSeconds("2026-12-12T04:59:58Z"); got != 1797051598 {
		t.Errorf("iso: %d", got)
	}
	if got := qoder.EpochSeconds(nil); got != 0 {
		t.Errorf("nil: %d", got)
	}
	if got := qoder.EpochSeconds(true); got != 0 {
		t.Errorf("bool must not be a timestamp: %d", got)
	}
}

// Legacy test_looks_like_pat_is_prefix_only.
func TestLooksLikePATIsPrefixOnly(t *testing.T) {
	if !qoder.LooksLikePAT("pt-abc") {
		t.Error("pt- must read PAT")
	}
	if qoder.LooksLikePAT("dt-abc") || qoder.LooksLikePAT("") {
		t.Error("anything else is not a PAT")
	}
}

// PKCE: verifier/challenge differ and the challenge is unpadded urlsafe.
func TestMakePKCEPair(t *testing.T) {
	verifier, challenge := qoder.MakePKCE()
	if verifier == "" || challenge == "" || verifier == challenge {
		t.Fatalf("pair: %q / %q", verifier, challenge)
	}
	if strings.Contains(challenge, "=") {
		t.Error("challenge must be unpadded")
	}
	if strings.ContainsAny(challenge, "+/") {
		t.Error("challenge must be urlsafe")
	}
}

// Legacy test_the_login_presents_one_stable_device_id: the machine id
// is persisted, not minted per login.
func TestLoginPresentsOneStableDeviceID(t *testing.T) {
	dir := t.TempDir()
	first := qoder.MachineIDFor(dir)
	second := qoder.MachineIDFor(dir)
	if first != second {
		t.Error("the id must be stable across logins")
	}
	// The authorize url wires nonce/challenge/machine_id/S256.
	url := qoder.AuthorizeURL("nonce-1", "challenge-1", first)
	for _, fragment := range []string{
		"challenge=challenge-1", "challenge_method=S256", "nonce=nonce-1",
		"machine_id=" + first, "client_id=" + qoder.ClientID,
		"redirect_uri=qoder-app%3A%2F%2F",
	} {
		if !strings.Contains(url, fragment) {
			t.Errorf("url missing %q: %s", fragment, url)
		}
	}
}

var _ = json.Marshal
