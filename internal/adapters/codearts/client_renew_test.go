package codearts_test

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/codearts"
	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// chatSTSTransport routes STS token calls to a scriptedSTS and chat calls to
// a scripted chat responder, recording each chat request's headers.
type chatSTS struct {
	sts       *scriptedSTS
	mu        sync.Mutex
	chatCalls int
	chatAuth  []string
	replies   []*zcode.Response
	chatErr   error
}

func (c *chatSTS) Do(method, url string, headers map[string]string, body []byte) (*zcode.Response, error) {
	if strings.HasPrefix(url, "https://sts.") {
		return c.sts.Do(method, url, headers, body)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.chatCalls++
	c.chatAuth = append(c.chatAuth, headers["Authorization"])
	if c.chatErr != nil {
		return nil, c.chatErr
	}
	index := c.chatCalls - 1
	if index >= len(c.replies) {
		index = len(c.replies) - 1
	}
	return c.replies[index], nil
}

func sseCodearts(text string) *zcode.Response {
	frame, _ := json.Marshal(map[string]any{
		"model": "GLM-5.2",
		"choices": []map[string]any{{
			"delta":         map[string]any{"content": text, "role": "assistant"},
			"finish_reason": nil,
		}},
	})
	finish := `{"model":"GLM-5.2","choices":[{"delta":{},"finish_reason":"stop"}]}`
	return &zcode.Response{StatusCode: 200, Body: []byte("data: " + string(frame) + "\n\ndata: " + finish + "\n\ndata: [DONE]\n\n")}
}

func codeartsChatRequest() contracts.CanonicalRequest {
	return contracts.CanonicalRequest{
		Model:    "GLM-5.2",
		Stream:   true,
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strPc("hi")}},
	}
}

func collect(t *testing.T, client *codearts.Client) ([]contracts.CanonicalEvent, *zcode.UpstreamError) {
	t.Helper()
	var events []contracts.CanonicalEvent
	err := client.Stream(codeartsChatRequest(), func(event contracts.CanonicalEvent) error {
		events = append(events, event)
		return nil
	})
	return events, err
}

func stsOK(now float64) stsReply {
	return stsReply{status: 200, body: `{"credentials":{"access_key_id":"AKNEW","secret_access_key":"SKNEW","security_token":"STNEW","expiration":` +
		formatFloat(now+3600) + `},"refresh_token":"rt-rotated"}`}
}

func formatFloat(value float64) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

func base64Raw(raw []byte) string { return base64.RawURLEncoding.EncodeToString(raw) }

func writeFile(path string, raw []byte) error { return os.WriteFile(path, raw, 0o600) }

func TestClient401RefreshesOnceReSignsAndReplays(t *testing.T) {
	now := 1800000000.0
	sts := &scriptedSTS{replies: []stsReply{stsOK(now)}}
	chat := &chatSTS{sts: sts, replies: []*zcode.Response{
		{StatusCode: 401, Body: []byte(`{"error_code":"APIG.0301","error_msg":"bad sig"}`)},
		sseCodearts("recovered"),
	}}
	account := freshAccount(t, now+3600) // live credential: only the 401 path fires
	renewer := &codearts.Renewer{Transport: chat, Now: func() float64 { return now }, STSURL: "https://sts.example/token"}
	client := &codearts.Client{BaseURL: "http://chat.local", Transport: chat, Renewer: renewer, Account: *account}
	events, err := collect(t, client)
	if err != nil {
		t.Fatalf("stream after 401 refresh: %+v", err)
	}
	if len(sts.proofs) != 1 || chat.chatCalls != 2 {
		t.Fatalf("sts calls=%d chat calls=%d, want 1 refresh and 2 chat calls", len(sts.proofs), chat.chatCalls)
	}
	if chat.chatAuth[0] == chat.chatAuth[1] {
		t.Fatalf("replay must carry a re-signed Authorization header: %q", chat.chatAuth[0])
	}
	if client.Account.AccessKey != "AKNEW" || client.Account.SecretKey != "SKNEW" || client.Account.SecurityToken != "STNEW" || client.Account.RefreshToken != "rt-rotated" {
		t.Fatalf("account not rotated in place: %+v", client.Account)
	}
	found := false
	for _, event := range events {
		if event.Type == contracts.EventTypeTextDelta && event.Delta != nil && *event.Delta == "recovered" {
			found = true
		}
	}
	if !found {
		t.Fatalf("recovered text not emitted: %+v", events)
	}
}

