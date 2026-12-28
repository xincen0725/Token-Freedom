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
}

func (c *Client) chatURL() string {
	if c.BaseURL != "" {
		return strings.TrimRight(c.BaseURL, "/") + ChatPath
	}
	return HostIntl + ChatPath
}

// Stream builds the plain OpenAI body, sends it with signed auth and
// the business identity headers, and frames the response through the
// shared Driver (business errors dressed as terminators included).
//
// Error envelopes follow legacy classify_error for HTTP>=400; a 2xx
// answer is replayed through the checked generator so an empty stream
// or a silent model substitution becomes a typed failure.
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
	url := c.chatURL()
	signing := SignRequest(
		SigningAccount{
			AccessKey:     c.Account.AccessKey,
			SecretKey:     c.Account.SecretKey,
			SecurityToken: c.Account.SecurityToken,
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
	response, transportErr := transport.Do("POST", url, headers, payload)
	if transportErr != nil {
		return &UpstreamError{
			Status: 502, Code: "upstream_error", Type: "upstream_error",
			Message: "codearts transport: " + transportErr.Error(),
			Cause:   transportErr,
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
	for _, event := range checked {
		if err := emit(event); err != nil {
			return &UpstreamError{Status: 502, Code: "upstream_error", Type: "upstream_error", Message: err.Error(), Cause: err}
		}
	}
	if checkErr != nil {
		return &UpstreamError{
			Status: 502, Code: checkErr.Code, Type: "upstream_error", Message: checkErr.Message,
		}
	}
	return nil
}
