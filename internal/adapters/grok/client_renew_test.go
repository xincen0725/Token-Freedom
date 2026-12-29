package grok_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/grok"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// sseOK is a minimal successful Responses stream.
const sseOK = "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"fresh\"}\n\nevent: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n"

// exchangeFunc adapts a test closure to grok.TokenExchanger.
type exchangeFunc func(form map[string]string) (*grok.ExchangeResult, error)

func (f exchangeFunc) Exchange(form map[string]string) (*grok.ExchangeResult, error) { return f(form) }

// scriptedGrok answers successive /responses calls from replies (repeating
// the last), records each request's authorization header and optional gate.
type scriptedGrok struct {
	mu      sync.Mutex
	replies []*grok.Response
	auth    []string
	calls   int
	headers []map[string]string
	gate    func(headers map[string]string, call int) *grok.Response
}

func (s *scriptedGrok) Do(method, url string, headers map[string]string, body []byte) (*grok.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	s.auth = append(s.auth, headers["authorization"])
	copied := map[string]string{}
	for key, value := range headers {
		copied[key] = value
	}
	s.headers = append(s.headers, copied)
	if s.gate != nil {
		return s.gate(headers, s.calls), nil
	}
	index := s.calls - 1
	if index >= len(s.replies) {
		index = len(s.replies) - 1
	}
	return s.replies[index], nil
}

func okGrok(text string) *grok.Response {
	return &grok.Response{StatusCode: 200, Body: []byte(strings.Replace(sseOK, "fresh", text, 1))}
}

func grok401() *grok.Response {
	return &grok.Response{StatusCode: 401, Body: []byte(`{"error":"invalid api key"}`)}
}

func grokRequest() contracts.CanonicalRequest {
	return contracts.CanonicalRequest{
		Model: "grok-4.7", Stream: true,
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strPg("hi")}},
	}
}

func liveGrokAccount() *grok.Account {
	return &grok.Account{UID: "u1", AccessToken: "stale", RefreshToken: "rt-old", Enabled: true,
		ExpiresAt: nowSeconds() + 3600, AgentID: "agent-1"}
}

// tokenResult is a successful xAI token exchange body.
func tokenResult(access, refresh string) *grok.ExchangeResult {
	return &grok.ExchangeResult{StatusCode: 200, Payload: map[string]any{
		"access_token": access, "refresh_token": refresh, "expires_in": 3600,
	}}
}

func collectGrok(client *grok.Client) ([]contracts.CanonicalEvent, *grok.UpstreamError) {
	var events []contracts.CanonicalEvent
	err := client.Stream(grokRequest(), func(event contracts.CanonicalEvent) error {
		events = append(events, event)
		return nil
	})
	return events, err
}

func hasDelta(events []contracts.CanonicalEvent, want string) bool {
	for _, event := range events {
		if event.Type == contracts.EventTypeTextDelta && event.Delta != nil && *event.Delta == want {
			return true
		}
	}
	return false
}

func TestGrok401TwiceRenewsOnceReplaysWithFreshToken(t *testing.T) {
	upstream := &scriptedGrok{replies: []*grok.Response{grok401(), grok401(), okGrok("recovered")}}
	exchanges := 0
	client := &grok.Client{
		Live: liveGrokAccount(), Transport: upstream, Pool: grok.NewPool(""),
		Exchange: exchangeFunc(func(form map[string]string) (*grok.ExchangeResult, error) {
			exchanges++
			if form["grant_type"] != "refresh_token" || form["refresh_token"] != "rt-old" || form["client_id"] != grok.ClientID {
				t.Errorf("refresh form: %v", form)
			}
			return tokenResult("fresh-token", "rt-new"), nil
		}),
	}
	events, err := collectGrok(client)
	if err != nil {
		t.Fatalf("stream: %+v", err)
	}
	if upstream.calls != 3 || exchanges != 1 {
		t.Fatalf("upstream calls=%d exchanges=%d, want 3 and 1", upstream.calls, exchanges)
	}
	if upstream.auth[0] != "Bearer stale" || upstream.auth[1] != "Bearer stale" || upstream.auth[2] != "Bearer fresh-token" {
		t.Fatalf("bearer sequence: %v", upstream.auth)
	}
	if !hasDelta(events, "recovered") {
		t.Fatalf("events: %+v", events)
	}
	if client.Live.AccessToken != "fresh-token" || client.Live.RefreshToken != "rt-new" {
		t.Fatalf("live account not rotated: %+v", client.Live)
	}
}

