// Package grok — P6 direct-slice addition: the fingerprint headers and
// the direct /responses client (legacy providers/grok_native.py
// _headers/_failure, lines 138-190).
package grok

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
	"github.com/xincen0725/token-freedom/internal/core/classify"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/egress"
)

// Wire constants from the legacy adapter.
const (
	ClientVersion    = "1.0.20"
	ClientIdentifier = "grok-shell"
	// RETRY_AFTER_FALLBACK supplies the missing Retry-After on 429: the
	// upstream sends only x-should-retry, and without one the caller
	// retries in a tight loop against a window that is still closed.
	RetryAfterFallback = 20.0
)

// BaseURL is the CLI chat proxy base. A variable only so an in-process
// test can point it at a scripted server; production never reassigns it.
var BaseURL = "https://cli-chat-proxy.grok.com/v1"

// UpstreamError is the shared platform failure envelope (zcode alias).
type UpstreamError = zcode.UpstreamError

// Account is one Grok Build login (the fields the wire path needs).
type Account struct {
	UID            string
	AccessToken    string
	RefreshToken   string
	UserID         string
	TeamID         string
	Email          string
	Label          string
	Enabled        bool
	ExpiresAt      float64
	AgentID        string
	ModelOverride  string
	ConversationID string
	TurnIndex      *int
	EgressID       string
	Proxy          string
	// Quota snapshot plus its wall (console card).
	Quota map[string]any
	// Revocation verdict, persisted: an event the issuer told us once.
	RefreshRevoked   bool
	RefreshRevokedAt float64
	RefreshError     string
	// Rolling free-usage wall stamp, persisted so a restart does not
	// re-serve an account whose window is still spent. Not
	// refresh-related; kept beside the verdict in state.
	QuotaPausedUntil float64
	// Non-persisted single-flight bookkeeping: the last attempt stamp
	// (cooldown) and the token value that attempt spent (adopt check).
	RefreshAttemptAt float64
	RefreshTried     string
	// Per-account refresh lock: the token rotates, so a second exchange
	// holding the same value gets invalid_grant and the account is gone.
	refreshMu *refreshLock
}

type refreshLock struct{ sync.Mutex }

// refreshLockInit guards only the lazy creation of refreshMu. Without it two
// goroutines refreshing the same account each allocate their own lock and
// both enter the single-use token exchange (data race, measured with -race on
// TestTwoConcurrentRefreshesDoNotReplayTheToken).
var refreshLockInit sync.Mutex

func (a *Account) lock() *refreshLock {
	refreshLockInit.Lock()
	defer refreshLockInit.Unlock()
	if a.refreshMu == nil {
		a.refreshMu = &refreshLock{}
	}
	return a.refreshMu
}

// Headers rebuilds the cli-chat-proxy fingerprint. The token-auth value
// is the enumerated one: any other value answers InvalidArgument.
func Headers(account Account) map[string]string {
	head := map[string]string{
		"authorization":            "Bearer " + account.AccessToken,
		"content-type":             "application/json",
		"accept":                   "text/event-stream",
		"user-agent":               "grok-shell/" + ClientVersion + " grok-shell/" + ClientVersion + " (windows; x86_64)",
		"x-xai-token-auth":         "xai-grok-cli",
		"x-authenticateresponse":   "authenticate-response",
		"x-grok-client-version":    ClientVersion,
		"x-grok-client-identifier": ClientIdentifier,
		"x-grok-client-mode":       "headless",
		"x-grok-model-override":    account.ModelOverride,
		"x-grok-conv-id":           account.ConversationID,
		"x-grok-session-id":        account.ConversationID,
		"x-grok-req-id":            uuid4Hex(),
		"x-grok-agent-id":          account.AgentID,
	}
	if account.UserID != "" {
		head["x-userid"] = account.UserID
		head["x-grok-user-id"] = account.UserID
	}
	if account.TeamID != "" {
		head["x-grok-team-id"] = account.TeamID
	}
	if account.TurnIndex != nil {
		head["x-grok-turn-idx"] = itoa(*account.TurnIndex)
	}
	return head
}

