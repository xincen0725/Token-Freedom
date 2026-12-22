// Package workbuddy — P8 login/refresh tests. The JWT helpers, login
// state-poll, refresh nesting/source, refresh-due margin and the per-uid
// lock cases port test_workbuddy_login.py lines 37-329 verbatim.
package workbuddy_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
)

func testJWT(t *testing.T, claims map[string]any) string {
	t.Helper()
	seg := func(value any) string {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	return seg(map[string]any{"alg": "HS256"}) + "." + seg(claims) + ".sig"
}

// jwt helpers read sub and exp, and tolerate garbage.
func TestJWTUidAndExp(t *testing.T) {
	token := testJWT(t, map[string]any{"sub": "203a335f-3fb4", "exp": 1826136481.0})
	if got := workbuddy.JWTUid(token); got != "203a335f-3fb4" {
		t.Fatalf("uid = %q", got)
	}
	if got := workbuddy.JWTExp(token); got != 1826136481 {
		t.Fatalf("exp = %d", got)
	}
	if workbuddy.JWTUid("not-a-jwt") != "" || workbuddy.JWTUid("") != "" || workbuddy.JWTUid("a.b.c") != "" {
		t.Fatal("garbage token produced a uid")
	}
	if workbuddy.JWTExp("") != 0 {
		t.Fatal("empty token produced an exp")
	}
}

// normalize_epoch accepts seconds and millis; ""/nil are 0.
func TestNormalizeEpoch(t *testing.T) {
	if got := workbuddy.NormalizeEpoch(1826136481.0); got != 1826136481 {
		t.Fatalf("seconds = %d", got)
	}
	if got := workbuddy.NormalizeEpoch(1826136481000.0); got != 1826136481 {
		t.Fatalf("millis = %d", got)
	}
	if workbuddy.NormalizeEpoch("") != 0 || workbuddy.NormalizeEpoch(nil) != 0 {
		t.Fatal("empty epoch was not 0")
	}
	if got := workbuddy.NormalizeEpoch("1826136481"); got != 1826136481 {
		t.Fatalf("string epoch = %d", got)
	}
}

type recordedCall struct {
	Method  string
	URL     string
	Params  map[string]string
	Headers map[string]string
	Body    map[string]any
}

type fakeTransport struct {
	calls   []recordedCall
	status  int
	payload any
	err     error
	// onCall lets a test answer differently per call.
	onCall func(call recordedCall) (int, any, error)
}

func (f *fakeTransport) do(method, url string, params map[string]string, headers map[string]string, body map[string]any) (int, any, error) {
	call := recordedCall{Method: method, URL: url, Params: params, Headers: headers, Body: body}
	f.calls = append(f.calls, call)
	if f.onCall != nil {
		return f.onCall(call)
	}
	return f.status, f.payload, f.err
}

// start_login uses the state endpoint and returns the upstream URL.
func TestStartLoginUsesTheStateEndpoint(t *testing.T) {
	fake := &fakeTransport{status: 200, payload: map[string]any{
		"code": 0, "data": map[string]any{"state": "abc", "authUrl": "https://x/login?state=abc"},
	}}
	payload := workbuddy.StartLogin("intl", "", fake.do)
	if payload.URL != "https://x/login?state=abc" {
		t.Fatalf("url = %q", payload.URL)
	}
	if payload.State != "abc" || payload.Realm != "intl" {
		t.Fatalf("handle = %q/%q", payload.State, payload.Realm)
	}
	if len(fake.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(fake.calls))
	}
	call := fake.calls[0]
	if call.Method != "POST" || !strings.HasSuffix(call.URL, "/v2/plugin/auth/state") {
		t.Fatalf("call = %+v", call)
	}
	if call.Params["platform"] != "CLI" {
		t.Fatalf("platform = %q", call.Params["platform"])
	}
	if call.Headers["Origin"] != "https://www.workbuddy.ai" || call.Headers["User-Agent"] != "WorkBuddy/5.9.4" {
		t.Fatalf("headers = %v", call.Headers)
	}
}

// A missing state is reported, not guessed at.
func TestStartLoginReportsAMissingState(t *testing.T) {
	fake := &fakeTransport{status: 200, payload: map[string]any{"code": 0, "data": map[string]any{}}}
	payload := workbuddy.StartLogin("intl", "", fake.do)
	if payload.URL != "" {
		t.Fatalf("url = %q, want empty", payload.URL)
	}
	if !strings.Contains(payload.Message, "state") {
		t.Fatalf("message = %q", payload.Message)
	}
	// A transport error is reported the same way.
	failing := &fakeTransport{err: errors.New("boom")}
	payload = workbuddy.StartLogin("intl", "", failing.do)
	if payload.URL != "" || !strings.Contains(payload.Message, "发起登录失败") {
		t.Fatalf("payload = %+v", payload)
	}
}