func TestClientReplay401IsFinalClassifiedAndNotRefreshedAgain(t *testing.T) {
	now := 1800000000.0
	sts := &scriptedSTS{replies: []stsReply{stsOK(now)}}
	chat := &chatSTS{sts: sts, replies: []*zcode.Response{{StatusCode: 401, Body: []byte(`{"error_code":"APIG.0301","error_msg":"still refused"}`)}}}
	account := freshAccount(t, now+3600)
	renewer := &codearts.Renewer{Transport: chat, Now: func() float64 { return now }, STSURL: "https://sts.example/token"}
	client := &codearts.Client{BaseURL: "http://chat.local", Transport: chat, Renewer: renewer, Account: *account}
	_, err := collect(t, client)
	if err == nil || err.Status != 401 || err.Code != "invalid_api_key" || err.Type != "authentication_error" || err.Decision != nil {
		t.Fatalf("err: %+v", err)
	}
	if len(sts.proofs) != 1 || chat.chatCalls != 2 {
		t.Fatalf("sts calls=%d chat calls=%d, want one refresh and one replay", len(sts.proofs), chat.chatCalls)
	}
}

func TestClient401WithDeadRefreshTokenSurfacesTheRenewFailure(t *testing.T) {
	now := 1800000000.0
	sts := &scriptedSTS{replies: []stsReply{{status: 400, body: `{"error_code":"STS5.1806","error_msg":"refresh token has been used"}`}}}
	chat := &chatSTS{sts: sts, replies: []*zcode.Response{{StatusCode: 401, Body: []byte(`{"error_msg":"expired"}`)}}}
	account := freshAccount(t, now+3600)
	renewer := &codearts.Renewer{Transport: chat, Now: func() float64 { return now }, STSURL: "https://sts.example/token"}
	client := &codearts.Client{BaseURL: "http://chat.local", Transport: chat, Renewer: renewer, Account: *account}
	_, err := collect(t, client)
	if err == nil || err.Status != 401 || err.Code != "invalid_api_key" || err.Type != "authentication_error" || !strings.Contains(err.Message, "CodeArts 登录态已失效，请重新登录 CodeArts Agent。") {
		t.Fatalf("err: %+v", err)
	}
	if chat.chatCalls != 1 {
		t.Fatalf("a failed refresh must not replay: chat calls=%d", chat.chatCalls)
	}
	if !client.Account.RefreshRevoked || client.Account.RefreshToken != "rt-old" {
		t.Fatalf("verdict: revoked=%v token=%q", client.Account.RefreshRevoked, client.Account.RefreshToken)
	}
}

func TestClient401RenewTransportErrorIs502WithoutReplay(t *testing.T) {
	now := 1800000000.0
	sts := &scriptedSTS{failTransport: true}
	chat := &chatSTS{sts: sts, replies: []*zcode.Response{{StatusCode: 401, Body: []byte(`{}`)}}}
	account := freshAccount(t, now+3600)
	renewer := &codearts.Renewer{Transport: chat, Now: func() float64 { return now }, STSURL: "https://sts.example/token"}
	client := &codearts.Client{BaseURL: "http://chat.local", Transport: chat, Renewer: renewer, Account: *account}
	_, err := collect(t, client)
	if err == nil || err.Status != 502 || err.Code != "upstream_error" || !strings.HasPrefix(err.Message, "codearts renew transport: ") {
		t.Fatalf("err: %+v", err)
	}
	if chat.chatCalls != 1 || client.Account.RefreshRevoked {
		t.Fatalf("transport failure: chat=%d revoked=%v", chat.chatCalls, client.Account.RefreshRevoked)
	}
}