func uuid4Hex() string {
	raw := make([]byte, 16)
	_, _ = rand.Read(raw)
	raw[6] = (raw[6] & 0x0F) | 0x40
	raw[8] = (raw[8] & 0x3F) | 0x80
	return hex.EncodeToString(raw)
}

// Transport is the HTTP seam.
type Transport interface {
	Do(method, url string, headers map[string]string, body []byte) (*Response, error)
}

// Response is a fully buffered upstream answer.
type Response struct {
	StatusCode int
	Headers    map[string]string
	Body       []byte
}

// HTTPTransport is the production round trip, reusing the shared read
// cap via the zcode transport. Proxy is the exit the request leaves
// through: empty dials direct and ignores HTTP_PROXY/HTTPS_PROXY from the
// environment (legacy httpx trust_env=False), a proxy URL routes the
// round trip through that exit.
type HTTPTransport struct {
	Timeout      time.Duration
	Proxy        string
	LocalAddress string
}

// Client returns the http.Client for this exit: no proxy when Proxy is
// empty (environment variables are never consulted), else the parsed proxy.
// LocalAddress, when set, is the source IP the connection leaves from.
func (t *HTTPTransport) Client() *http.Client {
	tr := &http.Transport{}
	if strings.TrimSpace(t.LocalAddress) != "" {
		if ip := net.ParseIP(strings.TrimSpace(t.LocalAddress)); ip != nil {
			dialer := &net.Dialer{LocalAddr: &net.TCPAddr{IP: ip}}
			tr.DialContext = dialer.DialContext
		}
	}
	if proxy := strings.TrimSpace(t.Proxy); proxy != "" {
		if parsed, err := url.Parse(proxy); err == nil {
			tr.Proxy = http.ProxyURL(parsed)
		}
	}
	return &http.Client{Timeout: t.Timeout, Transport: tr}
}

func (t *HTTPTransport) Do(method, url string, headers map[string]string, body []byte) (*Response, error) {
	inner := &zcode.HTTPTransport{Timeout: t.Timeout, Client: t.Client()}
	reply, err := inner.Do(method, url, headers, body)
	if err != nil {
		return nil, err
	}
	return &Response{StatusCode: reply.StatusCode, Headers: reply.Headers, Body: reply.Body}, nil
}

// Client performs one direct grok turn against the /responses backend.
type Client struct {
	Account   Account
	Transport Transport
	// Exchange enables renewal: a pre-turn refresh when the stored token is
	// expired and renewable, and one refresh after a second consecutive
	// 401. nil disables renewal (the free same-token replay still happens).
	Exchange TokenExchanger
	// Pool is the state pool a renewal adopts a sibling's rotation from and
	// the rotated account is written back to. May be nil.
	Pool *Pool
	// Now is the monotonic clock in seconds for the refresh cool-off; nil
	// uses MonoNow.
	Now func() float64
	// Persist overrides the pool write-back after a renewal attempt.
	Persist func(Account)
	// Live, when non-nil, is the account shared across turns (the gateway
	// mutates it in place on renewal); Account is then ignored.
	Live *Account
	// Egress is the process-wide exit pool (legacy self.egress). nil means no
	// pool wired: an account then leaves through its inline proxy only.
	Egress *egress.Pool
	// ProviderProxy / ProviderEgressID are the provider-level exit
	// declaration consulted last by _exit_for.
	ProviderProxy    string
	ProviderEgressID string
	// Siblings, when non-nil, lists the pool rows new accounts inherit an
	// exit from (the dispatcher's live rows). nil falls back to Pool.Accounts.
	Siblings func() []Account
}

func (c *Client) nowMono() float64 {
	if c.Now != nil {
		return c.Now()
	}
	return MonoNow()
}

func (c *Client) targetAccount() *Account {
	if c.Live != nil {
		return c.Live
	}
	return &c.Account
}

// renewQuietly runs one refresh attempt for target and writes the outcome
// back when it is worth persisting (a recorded revocation, or a rotated
// access token). It reports whether the renewal actually succeeded; every
// failure is swallowed, as in legacy _renew_quietly / renew_account.
func (c *Client) renewQuietly(target *Account) bool {
	if c.Exchange == nil {
		return false
	}
	ok := RenewQuietly(target, c.Pool, c.Exchange, c.nowMono())
	snapshot := target.Snapshot()
	if snapshot.RefreshRevoked || snapshot.AccessToken != "" {
		if c.Persist != nil {
			c.Persist(snapshot)
		} else if c.Pool != nil {
			_ = c.Pool.Upsert(snapshot)
		}
	}
	return ok
}

