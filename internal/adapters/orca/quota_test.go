// Package orca — P8 quota-pool tests. The transport shapes, the
// bearer-then-cookie fallback and the refusal readings are the behaviour in
// legacy providers/orca_native.py lines 2856-2960 and 3068-3115.
package orca_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/orca"
)

// A billing reply through the CGI wrapper shapes into the console reading.
func TestTheCookieConsoleShapesTheBillingReply(t *testing.T) {
	var gotURL string
	var gotHeaders map[string]string
	var gotBody map[string]any
	post := func(url string, headers map[string]string, body map[string]any) ([]byte, error) {
		gotURL, gotHeaders, gotBody = url, headers, body
		return []byte(`{"data":{"Response":{"roleType":"Pro","usageStats":[
			{"feature":"ai_credits","quotaLimit":20000,"quotaUsed":1025,
			 "quotaStartDate":"2026-12-01T00:00:00Z","quotaEndDate":"2027-01-01T00:00:00Z"},
			{"feature":"hunyuan_ai","quotaLimit":1000,"quotaUsed":0,
			 "quotaStartDate":"2026-12-01T00:00:00Z","quotaEndDate":"2027-01-01T00:00:00Z"}
		]}}}`), nil
	}
	account := orca.NewAccount("acct-a", map[string]string{
		"access_token": "opaque", "ot_session": "sess", "uin": "u1",
	})
	reading := orca.QuotaFromCookieConsole(account, "seq-1", post)
	if !reading.Available {
		t.Fatalf("unavailable: %s", reading.Reason)
	}
	if gotURL != orca.QuotaConsoleURL {
		t.Fatalf("url = %q", gotURL)
	}
	if gotBody["action"] != orca.QuotaAction {
		t.Fatalf("action = %v", gotBody["action"])
	}
	if _, ok := gotBody["data"].(map[string]any); !ok {
		t.Fatalf("data = %v", gotBody["data"])
	}
	if gotHeaders["Cookie"] != "access_token=opaque; ot_session=sess; uin=u1" {
		t.Fatalf("cookie header = %q", gotHeaders["Cookie"])
	}
	if gotHeaders["x-seqid"] != "seq-1" {
		t.Fatalf("seq = %q", gotHeaders["x-seqid"])
	}
	if code, ok := gotHeaders["x-csrfcode"]; !ok || code != "" {
		t.Fatalf("x-csrfcode = %q (present=%v), want an empty slot", code, ok)
	}
	if reading.Result.Plan != "Pro" || reading.Result.Total != 20000 || reading.Result.Used != 1025 {
		t.Fatalf("result = %+v", reading.Result)
	}
	if reading.Result.Unit != "积分/月" {
		t.Fatalf("unit = %q", reading.Result.Unit)
	}
	if reading.Result.Remaining != 20000-1025 {
		t.Fatalf("remaining = %d", reading.Result.Remaining)
	}
	if reading.Result.PeriodEnd == 0 {
		t.Fatal("the period end was not read")
	}
}

// An account with no web session is told to look in the console, and the
// transport is never called.
func TestAnOAuthOnlyAccountCannotUseTheConsole(t *testing.T) {
	called := false
	post := func(string, map[string]string, map[string]any) ([]byte, error) {
		called = true
		return nil, nil
	}
	account := orca.NewAccount("acct-a", map[string]string{"access_token": "opaque"})
	reading := orca.QuotaFromCookieConsole(account, "seq", post)
	if reading.Available {
		t.Fatal("the console answered for an OAuth-only account")
	}
	if called {
		t.Fatal("the transport ran without a web session")
	}
	if reading.DetailURL != orca.QuotaDetailURL {
		t.Fatalf("detail url = %q", reading.DetailURL)
	}
	if !strings.Contains(reading.Reason, "网页会话") {
		t.Fatalf("reason = %q", reading.Reason)
	}
}

// A transport failure is reported, not raised.
func TestATransportFailureIsReported(t *testing.T) {
	post := func(string, map[string]string, map[string]any) ([]byte, error) {
		return nil, errors.New("出口不可用：slot-3 已禁用")
	}
	account := orca.NewAccount("acct-a", map[string]string{"ot_session": "s"})
	reading := orca.QuotaFromCookieConsole(account, "seq", post)
	if reading.Available {
		t.Fatal("a dead exit still produced a reading")
	}
	if !strings.Contains(reading.Reason, "出口不可用") {
		t.Fatalf("reason = %q", reading.Reason)
	}
	// A nil transport (no egress pool configured) is its own reason.
	if got := orca.QuotaFromCookieConsole(account, "seq", nil); got.Available ||
		!strings.Contains(got.Reason, "出口池未配置") {
		t.Fatalf("nil transport = %+v", got)
	}
}