func TestGrok401ThreeTimesSurfacesOnlyAfterOneRefresh(t *testing.T) {
	upstream := &scriptedGrok{replies: []*grok.Response{grok401(), grok401(), grok401()}}
	exchanges := 0
	client := &grok.Client{
		Live: liveGrokAccount(), Transport: upstream, Pool: grok.NewPool(""),
		Exchange: exchangeFunc(func(form map[string]string) (*grok.ExchangeResult, error) {
			exchanges++
			return tokenResult("fresh-token", "rt-new"), nil
		}),
	}
	events, err := collectGrok(client)
	if err == nil || err.Status != 401 || err.Code != "auth_expired" || len(events) != 0 {
		t.Fatalf("err: %+v events=%v", err, events)
	}
	if upstream.calls != 3 || exchanges != 1 {
		t.Fatalf("calls=%d exchanges=%d, want 3 and 1 (third 401 reported, not hidden)", upstream.calls, exchanges)
	}
	if err.Message != `grok HTTP 401: {"error":"invalid api key"}` {
		t.Fatalf("message: %q", err.Message)
	}
	if client.Live.AccessToken != "fresh-token" {
		t.Fatalf("fresh token must stay on the account: %+v", client.Live)
	}
}

func TestGrokSingle401IsReplayedFreeWithTheSameToken(t *testing.T) {
	upstream := &scriptedGrok{replies: []*grok.Response{grok401(), okGrok("second-try")}}
	exchanges := 0
	client := &grok.Client{
		Live: liveGrokAccount(), Transport: upstream, Pool: grok.NewPool(""),
		Exchange: exchangeFunc(func(form map[string]string) (*grok.ExchangeResult, error) {
			exchanges++
			return tokenResult("unused", "unused"), nil
		}),
	}
	events, err := collectGrok(client)
	if err != nil || !hasDelta(events, "second-try") {
		t.Fatalf("err=%+v events=%v", err, events)
	}
	if upstream.calls != 2 || exchanges != 0 {
		t.Fatalf("calls=%d exchanges=%d, want 2 and 0 (a spurious 401 costs nothing)", upstream.calls, exchanges)
	}
	if upstream.auth[1] != "Bearer stale" {
		t.Fatalf("replay must carry the same token: %v", upstream.auth)
	}
}

func TestGrokExpiredAccountRenewsBeforeTheTurn(t *testing.T) {
	upstream := &scriptedGrok{replies: []*grok.Response{okGrok("after-preturn")}}
	exchanges := 0
	live := liveGrokAccount()
	live.ExpiresAt = nowSeconds() + 120 // inside the 300 s early-invalidation margin
	client := &grok.Client{
		Live: live, Transport: upstream, Pool: grok.NewPool(""),
		Exchange: exchangeFunc(func(form map[string]string) (*grok.ExchangeResult, error) {
			exchanges++
			return tokenResult("fresh-token", "rt-new"), nil
		}),
	}
	events, err := collectGrok(client)
	if err != nil || !hasDelta(events, "after-preturn") {
		t.Fatalf("err=%+v events=%v", err, events)
	}
	if exchanges != 1 || upstream.calls != 1 || upstream.auth[0] != "Bearer fresh-token" {
		t.Fatalf("exchanges=%d calls=%d auth=%v", exchanges, upstream.calls, upstream.auth)
	}
	if live.AccessToken != "fresh-token" || live.RefreshToken != "rt-new" {
		t.Fatalf("live: %+v", live)
	}
}

func TestGrokEarlyInvalidationMarginIs300Seconds(t *testing.T) {
	now := nowSeconds()
	inside := &grok.Account{ExpiresAt: now + 120}
	if !grok.AccountExpired(inside) {
		t.Fatal("a token 120 s from death must count as expired (300 s margin)")
	}
	outside := &grok.Account{ExpiresAt: now + 900}
	if grok.AccountExpired(outside) {
		t.Fatal("a token 900 s from death is live")
	}
	timeless := &grok.Account{ExpiresAt: 0}
	if grok.AccountExpired(timeless) {
		t.Fatal("no stated expiry is never expired")
	}
}

