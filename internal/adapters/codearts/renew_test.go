package codearts_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/codearts"
	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
)

func timeUnixUTC(epoch float64) time.Time { return time.Unix(int64(epoch), 0).UTC() }

func decodeProofPayload(t *testing.T, proof string) map[string]any {
	t.Helper()
	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		t.Fatalf("proof is not a JWT: %q", proof)
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("payload decode: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("payload json: %v", err)
	}
	return payload
}

// scriptedSTS answers successive STS calls from a fixed list, with a Date
// header on each reply.
type scriptedSTS struct {
	mu            sync.Mutex
	replies       []stsReply
	proofs        []string
	forms         []string
	headers       []map[string]string
	failTransport bool
}

type stsReply struct {
	status int
	body   string
	date   string
}

func (s *scriptedSTS) Do(method, url string, headers map[string]string, body []byte) (*zcode.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failTransport {
		return nil, errors.New("dial tcp: connection refused")
	}
	index := len(s.proofs)
	reply := s.replies[len(s.replies)-1]
	if index < len(s.replies) {
		reply = s.replies[index]
	}
	s.proofs = append(s.proofs, headers["DPoP"])
	s.forms = append(s.forms, string(body))
	s.headers = append(s.headers, headers)
	flat := map[string]string{}
	if reply.date != "" {
		flat["Date"] = reply.date
	}
	return &zcode.Response{StatusCode: reply.status, Body: []byte(reply.body), Headers: flat}, nil
}

func freshAccount(t *testing.T, now float64) *codearts.Account {
	t.Helper()
	pair := codearts.GenerateDPoPKeypair(nil)
	return &codearts.Account{
		AccountID: "acct-1", AccessKey: "AKOLD", SecretKey: "SKOLD", SecurityToken: "STOLD",
		RefreshToken: "rt-old", ExpiresAt: now - 10, HasDpop: true, DPoP: &pair,
		Enabled: true, PKCEVerifier: "verifier-1",
	}
}