// poll_login pending uses the token endpoint, not the profile endpoint.
func TestPollPendingUsesTheTokenEndpoint(t *testing.T) {
	fake := &fakeTransport{status: 200, payload: map[string]any{
		"code": workbuddy.LoginPending, "msg": "login ing...",
	}}
	result := workbuddy.PollLogin("intl", "abc", fake.do)
	if result.State != "pending" {
		t.Fatalf("state = %q", result.State)
	}
	call := fake.calls[0]
	if call.Method != "GET" || !strings.HasSuffix(call.URL, "/v2/plugin/auth/token") {
		t.Fatalf("call = %+v", call)
	}
	if call.Params["state"] != "abc" {
		t.Fatalf("params = %v", call.Params)
	}
}

// A finished poll returns a saveable account, with the uid read from the
// token and the nickname fetched from the profile endpoint.
func TestPollDoneReturnsASaveableAccount(t *testing.T) {
	token := testJWT(t, map[string]any{"sub": "uid-1", "exp": 1826136481.0})
	fake := &fakeTransport{onCall: func(call recordedCall) (int, any, error) {
		if strings.HasSuffix(call.URL, "/v2/plugin/auth/token") {
			return 200, map[string]any{"code": 0, "data": map[string]any{
				"accessToken": token, "refreshToken": "r1",
				"expiresAt": 1826136481.0, "domain": "www.workbuddy.ai",
			}}, nil
		}
		if strings.HasSuffix(call.URL, "/v2/plugin/login/account") {
			if call.Headers["Authorization"] != "Bearer "+token {
				t.Errorf("profile call lost the bearer: %v", call.Headers)
			}
			return 200, map[string]any{"data": map[string]any{"nickname": "Me"}}, nil
		}
		t.Fatalf("unexpected call %+v", call)
		return 0, nil, nil
	}}
	result := workbuddy.PollLogin("intl", "abc", fake.do)
	if result.State != "done" || result.AccountID != "uid-1" {
		t.Fatalf("result = %+v", result)
	}
	account := result.Account
	if account["accessToken"] != token || account["refreshToken"] != "r1" || account["realm"] != "intl" {
		t.Fatalf("account = %v", account)
	}
	if account["nickname"] != "Me" {
		t.Fatalf("nickname = %v", account["nickname"])
	}
	if account["expiresAt"] != int64(1826136481) {
		t.Fatalf("expiresAt = %v", account["expiresAt"])
	}
	if len(fake.calls) != 2 {
		t.Fatalf("calls = %d, want token then account", len(fake.calls))
	}
}

// Without a nickname from the profile the uid prefix stands in.
func TestPollDoneFallsBackToTheUidPrefix(t *testing.T) {
	token := testJWT(t, map[string]any{"sub": "uid-1234567890", "exp": 1900000000.0})
	fake := &fakeTransport{onCall: func(call recordedCall) (int, any, error) {
		if strings.HasSuffix(call.URL, "/v2/plugin/auth/token") {
			return 200, map[string]any{"code": 0, "data": map[string]any{"accessToken": token}}, nil
		}
		// Profile call fails: the login still succeeds.
		return 500, nil, nil
	}}
	result := workbuddy.PollLogin("intl", "abc", fake.do)
	if result.State != "done" {
		t.Fatalf("result = %+v", result)
	}
	if result.Account["nickname"] != "uid-1234" {
		t.Fatalf("nickname = %v", result.Account["nickname"])
	}
	if result.Account["expiresAt"] != int64(1900000000) {
		t.Fatalf("expiresAt = %v, want the jwt exp fallback", result.Account["expiresAt"])
	}
}

// A non-zero code other than pending is a failure.
func TestPollNonZeroCodeFails(t *testing.T) {
	fake := &fakeTransport{status: 200, payload: map[string]any{"code": 500, "msg": "bad"}}
	result := workbuddy.PollLogin("intl", "abc", fake.do)
	if result.State != "failed" || !strings.Contains(result.Message, "code=500") {
		t.Fatalf("result = %+v", result)
	}
}

// Refresh without a token is terminal and expired.
func TestRefreshWithoutATokenIsTerminal(t *testing.T) {
	result := workbuddy.RefreshToken("intl", "u", "d", "", "", nil)
	if result.OK || !result.Expired || !result.Terminal {
		t.Fatalf("result = %+v", result)
	}
}

