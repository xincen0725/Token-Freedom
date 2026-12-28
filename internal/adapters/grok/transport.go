// Package grok — P6 direct-slice addition: the fingerprint headers and
// the direct /responses client (legacy providers/grok_native.py
// _headers/_failure, lines 138-190).
package grok

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
	"github.com/xincen0725/token-freedom/internal/core/classify"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// Wire constants from the legacy adapter.
const (
	BaseURL          = "https://cli-chat-proxy.grok.com/v1"
	ClientVersion    = "1.0.20"
	ClientIdentifier = "grok-shell"
	// RETRY_AFTER_FALLBACK supplies the missing Retry-After on 429: the
	// upstream sends only x-should-retry, and without one the caller
	// retries in a tight loop against a window that is still closed.
	RetryAfterFallback = 20.0
)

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
// cap via the zcode transport.
type HTTPTransport struct {
	Timeout time.Duration
}

func (t *HTTPTransport) Do(method, url string, headers map[string]string, body []byte) (*Response, error) {
	inner := &zcode.HTTPTransport{Timeout: t.Timeout}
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
}

// Stream builds the Responses body, sends it with the fingerprint
// headers, and decodes the SSE event stream.
func (c *Client) Stream(request contracts.CanonicalRequest, emit func(contracts.CanonicalEvent) error) *UpstreamError {
	body := BuildBody(request, nil)
	payload, err := json.Marshal(body)
	if err != nil {
		return &UpstreamError{Status: 500, Code: "internal_error", Message: err.Error()}
	}
	transport := c.Transport
	if transport == nil {
		transport = &HTTPTransport{Timeout: 0}
	}
	response, transportErr := transport.Do("POST", BaseURL+"/responses", Headers(c.Account), payload)
	if transportErr != nil {
		return &UpstreamError{
			Status: 502, Code: "upstream_error", Type: "upstream_error",
			Message:   "grok transport error: " + transportErr.Error(),
			Retryable: true, Cause: transportErr,
		}
	}
	if response.StatusCode >= 400 {
		return Failure(response.StatusCode, string(response.Body))
	}
	for _, chunk := range splitGrokSSE(string(response.Body)) {
		for _, event := range EventsFromSSE(chunk) {
			if err := emit(event); err != nil {
				return &UpstreamError{Status: 502, Code: "upstream_error", Message: err.Error(), Cause: err}
			}
		}
	}
	// The terminal frame carries done; a stream that produced content but
	// no terminal still closes with a done mirroring the legacy loop.
	return nil
}

// Failure turns an upstream error response into the classified failure
// the caller sees. 429 supplies its own Retry-After because the upstream
// sends none.
func Failure(statusCode int, text string) *UpstreamError {
	decision := classify.Decide(statusCode, text, "grok", nil)
	message := text
	if len(message) > 300 {
		message = message[:300]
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