// TestRenewErrorClassifiesDeadTokensClockSkewAndOAuthShapes pins the legacy
// _renew_error mapping against the oracle table.
func TestRenewErrorClassifiesDeadTokensClockSkewAndOAuthShapes(t *testing.T) {
	dead := []string{
		`{"error_code":"STS5.1806","error_msg":"the refresh token has been used"}`,
		`{"error_code":"STS5.1805","error_msg":"invalid token/code grant"}`,
		`{"error":"invalid_grant","error_description":"bad"}`,
		`{"error_code":"","error_msg":"expiredRefreshToken"}`,
		`{"error_code":"","error_msg":"refresh token has been used"}`,
		`{"error_code":"","error_msg":"Refresh token has been revoked"}`,
		`{"error_code":"","error_msg":"refresh token expired"}`,
		`{"error_code":"","error_msg":"refresh_token revoked"}`,
		`{"error_code":"","error_msg":"refresh_token expired"}`,
		`{"error_code":"","error_msg":"refresh code has expired"}`,
		`{"error_code":"","error_msg":"invalid refresh token"}`,
		`{"error_code":"","error_msg":"invalid_refresh_token"}`,
		`{"error_code":"","error_msg":"refresh token is invalid"}`,
		`{"error_code":"","error_msg":"refresh token EXPIRED"}`,
		`{"error_code":"STS5.1806","error_msg":"used"}`,
	}
	for _, body := range dead {
		got := codearts.RenewError(400, body)
		if got.Kind != "unauthorized" || got.Status != 401 || got.Code != "invalid_api_key" || got.ErrorType != "authentication_error" {
			t.Errorf("%s: got %s/%d/%s/%s, want unauthorized/401/invalid_api_key/authentication_error", body, got.Kind, got.Status, got.Code, got.ErrorType)
		}
		if !strings.Contains(got.Message, "CodeArts 登录态已失效，请重新登录 CodeArts Agent。（") || !strings.Contains(got.Message, "）") {
			t.Errorf("%s: message %q", body, got.Message)
		}
		if got.UpstreamError().Status != 401 || got.UpstreamError().Code != "invalid_api_key" || got.UpstreamError().Decision != nil {
			t.Errorf("%s: typed error wrong: %+v", body, got.UpstreamError())
		}
	}
	// The display code when the body carries none is invalid_grant.
	none := codearts.RenewError(400, `{"error_code":"","error_msg":"refresh token has been used"}`)
	if !strings.Contains(none.Message, "（invalid_grant：refresh token has been used）") {
		t.Errorf("display code: %q", none.Message)
	}
	// OAuth-shaped body uses its error field in the message.
	oauth := codearts.RenewError(400, `{"error":"invalid_grant","error_description":"bad"}`)
	if oauth.Message != "CodeArts 登录态已失效，请重新登录 CodeArts Agent。（invalid_grant：bad）" {
		t.Errorf("oauth message: %q", oauth.Message)
	}

	// STS5.1804 is always a DPoP proof problem: clock wording gets the
	// clock message; any other 1804 gets the DPoP rejection text. Neither
	// is ever Unauthorized.
	clock := []string{
		`{"error_code":"STS5.1804","error_msg":"DPoP proof issued in the future"}`,
		`{"error_code":"STS5.1804","error_msg":"DPoP proof has expired"}`,
		`{"error_code":"STS5.1804","error_msg":"InvalidSystemTime"}`,
		`{"error_code":"STS5.1804","error_msg":"clock skew"}`,
		`{"error_code":"STS5.1804","error_msg":"DPoP proof issued in the future"}`,
	}
	for _, body := range clock {
		got := codearts.RenewError(400, body)
		if got.Kind != "upstream" || got.UpstreamStatus != 502 || got.Status != 502 || got.Code != "upstream_error" || got.ErrorType != "upstream_error" {
			t.Errorf("%s: got %+v", body, got)
		}
		if !strings.Contains(got.Message, "codearts renew DPoP 时钟偏差（STS5.1804：") || !strings.Contains(got.Message, "已尝试按服务器时间重同步；若持续失败请检查本机系统时间。") {
			t.Errorf("%s: clock message %q", body, got.Message)
		}
	}
	other1804 := []string{
		`{"error_code":"STS5.1804","error_msg":"DPoP: invalid_refresh_token is irrelevant here"}`,
		`{"error_code":"STS5.1804","error_msg":"some other dpop complaint"}`,
	}
	for _, body := range other1804 {
		got := codearts.RenewError(400, body)
		if got.Kind != "upstream" || got.Status != 502 || got.Code != "upstream_error" {
			t.Errorf("%s: got %+v", body, got)
		}
		// The dead-sounding invalid_refresh_token must not leak into the
		// classification: it stays a DPoP proof rejection.
		if !strings.Contains(got.Message, "codearts renew DPoP 校验被拒（STS5.1804：") || !strings.HasSuffix(got.Message, "，可重试。") {
			t.Errorf("%s: message %q", body, got.Message)
		}
	}

	// APIG signature refusals are Unauthorized with the signature message.
	sig := codearts.RenewError(400, `{"error_code":"APIG.0301","error_msg":"bad sig"}`)
	if sig.Kind != "unauthorized" || sig.Status != 401 || sig.Code != "invalid_api_key" || sig.Message != "CodeArts 签名校验失败（APIG.0301）。检查 AK/SK 与系统时间。" {
		t.Errorf("APIG: %+v", sig)
	}
	// Anything else is a generic upstream 502.
	other := codearts.RenewError(500, `{"error_code":"OTHER","error_msg":"boom"}`)
	if other.Kind != "upstream" || other.Status != 502 || other.Code != "upstream_error" {
		t.Errorf("other: %+v", other)
	}
	if other.Message != "codearts renew: HTTP 500 OTHER boom" {
		t.Errorf("other message: %q", other.Message)
	}
	html := codearts.RenewError(500, "<html>oops</html>")
	if html.Message != "codearts renew: HTTP 500  <html>oops</html>" {
		t.Errorf("html message: %q", html.Message)
	}
	// 200 with a dead-token body is still classified by its body.
	ok200 := codearts.RenewError(200, `{"error_code":"STS5.1806","error_msg":"used"}`)
	if ok200.Kind != "unauthorized" || ok200.Status != 401 {
		t.Errorf("200: %+v", ok200)
	}
}

func TestEpochFromAnyAcceptsISOEpochSecondsAndMillis(t *testing.T) {
	if got := codearts.EpochFromAny(float64(1798761600)); got != 1798761600 {
		t.Errorf("seconds: %v", got)
	}
	if got := codearts.EpochFromAny(float64(1798761600000)); got != 1798761600 {
		t.Errorf("millis: %v", got)
	}
	if got := codearts.EpochFromAny("2027-01-01T00:00:00Z"); got != 1798761600 {
		t.Errorf("iso utc: %v", got)
	}
	if got := codearts.EpochFromAny("2027-01-01T08:00:00+08:00"); got != 1798761600 {
		t.Errorf("iso offset: %v", got)
	}
	// Naive ISO timestamps are UTC in the legacy parser.
	if got := codearts.EpochFromAny("2027-01-01T00:00:00"); got != 1798761600 {
		t.Errorf("iso naive: %v", got)
	}
	if got := codearts.EpochFromAny(""); got != 0 {
		t.Errorf("empty: %v", got)
	}
	if got := codearts.EpochFromAny("not a date"); got != 0 {
		t.Errorf("garbage: %v", got)
	}
	if got := codearts.EpochFromAny(nil); got != 0 {
		t.Errorf("nil: %v", got)
	}
}

