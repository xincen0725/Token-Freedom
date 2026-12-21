package grok_test

import (
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/grok"
)

// Legacy test_the_login_url_carries_every_parameter_the_cli_sends.
func TestTheLoginURLCarriesEveryParameterTheCLISends(t *testing.T) {
	loginURL := grok.LoginURL("st", "no", "ch", 0)
	if !strings.HasPrefix(loginURL, "https://auth.x.ai/oauth2/authorize?") {
		t.Fatalf("url: %s", loginURL)
	}
	for _, want := range []string{
		"client_id=b1a00492-073a-47ea-816f-4c329264a828",
		"code_challenge_method=S256",
		"code_challenge=ch",
		"state=st",
		"nonce=no",
		"referrer=grok-build",
	} {
		if !strings.Contains(loginURL, want) {
			t.Errorf("missing %q in %s", want, loginURL)
		}
	}
	// The scopes are URL-escaped; grok-cli:access is the decisive one.
	if !strings.Contains(loginURL, "grok-cli%3Aaccess") {
		t.Errorf("scopes missing: %s", loginURL)
	}
	if !strings.Contains(loginURL, "redirect_uri=http%3A%2F%2F127.0.0.1%3A56121%2Fcallback") {
		t.Errorf("redirect missing: %s", loginURL)
	}
}

// Legacy test_the_url_never_carries_the_verifier.
func TestTheURLNeverCarriesTheVerifier(t *testing.T) {
	login := grok.NewLogin(0)
	if strings.Contains(login["url"], login["verifier"]) {
		t.Error("the verifier must never ride the URL")
	}
	if login["verifier"] == "" {
		t.Error("empty verifier")
	}
	if !strings.Contains(login["url"], "code_challenge=") {
		t.Error("challenge missing")
	}
}

// Legacy test_each_login_gets_a_fresh_challenge_and_state.
func TestEachLoginGetsAFreshChallengeAndState(t *testing.T) {
	first := grok.NewLogin(0)
	second := grok.NewLogin(0)
	if first["verifier"] == second["verifier"] {
		t.Error("verifiers must differ")
	}
	if first["state"] == second["state"] {
		t.Error("states must differ")
	}
	if first["nonce"] == second["nonce"] {
		t.Error("nonces must differ")
	}
}

// Legacy test_a_corrupt_state_file_does_not_crash_the_gateway.
func TestACorruptStateFileDoesNotCrashTheGateway(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/grok/state.json"
	writeFile(t, path, "{not json")
	pool := grok.NewPool(path)
	if len(pool.Accounts()) != 0 {
		t.Errorf("corrupt state must be an empty pool: %v", pool.Accounts())
	}
}

// Legacy test_a_missing_state_file_is_an_empty_pool.
func TestAMissingStateFileIsAnEmptyPool(t *testing.T) {
	pool := grok.NewPool(t.TempDir() + "/grok/state.json")
	if len(pool.Accounts()) != 0 {
		t.Errorf("missing state must be an empty pool: %v", pool.Accounts())
	}
}

// ExtractCode handles the callback URL, a bare query, and a raw code.
func TestExtractCodeHandlesTheThreePasteShapes(t *testing.T) {
	callback := "http://127.0.0.1:56121/callback?code=abc-123&state=st"
	if got := grok.ExtractCode(callback); got != "abc-123" {
		t.Errorf("callback: %q", got)
	}
	if got := grok.ExtractCode("code=abc-123&state=st"); got != "abc-123" {
		t.Errorf("query: %q", got)
	}
	if got := grok.ExtractParam("state=st&code=abc-123", "state"); got != "st" {
		t.Errorf("param: %q", got)
	}
	if got := grok.ExtractCode("rawcode"); got != "rawcode" {
		t.Errorf("raw: %q", got)
	}
	if got := grok.ExtractCode(""); got != "" {
		t.Errorf("empty: %q", got)
	}
}

// SaveLogin persists and keeps a stable agent id.
func TestSaveLoginPersistsAStableAgentID(t *testing.T) {
	dir := t.TempDir()
	pool := grok.NewPool(dir + "/state.json")
	payload := map[string]any{
		"access_token":  jwt(map[string]any{"sub": "u-1"}),
		"refresh_token": "rt-1",
		"expires_in":    90000,
	}
	account, err := grok.SaveLogin(pool, payload, "socks5://x")
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	if account.AgentID == "" {
		t.Error("a fresh login must mint a stable agent id")
	}
	if account.Proxy != "socks5://x" {
		t.Errorf("proxy: %s", account.Proxy)
	}
	if account.UID != "u-1" {
		t.Errorf("uid from jwt: %s", account.UID)
	}
	rows := grok.NewPool(pool.Path()).Accounts()
	if len(rows) != 1 || rows[0].AgentID != account.AgentID {
		t.Errorf("reload: %+v", rows)
	}
	if account.ExpiresAt-60 <= float64(time.Now().UnixNano())/1e9 {
		t.Error("fresh login must not be expired")
	}
}