func TestGrokFailedPreTurnRenewalIsSwallowedAndTheTurnStillRuns(t *testing.T) {
	upstream := &scriptedGrok{replies: []*grok.Response{okGrok("old-but-served")}}
	live := liveGrokAccount()
	live.ExpiresAt = nowSeconds() - 10
	client := &grok.Client{
		Live: live, Transport: upstream, Pool: grok.NewPool(""),
		Exchange: exchangeFunc(func(form map[string]string) (*grok.ExchangeResult, error) {
			return nil, errors.New("dial tcp: timeout")
		}),
	}
	events, err := collectGrok(client)
	if err != nil || !hasDelta(events, "old-but-served") {
		t.Fatalf("a failed pre-turn renewal must not fail the turn: err=%+v events=%v", err, events)
	}
	if upstream.auth[0] != "Bearer stale" {
		t.Fatalf("bearer: %v", upstream.auth)
	}
	if live.RefreshRevoked {
		t.Fatal("a transport error must never convict the account")
	}
}

func TestGrokRefreshFailureAfterSecond401UsesTheLegacyFailureEnvelope(t *testing.T) {
	cases := []struct {
		name        string
		exchange    exchangeFunc
		wantMsg     string
		wantRevoked bool
	}{
		{
			name: "terminal invalid_grant surfaces the refresh_error text",
			exchange: func(form map[string]string) (*grok.ExchangeResult, error) {
				return &grok.ExchangeResult{StatusCode: 400, Body: []byte(`{"error":"invalid_grant","error_description":"Refresh token has been revoked"}`)}, nil
			},
			wantMsg:     `grok HTTP 401: {"error":"invalid_grant","error_description":"Refresh token has been revoked"}`,
			wantRevoked: true,
		},
		{
			name: "transport error has no refresh_error so unauthorized is the fallback",
			exchange: func(form map[string]string) (*grok.ExchangeResult, error) {
				return nil, errors.New("connection reset")
			},
			wantMsg: "grok HTTP 401: unauthorized",
		},
		{
			name:     "exchange disabled falls back to unauthorized",
			exchange: nil,
			wantMsg:  "grok HTTP 401: unauthorized",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &scriptedGrok{replies: []*grok.Response{grok401(), grok401(), grok401()}}
			live := liveGrokAccount()
			client := &grok.Client{Live: live, Transport: upstream, Pool: grok.NewPool("")}
			if tc.exchange != nil {
				client.Exchange = tc.exchange
			}
			events, err := collectGrok(client)
			if err == nil || err.Status != 401 || err.Code != "auth_expired" || err.Type != "authentication_error" {
				t.Fatalf("err: %+v events=%v", err, events)
			}
			if err.Message != tc.wantMsg {
				t.Fatalf("message:\n got %q\nwant %q", err.Message, tc.wantMsg)
			}
			if err.Decision == nil || err.Decision.Action != "disable_account" {
				t.Fatalf("decision: %+v", err.Decision)
			}
			if upstream.calls != 2 {
				t.Fatalf("calls=%d: a failed refresh is not followed by a third request", upstream.calls)
			}
			if live.RefreshRevoked != tc.wantRevoked {
				t.Fatalf("revoked=%v want %v", live.RefreshRevoked, tc.wantRevoked)
			}
		})
	}
}

func TestGrokCoolOffAfterFailedRefreshRefusesLoudlyWithoutSpending(t *testing.T) {
	// First refresh attempt fails transiently (stamps the cool-off). A second
	// turn inside the 120 s window must not exchange again; with no live
	// token the cooling refusal surfaces as the legacy unauthorized.
	// Note: liveGrokAccount() is far from expiry with no RefreshAttemptAt, so
	// the first turn's two 401s reach the one allowed exchange (which fails
	// with a transport error and stamps the cool-off). The live token is not
	// expired, so a second turn's 401 pair finds the cool-off's "already
	// succeeded" branch: RenewQuietly reports true and the request is
	// replayed with the still-live token rather than spending another
	// single-use refresh token. What matters is that the exchanger is not
	// called again inside 120 s.
	nowMono := 1000.0
	upstream := &scriptedGrok{replies: []*grok.Response{grok401()}}
	exchanges := 0
	live := liveGrokAccount()
	client := &grok.Client{Live: live, Transport: upstream, Pool: grok.NewPool(""), Now: func() float64 { return nowMono },
		Exchange: exchangeFunc(func(form map[string]string) (*grok.ExchangeResult, error) {
			exchanges++
			return nil, errors.New("connection reset")
		}),
	}
	if _, err := collectGrok(client); err == nil {
		t.Fatal("expected failure")
	}
	if exchanges != 1 || upstream.calls != 2 {
		t.Fatalf("first turn: exchanges=%d calls=%d", exchanges, upstream.calls)
	}
	// Second turn inside the cool-off: no second exchange happens.
	_, err := collectGrok(client)
	if err == nil {
		t.Fatal("401 must surface")
	}
	if exchanges != 1 {
		t.Fatalf("cool-off spent another exchange: %d", exchanges)
	}
	// After the cool-off lapses (monotonic clock advances 121 s) a fresh
	// exchange is allowed again.
	nowMono += 121
	_, _ = collectGrok(client)
	if exchanges != 2 {
		t.Fatalf("after cool-off exchanges=%d, want 2", exchanges)
	}
}