// TestRefreshAccountRotatesCredentialsAndPersists pins the happy path: a
// DPoP-signed POST to STS, credentials rotated in place, expiry accepted as
// epoch seconds, refresh token rotated and saved, verdict cleared.
func TestRefreshAccountRotatesCredentialsAndPersists(t *testing.T) {
	now := 1800000000.0
	sts := &scriptedSTS{replies: []stsReply{{
		status: 200,
		body: `{"credentials":{"access_key_id":"AKNEW","secret_access_key":"SKNEW","security_token":"STNEW","expiration":1800003600},` +
			`"refresh_token":"rotated-rt"}`,
	}}}
	account := freshAccount(t, now)
	account.RefreshRevoked = true
	account.RefreshError = "old error"
	saved := 0
	var savedAccount codearts.Account
	renewer := &codearts.Renewer{Transport: sts, Now: func() float64 { return now }, STSURL: "https://sts.example/v1/oauth2/tokens",
		Persist: func(a *codearts.Account) { saved++; savedAccount = *a }}
	if err := renewer.RefreshAccount(account); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if account.AccessKey != "AKNEW" || account.SecretKey != "SKNEW" || account.SecurityToken != "STNEW" {
		t.Fatalf("credentials: %+v", account)
	}
	if account.ExpiresAt != 1800003600 || account.RefreshToken != "rotated-rt" {
		t.Fatalf("expiry %v / refresh %q", account.ExpiresAt, account.RefreshToken)
	}
	if account.RefreshRevoked || account.RefreshError != "" {
		t.Fatalf("verdict not cleared: revoked=%v err=%q", account.RefreshRevoked, account.RefreshError)
	}
	if saved != 1 || savedAccount.RefreshToken != "rotated-rt" {
		t.Fatalf("persist: calls=%d account=%+v", saved, savedAccount)
	}
	if len(sts.proofs) != 1 || !codearts.VerifyDPoPProof(account.DPoP.PublicJWK, sts.proofs[0]) {
		t.Fatalf("DPoP proof missing or not verifiable with the account's public JWK")
	}
	payload := decodeProofPayload(t, sts.proofs[0])
	if payload["htm"] != "POST" || payload["htu"] != "https://sts.example/v1/oauth2/tokens" || int64(payload["iat"].(float64)) != int64(now) {
		t.Fatalf("proof payload: %v", payload)
	}
	if len(payload["jti"].(string)) != 64 {
		t.Fatalf("jti should be 32 random bytes hex: %v", payload["jti"])
	}
	if _, hasAth := payload["ath"]; hasAth {
		t.Fatalf("legacy dpop_proof carries no ath: %v", payload)
	}
	if sts.headers[0]["User-Agent"] != codearts.IDEUserAgent || sts.headers[0]["Content-Type"] != "application/x-www-form-urlencoded" {
		t.Fatalf("headers: %v", sts.headers[0])
	}
	form := sts.forms[0]
	for _, want := range []string{"client_id=codearts-agent", "code_verifier=verifier-1", "grant_type=refresh_token", "refresh_token=rt-old"} {
		if !strings.Contains(form, want) {
			t.Fatalf("form %q missing %q", form, want)
		}
	}
	if account.AccountID != "acct-1" {
		t.Fatalf("account id changed: %q", account.AccountID)
	}
}

