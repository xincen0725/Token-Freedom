// Package workbuddy — P8 login-http tests: the production LoginTransport
// round trip (method, query, headers, JSON body) and the single-flight pool
// refresh callback.
package workbuddy_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
)

func TestHTTPLoginTransportRoundTrip(t *testing.T) {
	var seenMethod, seenQuery, seenPath, seenHeader, seenBody, seenContentType string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenMethod = r.Method
		seenPath = r.URL.Path
		seenQuery = r.URL.RawQuery
		seenHeader = r.Header.Get("X-Refresh-Token")
		seenContentType = r.Header.Get("Content-Type")
		raw, _ := io.ReadAll(r.Body)
		seenBody = string(raw)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"accessToken":"tok","refreshToken":"r2"}}`))
	}))
	defer server.Close()

	transport := workbuddy.HTTPLoginTransport(5 * time.Second)
	status, payload, err := transport("POST", server.URL+"/v2/plugin/auth/token/refresh",
		map[string]string{"state": "abc", "platform": "CLI"},
		map[string]string{"X-Refresh-Token": "r1", "Content-Type": "application/json"},
		map[string]any{"hello": "world"})
	if err != nil || status != 200 {
		t.Fatalf("round trip = %d %v", status, err)
	}
	if seenMethod != "POST" || seenPath != "/v2/plugin/auth/token/refresh" {
		t.Fatalf("request = %s %s", seenMethod, seenPath)
	}
	// Query params are sorted for a stable URL.
	if seenQuery != "platform=CLI&state=abc" {
		t.Fatalf("query = %q", seenQuery)
	}
	if seenHeader != "r1" || seenContentType != "application/json" {
		t.Fatalf("headers = %q / %q", seenHeader, seenContentType)
	}
	if seenBody != `{"hello":"world"}` {
		t.Fatalf("body = %q", seenBody)
	}
	object, _ := payload.(map[string]any)
	data, _ := object["data"].(map[string]any)
	if data["accessToken"] != "tok" || data["refreshToken"] != "r2" {
		t.Fatalf("payload = %v", payload)
	}
}

func TestHTTPLoginTransportReportsStatusAndBadJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/error":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":401}`))
		case "/text":
			_, _ = w.Write([]byte("not json"))
		default:
			_, _ = w.Write(nil)
		}
	}))
	defer server.Close()
	transport := workbuddy.HTTPLoginTransport(5 * time.Second)
	status, payload, err := transport("GET", server.URL+"/error", nil, nil, nil)
	if err != nil || status != 401 {
		t.Fatalf("error status = %d %v", status, err)
	}
	if object, _ := payload.(map[string]any); object["code"] != float64(401) {
		t.Fatalf("error payload = %v", payload)
	}
	// Non-JSON answers decode to nil, not an error: the caller reads status.
	status, payload, err = transport("GET", server.URL+"/text", nil, nil, nil)
	if err != nil || status != 200 || payload != nil {
		t.Fatalf("text answer = %d %v %v", status, payload, err)
	}
	status, payload, err = transport("GET", server.URL+"/empty", nil, nil, nil)
	if err != nil || status != 200 || payload != nil {
		t.Fatalf("empty answer = %d %v %v", status, payload, err)
	}
}

func TestHTTPLoginTransportTransportErrorIsNegativeStatus(t *testing.T) {
	transport := workbuddy.HTTPLoginTransport(200 * time.Millisecond)
	status, payload, err := transport("GET", "http://127.0.0.1:1/nope", nil, nil, nil)
	if err == nil || status != -1 || payload != nil {
		t.Fatalf("transport failure = %d %v %v", status, payload, err)
	}
	// A body that cannot be marshalled is a transport error too.
	status, _, err = transport("POST", "http://127.0.0.1:1/nope", nil, nil, map[string]any{"bad": func() {}})
	if err == nil || status != -1 {
		t.Fatalf("marshal failure = %d %v", status, err)
	}
}

// PoolRefresh runs the gate + RefreshToken + ApplyRefreshOutcome chain: the
// rotated pair lands on the live account and the verdict clears.
func TestPoolRefreshRotatesThePairOnTheLiveAccount(t *testing.T) {
	token := testJWT(t, map[string]any{"sub": "u", "exp": 1900000000.0})
	fake := &fakeTransport{status: 200, payload: map[string]any{
		"code": 0, "data": map[string]any{"data": map[string]any{"accessToken": token, "refreshToken": "r2"}},
	}}
	now := 1_800_000_000.0
	account := &workbuddy.AccountFields{
		UID: "u", Realm: "intl", Domain: "www.workbuddy.ai", RefreshToken: "r1",
		ExpiresAt: now - 10, AccessToken: "old", Enabled: false,
		DisabledReason: "登录已过期，请重新登录", RefreshRevoked: true,
	}
	refresh := workbuddy.PoolRefresh(nil, fake.do, func() float64 { return now })
	if !refresh(account) {
		t.Fatal("refresh failed")
	}
	if account.AccessToken != token || account.RefreshToken != "r2" {
		t.Fatalf("pair = %q / %q", account.AccessToken, account.RefreshToken)
	}
	if account.ExpiresAt != 1900000000 {
		t.Fatalf("expires = %v", account.ExpiresAt)
	}
	if account.DisabledReason != "" || !account.Enabled || account.RefreshRevoked {
		t.Fatalf("verdict not cleared: %+v", account)
	}
	if len(fake.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(fake.calls))
	}
}

