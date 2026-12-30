// Package codearts — P6 direct client: POST /api/v2/chat/completions
// with SDK-signed auth plus the business identity headers, framing SSE
// with the shared Driver (legacy CodeartsNativeClient.shape).
package codearts

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// HostIntl is the international endpoint.
const HostIntl = "https://snap-access.ap-southeast-1.myhuaweicloud.com"

// ChatPath is the OpenAI-compatible kernel path.
const ChatPath = "/api/v2/chat/completions"

// UpstreamError is the shared failure envelope.
type UpstreamError = zcode.UpstreamError

// Transport is the HTTP seam.
type Transport interface {
	Do(method, url string, headers map[string]string, body []byte) (*zcode.Response, error)
}

// Client performs one direct codearts turn. The request goes out
// PLAIN: the SM4-GCM layer exists but is optional — measured, a request
// without it answers 200.
type Client struct {
	// BaseURL overrides HostIntl when set (provider.base_url in config).
	BaseURL   string
	Account   Account
	Transport Transport
	// Renewer owns this account's STS refresh flow. nil disables renewal:
	// the client then sends the credential once and classifies the answer.
	Renewer *Renewer
	// Live, when non-nil with a Renewer wired, is the shared account the
	// gateway mutates across turns; Account is then only a fallback copy.
	Live *Account
	// OnServed, when non-nil, is called after a 2xx turn that actually
	// produced a normal terminator (DONE with a finish_reason other than
	// "error" or empty) — legacy _stream_one's `served` flag, which clears
	// the credit-exhaustion ladder. The pool dispatcher binds it to
	// ClearCreditStreak; the callback receives the live target account.
	OnServed func(account *Account)
	// Seats, when non-nil, is the shared per-account concurrency table
	// (legacy self._seats). A turn occupies one seat of the account it is
	// about to send as — after any pre-turn renewal, before the HTTP
	// request — and refunds it when the turn ends (legacy _stream_one's
	// try/finally around seat.acquire()). Nil sends without a seat budget.
	Seats *Seats
	// SeatWait bounds the wait for a free seat; zero uses SeatWaitSeconds.
	SeatWait time.Duration
}

// acquireSeat occupies one concurrency seat for account, waiting up to the
// seat wait. It returns the refund on success, or the legacy PoolBusy error
// ("CodeArts 账号并发已满（2/2），请稍后重试", 429 pool_busy, Retry-After 5)
// when the whole wait passed with the budget still spent.
func (c *Client) acquireSeat(account *Account) (func(), *UpstreamError) {
	if c.Seats == nil {
		return func() {}, nil
	}
	wait := c.SeatWait
	if wait <= 0 {
		wait = time.Duration(SeatWaitSeconds * float64(time.Second))
	}
	key := account.UID()
	if key == "" {
		key = account.AccessKey
	}
	seat := c.Seats.For(key)
	if !seat.Acquire(wait) {
		return nil, PoolBusyError(SeatBusyMessage(), SeatWaitSeconds)
	}
	return seat.Release, nil
}

func (c *Client) chatURL() string {
	if c.BaseURL != "" {
		return strings.TrimRight(c.BaseURL, "/") + ChatPath
	}
	return HostIntl + ChatPath
}

// signedHeaders builds the business identity headers plus the SDK-HMAC
// signature for the given credentials and request URL.
func signedHeaders(account Account, url string, payload []byte) map[string]string {
	sessionID := SessionIDFor(account)
	identity := IdentityHeaders("", sessionID, "")
	signing := SignRequest(
		SigningAccount{
			AccessKey:     account.AccessKey,
			SecretKey:     account.SecretKey,
			SecurityToken: account.SecurityToken,
		},
		"POST", url, payload, "application/json", SDKDate(time.Now()),
	)
	headers := map[string]string{"Accept": "text/event-stream"}
	for key, value := range identity {
		headers[key] = value
	}
	for key, value := range signing {
		headers[key] = value
	}
	return headers
}

func transportFailure(transportErr error) *UpstreamError {
	return &UpstreamError{
		Status: 502, Code: "upstream_error", Type: "upstream_error",
		Message: "codearts transport: " + transportErr.Error(),
		Cause:   transportErr,
	}
}

