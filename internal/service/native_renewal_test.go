package service

import (
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/codearts"
	"github.com/xincen0725/token-freedom/internal/adapters/vibe"
	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
	"github.com/xincen0725/token-freedom/internal/core/providers"
)

// renewIssuer is a scripted fake Transport for both the OAuth token endpoint
// and the STS token endpoint, with counters shared by every client a
// registry builds (so a test sees whether a rotation happened once across
// turns).
type renewIssuer struct {
	mu          sync.Mutex
	kind        string // "vibe" | "codearts"
	tokenURL    string
	discoveryOK bool
	tokenCalls  int
	tokenForms  []string
	tokenReply  func(call int) *zcode.Response
	stsDate     string
	stsCalls    int
	stsProofs   []string
}

func (i *renewIssuer) Do(method, url string, headers map[string]string, body []byte) (*zcode.Response, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.kind == "vibe" && strings.Contains(url, "/.well-known/openid-configuration") {
		if !i.discoveryOK {
			return &zcode.Response{StatusCode: 502, Body: []byte("{}")}, nil
		}
		raw, _ := json.Marshal(map[string]any{"token_endpoint": i.tokenURL})
		return &zcode.Response{StatusCode: 200, Body: raw}, nil
	}
	if url == i.tokenURL {
		i.tokenCalls++
		i.tokenForms = append(i.tokenForms, string(body))
		if i.tokenReply != nil {
			return i.tokenReply(i.tokenCalls), nil
		}
		return &zcode.Response{StatusCode: 500, Body: []byte("{}")}, nil
	}
	if strings.Contains(url, "sts.") {
		i.stsCalls++
		i.stsProofs = append(i.stsProofs, headers["DPoP"])
		flat := map[string]string{}
		if i.stsDate != "" {
			flat["Date"] = i.stsDate
		}
		if i.tokenReply != nil {
			reply := i.tokenReply(i.stsCalls)
			reply.Headers = flat
			return reply, nil
		}
		return &zcode.Response{StatusCode: 500, Body: []byte("{}"), Headers: flat}, nil
	}
	return &zcode.Response{StatusCode: 500, Body: []byte("{}")}, nil
}

func (i *renewIssuer) counts() (int, int) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.tokenCalls, i.stsCalls
}

func wantChat(access, refresh, id string) *zcode.Response {
	payload, _ := json.Marshal(map[string]any{"access_token": access, "refresh_token": refresh, "id_token": id, "expires_in": 3600})
	return &zcode.Response{StatusCode: 200, Body: payload}
}

// vibeAccountDir writes a keyed account file the gateway can own.
func vibeAccountDir(t *testing.T, account vibe.Account) string {
	t.Helper()
	dir := t.TempDir()
	if err := vibe.SaveAccount(dir, account); err != nil {
		t.Fatal(err)
	}
	return dir
}

func vibeProvider(id, base string, model string) providers.ProviderConfig {
	config := providers.ProviderConfig{
		ID: id, Platform: "vibe", Realm: "intl", Kind: "vibe-native", BaseURL: base,
		Models: []string{model}, Enabled: true, MaxRPM: 30, TimeoutSeconds: 5, HealthPath: "/health",
	}
	config.Normalise()
	return config
}

