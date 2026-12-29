// Package vibe — P6 direct client: POST /v1/chat/completions with the
// id_token bearer and the two mandatory tenant headers, framing SSE
// with the Driver (legacy VibeNativeClient._open/_events shape).
package vibe

import (
	"encoding/json"
	"reflect"
	"strings"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// tryJSONV mirrors vibe's _try_json: invalid JSON or empty body -> nil
// (the classifier then sees a non-dict payload and uses {}).
func tryJSONV(raw []byte) any {
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil
	}
	return payload
}

// reflectTypeName mirrors Python's type(exc).__name__ for Go transport
// errors, dropping the leading *url.Error wrapper so the inner cause shows.
func reflectTypeName(err error) string {
	typed := reflect.TypeOf(err)
	if typed == nil {
		return "error"
	}
	for typed.Kind() == reflect.Pointer {
		typed = typed.Elem()
	}
	name := typed.Name()
	if name == "Error" && typed.PkgPath() == "net/url" {
		if unwrapped, ok := err.(interface{ Unwrap() error }); ok {
			if inner := unwrapped.Unwrap(); inner != nil {
				return reflectTypeName(inner)
			}
		}
	}
	return name
}

// BaseURL is the A face.
const BaseURL = "https://api.mistral.ai/v1"

// UpstreamError is the shared failure envelope.
type UpstreamError = zcode.UpstreamError

// Transport is the HTTP seam.
type Transport interface {
	Do(method, url string, headers map[string]string, body []byte) (*zcode.Response, error)
}

// Client performs one direct vibe turn.
type Client struct {
	// BaseURL overrides BaseURL when set (provider.base_url in config).
	BaseURL   string
	Account   Account
	Transport Transport
	// Renewer owns this account's refresh flow. nil disables renewal: the
	// client then never spends a single-use refresh token.
	Renewer *Renewer
	// Live, when non-nil with a Renewer wired, is the shared account the
	// gateway mutates across turns; Account is then only a fallback copy.
	// Adapter tests that drive a one-shot client leave it nil and have
	// their own Account value rotated in place.
	Live *Account
}

func (c *Client) chatURL() string {
	base := c.BaseURL
	if base == "" {
		base = BaseURL
	}
	return strings.TrimRight(base, "/") + "/chat/completions"
}

// transportError is the classified shape of a transport failure: 502
// upstream_error in the gateway vocabulary, no attached decision.
func (c *Client) transportError(transportErr error) *UpstreamError {
	message := "vibe transport: " + reflectTypeName(transportErr) + ": " + transportErr.Error()
	if timeout, ok := transportErr.(interface{ Timeout() bool }); ok && timeout.Timeout() {
		message = "vibe upstream timed out (unknown): " + reflectTypeName(transportErr)
	}
	return &UpstreamError{
		Status: 502, Code: "upstream_error", Type: "upstream_error",
		Message: message, Cause: transportErr,
	}
}

// unavailableExpiry is the legacy tail of the pre-turn renewal attempt: an
// expired account that is still not serviceable names the real fix
// (re-login) instead of spending two requests to collect a 401.
func unavailableExpiry(account Account) *UpstreamError {
	label := account.Label
	if label == "" {
		uid := account.UID
		if len(uid) > 12 {
			uid = uid[:12]
		}
		label = uid
	}
	return &UpstreamError{
		Status: 401, Code: "invalid_api_key", Type: "authentication_error",
		Message: "vibe 账号令牌已过期且无法自动续期（刷新令牌被拒或无刷新令牌），需重新登录：" + label,
	}
}

// Stream builds the A-face body, sends it with the tenant headers, and
// frames the response through the shared Driver.
//
// Renewal follows legacy VibeNativeClient.stream when a Renewer is wired:
//   - an expired account (expires_at stated and within 60 s) is renewed
//     before the turn; a failed renewal is not fatal, but an account that
//     is still unserviceable afterwards raises Unauthorized naming re-login;
//   - a 401 on a renewing account is answered by one _renew and one replay
//     of the same request with the refreshed bearer; the replay's answer
//     is final (no second renewal).
func (c *Client) Stream(request contracts.CanonicalRequest, emit func(contracts.CanonicalEvent) error) *UpstreamError {
	body := BuildBody(request, nil)
	payload, err := json.Marshal(body)
	if err != nil {
		return &UpstreamError{Status: 500, Code: "internal_error", Message: err.Error()}
	}
	transport := c.Transport
	if transport == nil {
		transport = &zcode.HTTPTransport{Timeout: 120 * time.Second}
	}
	account := c.Account
	if c.Renewer != nil {
		target := &c.Account
		if c.Live != nil {
			target = c.Live
		}
		account = c.Renewer.Snapshot(target)
		now := c.Renewer.now()
		if account.expiredAt(now) {
			if account.RefreshToken != "" {
				c.Renewer.Renew(target)
				account = c.Renewer.Snapshot(target)
			}
			if !account.serviceableAt(c.Renewer.now()) {
				return unavailableExpiry(account)
			}
		}
	}
	response, transportErr := transport.Do("POST", c.chatURL(), Headers(account), payload)
	if transportErr != nil {
		return c.transportError(transportErr)
	}
	if response.StatusCode == 401 && c.Renewer != nil && account.RefreshToken != "" {
		// One refresh, one replay. The replay's outcome is final: a second
		// 401 is classified below and never starts another token exchange.
		target := &c.Account
		if c.Live != nil {
			target = c.Live
		}
		// The refresh token this turn presented is what a sibling renewal
		// will have rotated away; passing it collapses concurrent 401s
		// into one exchange.
		c.Renewer.Renew(target, account.RefreshToken)
		account = c.Renewer.Snapshot(target)
		response, transportErr = transport.Do("POST", c.chatURL(), Headers(account), payload)
		if transportErr != nil {
			return c.transportError(transportErr)
		}
	}
	if response.StatusCode >= 400 {
		failure := ClassifyError(response.StatusCode, tryJSONV(response.Body), response.Headers)
		return failure.upstreamError()
	}
	driver := NewDriver()
	events := driver.Feed(string(response.Body))
	events = append(events, driver.Close()...)
	for _, event := range events {
		if err := emit(event); err != nil {
			return &UpstreamError{Status: 502, Code: "upstream_error", Message: err.Error(), Cause: err}
		}
	}
	return nil
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	return digits
}