// Stream builds the plain OpenAI body, sends it with signed auth and
// the business identity headers, and frames the response through the
// shared Driver (business errors dressed as terminators included).
//
// Error envelopes follow legacy classify_error for HTTP>=400; a 2xx
// answer is replayed through the checked generator so an empty stream
// or a silent model substitution becomes a typed failure.
//
// Renewal follows legacy CodeartsNativeClient when a Renewer is wired:
// an expired STS credential is refreshed before the turn (under the
// per-account lock), a 401 from the chat edge triggers one refresh and one
// re-signed replay of the same request, and the replay's answer is final.
// A failed pre-turn or 401 refresh surfaces its typed renew failure.
func (c *Client) Stream(request contracts.CanonicalRequest, emit func(contracts.CanonicalEvent) error) *UpstreamError {
	body := BuildBody(request, request.Model, nil, nil)
	payload, err := json.Marshal(body)
	if err != nil {
		return &UpstreamError{Status: 500, Code: "internal_error", Message: err.Error()}
	}
	transport := c.Transport
	if transport == nil {
		transport = &zcode.HTTPTransport{Timeout: 120 * time.Second}
	}
	url := c.chatURL()
	account := c.Account
	if c.Renewer != nil {
		target := &c.Account
		if c.Live != nil {
			target = c.Live
		}
		if renewedErr := c.Renewer.EnsureFresh(target); renewedErr != nil {
			if failure, ok := renewedErr.(*RenewFailure); ok {
				return failure.UpstreamError()
			}
			return &UpstreamError{Status: 502, Code: "upstream_error", Type: "upstream_error", Message: renewedErr.Error()}
		}
		account = c.Renewer.Snapshot(target)
	}
	// Concurrency budget: the upstream counts sessions by user-session-id
	// and answers TM.00001041 on the fourth. A turn waits up to the seat
	// wait for one of this account's seats, then gives up with PoolBusy;
	// the seat is refunded whenever the turn ends (legacy finally block).
	seatAccount := &c.Account
	if c.Live != nil {
		seatAccount = c.Live
	}
	release, busyErr := c.acquireSeat(seatAccount)
	if busyErr != nil {
		return busyErr
	}
	defer release()
	response, transportErr := transport.Do("POST", url, signedHeaders(account, url, payload), payload)
	if transportErr != nil {
		return transportFailure(transportErr)
	}
	if response.StatusCode == 401 && c.Renewer != nil {
		target := &c.Account
		if c.Live != nil {
			target = c.Live
		}
		if renewedErr := c.Renewer.RefreshAccount(target, account.AccessKey); renewedErr != nil {
			if failure, ok := renewedErr.(*RenewFailure); ok {
				return failure.UpstreamError()
			}
			return &UpstreamError{Status: 502, Code: "upstream_error", Type: "upstream_error", Message: renewedErr.Error()}
		}
		account = c.Renewer.Snapshot(target)
		response, transportErr = transport.Do("POST", url, signedHeaders(account, url, payload), payload)
		if transportErr != nil {
			return transportFailure(transportErr)
		}
	}
	if response.StatusCode >= 400 {
		var decoded any
		if json.Unmarshal(response.Body, &decoded) != nil {
			decoded = string(response.Body)
		}
		failure := ClassifyError(response.StatusCode, decoded)
		return failure.upstreamError()
	}
	driver := NewDriver()
	events := driver.Feed(string(response.Body))
	events = append(events, driver.Close()...)
	checked, checkErr := CheckedEvents(events, request.Model)
	served := false
	for _, event := range checked {
		if event.Type == contracts.EventTypeDone && event.FinishReason != "error" && event.FinishReason != "" {
			served = true
		}
		if err := emit(event); err != nil {
			return &UpstreamError{Status: 502, Code: "upstream_error", Type: "upstream_error", Message: err.Error(), Cause: err}
		}
	}
	if checkErr != nil {
		return &UpstreamError{
			Status: 502, Code: checkErr.Code, Type: "upstream_error", Message: checkErr.Message,
		}
	}
	if served && c.OnServed != nil {
		target := &c.Account
		if c.Live != nil {
			target = c.Live
		}
		c.OnServed(target)
	}
	return nil
}