// The bearer path builds its URL with the uin/ownerUin pair and carries the
// product headers.
func TestTheBearerPathBuildsItsURLAndHeaders(t *testing.T) {
	var gotURL string
	var gotHeaders map[string]string
	post := func(url string, headers map[string]string, body map[string]any) ([]byte, error) {
		gotURL, gotHeaders = url, headers
		return []byte(`{"code":0,"data":{"usageStats":[
			{"feature":"hunyuan_ai","quotaLimit":1000,"quotaUsed":250}
		]},"message":"OK"}`), nil
	}
	reading := orca.QuotaFromBearer("tok-1", "uid-9", "seq-2", post)
	if !reading.Available {
		t.Fatalf("unavailable: %s", reading.Reason)
	}
	want := orca.QuotaBearerHost + "?action=" + orca.QuotaAction + "&uin=uid-9&ownerUin=uid-9"
	if gotURL != want {
		t.Fatalf("url = %q, want %q", gotURL, want)
	}
	if gotHeaders["Authorization"] != "Bearer tok-1" {
		t.Fatalf("authorization = %q", gotHeaders["Authorization"])
	}
	if gotHeaders["x-product"] != "orcaterm" {
		t.Fatalf("x-product = %q", gotHeaders["x-product"])
	}
	if gotHeaders["X-SeqId"] != "seq-2" {
		t.Fatalf("X-SeqId = %q", gotHeaders["X-SeqId"])
	}
	if reading.Result.Total != 1000 || reading.Result.Used != 250 {
		t.Fatalf("result = %+v", reading.Result)
	}
	// A non-JWT token still gets a URL, just with an empty uid.
	if got := orca.BearerQuotaURL(""); !strings.Contains(got, "uin=&ownerUin=") {
		t.Fatalf("empty-uid url = %q", got)
	}
	// With no token at all there is nothing to ask.
	if reading := orca.QuotaFromBearer("  ", "uid-9", "seq", post); reading.Available {
		t.Fatal("a blank token produced a reading")
	}
}

// A non-zero AI-gateway code is a refusal even on HTTP 200.
func TestANonZeroGatewayCodeIsARefusal(t *testing.T) {
	post := func(string, map[string]string, map[string]any) ([]byte, error) {
		return []byte(`{"code":40001,"data":null,"message":"无权限"}`), nil
	}
	reading := orca.QuotaFromBearer("tok", "uid", "seq", post)
	if reading.Available {
		t.Fatal("a refusal produced a reading")
	}
	if !strings.Contains(reading.Reason, "40001") || !strings.Contains(reading.Reason, "无权限") {
		t.Fatalf("reason = %q", reading.Reason)
	}
}

// A CGI error node is reported with its own code and message.
func TestACGITErrorNodeIsReported(t *testing.T) {
	post := func(string, map[string]string, map[string]any) ([]byte, error) {
		return []byte(`{"data":{"Response":{"Error":{"Code":"AuthFailure","Message":"bad session"}}}}`), nil
	}
	account := orca.NewAccount("acct-a", map[string]string{"ot_session": "s"})
	reading := orca.QuotaFromCookieConsole(account, "seq", post)
	if reading.Available {
		t.Fatal("an error node produced a reading")
	}
	if !strings.Contains(reading.Reason, "AuthFailure") || !strings.Contains(reading.Reason, "bad session") {
		t.Fatalf("reason = %q", reading.Reason)
	}
}

// A reply with no usageStats is unavailable rather than zero-filled.
func TestAReplyWithoutUsageStatsIsUnavailable(t *testing.T) {
	post := func(string, map[string]string, map[string]any) ([]byte, error) {
		return []byte(`{"data":{"Response":{"roleType":"Pro"}}}`), nil
	}
	account := orca.NewAccount("acct-a", map[string]string{"ot_session": "s"})
	reading := orca.QuotaFromCookieConsole(account, "seq", post)
	if reading.Available {
		t.Fatal("an empty reply produced a reading")
	}
	if !strings.Contains(reading.Reason, "usageStats") {
		t.Fatalf("reason = %q", reading.Reason)
	}
	// Malformed JSON likewise.
	bad := func(string, map[string]string, map[string]any) ([]byte, error) {
		return []byte("not json"), nil
	}
	if got := orca.QuotaFromCookieConsole(account, "seq", bad); got.Available || got.Reason != "invalid json" {
		t.Fatalf("bad json = %+v", got)
	}
}