// view is the per-request account face the wire headers are built from.
// Legacy stream sets model_override to the requested model and
// conversation_id to the request's session (or keeps the account's own, or
// mints cid-<uuid>) before the attempts; both ride every attempt's headers.
func view(account Account, model, conversationID string) Account {
	account.ModelOverride = model
	account.ConversationID = conversationID
	return account
}

func transportError(transportErr error) *UpstreamError {
	return &UpstreamError{
		Status: 502, Code: "upstream_error", Type: "upstream_error",
		Message:   "grok transport: " + transportErr.Error(),
		Retryable: true, Cause: transportErr,
	}
}

// Stream builds the Responses body, sends it with the fingerprint headers,
// and decodes the SSE event stream.
//
// The 401 policy follows legacy GrokNativeClient.stream:
//   - an expired (300 s early margin) and renewable account is refreshed
//     before the turn; the failure is swallowed and the turn proceeds;
//   - the first 401 is replayed with the SAME token for free (a 401 means
//     no turn started upstream, while a refresh spends a single-use token);
//   - a second 401 triggers one quiet refresh, then the request is replayed
//     with the new token. When the account is not renewable or the refresh
//     failed, the turn fails as the legacy _failure(401, refresh_error or
//     "unauthorized");
//   - any other >=400 answer is classified by Failure; other outcomes are
//     decoded as SSE and emitted.
//
// Deliberate difference from legacy: when the post-renewal replay itself
// answers >=400, legacy feeds the error body to its SSE parser and yields
// nothing; here it is classified by Failure so the caller reads the truth.
func (c *Client) Stream(request contracts.CanonicalRequest, emit func(contracts.CanonicalEvent) error) *UpstreamError {
	body := BuildBody(request, nil)
	payload, err := json.Marshal(body)
	if err != nil {
		return &UpstreamError{Status: 500, Code: "internal_error", Message: err.Error()}
	}
	transport := c.Transport
	if transport == nil {
		// No injected transport: the production round trip leaves through
		// this account's exit, resolved by the same rules a renewal uses
		// (legacy self._client(account): proxy=self._exit_for(account)).
		exit := c.ResolveExit(c.targetAccount().Snapshot())
		transport = &HTTPTransport{Timeout: 0, Proxy: exit.Proxy, LocalAddress: exit.LocalAddress}
	}
	url := BaseURL + "/responses"
	target := c.targetAccount()
	account := target.Snapshot()
	conversationID := account.ConversationID
	if request.Metadata.SessionID != "" {
		conversationID = request.Metadata.SessionID
	} else if conversationID == "" {
		conversationID = "cid-" + uuid4()
	}
	if c.Exchange != nil && AccountExpired(&account) && account.Renewable() {
		c.renewQuietly(target)
	}
	send := func() (*Response, *UpstreamError) {
		head := Headers(view(target.Snapshot(), request.Model, conversationID))
		response, transportErr := transport.Do("POST", url, head, payload)
		if transportErr != nil {
			return nil, transportError(transportErr)
		}
		return response, nil
	}
	handle := func(response *Response, emit func(contracts.CanonicalEvent) error) *UpstreamError {
		if response.StatusCode >= 400 {
			return Failure(response.StatusCode, string(response.Body))
		}
		return c.emitEvents(response.Body, emit)
	}
	for attempt := 0; attempt < 2; attempt++ {
		response, upErr := send()
		if upErr != nil {
			return upErr
		}
		if response.StatusCode == 401 {
			if attempt == 0 {
				// Free same-token replay: a mangled header or a proxy
				// rewrite answers 401 too, and no turn started upstream.
				continue
			}
			renewed := false
			current := target.Snapshot()
			if c.Exchange != nil && current.Renewable() {
				renewed = c.renewQuietly(target)
			}
			if !renewed {
				message := target.Snapshot().RefreshError
				if message == "" {
					message = "unauthorized"
				}
				return Failure(401, message)
			}
			retry, retryErr := send()
			if retryErr != nil {
				return retryErr
			}
			return handle(retry, emit)
		}
		return handle(response, emit)
	}
	// Unreachable: both attempts return above.
	return &UpstreamError{Status: 502, Code: "upstream_error", Type: "upstream_error", Message: "grok stream exhausted attempts"}
}

