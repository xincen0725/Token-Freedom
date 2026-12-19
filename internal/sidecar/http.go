// Package sidecar: the production net/http transport.
package sidecar

import (
	"bytes"
	"io"
	"net/http"
	"time"
)

// HTTPTransport is the real round trip. The timeout matches the legacy
// httpx.Timeout(provider.timeout_seconds) — one deadline for connect,
// headers and body alike.
type HTTPTransport struct {
	Timeout time.Duration
	Client  *http.Client
}

func (t *HTTPTransport) client() *http.Client {
	if t.Client != nil {
		return t.Client
	}
	return &http.Client{Timeout: t.Timeout}
}

// Do performs one round trip.
func (t *HTTPTransport) Do(method, url string, headers map[string]string, body []byte) (*Response, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		return nil, err
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	raw, err := t.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer raw.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(raw.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	out := &Response{
		StatusCode: raw.StatusCode,
		Headers:    map[string]string{},
		Body:       payload,
	}
	for name, values := range raw.Header {
		if len(values) > 0 {
			out.Headers[http.CanonicalHeaderKey(name)] = values[0]
		}
	}
	return out, nil
}