// TestRefreshAccountDPoPClockSkewResyncsAndRetriesOnce pins legacy
// test_dpop_1804_clock_skew_is_retried_and_never_wipes_the_token: the host
// clock runs 65 s ahead of STS; the first proof is rejected with the STS
// Date header, which teaches the offset; the retry's iat is derived from the
// released Date (server_ts - 10), rotates credentials and never clears the
// refresh token.
func TestRefreshAccountDPoPClockSkewResyncsAndRetriesOnce(t *testing.T) {
	serverTS := 1800000000.0
	localNow := serverTS + 65.0
	dateHeader := formatHTTPDate(serverTS)
	sts := &scriptedSTS{replies: []stsReply{
		{status: 400, date: dateHeader, body: `{"error_code":"STS5.1804","error_msg":"invalid DPoP proof: 'DPoP proof issued in the future'"}`},
		{status: 200, date: dateHeader, body: `{"credentials":{"access_key_id":"AKNEW","secret_access_key":"SKNEW","security_token":"STNEW","expiration":"2027-01-01T01:00:00Z"},"refresh_token":"rotated-rt"}`},
	}}
	account := freshAccount(t, localNow)
	renewer := &codearts.Renewer{Transport: sts, Now: func() float64 { return localNow }, STSURL: "https://sts.example/token"}
	if err := renewer.RefreshAccount(account); err != nil {
		t.Fatalf("refresh after clock skew: %v", err)
	}
	if len(sts.proofs) != 2 {
		t.Fatalf("calls = %d, want 2 (one clock retry)", len(sts.proofs))
	}
	first := int64(decodeProofPayload(t, sts.proofs[0])["iat"].(float64))
	second := int64(decodeProofPayload(t, sts.proofs[1])["iat"].(float64))
	if first != int64(localNow) {
		t.Fatalf("first iat = %d, want the local clock %d", first, int64(localNow))
	}
	// Retry iat comes from the learned server clock backed off 10 s.
	if float64(second) < serverTS-codearts.DPoPBackoffSec-2 || float64(second) > serverTS-codearts.DPoPBackoffSec+2 {
		t.Fatalf("second iat = %d, want about server_ts-10 = %d", second, int64(serverTS-codearts.DPoPBackoffSec))
	}
	if account.RefreshToken != "rotated-rt" || account.AccessKey != "AKNEW" || account.RefreshRevoked || account.RefreshError != "" {
		t.Fatalf("account after resync: %+v", account)
	}
	if account.ExpiresAt != 1798765200 {
		t.Fatalf("iso expiry parsed: %v", account.ExpiresAt)
	}
	// The learned offset persists for the next refresh within this Renewer.
	if offset := renewer.ClockOffset(); offset < -66 || offset > -64 {
		t.Fatalf("learned offset = %v, want about -65", offset)
	}
}

// TestRefreshAccountNonClock1804NeverRevokesOrRetriesTwice pins that a
// non-clock DPoP complaint fails with 502 after one call, keeps the token,
// and does not mark the account revoked.
func TestRefreshAccountNonClock1804NeverRevokesOrRetriesTwice(t *testing.T) {
	now := 1800000000.0
	for _, message := range []string{
		"some other dpop complaint",
		"DPoP: invalid_refresh_token is irrelevant here",
	} {
		sts := &scriptedSTS{replies: []stsReply{{status: 400, body: `{"error_code":"STS5.1804","error_msg":"` + message + `"}`}}}
		account := freshAccount(t, now)
		renewer := &codearts.Renewer{Transport: sts, Now: func() float64 { return now }, STSURL: "https://sts.example/token"}
		err := renewer.RefreshAccount(account)
		failure, ok := err.(*codearts.RenewFailure)
		if !ok || failure.Kind != "upstream" || failure.Status != 502 {
			t.Fatalf("%s: err %#v", message, err)
		}
		if len(sts.proofs) != 1 {
			t.Fatalf("%s: calls = %d, want 1 (no clock retry)", message, len(sts.proofs))
		}
		if account.RefreshToken != "rt-old" || account.RefreshRevoked || account.RefreshError != "" {
			t.Fatalf("%s: account mutated: %+v", message, account)
		}
	}
}

// TestRefreshAccountSpentTokenMarksRevokedButKeepsTheString pins the dead
// refresh token path: Unauthorized with the envelope, RefreshRevoked=true,
// RefreshError recorded, refresh token string kept for the operator.
func TestRefreshAccountSpentTokenMarksRevokedButKeepsTheString(t *testing.T) {
	now := 1800000000.0
	sts := &scriptedSTS{replies: []stsReply{{status: 400, body: `{"error_code":"STS5.1806","error_msg":"the refresh token has been used"}`}}}
	account := freshAccount(t, now)
	renewer := &codearts.Renewer{Transport: sts, Now: func() float64 { return now }, STSURL: "https://sts.example/token"}
	err := renewer.RefreshAccount(account)
	failure, ok := err.(*codearts.RenewFailure)
	if !ok || failure.Kind != "unauthorized" || failure.Status != 401 || failure.Code != "invalid_api_key" {
		t.Fatalf("err: %#v", err)
	}
	if !account.RefreshRevoked || account.RefreshError != failure.Message {
		t.Fatalf("verdict: revoked=%v err=%q", account.RefreshRevoked, account.RefreshError)
	}
	if account.RefreshToken != "rt-old" {
		t.Fatalf("refresh token string must be kept: %q", account.RefreshToken)
	}
	if account.Renewable() {
		t.Fatal("a revoked refresh token is no longer renewable until a sign-in/enable")
	}
	if len(sts.proofs) != 1 {
		t.Fatalf("calls = %d, want 1 (a dead token is not retried)", len(sts.proofs))
	}
}

