package vibe_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/vibe"
	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// oidcIssuer is a scripted OAuth issuer + chat upstream sharing one
// Transport: discovery answers token_endpoint, the token endpoint answers
// from a script, and /chat/completions answers from the chat script.
type oidcIssuer struct {
	mu              sync.Mutex
	tokenURL        string
	tokenReplies    []*zcode.Response
	tokenErr        error
	chatReplies     []*zcode.Response
	tokenCalls      int
	chatCalls       int
	lastForms       []string
	lastAuth        []string
	seenTokenURL    []string
	discoveryStatus int
	// chatGate, when set, decides each chat answer from the request
	// headers (lets a test accept only the renewed bearer).
	chatGate func(headers map[string]string) *zcode.Response
}

func newOIDCIssuer(tokenURL string) *oidcIssuer {
	return &oidcIssuer{tokenURL: tokenURL}
}

func (o *oidcIssuer) Do(method, target string, headers map[string]string, body []byte) (*zcode.Response, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	switch {
	case strings.Contains(target, "/.well-known/openid-configuration"):
		if o.discoveryStatus >= 400 {
			return &zcode.Response{StatusCode: o.discoveryStatus, Body: []byte("{}")}, nil
		}
		payload, _ := json.Marshal(map[string]any{"token_endpoint": o.tokenURL})
		return &zcode.Response{StatusCode: 200, Body: payload}, nil
	case target == o.tokenURL:
		o.tokenCalls++
		o.lastForms = append(o.lastForms, string(body))
		if o.tokenErr != nil {
			return nil, o.tokenErr
		}
		index := o.tokenCalls - 1
		if index >= len(o.tokenReplies) {
			index = len(o.tokenReplies) - 1
		}
		if len(o.tokenReplies) == 0 {
			return &zcode.Response{StatusCode: 500, Body: []byte("{}")}, nil
		}
		return o.tokenReplies[index], nil
	default:
		o.chatCalls++
		o.lastAuth = append(o.lastAuth, headers["authorization"])
		if o.chatGate != nil {
			return o.chatGate(headers), nil
		}
		index := o.chatCalls - 1
		if index >= len(o.chatReplies) {
			index = len(o.chatReplies) - 1
		}
		return o.chatReplies[index], nil
	}
}

func tokenSuccess(access, refresh, id string) *zcode.Response {
	payload, _ := json.Marshal(map[string]any{
		"access_token": access, "refresh_token": refresh, "id_token": id, "expires_in": 3600,
	})
	return &zcode.Response{StatusCode: 200, Body: payload}
}

func sseText(text string) *zcode.Response {
	return &zcode.Response{StatusCode: 200, Body: []byte(
		"data: {\"choices\":[{\"delta\":{\"content\":\"" + text + "\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")}
}

func chatRequest() contracts.CanonicalRequest {
	return contracts.CanonicalRequest{
		Model:    "glm-vibe",
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strPv("hi")}},
	}
}