func TestGrokFailedRefreshKeepsTheOldTokenAndVerdictClearsOnSuccess(t *testing.T) {
	live := liveGrokAccount()
	live.RefreshRevoked = true
	live.RefreshRevokedAt = nowSeconds() - 700 // aged out: one probe allowed
	live.RefreshError = "old error"
	exchanges := 0
	upstream := &scriptedGrok{replies: []*grok.Response{grok401(), grok401(), okGrok("healed")}}
	client := &grok.Client{Live: live, Transport: upstream, Pool: grok.NewPool(""),
		Exchange: exchangeFunc(func(form map[string]string) (*grok.ExchangeResult, error) {
			exchanges++
			return tokenResult("healed-token", "rt-new"), nil
		}),
	}
	events, err := collectGrok(client)
	if err != nil || !hasDelta(events, "healed") {
		t.Fatalf("err=%+v events=%v", err, events)
	}
	if exchanges != 1 || live.RefreshRevoked || live.RefreshRevokedAt != 0 || live.RefreshError != "" {
		t.Fatalf("probe success must clear the verdict: exchanges=%d %+v", exchanges, live)
	}
}

func TestGrokRequestHeadersRideEveryAttempt(t *testing.T) {
	upstream := &scriptedGrok{replies: []*grok.Response{grok401(), okGrok("h")}}
	request := grokRequest()
	request.Metadata.SessionID = "sess-77"
	client := &grok.Client{Live: &grok.Account{UID: "u1", AccessToken: "tok", Enabled: true}, Transport: upstream}
	if err := client.Stream(request, func(contracts.CanonicalEvent) error { return nil }); err != nil {
		t.Fatalf("stream: %+v", err)
	}
	for index, head := range upstream.headers {
		if head["x-grok-model-override"] != "grok-4.7" {
			t.Errorf("attempt %d model override: %q", index, head["x-grok-model-override"])
		}
		if head["x-grok-conv-id"] != "sess-77" || head["x-grok-session-id"] != "sess-77" {
			t.Errorf("attempt %d conversation: %q / %q", index, head["x-grok-conv-id"], head["x-grok-session-id"])
		}
		if head["x-xai-token-auth"] != "xai-grok-cli" {
			t.Errorf("attempt %d token-auth header: %q", index, head["x-xai-token-auth"])
		}
	}
	// Without a session id a cid-<uuid> is minted once and reused across
	// attempts and turns (the live account keeps it).
	upstream2 := &scriptedGrok{replies: []*grok.Response{grok401(), okGrok("h")}}
	live := &grok.Account{UID: "u1", AccessToken: "tok", Enabled: true}
	client2 := &grok.Client{Live: live, Transport: upstream2}
	if err := client2.Stream(grokRequest(), func(contracts.CanonicalEvent) error { return nil }); err != nil {
		t.Fatalf("stream 2: %+v", err)
	}
	cid := upstream2.headers[0]["x-grok-conv-id"]
	if !strings.HasPrefix(cid, "cid-") || upstream2.headers[1]["x-grok-conv-id"] != cid {
		t.Fatalf("minted conversation id: %q then %q", cid, upstream2.headers[1]["x-grok-conv-id"])
	}
	if live.ConversationID != "" {
		t.Fatalf("minted cid must not be written back to the live account (legacy keeps it per turn): %q", live.ConversationID)
	}
	// An account that already carries a conversation id keeps it when the
	// request names no session.
	upstream3 := &scriptedGrok{replies: []*grok.Response{okGrok("h")}}
	client3 := &grok.Client{Live: &grok.Account{UID: "u1", AccessToken: "tok", Enabled: true, ConversationID: "existing-cid"}, Transport: upstream3}
	if err := client3.Stream(grokRequest(), func(contracts.CanonicalEvent) error { return nil }); err != nil {
		t.Fatalf("stream 3: %+v", err)
	}
	if upstream3.headers[0]["x-grok-conv-id"] != "existing-cid" {
		t.Fatalf("existing conversation id: %q", upstream3.headers[0]["x-grok-conv-id"])
	}
}

