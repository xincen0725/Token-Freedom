// Package vibe — P6 direct client: POST /v1/chat/completions with the
// id_token bearer and the two mandatory tenant headers, framing SSE
// with the Driver (legacy VibeNativeClient._open/_events shape).
package vibe

import (
	"encoding/json"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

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
	Account   Account
	Transport Transport
}

// Stream builds the A-face body, sends it with the tenant headers, and
// frames the response through the shared Driver.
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
	response, transportErr := transport.Do("POST", BaseURL+"/chat/completions", Headers(c.Account), payload)
	if transportErr != nil {
		return &UpstreamError{
			Status: 502, Code: "upstream_error", Type: "upstream_error",
			Message:   "vibe transport error: " + transportErr.Error(),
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
			Message: "vibe HTTP " + itoa(response.StatusCode) + ": " + message,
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