func TestClientExpiredCredentialIsRefreshedBeforeTheTurn(t *testing.T) {
	now := float64(0)
	// The STS expiry is compared against the wall clock inside Expired(), so
	// use a real "just expired" stamp: ExpiresAt in the past.
	sts := &scriptedSTS{replies: []stsReply{{status: 200, body: `{"credentials":{"access_key_id":"AKNEW","secret_access_key":"SKNEW","security_token":"STNEW","expiration":4102444800000},"refresh_token":"rt-rotated"}`}}}
	chat := &chatSTS{sts: sts, replies: []*zcode.Response{sseCodearts("fresh")}}
	account := freshAccount(t, now+1)
	account.ExpiresAt = 1000 // long expired
	renewer := &codearts.Renewer{Transport: chat, STSURL: "https://sts.example/token"}
	client := &codearts.Client{BaseURL: "http://chat.local", Transport: chat, Renewer: renewer, Account: *account}
	events, err := collect(t, client)
	if err != nil {
		t.Fatalf("stream: %+v", err)
	}
	if len(sts.proofs) != 1 || chat.chatCalls != 1 {
		t.Fatalf("sts=%d chat=%d, want one pre-turn refresh and one chat call", len(sts.proofs), chat.chatCalls)
	}
	if client.Account.AccessKey != "AKNEW" || client.Account.RefreshToken != "rt-rotated" {
		t.Fatalf("account: %+v", client.Account)
	}
	// expiration was epoch milliseconds: normalised to seconds (> 1e11 / 1000).
	if client.Account.ExpiresAt != 4102444800 {
		t.Fatalf("expiry normalised: %v", client.Account.ExpiresAt)
	}
	if len(events) == 0 {
		t.Fatal("no events")
	}
}

func TestClientLiveAccountIsSharedAcrossPerTurnClients(t *testing.T) {
	now := 1800000000.0
	sts := &scriptedSTS{replies: []stsReply{stsOK(now)}}
	chat := &chatSTS{sts: sts, replies: []*zcode.Response{
		{StatusCode: 401, Body: []byte(`{"error_msg":"expired"}`)},
		sseCodearts("ok"),
		sseCodearts("second-turn"),
	}}
	live := *freshAccount(t, now+3600)
	renewer := &codearts.Renewer{Transport: chat, Now: func() float64 { return now }, STSURL: "https://sts.example/token"}
	first := &codearts.Client{BaseURL: "http://chat.local", Transport: chat, Renewer: renewer, Live: &live}
	if _, err := collect(t, first); err != nil {
		t.Fatalf("first turn: %+v", err)
	}
	second := &codearts.Client{BaseURL: "http://chat.local", Transport: chat, Renewer: renewer, Live: &live}
	if _, err := collect(t, second); err != nil {
		t.Fatalf("second turn: %+v", err)
	}
	if len(sts.proofs) != 1 {
		t.Fatalf("sts calls=%d, want 1 (second turn reuses the rotated credential)", len(sts.proofs))
	}
	if live.AccessKey != "AKNEW" {
		t.Fatalf("live account: %+v", live)
	}
}

func TestStateFileRoundTripsTheDPoPKeyAndVerdict(t *testing.T) {
	path := t.TempDir() + "/state.json"
	now := 1800000000.0
	account := freshAccount(t, now)
	account.RefreshRevoked = true
	account.RefreshError = "dead"
	account.Label = "主号"
	account.UserName = "hw123"
	account.DomainID = "dom-1"
	account.PKCEVerifier = "verifier-xyz"
	if err := codearts.SaveState(path, []*codearts.Account{account}); err != nil {
		t.Fatalf("save: %v", err)
	}
	loaded := codearts.LoadState(path)
	if len(loaded) != 1 {
		t.Fatalf("loaded %d", len(loaded))
	}
	got := loaded[0]
	if got.AccountID != "acct-1" || got.AccessKey != account.AccessKey || got.RefreshToken != "rt-old" || got.ExpiresAt != now-10 {
		t.Fatalf("fields: %+v", got)
	}
	if !got.RefreshRevoked || got.RefreshError != "dead" || got.Label != "主号" || got.PKCEVerifier != "verifier-xyz" || got.DomainID != "dom-1" || got.UserName != "hw123" {
		t.Fatalf("overlays: %+v", got)
	}
	if got.DPoP == nil || !got.HasDpop || got.DPoP.PrivateJWK["d"] != account.DPoP.PrivateJWK["d"] {
		t.Fatalf("DPoP key not persisted: %+v", got.DPoP)
	}
	if !codearts.VerifyDPoPProof(got.DPoP.PublicJWK, codearts.DPoPProof(*got.DPoP, "POST", "https://sts.example", 1, "j")) {
		t.Fatal("persisted key pair does not sign/verify")
	}
	// The loaded account can renew (Renewable is true only when revoked is false).
	if got.Renewable() {
		t.Fatal("revoked row must not be renewable")
	}
	got.RefreshRevoked = false
	if !got.Renewable() {
		t.Fatal("cleared row with DPoP key + refresh token must be renewable")
	}
}