// The whole decision: the bearer is tried first when the account carries an
// OAuth token, and the cookie console answers when it can.
func TestQuotaFromAccountPrefersTheBearerThenTheConsole(t *testing.T) {
	token := jwtFor(t, map[string]any{"userId": "uid-77", "exp": 2_000_000_000})
	calls := []string{}
	post := func(url string, headers map[string]string, body map[string]any) ([]byte, error) {
		calls = append(calls, url)
		if strings.Contains(url, "api.orcaterm.ai") {
			if !strings.Contains(url, "uin=uid-77") {
				t.Fatalf("the bearer url lost the uid: %s", url)
			}
			return []byte(`{"code":0,"data":{"usageStats":[
				{"feature":"ai_credits","quotaLimit":5000,"quotaUsed":10}
			]}}`), nil
		}
		return []byte(`{"data":{"Response":{"usageStats":[
			{"feature":"hunyuan_ai","quotaLimit":1000,"quotaUsed":999}
		]}}}`), nil
	}
	account := orca.NewAccount("acct-a", map[string]string{
		"access_token": token, "ot_session": "sess",
	})
	reading := orca.QuotaFromAccount(account, "seq", post)
	if !reading.Available {
		t.Fatalf("unavailable: %s", reading.Reason)
	}
	if len(calls) != 1 || !strings.Contains(calls[0], "api.orcaterm.ai") {
		t.Fatalf("calls = %v, want only the bearer path", calls)
	}
	if reading.Result.Total != 5000 {
		t.Fatalf("total = %d, want the bearer reading", reading.Result.Total)
	}
	// When the bearer refuses, the cookie console is the fallback.
	calls = nil
	refusing := func(url string, headers map[string]string, body map[string]any) ([]byte, error) {
		calls = append(calls, url)
		if strings.Contains(url, "api.orcaterm.ai") {
			return []byte(`{"code":40001,"data":null,"message":"no"}`), nil
		}
		return []byte(`{"data":{"Response":{"usageStats":[
			{"feature":"hunyuan_ai","quotaLimit":1000,"quotaUsed":999}
		]}}}`), nil
	}
	fallback := orca.QuotaFromAccount(account, "seq", refusing)
	if !fallback.Available || fallback.Result.Total != 1000 {
		t.Fatalf("fallback = %+v", fallback)
	}
	if len(calls) != 2 {
		t.Fatalf("calls = %v, want bearer then console", calls)
	}
}

// An OAuth-only account whose bearer path fails has nothing left to ask.
func TestAnOAuthOnlyAccountWithADeadBearerSaysWhereToLook(t *testing.T) {
	post := func(string, map[string]string, map[string]any) ([]byte, error) {
		return []byte(`{"code":40001,"data":null,"message":"no"}`), nil
	}
	account := orca.NewAccount("acct-a", map[string]string{"access_token": "opaque"})
	reading := orca.QuotaFromAccount(account, "seq", post)
	if reading.Available {
		t.Fatal("an OAuth-only account produced a reading")
	}
	if reading.DetailURL != orca.QuotaDetailURL {
		t.Fatalf("detail url = %q", reading.DetailURL)
	}
	if !strings.Contains(reading.Reason, "网页会话") {
		t.Fatalf("reason = %q", reading.Reason)
	}
}

// DecodeJWTClaims reads the payload and refuses anything that is not a JWT.
func TestDecodeJWTClaims(t *testing.T) {
	token := jwtFor(t, map[string]any{"userId": "uid-1", "email": "me@example.com"})
	claims := orca.DecodeJWTClaims(token)
	if claims["userId"] != "uid-1" || claims["email"] != "me@example.com" {
		t.Fatalf("claims = %v", claims)
	}
	for _, bad := range []string{"", "opaque", "a.b", "a.b.c.d", "h.!!!.s"} {
		if got := orca.DecodeJWTClaims(bad); len(got) != 0 {
			t.Fatalf("%q produced claims %v", bad, got)
		}
	}
}

// The quota reading serialises without leaking the cookie jar.
func TestTheQuotaReadingCarriesNoCredential(t *testing.T) {
	post := func(string, map[string]string, map[string]any) ([]byte, error) {
		return []byte(`{"data":{"Response":{"usageStats":[
			{"feature":"ai_credits","quotaLimit":100,"quotaUsed":1}
		]}}}`), nil
	}
	account := orca.NewAccount("acct-a", map[string]string{
		"ot_session": "secret-session-value", "uin": "secret-uin",
	})
	reading := orca.QuotaFromCookieConsole(account, "seq", post)
	encoded, err := json.Marshal(reading.Result)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, secret := range []string{"secret-session-value", "secret-uin"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("the reading leaked %q", secret)
		}
	}
}