// Refresh reads the doubly-nested payload and sends the refresh token in
// the header with the per-realm source.
func TestRefreshReadsADoublyNestedPayload(t *testing.T) {
	token := testJWT(t, map[string]any{"sub": "u", "exp": 1900000000.0})
	fake := &fakeTransport{status: 200, payload: map[string]any{
		"code": 0, "data": map[string]any{"data": map[string]any{"accessToken": token, "refreshToken": "r2"}},
	}}
	result := workbuddy.RefreshToken("intl", "u", "d", "r1", "", fake.do)
	if !result.OK || result.AccessToken != token || result.RefreshTo != "r2" {
		t.Fatalf("result = %+v", result)
	}
	if result.ExpiresAt != 1900000000 {
		t.Fatalf("expires = %d, want the jwt exp", result.ExpiresAt)
	}
	headers := fake.calls[0].Headers
	if headers["X-Refresh-Token"] != "r1" {
		t.Fatalf("refresh token header = %q", headers["X-Refresh-Token"])
	}
	// intl rides the plugin identity, cn the workbuddy one.
	if headers["X-Auth-Refresh-Source"] != "plugin" {
		t.Fatalf("source = %q, want plugin", headers["X-Auth-Refresh-Source"])
	}
	if fake.calls[0].URL != "https://www.workbuddy.ai/v2/plugin/auth/token/refresh" {
		t.Fatalf("url = %q", fake.calls[0].URL)
	}
}

// cn is marked as the desktop source and rides the cn base.
func TestRefreshMarksCNAsTheDesktopSource(t *testing.T) {
	fake := &fakeTransport{status: 200, payload: map[string]any{"code": 0, "data": map[string]any{"accessToken": "t"}}}
	workbuddy.RefreshToken("cn", "u", "d", "r1", "", fake.do)
	headers := fake.calls[0].Headers
	if headers["X-Auth-Refresh-Source"] != "workbuddy" {
		t.Fatalf("source = %q, want workbuddy", headers["X-Auth-Refresh-Source"])
	}
	if fake.calls[0].URL != "https://copilot.tencent.com/v2/plugin/auth/token/refresh" {
		t.Fatalf("url = %q", fake.calls[0].URL)
	}
	if headers["Accept-Language"] != "zh-CN" || headers["Origin"] != "https://www.codebuddy.cn" {
		t.Fatalf("cn headers = %v", headers)
	}
}

// A 401/403 is terminal; a 500 or transport error is retryable; a 200 with
// no token is expired but not terminal.
func TestRefreshFailureClassifiesTerminalCorrectly(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		payload  any
		err      error
		terminal bool
		expired  bool
	}{
		{"401", 401, nil, nil, true, true},
		{"403", 403, nil, nil, true, true},
		{"500", 500, nil, nil, false, false},
		{"transport", -1, nil, errors.New("timeout"), false, false},
		{"no token", 200, map[string]any{"code": 0, "data": map[string]any{}, "msg": "bad"}, nil, false, true},
		{"non-object", 200, []any{1}, nil, false, false},
	}
	for _, tc := range cases {
		fake := &fakeTransport{status: tc.status, payload: tc.payload, err: tc.err}
		result := workbuddy.RefreshToken("intl", "u", "d", "r1", "", fake.do)
		if result.OK {
			t.Fatalf("%s: ok = true", tc.name)
		}
		if result.Terminal != tc.terminal {
			t.Fatalf("%s: terminal = %v, want %v", tc.name, result.Terminal, tc.terminal)
		}
		if result.Expired != tc.expired {
			t.Fatalf("%s: expired = %v, want %v", tc.name, result.Expired, tc.expired)
		}
	}
}

// No X-Enterprise-Id header is sent unless an enterprise id exists.
func TestRefreshAddsTheEnterpriseHeaderOnlyWhenSet(t *testing.T) {
	fake := &fakeTransport{status: 200, payload: map[string]any{"code": 0, "data": map[string]any{"accessToken": "t"}}}
	workbuddy.RefreshToken("intl", "u", "d", "r1", "", fake.do)
	if _, ok := fake.calls[0].Headers["X-Enterprise-Id"]; ok {
		t.Fatal("an empty enterprise header was sent")
	}
	fake = &fakeTransport{status: 200, payload: map[string]any{"code": 0, "data": map[string]any{"accessToken": "t"}}}
	workbuddy.RefreshToken("intl", "u", "d", "r1", "ent-9", fake.do)
	if fake.calls[0].Headers["X-Enterprise-Id"] != "ent-9" {
		t.Fatalf("enterprise header = %q", fake.calls[0].Headers["X-Enterprise-Id"])
	}
}