// oauthJWT builds an unsigned JWT-shaped token whose payload is claims.
// The audience is the only thing the renewer reads from id_token.
func oauthJWT(claims map[string]any) string {
	encode := func(value any) string {
		raw, _ := json.Marshal(value)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	return encode(map[string]any{"alg": "RS256", "typ": "JWT"}) + "." +
		encode(claims) + ".c2lnbmF0dXJl"
}

func tenantAccount() vibe.Account {
	return vibe.Account{UID: "u1", IDToken: "id-old", AccessToken: "at-old", RefreshToken: "rt-old",
		OrgID: "org", WorkspaceID: "ws", Enabled: true}
}

func TestRefreshOIDCUsesDiscoveredEndpointAndNoGuessedPath(t *testing.T) {
	// Discovery failure: no token endpoint, no POST anywhere (a guessed
	// /oauth2/token would burn the single-use refresh token on a 404).
	issuer := newOIDCIssuer("https://auth.example/oauth2/token")
	issuer.discoveryStatus = 500
	got := vibe.RefreshOIDC(issuer, "rt-1", "client-1", "https://auth.example")
	if got != nil || issuer.tokenCalls != 0 {
		t.Fatalf("discovery failure must return nil without a token POST: %v calls=%d", got, issuer.tokenCalls)
	}
	// Success: form carries grant_type/refresh_token/client_id.
	issuer = newOIDCIssuer("https://auth.example/oauth2/token")
	issuer.tokenReplies = []*zcode.Response{tokenSuccess("at-new", "rt-new", "id-new")}
	got = vibe.RefreshOIDC(issuer, "rt-1", "", "")
	if got["access_token"] != "at-new" || got["refresh_token"] != "rt-new" {
		t.Fatalf("payload: %v", got)
	}
	form, _ := url.ParseQuery(issuer.lastForms[0])
	if form.Get("grant_type") != "refresh_token" || form.Get("refresh_token") != "rt-1" || form.Get("client_id") != vibe.CLIClientID {
		t.Fatalf("form: %v", form)
	}
	// Empty refresh token: nothing is called at all.
	issuer = newOIDCIssuer("https://auth.example/oauth2/token")
	if got := vibe.RefreshOIDC(issuer, "", "c", ""); got != nil || issuer.tokenCalls != 0 {
		t.Fatalf("empty refresh token must short-circuit")
	}
}

func TestRefreshOIDCErrorShapes(t *testing.T) {
	issuer := newOIDCIssuer("https://auth.example/token")
	issuer.tokenReplies = []*zcode.Response{{StatusCode: 400, Body: []byte(`{"error":"invalid_grant","error_description":"refresh token revoked"}`)}}
	got := vibe.RefreshOIDC(issuer, "rt", "c", "https://auth.example")
	if got["error"] != "invalid_grant" || got["error_description"] != "refresh token revoked" {
		t.Fatalf("oauth error shape: %v", got)
	}
	// 5xx/429 -> nil (requester's fate unknown, not a verdict).
	for _, status := range []int{500, 502, 503, 429, 408, 425, 520, 529} {
		issuer = newOIDCIssuer("https://auth.example/token")
		issuer.tokenReplies = []*zcode.Response{{StatusCode: status, Body: []byte(`oops`)}}
		if got := vibe.RefreshOIDC(issuer, "rt", "c", "https://auth.example"); got != nil {
			t.Errorf("HTTP %d: got %v, want nil", status, got)
		}
	}
	// Other non-OAuth refusals carry http_<status>.
	issuer = newOIDCIssuer("https://auth.example/token")
	issuer.tokenReplies = []*zcode.Response{{StatusCode: 404, Body: []byte(`not found`)}}
	if got := vibe.RefreshOIDC(issuer, "rt", "c", "https://auth.example"); got["error"] != "http_404" {
		t.Errorf("HTTP 404 body: %v", got)
	}
	// Transport error -> nil.
	issuer = newOIDCIssuer("https://auth.example/token")
	issuer.tokenErr = errors.New("dial tcp: refused")
	if got := vibe.RefreshOIDC(issuer, "rt", "c", "https://auth.example"); got != nil {
		t.Errorf("transport error: %v", got)
	}
}

func TestRenewerRenewsRotatesPersistsAndRecordsTheExit(t *testing.T) {
	now := 1800000000.0
	issuer := newOIDCIssuer("https://auth.example/token")
	issuer.tokenReplies = []*zcode.Response{tokenSuccess("at-new", "rt-new", "id-new")}
	var saved []vibe.Account
	renewer := &vibe.Renewer{Transport: issuer, Now: func() float64 { return now }, Issuer: "https://auth.example",
		Persist: func(account vibe.Account) error { saved = append(saved, account); return nil }}
	account := tenantAccount()
	account.ExpiresAt = now - 10
	account.Proxy = ""
	if !renewer.Renew(&account) {
		t.Fatal("renew must succeed")
	}
	if account.AccessToken != "at-new" || account.IDToken != "id-new" || account.RefreshToken != "rt-new" {
		t.Fatalf("tokens: %+v", account)
	}
	if account.ExpiresAt != now+3600 {
		t.Fatalf("expires_at: %v", account.ExpiresAt)
	}
	if account.RefreshRevoked || account.RenewExit != "" {
		t.Fatalf("verdict/exit: %+v", account)
	}
	if len(saved) != 1 || saved[0].RefreshToken != "rt-new" {
		t.Fatalf("persist: %+v", saved)
	}
	// client_id: an id_token that is not a readable JWT falls back to the
	// desktop client id (a guess), and the guess is flagged not-known.
	form, _ := url.ParseQuery(issuer.lastForms[0])
	if form.Get("client_id") != vibe.DesktopClientID {
		t.Fatalf("client_id: %v", form)
	}
}

func TestRenewerInvalidGrantOnlyRevokesWhenClientIDWasKnown(t *testing.T) {
	now := 1800000000.0
	revocation := &zcode.Response{StatusCode: 400, Body: []byte(`{"error":"invalid_grant","error_description":"refresh token has been used"}`)}

	// Unknown client id (opaque id_token): a verdict is NOT recorded,
	// because invalid_grant is also what a mismatched guessed client_id says.
	issuer := newOIDCIssuer("https://auth.example/token")
	issuer.tokenReplies = []*zcode.Response{revocation}
	renewer := &vibe.Renewer{Transport: issuer, Now: func() float64 { return now }, Issuer: "https://auth.example"}
	account := tenantAccount()
	if renewer.Renew(&account) {
		t.Fatal("must fail")
	}
	if account.RefreshRevoked || account.RefreshRevokedAt != 0 {
		t.Fatalf("guessed client id must not convict the account: %+v", account)
	}
	if account.RefreshToken != "rt-old" {
		t.Fatalf("token string must be kept: %q", account.RefreshToken)
	}

	// Readable audience: it is a real verdict, stamped and persisted.
	known := tenantAccount()
	known.IDToken = oauthJWT(map[string]any{"aud": "client-abc"})
	issuer = newOIDCIssuer("https://auth.example/token")
	issuer.tokenReplies = []*zcode.Response{revocation}
	persisted := 0
	renewer = &vibe.Renewer{Transport: issuer, Now: func() float64 { return now }, Issuer: "https://auth.example",
		Persist: func(vibe.Account) error { persisted++; return nil }}
	if renewer.Renew(&known) {
		t.Fatal("must fail")
	}
	if !known.RefreshRevoked || known.RefreshRevokedAt != now || persisted != 1 {
		t.Fatalf("verdict: %+v persisted=%d", known, persisted)
	}
	form, _ := url.ParseQuery(issuer.lastForms[0])
	if form.Get("client_id") != "client-abc" {
		t.Fatalf("client id from aud: %v", form)
	}
	// While revoked and inside the cool-off, Renew does not spend a call.
	before := issuer.tokenCalls
	if renewer.Renew(&known) {
		t.Fatal("cool-off verdict must refuse")
	}
	if issuer.tokenCalls != before {
		t.Fatalf("revoked cool-off made %d new token calls, want 0", issuer.tokenCalls-before)
	}
	// After REVOKE_RETRY_AFTER (600 s) one probe is allowed again.
	now += 600
	issuer.tokenReplies = []*zcode.Response{tokenSuccess("at-2", "rt-2", "id-2")}
	if !renewer.Renew(&known) {
		t.Fatal("aged verdict must allow one probe")
	}
	if known.RefreshRevoked || known.AccessToken != "at-2" {
		t.Fatalf("successful probe must clear the verdict: %+v", known)
	}
}

func TestRenewerNonVerdictAnswersNeverRevoke(t *testing.T) {
	now := 1800000000.0
	// Transport failure, 500, 404 http_, and a 200 without access_token are
	// not verdicts: no revocation, no token rotation.
	for _, tc := range []struct {
		name  string
		reply *zcode.Response
		err   error
	}{
		{"transport", nil, errors.New("timeout")},
		{"500", &zcode.Response{StatusCode: 500, Body: []byte(`{"error":"server_error"}`)}, nil},
		{"empty 200", &zcode.Response{StatusCode: 200, Body: []byte(`{"token_type":"bearer"}`)}, nil},
	} {
		issuer := newOIDCIssuer("https://auth.example/token")
		issuer.tokenReplies = []*zcode.Response{tc.reply}
		issuer.tokenErr = tc.err
		renewer := &vibe.Renewer{Transport: issuer, Now: func() float64 { return now }, Issuer: "https://auth.example"}
		account := tenantAccount()
		account.IDToken = oauthJWT(map[string]any{"aud": "client-abc"})
		if renewer.Renew(&account) {
			t.Errorf("%s: must fail", tc.name)
		}
		if account.RefreshRevoked || account.AccessToken != "at-old" || account.RefreshToken != "rt-old" {
			t.Errorf("%s: non-verdict answer mutated the account: %+v", tc.name, account)
		}
	}
}

func TestRenewerIsSerialisedPerAccountSoTheRotatedTokenIsWhatGetsSpentNext(t *testing.T) {
	now := 1800000000.0
	issuer := newOIDCIssuer("https://auth.example/token")
	// The second goroutine must present the token the first one got back,
	// never the already-spent rt-old again.
	issuer.tokenReplies = []*zcode.Response{
		tokenSuccess("at-1", "rt-1", "id-1"),
		tokenSuccess("at-2", "rt-2", "id-2"),
	}
	renewer := &vibe.Renewer{Transport: issuer, Now: func() float64 { return now }, Issuer: "https://auth.example"}
	account := tenantAccount()
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			renewer.Renew(&account)
		}()
	}
	close(start)
	wg.Wait()
	if issuer.tokenCalls != 2 {
		t.Fatalf("token calls = %d, want 2", issuer.tokenCalls)
	}
	first, _ := url.ParseQuery(issuer.lastForms[0])
	second, _ := url.ParseQuery(issuer.lastForms[1])
	if first.Get("refresh_token") != "rt-old" || second.Get("refresh_token") != "rt-1" {
		t.Fatalf("tokens spent: first=%q second=%q, want rt-old then rt-1", first.Get("refresh_token"), second.Get("refresh_token"))
	}
	if account.RefreshToken != "rt-2" || account.IDToken != "id-2" {
		t.Fatalf("final account: %+v", account)
	}
}