// TestVibeRoute401RenewsReplaysAndPersistsTheRotation drives the whole
// gateway path: a file-backed vibe account whose id_token was revoked
// upstream; the first chat call answers 401, the renewer trades the refresh
// token at the discovered endpoint, the replay carries the new bearer and
// the rotated bundle lands in the account directory for the next process.
func TestVibeRoute401RenewsReplaysAndPersistsTheRotation(t *testing.T) {
	upstream := &nativeScripted{replies: []nativeReply{
		{status: 401, body: `{"message":"Invalid API Key"}`},
		{status: 200, body: "data: {\"choices\":[{\"delta\":{\"content\":\"renewed-ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"},
	}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	dir := vibeAccountDir(t, vibe.Account{UID: "acct-vibe-1", IDToken: "id-old", AccessToken: "at-old",
		RefreshToken: "rt-old", OrgID: "org-1", WorkspaceID: "ws-1", Enabled: true})
	t.Setenv("TF_VIBE_ACCOUNTS", dir)
	t.Setenv("TF_VIBE_BUNDLE", "")
	issuer := &renewIssuer{kind: "vibe", tokenURL: "https://auth.example/oauth2/token", discoveryOK: true,
		tokenReply: func(int) *zcode.Response { return wantChat("at-new", "rt-new", "id-new") }}
	previous := VibeRenewTransport["vibe-route-test"]
	VibeRenewTransport["vibe-route-test"] = issuer
	t.Cleanup(func() { VibeRenewTransport["vibe-route-test"] = previous })
	registry := NewRegistry([]providers.ProviderConfig{vibeProvider("vibe-route-test", server.URL, "glm-vibe")}, nil, t.TempDir())
	registry.RetrySleep = func(float64) {}
	t.Cleanup(ResetNativeRenewalPools)

	status, err, frames := forwardNative(t, registry, "glm-vibe", "glm-vibe")
	if err != nil {
		t.Fatalf("route after 401 renewal: %v (status %d frames %q)", err, status, frames)
	}
	if !strings.Contains(frames, "renewed-ok") {
		t.Fatalf("frames: %q", frames)
	}
	if upstream.count() != 2 {
		t.Fatalf("upstream calls = %d, want 2 (original + one replay)", upstream.count())
	}
	if auth := upstream.lastReq.Header.Get("Authorization"); auth != "Bearer id-new" {
		t.Fatalf("replay bearer = %q, want the renewed id_token", auth)
	}
	if tokenCalls, _ := issuer.counts(); tokenCalls != 1 {
		t.Fatalf("token calls = %d, want 1", tokenCalls)
	}
	// Persisted rotation: a fresh process (new registry, fresh caches) picks
	// up the new tokens from disk instead of replaying the spent rt-old.
	persisted := vibe.LoadAccounts(dir)
	if len(persisted) != 1 || persisted[0].RefreshToken != "rt-new" || persisted[0].IDToken != "id-new" || persisted[0].AccessToken != "at-new" {
		t.Fatalf("persisted bundle: %+v", persisted)
	}
	if _, err := os.Stat(filepath.Join(dir, "acct-vibe-1.json")); err != nil {
		t.Fatalf("account file: %v", err)
	}
	ResetNativeRenewalPools()
	upstream.replies = []nativeReply{{status: 200, body: "data: {\"choices\":[{\"delta\":{\"content\":\"second\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"}}
	registry2 := NewRegistry([]providers.ProviderConfig{vibeProvider("vibe-route-test", server.URL, "glm-vibe")}, nil, t.TempDir())
	registry2.RetrySleep = func(float64) {}
	if _, err, _ := forwardNative(t, registry2, "glm-vibe", "glm-vibe"); err != nil {
		t.Fatalf("second process turn: %v", err)
	}
	if auth := upstream.lastReq.Header.Get("Authorization"); auth != "Bearer id-new" {
		t.Fatalf("second process bearer = %q, want the persisted id-new", auth)
	}
	if tokenCalls, _ := issuer.counts(); tokenCalls != 1 {
		t.Fatalf("second process spent another token: %d calls", tokenCalls)
	}
}

// TestVibeRouteInvalidGrantSurfacesAs502InvalidAPIKey pins the final client
// envelope when the refresh token is dead: the route renders the classified
// 401 invalid_api_key as 502 upstream_error, no retry, no cooldown, and the
// verdict is persisted.
func TestVibeRouteInvalidGrantSurfacesAs502InvalidAPIKey(t *testing.T) {
	upstream := &nativeScripted{replies: []nativeReply{{status: 401, body: `{"message":"Invalid API Key"}`}}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	// A readable audience makes invalid_grant a real verdict.
	claims, _ := json.Marshal(map[string]any{"aud": "client-abc"})
	idToken := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`)) + "." + base64.RawURLEncoding.EncodeToString(claims) + ".sig"
	dir := vibeAccountDir(t, vibe.Account{UID: "acct-dead", IDToken: idToken, RefreshToken: "rt-dead", OrgID: "o", WorkspaceID: "w", Enabled: true})
	t.Setenv("TF_VIBE_ACCOUNTS", dir)
	t.Setenv("TF_VIBE_BUNDLE", "")
	issuer := &renewIssuer{kind: "vibe", tokenURL: "https://auth.example/oauth2/token", discoveryOK: true,
		tokenReply: func(int) *zcode.Response {
			return &zcode.Response{StatusCode: 400, Body: []byte(`{"error":"invalid_grant","error_description":"refresh token revoked"}`)}
		}}
	previous := VibeRenewTransport["vibe-dead-test"]
	VibeRenewTransport["vibe-dead-test"] = issuer
	t.Cleanup(func() { VibeRenewTransport["vibe-dead-test"] = previous })
	registry := NewRegistry([]providers.ProviderConfig{vibeProvider("vibe-dead-test", server.URL, "glm-vibe")}, nil, t.TempDir())
	registry.RetrySleep = func(float64) {}
	t.Cleanup(ResetNativeRenewalPools)
	_, err, frames := forwardNative(t, registry, "glm-vibe", "glm-vibe")
	if err == nil || frames != "" {
		t.Fatalf("expected a pre-stream failure, frames=%q err=%v", frames, err)
	}
	presented := PresentError(err)
	if presented.Status != 502 || presented.Code != "invalid_api_key" || presented.Type != "upstream_error" {
		t.Fatalf("presented %d/%s/%s (%s)", presented.Status, presented.Code, presented.Type, presented.Message)
	}
	if presented.Decision != nil || presented.Retryable {
		t.Fatalf("no retry verdict for a dead refresh token: %+v", presented)
	}
	if upstream.count() != 2 {
		t.Fatalf("upstream calls = %d, want 2 (legacy replays once even when renewal failed)", upstream.count())
	}
	if tokenCalls, _ := issuer.counts(); tokenCalls != 1 {
		t.Fatalf("token calls = %d, want 1", tokenCalls)
	}
	persisted := vibe.LoadAccounts(dir)
	if len(persisted) != 1 || !persisted[0].RefreshRevoked || persisted[0].RefreshToken != "rt-dead" {
		t.Fatalf("verdict not persisted: %+v", persisted)
	}
}

// TestVibeExpiredAccountWithoutRefreshTokenNamesReloginOnTheRoute pins the
// pre-turn refusal: an expired account that cannot renew fails before any
// upstream call with the legacy re-login message.
func TestVibeExpiredAccountWithoutRefreshTokenNamesReloginOnTheRoute(t *testing.T) {
	upstream := &nativeScripted{replies: []nativeReply{{status: 200, body: "data: [DONE]\n\n"}}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	dir := vibeAccountDir(t, vibe.Account{UID: "acct-expired", IDToken: "id-old", OrgID: "org-1", WorkspaceID: "ws-1",
		Label: "主账号", Enabled: true, ExpiresAt: 1000})
	t.Setenv("TF_VIBE_ACCOUNTS", dir)
	t.Setenv("TF_VIBE_BUNDLE", "")
	registry := NewRegistry([]providers.ProviderConfig{vibeProvider("vibe-expired-test", server.URL, "glm-vibe")}, nil, t.TempDir())
	registry.RetrySleep = func(float64) {}
	t.Cleanup(ResetNativeRenewalPools)
	_, err, frames := forwardNative(t, registry, "glm-vibe", "glm-vibe")
	if err == nil || frames != "" {
		t.Fatalf("expected pre-turn refusal err=%v frames=%q", err, frames)
	}
	presented := PresentError(err)
	if presented.Status != 502 || presented.Code != "invalid_api_key" {
		t.Fatalf("presented: %d/%s (%s)", presented.Status, presented.Code, presented.Message)
	}
	if presented.Message != "vibe 账号令牌已过期且无法自动续期（刷新令牌被拒或无刷新令牌），需重新登录：主账号" {
		t.Fatalf("message: %q", presented.Message)
	}
	if upstream.count() != 0 {
		t.Fatalf("upstream calls = %d, want 0", upstream.count())
	}
}

func codeartsProvider(id, base string, model string) providers.ProviderConfig {
	config := providers.ProviderConfig{
		ID: id, Platform: "codearts", Realm: "intl", Kind: "codearts-native", BaseURL: base,
		Models: []string{model}, Enabled: true, MaxRPM: 30, TimeoutSeconds: 5, HealthPath: "/health",
	}
	config.Normalise()
	return config
}

// TestCodeartsRoute401RefreshesReSignsReplaysAndPersists drives codearts
// end to end: the STS credential died mid-flight; the gateway renews with a
// DPoP proof, re-signs, replays once, serves the text, and writes the new
// triple, rotated refresh token and DPoP key to the state file.
func TestCodeartsRoute401RefreshesReSignsReplaysAndPersists(t *testing.T) {
	upstream := &nativeScripted{replies: []nativeReply{
		{status: 401, body: `{"error_code":"APIG.0301","error_msg":"bad sig"}`},
		{status: 200, body: "data: {\"model\":\"GLM-5.2\",\"choices\":[{\"delta\":{\"content\":\"codearts-ok\",\"role\":\"assistant\"},\"finish_reason\":null}]}\n\ndata: {\"model\":\"GLM-5.2\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"},
	}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	pair := codearts.GenerateDPoPKeypair(nil)
	acct := &codearts.Account{AccountID: "acct-ca-1", AccessKey: "AKOLD", SecretKey: "SKOLD", SecurityToken: "STOLD",
		RefreshToken: "rt-old", PKCEVerifier: "verifier-1", Enabled: true, HasDpop: true, DPoP: &pair,
		ExpiresAt: 4102444800}
	stateFile := filepath.Join(t.TempDir(), "state.json")
	sibling := &codearts.Account{AccountID: "acct-ca-2", AccessKey: "AKSIB", SecretKey: "SKSIB", SecurityToken: "STSIB", Enabled: true, ExpiresAt: 4102444800}
	if err := codearts.SaveState(stateFile, []*codearts.Account{acct, sibling}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TF_CODEARTS_STATE", stateFile)
	t.Setenv("TF_CODEARTS_BUNDLE", "")
	issuer := &renewIssuer{kind: "codearts", tokenReply: func(int) *zcode.Response {
		return &zcode.Response{StatusCode: 200, Body: []byte(`{"credentials":{"access_key_id":"AKNEW","secret_access_key":"SKNEW","security_token":"STNEW","expiration":4102500000},"refresh_token":"rt-rotated"}`)}
	}}
	previous := CodeartsRenewTransport["codearts-route-test"]
	CodeartsRenewTransport["codearts-route-test"] = issuer
	t.Cleanup(func() { CodeartsRenewTransport["codearts-route-test"] = previous })
	registry := NewRegistry([]providers.ProviderConfig{codeartsProvider("codearts-route-test", server.URL, "GLM-5.2")}, nil, t.TempDir())
	registry.RetrySleep = func(float64) {}
	t.Cleanup(ResetNativeRenewalPools)

	status, err, frames := forwardNative(t, registry, "GLM-5.2", "GLM-5.2")
	if err != nil {
		t.Fatalf("route after 401 refresh: %v (status %d frames %q)", err, status, frames)
	}
	if !strings.Contains(frames, "codearts-ok") {
		t.Fatalf("frames: %q", frames)
	}
	if upstream.count() != 2 {
		t.Fatalf("upstream calls = %d, want 2 (original + one re-signed replay)", upstream.count())
	}
	if auth := upstream.lastReq.Header.Get("Authorization"); !strings.Contains(auth, "AKNEW") {
		t.Fatalf("replay must be signed with the renewed AK: %q", auth)
	}
	if _, stsCalls := issuer.counts(); stsCalls != 1 {
		t.Fatalf("sts calls = %d, want 1", stsCalls)
	}
	if len(issuer.stsProofs) != 1 || !codearts.VerifyDPoPProof(pair.PublicJWK, issuer.stsProofs[0]) {
		t.Fatal("STS proof not verifiable with the account DPoP public key")
	}
	rows := codearts.LoadState(stateFile)
	if len(rows) != 2 {
		t.Fatalf("state rows = %d, want 2 (sibling kept)", len(rows))
	}
	for _, row := range rows {
		if row.AccountID == "acct-ca-1" {
			if row.AccessKey != "AKNEW" || row.SecretKey != "SKNEW" || row.SecurityToken != "STNEW" || row.RefreshToken != "rt-rotated" || row.RefreshRevoked {
				t.Fatalf("persisted acct-1: %+v", row)
			}
			if row.DPoP == nil || row.DPoP.PrivateJWK["d"] != pair.PrivateJWK["d"] {
				t.Fatalf("DPoP key lost on persist: %+v", row.DPoP)
			}
		}
		if row.AccountID == "acct-ca-2" && row.AccessKey != "AKSIB" {
			t.Fatalf("sibling changed: %+v", row)
		}
	}
}

// TestCodeartsRouteClockSkewOnRenewalIsRetriedAndNeverRevokes pins the
// misread-verdict fix end to end: the host clock is 65 s ahead, STS answers
// the first proof with 1804 + Date; the renewer resyncs, retries, succeeds;
// the account keeps its refresh token and is not marked revoked.
func TestCodeartsRouteClockSkewOnRenewalIsRetriedAndNeverRevokes(t *testing.T) {
	upstream := &nativeScripted{replies: []nativeReply{
		{status: 401, body: `{"error_msg":"expired"}`},
		{status: 200, body: "data: {\"model\":\"GLM-5.2\",\"choices\":[{\"delta\":{\"content\":\"after-skew\",\"role\":\"assistant\"},\"finish_reason\":null}]}\n\ndata: {\"model\":\"GLM-5.2\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"},
	}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	pair := codearts.GenerateDPoPKeypair(nil)
	acct := &codearts.Account{AccountID: "acct-skew", AccessKey: "AKOLD", SecretKey: "SKOLD", SecurityToken: "STOLD",
		RefreshToken: "rt-old", PKCEVerifier: "v", Enabled: true, HasDpop: true, DPoP: &pair, ExpiresAt: 4102444800}
	stateFile := filepath.Join(t.TempDir(), "state.json")
	if err := codearts.SaveState(stateFile, []*codearts.Account{acct}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TF_CODEARTS_STATE", stateFile)
	t.Setenv("TF_CODEARTS_BUNDLE", "")
	issuer := &renewIssuer{kind: "codearts", tokenReply: func(call int) *zcode.Response {
		if call == 1 {
			return &zcode.Response{StatusCode: 400, Body: []byte(`{"error_code":"STS5.1804","error_msg":"DPoP proof issued in the future"}`)}
		}
		return &zcode.Response{StatusCode: 200, Body: []byte(`{"credentials":{"access_key_id":"AKNEW","secret_access_key":"SKNEW","security_token":"STNEW","expiration":4102500000},"refresh_token":"rt-rotated"}`)}
	}}
	previous := CodeartsRenewTransport["codearts-skew-test"]
	CodeartsRenewTransport["codearts-skew-test"] = issuer
	t.Cleanup(func() { CodeartsRenewTransport["codearts-skew-test"] = previous })
	registry := NewRegistry([]providers.ProviderConfig{codeartsProvider("codearts-skew-test", server.URL, "GLM-5.2")}, nil, t.TempDir())
	registry.RetrySleep = func(float64) {}
	t.Cleanup(ResetNativeRenewalPools)
	if _, err, frames := forwardNative(t, registry, "GLM-5.2", "GLM-5.2"); err != nil {
		t.Fatalf("route: %v frames=%q", err, frames)
	}
	if _, stsCalls := issuer.counts(); stsCalls != 2 {
		t.Fatalf("sts calls = %d, want 2 (clock retry)", stsCalls)
	}
	rows := codearts.LoadState(stateFile)
	if len(rows) != 1 || rows[0].RefreshRevoked || rows[0].AccessKey != "AKNEW" || rows[0].RefreshToken != "rt-rotated" {
		t.Fatalf("row after skew recovery: %+v", rows)
	}
}

// TestCodeartsRouteDeadRefreshTokenSurfaces401As502InvalidAPIKey pins the
// final envelope for a spent refresh token and that neither an extra chat
// replay nor a retry verdict happens at the route.
func TestCodeartsRouteDeadRefreshTokenSurfaces401As502InvalidAPIKey(t *testing.T) {
	upstream := &nativeScripted{replies: []nativeReply{{status: 401, body: `{"error_msg":"expired"}`}}}
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	pair := codearts.GenerateDPoPKeypair(nil)
	acct := &codearts.Account{AccountID: "acct-dead", AccessKey: "AKOLD", SecretKey: "SKOLD", SecurityToken: "STOLD",
		RefreshToken: "rt-dead", PKCEVerifier: "v", Enabled: true, HasDpop: true, DPoP: &pair, ExpiresAt: 4102444800}
	stateFile := filepath.Join(t.TempDir(), "state.json")
	if err := codearts.SaveState(stateFile, []*codearts.Account{acct}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TF_CODEARTS_STATE", stateFile)
	t.Setenv("TF_CODEARTS_BUNDLE", "")
	issuer := &renewIssuer{kind: "codearts", tokenReply: func(int) *zcode.Response {
		return &zcode.Response{StatusCode: 400, Body: []byte(`{"error_code":"STS5.1806","error_msg":"the refresh token has been used"}`)}
	}}
	previous := CodeartsRenewTransport["codearts-dead-test"]
	CodeartsRenewTransport["codearts-dead-test"] = issuer
	t.Cleanup(func() { CodeartsRenewTransport["codearts-dead-test"] = previous })
	registry := NewRegistry([]providers.ProviderConfig{codeartsProvider("codearts-dead-test", server.URL, "GLM-5.2")}, nil, t.TempDir())
	registry.RetrySleep = func(float64) {}
	t.Cleanup(ResetNativeRenewalPools)
	status, err, frames := forwardNative(t, registry, "GLM-5.2", "GLM-5.2")
	if err == nil || frames != "" {
		t.Fatalf("expected pre-stream failure; status=%d frames=%q err=%v", status, frames, err)
	}
	presented := PresentError(err)
	if presented.Status != 502 || presented.Code != "invalid_api_key" || presented.Type != "upstream_error" {
		t.Fatalf("presented %d/%s/%s (%s)", presented.Status, presented.Code, presented.Type, presented.Message)
	}
	if !strings.Contains(presented.Message, "CodeArts 登录态已失效，请重新登录 CodeArts Agent。") {
		t.Fatalf("message: %q", presented.Message)
	}
	if presented.Decision != nil || presented.Retryable {
		t.Fatalf("renew failure must carry no retry verdict: %+v", presented)
	}
	if upstream.count() != 1 {
		t.Fatalf("chat calls = %d, want 1 (failed refresh is not replayed)", upstream.count())
	}
	rows := codearts.LoadState(stateFile)
	if len(rows) != 1 || !rows[0].RefreshRevoked || rows[0].RefreshToken != "rt-dead" || rows[0].RefreshError == "" {
		t.Fatalf("verdict not persisted: %+v", rows)
	}
}

// TestBundleOnlyCredentialsRemainSingleShot pins that the smoke-path bundle
// has no owned store to renew against: a 401 is classified directly and no
// refresh is attempted.
func TestBundleOnlyCredentialsRemainSingleShot(t *testing.T) {
	upstream := &nativeScripted{replies: []nativeReply{{status: 401, body: `{"message":"Invalid API Key"}`}}}
	registry, _ := nativeRegistry(t, "vibe", "vibe-native", "glm-vibe", upstream)
	t.Cleanup(ResetNativeRenewalPools)
	_, err, _ := forwardNative(t, registry, "glm-vibe", "glm-vibe")
	if err == nil || PresentError(err).Code != "invalid_api_key" {
		t.Fatalf("err: %v", err)
	}
	if upstream.count() != 1 {
		t.Fatalf("calls = %d, want 1 (bundle-only stays single-shot)", upstream.count())
	}
}