func TestPersistAccountUpsertsWithoutDroppingSiblings(t *testing.T) {
	path := t.TempDir() + "/state.json"
	now := 1800000000.0
	a := freshAccount(t, now)
	b := freshAccount(t, now)
	b.AccountID = "acct-2"
	b.AccessKey = "AKB"
	if err := codearts.SaveState(path, []*codearts.Account{a, b}); err != nil {
		t.Fatal(err)
	}
	a.AccessKey = "AK-ROTATED"
	if err := codearts.PersistAccount(path, a); err != nil {
		t.Fatal(err)
	}
	loaded := codearts.LoadState(path)
	if len(loaded) != 2 {
		t.Fatalf("rows after upsert: %d", len(loaded))
	}
	for _, row := range loaded {
		if row.AccountID == "acct-1" && row.AccessKey != "AK-ROTATED" {
			t.Fatalf("acct-1 not updated: %+v", row)
		}
		if row.AccountID == "acct-2" && row.AccessKey != "AKB" {
			t.Fatalf("sibling dropped: %+v", row)
		}
	}
	// A new account is appended.
	c := freshAccount(t, now)
	c.AccountID = "acct-3"
	if err := codearts.PersistAccount(path, c); err != nil {
		t.Fatal(err)
	}
	if len(codearts.LoadState(path)) != 3 {
		t.Fatal("append failed")
	}
}

func TestStatePathEnvAndLegacyRowTolerance(t *testing.T) {
	t.Setenv("APIHUB_DATA_DIR", t.TempDir())
	if got := codearts.StatePath(""); !strings.HasSuffix(strings.ReplaceAll(got, "\\", "/"), "codearts/state.json") {
		t.Fatalf("state path: %q", got)
	}
	dir := t.TempDir()
	path := dir + "/state.json"
	// Bare array payload with camelCase keys and a decodable refresh JWT.
	payloadBase := map[string]any{}
	profileRaw, _ := json.Marshal(map[string]any{"principal_urn": "iam::acct:user:hw777", "account_id": "acct-7"})
	profileSegment := base64Raw(profileRaw)
	claimsRaw, _ := json.Marshal(map[string]any{"user_profile": profileSegment})
	jwtToken := "e30." + base64Raw(claimsRaw) + ".sig"
	payloadBase["accounts"] = []any{
		map[string]any{"accountId": "acct-7", "accessKey": "AK7", "refreshToken": jwtToken},
		map[string]any{"access_key": "ak8"},
		map[string]any{"label": "no id"},
		"not an object",
	}
	raw, _ := json.Marshal(payloadBase["accounts"])
	if err := writeFile(path, raw); err != nil {
		t.Fatal(err)
	}
	loaded := codearts.LoadState(path)
	if len(loaded) != 2 {
		t.Fatalf("rows: got %d, want 2 (one missing id, one non-object skipped)", len(loaded))
	}
	if loaded[0].AccountID != "acct-7" || loaded[0].AccessKey != "AK7" || loaded[0].UserName != "hw777" || !loaded[0].Enabled {
		t.Fatalf("camel row: %+v", loaded[0])
	}
	if loaded[1].AccountID != "ak8" || loaded[1].RefreshRevoked {
		t.Fatalf("ak-as-id row: %+v", loaded[1])
	}
	// Missing file yields an empty slice, not a panic.
	if got := codearts.LoadState(dir + "/absent.json"); len(got) != 0 {
		t.Fatalf("absent: %d", len(got))
	}
}