func TestGrokPostRenewalReplayErrorIsClassifiedNotSwallowed(t *testing.T) {
	upstream := &scriptedGrok{replies: []*grok.Response{grok401(), grok401(), {StatusCode: 402, Body: []byte(`{"code":"usage_balance_exhausted","error":"balance"}`)}}}
	client := &grok.Client{Live: liveGrokAccount(), Transport: upstream, Pool: grok.NewPool(""),
		Exchange: exchangeFunc(func(form map[string]string) (*grok.ExchangeResult, error) {
			return tokenResult("fresh-token", "rt-new"), nil
		})}
	_, err := collectGrok(client)
	if err == nil || err.Status != 402 || err.Code != "quota_exhausted" {
		t.Fatalf("err: %+v", err)
	}
	if upstream.calls != 3 {
		t.Fatalf("calls=%d", upstream.calls)
	}
}

func TestGrokTransportErrorIsTheLegacyText(t *testing.T) {
	client := &grok.Client{Account: grok.Account{UID: "u1", AccessToken: "tok"},
		Transport: failingGrokTransport{err: errors.New("dial tcp: refused")}}
	_, err := collectGrok(client)
	if err == nil || err.Status != 502 || err.Code != "upstream_error" || !err.Retryable {
		t.Fatalf("err: %+v", err)
	}
	if err.Message != "grok transport: dial tcp: refused" {
		t.Fatalf("message: %q", err.Message)
	}
}

type failingGrokTransport struct{ err error }

func (f failingGrokTransport) Do(method, url string, headers map[string]string, body []byte) (*grok.Response, error) {
	return nil, f.err
}

func TestGrokFailureSlicesByRunesNotBytes(t *testing.T) {
	// 400 Chinese characters = 1200 bytes: a byte slice would cut mid-rune
	// and leave invalid UTF-8; legacy slices text[:300] as characters.
	text := strings.Repeat("错", 400)
	err := grok.Failure(500, text)
	if err.Status != 502 || err.Code != "upstream_error" {
		t.Fatalf("envelope: %+v", err)
	}
	prefix := "grok HTTP 500: "
	got := []rune(strings.TrimPrefix(err.Message, prefix))
	if len(got) != 300 {
		t.Fatalf("message runes: %d, want 300", len(got))
	}
	for _, r := range got {
		if r != '错' {
			t.Fatalf("message cut mid-rune: %q", string(r))
		}
	}
	// Moderation detail is sliced to 200 characters.
	moderation := `{"code":"permission-denied","error":"I'm sorry, I cannot help with that request. ` + strings.Repeat("拒", 300) + `"}`
	modErr := grok.Failure(403, moderation)
	if modErr.Code != "content_filtered" {
		t.Fatalf("moderation code: %s (%s)", modErr.Code, modErr.Message)
	}
	if !strings.HasSuffix(modErr.Message, "上游说明：I'm sorry, I cannot help with that request. "+strings.Repeat("拒", 300)) {
		t.Fatalf("moderation detail not sliced to 200 runes: %d runes total", len([]rune(modErr.Message)))
	}
}

