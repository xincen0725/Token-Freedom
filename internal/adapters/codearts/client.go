// Package codearts — P6 direct client: POST /api/v2/chat/completions
// with SDK-signed auth plus the business identity headers, framing SSE
// with the shared Driver (legacy CodeartsNativeClient.shape).
package codearts

import (
	"encoding/json"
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
	Account   Account
	Transport Transport
}

// Stream builds the plain OpenAI body, sends it with signed auth and
// the business identity headers, and frames the response through the
// shared Driver (business errors dressed as terminators included).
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
	sessionID := SessionIDFor(c.Account)
	identity := IdentityHeaders("", sessionID, "")
	signing := SignRequest(
		SigningAccount{
			AccessKey:     c.Account.AccessKey,
			SecretKey:     c.Account.SecretKey,
			SecurityToken: c.Account.SecurityToken,
		},
		"POST", HostIntl+ChatPath, payload, "application/json", SDKDate(time.Now()),
	)
	headers := map[string]string{}
	for key, value := range identity {
		headers[key] = value
	}
	for key, value := range signing {
		headers[key] = value
	}
	response, transportErr := transport.Do("POST", HostIntl+ChatPath, headers, payload)
	if transportErr != nil {
		return &UpstreamError{
			Status: 502, Code: "upstream_error", Type: "upstream_error",
			Message:   "codearts transport error: " + transportErr.Error(),
			Retryable: true, Cause: transportErr,
		}
	}
	if response.StatusCode >= 400 {
		message := string(response.Body)
		if len(message) > 300 {
			message = message[:300]
		}
		return &UpstreamError{
			Status: response.StatusCode, Code: "upstream_error",
			Type: "upstream_error", Retryable: response.StatusCode >= 500,
			Message: "codearts HTTP " + toString(response.StatusCode) + ": " + message,
		}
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

func toString(value int) string {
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