func TestSaveAndLoadAccountsRoundTripAndRejectPathEscapes(t *testing.T) {
	dir := t.TempDir()
	account := tenantAccount()
	account.RefreshRevoked = true
	account.RefreshRevokedAt = 123.0
	account.RenewExit = "socks5://127.0.0.1:1080"
	account.ExpiresAt = 1800003600
	if err := vibe.SaveAccount(dir, account); err != nil {
		t.Fatalf("save: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "u1.json")); err != nil {
		t.Fatalf("file name: %v", err)
	}
	loaded := vibe.LoadAccounts(dir)
	if len(loaded) != 1 {
		t.Fatalf("loaded %d accounts", len(loaded))
	}
	got := loaded[0]
	if got.UID != "u1" || got.IDToken != account.IDToken || got.RefreshToken != account.RefreshToken ||
		!got.RefreshRevoked || got.RefreshRevokedAt != 123.0 || got.RenewExit != "socks5://127.0.0.1:1080" ||
		got.ExpiresAt != 1800003600 || got.OrgID != "org" || got.WorkspaceID != "ws" || !got.Enabled {
		t.Fatalf("round trip: %+v", got)
	}
	// Path traversal ids are squashed into a safe single stem.
	if root := vibe.SafeStem("../../etc/passwd"); strings.Contains(root, "..") || strings.ContainsAny(root, "/\\") {
		t.Fatalf("safe stem: %q", root)
	}
	if stem := vibe.SafeStem("a/b"); stem != "a_b" {
		t.Fatalf("stem: %q", stem)
	}
	if stem := vibe.SafeStem("a..b"); strings.Contains(stem, "..") {
		t.Fatalf("dot run: %q", stem)
	}
	// Unparsable files are skipped; an encrypted safeStorage blob is not
	// usable and is left out of the direct pool.
	if err := os.WriteFile(filepath.Join(dir, "broken.json"), []byte("{nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	if loaded := vibe.LoadAccounts(dir); len(loaded) != 1 {
		t.Fatalf("broken file should be skipped: %d", len(loaded))
	}
}

func TestClientRenewsExpiredAccountBeforeTheTurn(t *testing.T) {
	now := 1800000000.0
	issuer := newOIDCIssuer("https://auth.example/token")
	issuer.tokenReplies = []*zcode.Response{tokenSuccess("at-new", "rt-new", "id-new")}
	issuer.chatReplies = []*zcode.Response{sseText("fresh")}
	renewer := &vibe.Renewer{Transport: issuer, Now: func() float64 { return now }, Issuer: "https://auth.example"}
	client := &vibe.Client{BaseURL: "http://chat.local/v1", Transport: issuer, Renewer: renewer, Account: tenantAccount()}
	client.Account.ExpiresAt = now - 100
	var events []contracts.CanonicalEvent
	if err := client.Stream(chatRequest(), func(event contracts.CanonicalEvent) error {
		events = append(events, event)
		return nil
	}); err != nil {
		t.Fatalf("stream: %+v", err)
	}
	if issuer.tokenCalls != 1 {
		t.Fatalf("token calls = %d, want 1 (renew before the turn)", issuer.tokenCalls)
	}
	if len(issuer.lastAuth) != 1 || issuer.lastAuth[0] != "Bearer id-new" {
		t.Fatalf("chat bearer = %v, want the renewed id_token", issuer.lastAuth)
	}
	if len(events) == 0 || events[0].Delta == nil || *events[0].Delta != "fresh" {
		t.Fatalf("events: %+v", events)
	}
	if client.Account.RefreshToken != "rt-new" || client.Account.AccessToken != "at-new" {
		t.Fatalf("client account not rotated in place: %+v", client.Account)
	}
}

func TestClientExpiredUnrenewableAccountNamesReloginWithoutCallingChat(t *testing.T) {
	now := 1800000000.0
	issuer := newOIDCIssuer("https://auth.example/token")
	renewer := &vibe.Renewer{Transport: issuer, Now: func() float64 { return now }, Issuer: "https://auth.example"}
	account := tenantAccount()
	account.ExpiresAt = now - 100
	account.RefreshToken = ""
	account.Label = "主账号"
	client := &vibe.Client{BaseURL: "http://chat.local/v1", Transport: issuer, Renewer: renewer, Account: account}
	err := client.Stream(chatRequest(), func(contracts.CanonicalEvent) error { return nil })
	if err == nil || err.Code != "invalid_api_key" || err.Status != 401 || err.Type != "authentication_error" || err.Decision != nil {
		t.Fatalf("err: %+v", err)
	}
	want := "vibe 账号令牌已过期且无法自动续期（刷新令牌被拒或无刷新令牌），需重新登录：主账号"
	if err.Message != want {
		t.Fatalf("message:\n got %q\nwant %q", err.Message, want)
	}
	if issuer.chatCalls != 0 || issuer.tokenCalls != 0 {
		t.Fatalf("unrenewable expired account must not call anything: chat=%d token=%d", issuer.chatCalls, issuer.tokenCalls)
	}
	// Without a Label the uid prefix (first 12 chars) is the fallback.
	account.Label = ""
	account.UID = "abcdefghijklmnopqrstuvwxyz"
	client.Account = account
	err = client.Stream(chatRequest(), func(contracts.CanonicalEvent) error { return nil })
	if err == nil || !strings.HasSuffix(err.Message, "需重新登录：abcdefghijkl") {
		t.Fatalf("uid fallback: %+v", err)
	}
}

func TestClientExpiredAccountWithRevokedVerdictIsUnserviceableWithoutSpendingACall(t *testing.T) {
	now := 1800000000.0
	issuer := newOIDCIssuer("https://auth.example/token")
	renewer := &vibe.Renewer{Transport: issuer, Now: func() float64 { return now }, Issuer: "https://auth.example"}
	account := tenantAccount()
	account.ExpiresAt = now - 100
	account.RefreshRevoked = true
	account.RefreshRevokedAt = now - 10 // inside the 600 s cool-off
	client := &vibe.Client{BaseURL: "http://chat.local/v1", Transport: issuer, Renewer: renewer, Account: account}
	err := client.Stream(chatRequest(), func(contracts.CanonicalEvent) error { return nil })
	if err == nil || !strings.Contains(err.Message, "需重新登录") {
		t.Fatalf("err: %+v", err)
	}
	if issuer.tokenCalls != 0 || issuer.chatCalls != 0 {
		t.Fatalf("revoked cool-off must not spend anything: token=%d chat=%d", issuer.tokenCalls, issuer.chatCalls)
	}
}

func TestClientNotExpiredNeverRenews(t *testing.T) {
	now := 1800000000.0
	issuer := newOIDCIssuer("https://auth.example/token")
	issuer.chatReplies = []*zcode.Response{sseText("ok")}
	renewer := &vibe.Renewer{Transport: issuer, Now: func() float64 { return now }, Issuer: "https://auth.example"}
	account := tenantAccount()
	account.ExpiresAt = now + 3600
	client := &vibe.Client{BaseURL: "http://chat.local/v1", Transport: issuer, Renewer: renewer, Account: account}
	if err := client.Stream(chatRequest(), func(contracts.CanonicalEvent) error { return nil }); err != nil {
		t.Fatalf("stream: %+v", err)
	}
	if issuer.tokenCalls != 0 {
		t.Fatalf("a live token must not be renewed: %d token calls", issuer.tokenCalls)
	}
	if len(issuer.lastAuth) != 1 || issuer.lastAuth[0] != "Bearer id-old" {
		t.Fatalf("bearer: %v", issuer.lastAuth)
	}
}

func TestClient401TriggersOneRenewalAndOneReplayWithTheFreshBearer(t *testing.T) {
	now := 1800000000.0
	issuer := newOIDCIssuer("https://auth.example/token")
	issuer.tokenReplies = []*zcode.Response{tokenSuccess("at-new", "rt-new", "id-new")}
	issuer.chatReplies = []*zcode.Response{
		{StatusCode: 401, Body: []byte(`{"message":"Invalid API Key"}`)},
		sseText("recovered"),
	}
	renewer := &vibe.Renewer{Transport: issuer, Now: func() float64 { return now }, Issuer: "https://auth.example"}
	client := &vibe.Client{BaseURL: "http://chat.local/v1", Transport: issuer, Renewer: renewer, Account: tenantAccount()}
	var events []contracts.CanonicalEvent
	if err := client.Stream(chatRequest(), func(event contracts.CanonicalEvent) error {
		events = append(events, event)
		return nil
	}); err != nil {
		t.Fatalf("stream after 401 renew: %+v", err)
	}
	if issuer.tokenCalls != 1 || issuer.chatCalls != 2 {
		t.Fatalf("token=%d chat=%d, want 1 renewal and 2 chat calls", issuer.tokenCalls, issuer.chatCalls)
	}
	if issuer.lastAuth[0] != "Bearer id-old" || issuer.lastAuth[1] != "Bearer id-new" {
		t.Fatalf("bearers: %v", issuer.lastAuth)
	}
	if len(events) == 0 || events[0].Delta == nil || *events[0].Delta != "recovered" {
		t.Fatalf("events: %+v", events)
	}
	if client.Account.RefreshToken != "rt-new" || client.Account.IDToken != "id-new" {
		t.Fatalf("account: %+v", client.Account)
	}
}

func TestClientReplay401IsFinalAndNotRenewedAgain(t *testing.T) {
	now := 1800000000.0
	issuer := newOIDCIssuer("https://auth.example/token")
	issuer.tokenReplies = []*zcode.Response{tokenSuccess("at-new", "rt-new", "id-new")}
	issuer.chatReplies = []*zcode.Response{{StatusCode: 401, Body: []byte(`{"message":"still refused"}`)}}
	renewer := &vibe.Renewer{Transport: issuer, Now: func() float64 { return now }, Issuer: "https://auth.example"}
	client := &vibe.Client{BaseURL: "http://chat.local/v1", Transport: issuer, Renewer: renewer, Account: tenantAccount()}
	err := client.Stream(chatRequest(), func(contracts.CanonicalEvent) error { return nil })
	if err == nil || err.Status != 401 || err.Code != "invalid_api_key" || err.Type != "authentication_error" {
		t.Fatalf("err: %+v", err)
	}
	if issuer.tokenCalls != 1 {
		t.Fatalf("token calls = %d, want 1 (the replay's 401 is final)", issuer.tokenCalls)
	}
	if issuer.chatCalls != 2 {
		t.Fatalf("chat calls = %d, want 2 (original + one replay)", issuer.chatCalls)
	}
}

func TestClient401WithoutRefreshTokenOrRenewerIsNotRetried(t *testing.T) {
	now := 1800000000.0
	// No renewer at all: previous behaviour, single call.
	issuer := newOIDCIssuer("https://auth.example/token")
	issuer.chatReplies = []*zcode.Response{{StatusCode: 401, Body: []byte(`{"message":"Invalid API Key"}`)}}
	client := &vibe.Client{BaseURL: "http://chat.local/v1", Transport: issuer, Account: tenantAccount()}
	if err := client.Stream(chatRequest(), func(contracts.CanonicalEvent) error { return nil }); err == nil || err.Status != 401 {
		t.Fatalf("no renewer: %+v", err)
	}
	if issuer.chatCalls != 1 || issuer.tokenCalls != 0 {
		t.Fatalf("no renewer calls: chat=%d token=%d", issuer.chatCalls, issuer.tokenCalls)
	}
	// Renewer wired but no refresh token: no renewal attempt, one call.
	issuer = newOIDCIssuer("https://auth.example/token")
	issuer.chatReplies = []*zcode.Response{{StatusCode: 401, Body: []byte(`{"message":"Invalid API Key"}`)}}
	renewer := &vibe.Renewer{Transport: issuer, Now: func() float64 { return now }, Issuer: "https://auth.example"}
	account := tenantAccount()
	account.RefreshToken = ""
	account.ExpiresAt = 0
	client = &vibe.Client{BaseURL: "http://chat.local/v1", Transport: issuer, Renewer: renewer, Account: account}
	if err := client.Stream(chatRequest(), func(contracts.CanonicalEvent) error { return nil }); err == nil || err.Status != 401 {
		t.Fatalf("no refresh token: %+v", err)
	}
	if issuer.chatCalls != 1 || issuer.tokenCalls != 0 {
		t.Fatalf("no refresh token calls: chat=%d token=%d", issuer.chatCalls, issuer.tokenCalls)
	}
}

func TestClient401RenewalFailureStillReplaysOnceThenClassifies(t *testing.T) {
	// Legacy: a 401 with a refresh token calls _renew, ignores its boolean
	// result and replays once. With a dead refresh token the replay still
	// gets 401 and that is the final classified answer.
	now := 1800000000.0
	issuer := newOIDCIssuer("https://auth.example/token")
	issuer.tokenReplies = []*zcode.Response{{StatusCode: 400, Body: []byte(`{"error":"invalid_grant"}`)}}
	issuer.chatReplies = []*zcode.Response{{StatusCode: 401, Body: []byte(`{"message":"Invalid API Key"}`)}}
	renewer := &vibe.Renewer{Transport: issuer, Now: func() float64 { return now }, Issuer: "https://auth.example"}
	client := &vibe.Client{BaseURL: "http://chat.local/v1", Transport: issuer, Renewer: renewer, Account: tenantAccount()}
	err := client.Stream(chatRequest(), func(contracts.CanonicalEvent) error { return nil })
	if err == nil || err.Status != 401 || err.Code != "invalid_api_key" {
		t.Fatalf("err: %+v", err)
	}
	if issuer.tokenCalls != 1 || issuer.chatCalls != 2 {
		t.Fatalf("token=%d chat=%d, want 1 failed renewal + one replay", issuer.tokenCalls, issuer.chatCalls)
	}
}

func TestClientRenewalTransportErrorStillAttemptsTheTurn(t *testing.T) {
	// A failed pre-turn renewal is not fatal: the turn is still sent with
	// the old credential when the account remains serviceable (has a
	// refresh token, no recorded verdict).
	now := 1800000000.0
	issuer := newOIDCIssuer("https://auth.example/token")
	issuer.tokenErr = errors.New("dial tcp: timeout")
	issuer.chatReplies = []*zcode.Response{sseText("served-with-old-token")}
	renewer := &vibe.Renewer{Transport: issuer, Now: func() float64 { return now }, Issuer: "https://auth.example"}
	account := tenantAccount()
	account.ExpiresAt = now - 100
	client := &vibe.Client{BaseURL: "http://chat.local/v1", Transport: issuer, Renewer: renewer, Account: account}
	var events []contracts.CanonicalEvent
	if err := client.Stream(chatRequest(), func(event contracts.CanonicalEvent) error {
		events = append(events, event)
		return nil
	}); err != nil {
		t.Fatalf("stream: %+v", err)
	}
	if issuer.tokenCalls != 1 || issuer.chatCalls != 1 {
		t.Fatalf("token=%d chat=%d", issuer.tokenCalls, issuer.chatCalls)
	}
	if issuer.lastAuth[0] != "Bearer id-old" {
		t.Fatalf("bearer: %v", issuer.lastAuth)
	}
	if len(events) == 0 || events[0].Delta == nil || *events[0].Delta != "served-with-old-token" {
		t.Fatalf("events: %+v", events)
	}
}

// TestConcurrent401sOnTheSharedAccountCollapseIntoOneRenewal pins the
// single-flight property across turns: two turns that both presented rt-old
// and both got 401 share one live account; the first renews to rt-new and
// the second, finding the token already rotated, replays without spending
// the freshly issued refresh token again.
func TestConcurrent401sOnTheSharedAccountCollapseIntoOneRenewal(t *testing.T) {
	now := 1800000000.0
	issuer := newOIDCIssuer("https://auth.example/token")
	// First token exchange succeeds and rotates; any second exchange would
	// be answered with invalid_grant, which this script exposes.
	issuer.tokenReplies = []*zcode.Response{
		tokenSuccess("at-new", "rt-new", "id-new"),
		{StatusCode: 400, Body: []byte(`{"error":"invalid_grant"}`)},
	}
	issuer.chatGate = func(headers map[string]string) *zcode.Response {
		if headers["authorization"] == "Bearer id-new" {
			return &zcode.Response{StatusCode: 200, Body: []byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")}
		}
		return &zcode.Response{StatusCode: 401, Body: []byte(`{"message":"Invalid API Key"}`)}
	}
	renewer := &vibe.Renewer{Transport: issuer, Now: func() float64 { return now }, Issuer: "https://auth.example"}
	live := tenantAccount()
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]*zcode.UpstreamError, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			client := &vibe.Client{BaseURL: "http://chat.local/v1", Transport: issuer, Renewer: renewer, Live: &live}
			<-start
			errs[index] = client.Stream(chatRequest(), func(contracts.CanonicalEvent) error { return nil })
		}(i)
	}
	close(start)
	wg.Wait()
	for index, err := range errs {
		if err != nil {
			t.Fatalf("turn %d: %+v", index, err)
		}
	}
	if issuer.tokenCalls != 1 {
		t.Fatalf("token calls = %d, want 1 (concurrent 401s share one renewal)", issuer.tokenCalls)
	}
	if live.RefreshToken != "rt-new" || live.IDToken != "id-new" {
		t.Fatalf("live account: %+v", live)
	}
}