// TestRefreshAccountMissingKeyOrTokenIsUnauthorizedWithoutAnyCall pins the
// two precondition refusals.
func TestRefreshAccountMissingKeyOrTokenIsUnauthorizedWithoutAnyCall(t *testing.T) {
	sts := &scriptedSTS{replies: []stsReply{{status: 200, body: `{}`}}}
	renewer := &codearts.Renewer{Transport: sts, STSURL: "https://sts.example/token"}
	noKey := freshAccount(t, 1)
	noKey.DPoP = nil
	noKey.HasDpop = false
	if err := renewer.RefreshAccount(noKey); err == nil || err.(*codearts.RenewFailure).Kind != "unauthorized" || !strings.Contains(err.Error(), "缺少 DPoP 私钥") {
		t.Fatalf("no key: %v", err)
	}
	noRefresh := freshAccount(t, 1)
	noRefresh.RefreshToken = ""
	if err := renewer.RefreshAccount(noRefresh); err == nil || err.(*codearts.RenewFailure).Kind != "unauthorized" || !strings.Contains(err.Error(), "缺少 refresh_token") {
		t.Fatalf("no refresh: %v", err)
	}
	if len(sts.proofs) != 0 {
		t.Fatalf("precondition refusal must not call STS: %d", len(sts.proofs))
	}
	// A locked account (revoked) is not renewable, so Serve/EnsureFresh skips it.
	if noKey.Renewable() {
		t.Fatal("no DPoP key must not be renewable")
	}
}

// TestRefreshAccountTransportAndMissingCredentialShapes pins error mapping
// for a transport failure, a non-JSON 200 and a response without
// credentials.access_key_id: all upstream 502 and no account mutation.
func TestRefreshAccountTransportAndMissingCredentialShapes(t *testing.T) {
	now := 1800000000.0
	cases := []struct {
		name    string
		reply   stsReply
		wantMsg string
	}{
		{"missing access key", stsReply{status: 200, body: `{"credentials":{},"refresh_token":"r2"}`}, "codearts renew: 响应缺少 credentials.access_key_id"},
		{"not json", stsReply{status: 200, body: `<html>ok</html>`}, "codearts renew: 响应不是 JSON 对象"},
		{"http 500", stsReply{status: 500, body: `{"error_code":"OTHER","error_msg":"boom"}`}, "codearts renew: HTTP 500 OTHER boom"},
	}
	for _, tc := range cases {
		sts := &scriptedSTS{replies: []stsReply{tc.reply}}
		account := freshAccount(t, now)
		renewer := &codearts.Renewer{Transport: sts, Now: func() float64 { return now }, STSURL: "https://sts.example/token"}
		err := renewer.RefreshAccount(account)
		failure, ok := err.(*codearts.RenewFailure)
		if !ok || failure.Kind != "upstream" || failure.Status != 502 || failure.Message != tc.wantMsg {
			t.Errorf("%s: got %#v, want 502 %q", tc.name, err, tc.wantMsg)
		}
		if account.AccessKey != "AKOLD" || account.RefreshToken != "rt-old" || account.RefreshRevoked {
			t.Errorf("%s: account mutated on failure: %+v", tc.name, account)
		}
	}
	// Transport error never mutates and reads codearts renew transport: ...
	transportErr := &scriptedSTS{failTransport: true}
	account := freshAccount(t, now)
	renewer := &codearts.Renewer{Transport: transportErr, Now: func() float64 { return now }, STSURL: "https://sts.example/token"}
	err := renewer.RefreshAccount(account)
	failure, ok := err.(*codearts.RenewFailure)
	if !ok || failure.Kind != "upstream" || failure.Status != 502 || !strings.HasPrefix(failure.Message, "codearts renew transport: ") {
		t.Fatalf("transport: %#v", err)
	}
	if account.RefreshToken != "rt-old" || account.RefreshRevoked {
		t.Fatalf("transport failure mutated account: %+v", account)
	}
}

func formatHTTPDate(epoch float64) string {
	return timeUnixUTC(epoch).Format("Mon, 02 Jan 2006 15:04:05 GMT")
}