// emitEvents drives one turn's SSE body through a fresh per-turn Driver, the
// legacy _events generator: tool-call indices are renumbered to dense
// 0-based seats keyed by the upstream output slot, blocks are framed on
// blank lines and a trailing partial block is flushed. Unlike the legacy
// generator the Driver's Close appends a fallback done marker when the
// upstream never sent completed/incomplete/failed: the gateway's renderers
// need one terminator per turn.
func (c *Client) emitEvents(raw []byte, emit func(contracts.CanonicalEvent) error) *UpstreamError {
	driver := NewDriver()
	events := driver.Feed(string(raw))
	events = append(events, driver.Close()...)
	for _, event := range events {
		if err := emit(event); err != nil {
			return &UpstreamError{Status: 502, Code: "upstream_error", Message: err.Error(), Cause: err}
		}
	}
	return nil
}

// Failure turns an upstream error response into the classified failure
// the caller sees. 429 supplies its own Retry-After because the upstream
// sends none.
func Failure(statusCode int, text string) *UpstreamError {
	decision := classify.Decide(statusCode, text, "grok", nil)
	// Legacy slices the upstream text by characters: text[:300] for the
	// message and text[:200] for the moderation detail.
	runes := []rune(text)
	message := text
	if len(runes) > 300 {
		message = string(runes[:300])
	}
	detail := message
	if decision.Code == "content_filtered" {
		// xAI's moderation refusal is a verdict on the prompt, not on the
		// credential: swapping accounts or retrying is refused identically.
		// The operator needs to read that it is the conversation text.
		extracted := classify.ExtractMessage(text)
		if extracted == "" {
			if runes := []rune(text); len(runes) > 200 {
				extracted = string(runes[:200])
			} else {
				extracted = text
			}
		}
		out := &UpstreamError{
			Status: decision.HTTPStatus, Code: decision.Code,
			Type: decision.ErrorType, Retryable: decision.Retryable,
			Message: "grok 内容审核拒绝（非密钥/账号失效）：上游安全策略拦截了本轮输入内容，" +
				"换账号或重试同样会被拒绝。请调整或删减上下文中的敏感内容。上游说明：" + extracted,
			Decision: &decision,
		}
		return out
	}
	out := &UpstreamError{
		Status: decision.HTTPStatus, Code: decision.Code,
		Type: decision.ErrorType, Retryable: decision.Retryable,
		Message:  "grok HTTP " + itoa(statusCode) + ": " + detail,
		Decision: &decision,
	}
	if statusCode == 429 {
		out.Headers = map[string]string{"Retry-After": itoa(int(RetryAfterFallback))}
	}
	return out
}

// splitGrokSSE splits a raw response into one chunk per “event:“ /
// “data:“ pair, matching events_from_sse's input granularity.
func splitGrokSSE(raw string) []string {
	chunks := []string{}
	current := ""
	for _, line := range strings.Split(raw, "\n") {
		if strings.HasPrefix(line, "event:") {
			if current != "" {
				chunks = append(chunks, current)
			}
			current = line + "\n"
			continue
		}
		if strings.HasPrefix(line, "data:") {
			current += line + "\n"
			continue
		}
		if line == "" && current != "" {
			chunks = append(chunks, current)
			current = ""
		}
	}
	if current != "" {
		chunks = append(chunks, current)
	}
	return chunks
}

func parseAny(raw []byte) any {
	var value any
	_ = json.Unmarshal(raw, &value)
	return value
}

// AuthFailure is the dead-credential gate.
func AuthFailure(statusCode int, text string) bool {
	decision := classify.Decide(statusCode, text, "grok", nil)
	return decision.ErrorClass == classify.ClassAuthExpired
}