func TestGrokHTTPExchangerPostsTheFormAndReadsPayload(t *testing.T) {
	var gotForm, gotContent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		gotForm = r.PostForm.Encode()
		gotContent = r.Header.Get("content-type")
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"at-x","refresh_token":"rt-x","expires_in":3600}`))
	}))
	t.Cleanup(server.Close)
	exchanger := &grok.HTTPExchanger{URL: server.URL, Timeout: 5 * time.Second}
	result, err := exchanger.Exchange(map[string]string{"grant_type": "refresh_token", "refresh_token": "rt-old", "client_id": grok.ClientID})
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	if result.StatusCode != 200 || result.Payload["access_token"] != "at-x" || result.Payload["refresh_token"] != "rt-x" {
		t.Fatalf("result: %+v", result)
	}
	if gotContent != "application/x-www-form-urlencoded" {
		t.Fatalf("content-type: %q", gotContent)
	}
	if !strings.Contains(gotForm, "grant_type=refresh_token") || !strings.Contains(gotForm, "refresh_token=rt-old") || !strings.Contains(gotForm, "client_id="+grok.ClientID) {
		t.Fatalf("form: %q", gotForm)
	}
	// A refusal is data, not a transport error.
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
	}))
	t.Cleanup(refusing.Close)
	exchanger = &grok.HTTPExchanger{URL: refusing.URL, Timeout: 5 * time.Second}
	result, err = exchanger.Exchange(map[string]string{"refresh_token": "x"})
	if err != nil || result.StatusCode != 400 || !strings.Contains(string(result.Body), "invalid_grant") {
		t.Fatalf("refusal: %+v err=%v", result, err)
	}
}

func TestGrokPoolAdoptionWorksWhenThePoolStartedEmpty(t *testing.T) {
	// Legacy _adopt_rotated_token re-reads load_accounts() unconditionally; a
	// pool object created before the sibling wrote state.json must still
	// adopt the rotated token instead of convicting the account.
	path := t.TempDir() + "/state.json"
	pool := grok.NewPool(path)
	if len(pool.Accounts()) != 0 {
		t.Fatal("missing file must be an empty pool")
	}
	writeFile(t, path, `{"accounts":{"u1":{"access_token":"fresh-at","refresh_token":"rotated-by-sibling","expires_at":9999999999,"enabled":true}}}`)
	account := &grok.Account{UID: "u1", AccessToken: "stale", RefreshToken: "old-spent"}
	calls := []string{}
	exchanger := exchangeFunc(func(form map[string]string) (*grok.ExchangeResult, error) {
		calls = append(calls, form["refresh_token"])
		if form["refresh_token"] == "old-spent" {
			return &grok.ExchangeResult{StatusCode: 400, Body: []byte(`{"error":"invalid_grant"}`)}, nil
		}
		return tokenResult("at-2", "rt-2"), nil
	})
	if _, failure := grok.RefreshAccount(account, pool, exchanger, 5000); failure != nil {
		t.Fatalf("adopted refresh should succeed: %+v", failure)
	}
	if len(calls) != 2 || calls[0] != "old-spent" || calls[1] != "rotated-by-sibling" {
		t.Fatalf("exchanged tokens: %v", calls)
	}
	if account.RefreshRevoked || account.RefreshToken != "rt-2" {
		t.Fatalf("account: %+v", account)
	}
}

func TestGrokPoolIsSafeUnderConcurrentTurnsAndPersistence(t *testing.T) {
	path := t.TempDir() + "/state.json"
	pool := grok.NewPool(path)
	if err := pool.Upsert(grok.Account{UID: "u1", AccessToken: "a", RefreshToken: "r", Enabled: true, ExpiresAt: nowSeconds() + 3600}); err != nil {
		t.Fatal(err)
	}
	live := liveGrokAccount()
	upstream := &scriptedGrok{gate: func(headers map[string]string, call int) *grok.Response {
		if headers["authorization"] == "Bearer fresh-token" {
			return okGrok("shared")
		}
		return grok401()
	}}
	exchanges := 0
	var mu sync.Mutex
	client := &grok.Client{Live: live, Transport: upstream, Pool: pool,
		Exchange: exchangeFunc(func(form map[string]string) (*grok.ExchangeResult, error) {
			mu.Lock()
			exchanges++
			mu.Unlock()
			time.Sleep(15 * time.Millisecond)
			return tokenResult("fresh-token", "rt-new"), nil
		}),
	}
	var wg sync.WaitGroup
	errs := make([]*grok.UpstreamError, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			_, errs[index] = collectGrok(client)
		}(i)
	}
	wg.Wait()
	for index, err := range errs {
		if err != nil {
			t.Fatalf("turn %d: %+v", index, err)
		}
	}
	if exchanges != 1 {
		t.Fatalf("exchanges=%d, want 1 (a burst of 401s spends one refresh token)", exchanges)
	}
	// The refreshed rotation reached the state file; a fresh pool sees it.
	rows := grok.NewPool(path).Accounts()
	if len(rows) != 1 || rows[0].AccessToken != "fresh-token" || rows[0].RefreshToken != "rt-new" {
		t.Fatalf("persisted rotation: %+v", rows)
	}
}

func TestGrokStatePathAndSaveAccountsParity(t *testing.T) {
	t.Setenv("TF_GROK_STATE", "")
	t.Setenv("APIHUB_DATA_DIR", t.TempDir())
	if got := grok.StatePath(""); !strings.HasSuffix(strings.ReplaceAll(got, "\\", "/"), "grok/state.json") {
		t.Fatalf("state path: %q", got)
	}
	if got := grok.StatePath("/x/y.json"); got != "/x/y.json" {
		t.Fatalf("explicit path: %q", got)
	}
	t.Setenv("TF_GROK_STATE", "/env/state.json")
	if got := grok.StatePath(""); got != "/env/state.json" {
		t.Fatalf("env path: %q", got)
	}
}