// TestConcurrent401sOnTheSharedAccountCollapseIntoOneRefresh pins the
// single-flight property across turns: both turns presented AKOLD and both
// got 401; the first exchange rotates the account, the second finds its
// tried access key superseded and replays without spending the rotated
// refresh token again.
func TestConcurrent401sOnTheSharedAccountCollapseIntoOneRefresh(t *testing.T) {
	now := 1800000000.0
	sts := &scriptedSTS{replies: []stsReply{
		stsOK(now),
		{status: 400, body: `{"error_code":"STS5.1806","error_msg":"the refresh token has been used"}`},
	}}
	chat := &chatSTS{sts: sts, replies: []*zcode.Response{{StatusCode: 401, Body: []byte(`{"error_msg":"expired"}`)}}}
	// Once rotated, every chat call succeeds with the new signature.
	var mu sync.Mutex
	wrapped := TransportFunc(func(method, url string, headers map[string]string, body []byte) (*zcode.Response, error) {
		if strings.HasPrefix(url, "https://sts.") {
			return chat.Do(method, url, headers, body)
		}
		mu.Lock()
		defer mu.Unlock()
		chat.chatCalls++
		chat.chatAuth = append(chat.chatAuth, headers["Authorization"])
		if strings.Contains(headers["Authorization"], "AKNEW") {
			return sseCodearts("ok"), nil
		}
		return &zcode.Response{StatusCode: 401, Body: []byte(`{"error_msg":"expired"}`)}, nil
	})
	live := *freshAccount(t, now+3600)
	renewer := &codearts.Renewer{Transport: wrapped, Now: func() float64 { return now }, STSURL: "https://sts.example/token"}
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]*zcode.UpstreamError, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			client := &codearts.Client{BaseURL: "http://chat.local", Transport: wrapped, Renewer: renewer, Live: &live}
			<-start
			_, errs[index] = collect(t, client)
		}(i)
	}
	close(start)
	wg.Wait()
	for index, err := range errs {
		if err != nil {
			t.Fatalf("turn %d: %+v", index, err)
		}
	}
	if len(sts.proofs) != 1 {
		t.Fatalf("sts calls = %d, want 1 (concurrent 401s share one refresh)", len(sts.proofs))
	}
	if live.AccessKey != "AKNEW" || live.RefreshRevoked || live.RefreshToken != "rt-rotated" {
		t.Fatalf("live account: %+v", live)
	}
}

// TransportFunc adapts a function to the codearts Transport seam.
type TransportFunc func(method, url string, headers map[string]string, body []byte) (*zcode.Response, error)

func (f TransportFunc) Do(method, url string, headers map[string]string, body []byte) (*zcode.Response, error) {
	return f(method, url, headers, body)
}

// TestEnsureFreshIsSingleFlightForConcurrentExpiredTurns pins that two
// turns seeing the same expired STS key renew once, not twice.
func TestEnsureFreshIsSingleFlightForConcurrentExpiredTurns(t *testing.T) {
	sts := &scriptedSTS{replies: []stsReply{{status: 200, body: `{"credentials":{"access_key_id":"AKNEW","secret_access_key":"SKNEW","security_token":"STNEW","expiration":"2099-01-01T00:00:00Z"},"refresh_token":"rt-rotated"}`}}}
	account := freshAccount(t, 1)
	account.ExpiresAt = 1000
	renewer := &codearts.Renewer{Transport: sts, STSURL: "https://sts.example/token"}
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-start
			errs[index] = renewer.EnsureFresh(account)
		}(i)
	}
	close(start)
	wg.Wait()
	for index, err := range errs {
		if err != nil {
			t.Fatalf("turn %d: %v", index, err)
		}
	}
	if len(sts.proofs) != 1 {
		t.Fatalf("sts calls = %d, want 1", len(sts.proofs))
	}
	if account.AccessKey != "AKNEW" || account.RefreshToken != "rt-rotated" || account.Expired() {
		t.Fatalf("account: %+v", account)
	}
}