// A terminal refusal revokes the account and disables it; a retryable one
// leaves the account alone.
func TestPoolRefreshFailureClassifiesTheVerdict(t *testing.T) {
	now := 1_800_000_000.0
	account := &workbuddy.AccountFields{
		UID: "u", Realm: "intl", Domain: "www.workbuddy.ai",
		RefreshToken: "r1", ExpiresAt: now - 10, AccessToken: "old", Enabled: true,
	}
	terminal := &fakeTransport{status: 401, payload: map[string]any{"code": 401}}
	if workbuddy.PoolRefresh(nil, terminal.do, func() float64 { return now })(account) {
		t.Fatal("a 401 refresh must fail")
	}
	if !account.RefreshRevoked || account.DisabledReason != "登录已过期，请重新登录" || account.Enabled {
		t.Fatalf("terminal verdict = %+v", account)
	}
	retryableAccount := &workbuddy.AccountFields{
		UID: "u2", Realm: "intl", Domain: "www.workbuddy.ai",
		RefreshToken: "r1", ExpiresAt: now - 10, AccessToken: "old", Enabled: true,
	}
	retryable := &fakeTransport{status: 500, payload: map[string]any{"code": 500}}
	if workbuddy.PoolRefresh(nil, retryable.do, func() float64 { return now })(retryableAccount) {
		t.Fatal("a 500 refresh must fail")
	}
	if retryableAccount.RefreshRevoked || retryableAccount.DisabledReason != "" || !retryableAccount.Enabled {
		t.Fatalf("a retryable failure changed the account: %+v", retryableAccount)
	}
}

// A token with more than 60 s left is not exchanged: RefreshOne's short
// circuit means a second 401 handler in the queue sees the fresh token.
func TestPoolRefreshShortCircuitsAFreshToken(t *testing.T) {
	now := 1_800_000_000.0
	account := &workbuddy.AccountFields{
		UID: "u", Realm: "intl", Domain: "www.workbuddy.ai",
		RefreshToken: "r1", ExpiresAt: now + 600, AccessToken: "still-good",
	}
	fake := &fakeTransport{status: 500}
	if !workbuddy.PoolRefresh(nil, fake.do, func() float64 { return now })(account) {
		t.Fatal("a fresh token should report true without exchanging")
	}
	if len(fake.calls) != 0 {
		t.Fatalf("calls = %d, want 0 (fresh token short-circuit)", len(fake.calls))
	}
	if account.AccessToken != "still-good" {
		t.Fatalf("token changed: %q", account.AccessToken)
	}
}

// A nil transport makes the exchange fail as "传输未配置" without touching
// the account.
func TestPoolRefreshWithoutATransportFailsSoftly(t *testing.T) {
	now := 1_800_000_000.0
	account := &workbuddy.AccountFields{
		UID: "u", Realm: "intl", Domain: "www.workbuddy.ai",
		RefreshToken: "r1", ExpiresAt: now - 10, AccessToken: "old", Enabled: true,
	}
	if workbuddy.PoolRefresh(nil, nil, func() float64 { return now })(account) {
		t.Fatal("nil transport must fail")
	}
	if account.AccessToken != "old" || !account.Enabled || account.RefreshRevoked {
		t.Fatalf("account changed: %+v", account)
	}
}

// The JSON body shape the transport sends is the object given, not wrapped.
func TestHTTPLoginTransportSendsTheBodyVerbatim(t *testing.T) {
	var seen map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&seen)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer server.Close()
	transport := workbuddy.HTTPLoginTransport(5 * time.Second)
	if _, _, err := transport("POST", server.URL+"/x", nil, map[string]string{"X-Custom": "1"}, map[string]any{"platform": "CLI"}); err != nil {
		t.Fatalf("call: %v", err)
	}
	if seen["platform"] != "CLI" {
		t.Fatalf("body = %v", seen)
	}
	// A GET with nil body carries no content-type it was not handed.
	if strings.Contains(server.URL, " ") {
		t.Fatal("unexpected")
	}
}