// refresh_due skips accounts outside the margin and those without tokens.
func TestRefreshDueSkipsAccountsOutsideTheMargin(t *testing.T) {
	now := float64(time.Now().Unix())
	accounts := []*workbuddy.AccountFields{
		{UID: "fresh", AccessToken: "t", RefreshToken: "r", ExpiresAt: now + 86400},
		{UID: "due", AccessToken: "t", RefreshToken: "r", ExpiresAt: now + 60},
		{UID: "no-refresh", AccessToken: "t", ExpiresAt: now},
		{UID: "no-token", RefreshToken: "r", ExpiresAt: now},
	}
	called := []string{}
	result := workbuddy.RefreshDueResultOf(accounts, 1800, now, func(account *workbuddy.AccountFields) bool {
		called = append(called, account.UID)
		return true
	})
	if len(called) != 1 || called[0] != "due" {
		t.Fatalf("called = %v, want only due", called)
	}
	if !result.OK || result.Refreshed != 1 || result.Failed != 0 {
		t.Fatalf("result = %+v", result)
	}
}

// Two 401s at once must not spend the same refresh token twice.
func TestConcurrentRefreshSpendsTheTokenOnce(t *testing.T) {
	gate := workbuddy.NewRefreshGate()
	now := float64(time.Now().Unix())
	var calls atomic.Int32
	account := &workbuddy.AccountFields{UID: "race", ExpiresAt: now}
	results := make([]bool, 4)
	var wg sync.WaitGroup
	for index := range 4 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			results[worker] = gate.RefreshOne("race", account, now, func() bool {
				calls.Add(1)
				time.Sleep(60 * time.Millisecond)
				account.ExpiresAt = now + 3600
				return true
			})
		}(index)
	}
	wg.Wait()
	for index, ok := range results {
		if !ok {
			t.Fatalf("result %d = false", index)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("refreshed %d times, expected once", got)
	}
}

// A token that is still good is not re-spent.
func TestRefreshSkipsATokenThatIsStillGood(t *testing.T) {
	gate := workbuddy.NewRefreshGate()
	now := float64(time.Now().Unix())
	account := &workbuddy.AccountFields{UID: "ok", ExpiresAt: now + 3600}
	called := false
	if !gate.RefreshOne("ok", account, now, func() bool {
		called = true
		return true
	}) {
		t.Fatal("the gate refused a good token")
	}
	if called {
		t.Fatal("a still-good token was refreshed")
	}
}

// A terminal failure revokes the account; a retryable one leaves it alone;
// a success rotates the pair and clears the verdict.
func TestApplyRefreshOutcome(t *testing.T) {
	account := &workbuddy.AccountFields{
		UID: "u", AccessToken: "old", RefreshToken: "r-old", ExpiresAt: 0, Enabled: true,
	}
	// Retryable: nothing changes.
	if workbuddy.ApplyRefreshOutcome(account, workbuddy.RefreshOutcome{
		Error: "HTTP 500",
	}) {
		t.Fatal("a retryable failure reported success")
	}
	if account.RefreshRevoked || account.DisabledReason != "" || !account.Enabled {
		t.Fatalf("a retryable failure touched the account: %+v", account)
	}
	// Terminal: revoked + disabled + reason.
	if workbuddy.ApplyRefreshOutcome(account, workbuddy.RefreshOutcome{
		Error: "HTTP 401", Expired: true, Terminal: true,
	}) {
		t.Fatal("a terminal failure reported success")
	}
	if !account.RefreshRevoked || account.Enabled {
		t.Fatalf("a terminal failure did not revoke: %+v", account)
	}
	if !strings.Contains(account.DisabledReason, "重新登录") {
		t.Fatalf("reason = %q", account.DisabledReason)
	}
	// Success: rotates the pair and clears the verdict.
	if !workbuddy.ApplyRefreshOutcome(account, workbuddy.RefreshOutcome{
		OK: true, AccessToken: "new", RefreshTo: "r-new", ExpiresAt: 1900000000,
	}) {
		t.Fatal("a success reported failure")
	}
	if account.AccessToken != "new" || account.RefreshToken != "r-new" || account.ExpiresAt != 1900000000 {
		t.Fatalf("account = %+v", account)
	}
	if account.RefreshRevoked || account.DisabledReason != "" || !account.Enabled {
		t.Fatalf("a success kept the verdict: %+v", account)
	}
	// A success with an empty refresh keeps the old one.
	kept := &workbuddy.AccountFields{UID: "u", RefreshToken: "r-old"}
	workbuddy.ApplyRefreshOutcome(kept, workbuddy.RefreshOutcome{OK: true, AccessToken: "new"})
	if kept.RefreshToken != "r-old" {
		t.Fatalf("refresh token = %q, want the old one kept", kept.RefreshToken)
	}
}
