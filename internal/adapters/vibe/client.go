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
}

func (c *Client) chatURL() string {
	base := c.BaseURL
	if base == "" {
		base = BaseURL
	}
	return strings.TrimRight(base, "/") + "/chat/completions"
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
	response, transportErr := transport.Do("POST", c.chatURL(), Headers(c.Account), payload)
	if transportErr != nil {
		message := "vibe transport: " + reflectTypeName(transportErr) + ": " + transportErr.Error()
		if timeout, ok := transportErr.(interface{ Timeout() bool }); ok && timeout.Timeout() {
			message = "vibe upstream timed out (unknown): " + reflectTypeName(transportErr)
		}
		return &UpstreamError{
			Status: 502, Code: "upstream_error", Type: "upstream_error",
			Message: message, Cause: transportErr,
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
