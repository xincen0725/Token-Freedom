package grok

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// RefreshTimeout is the legacy 30 s budget for one token exchange.
const RefreshTimeout = 30 * time.Second

// HTTPExchanger is the production TokenExchanger: POST the OAuth refresh
// form to the xAI token endpoint with content-type
// application/x-www-form-urlencoded (legacy refresh_account's httpx client,
// timeout 30 s, proxy=account exit or none).
type HTTPExchanger struct {
	// URL overrides OIDCTokenURL (tests point at a local server).
	URL string
	// Timeout bounds one round trip; zero uses RefreshTimeout.
	Timeout time.Duration
	// Proxy is an optional proxy URL for this exit.
	Proxy string
}

// Exchange performs one refresh_token grant. A transport failure returns
// (nil, err) so the caller can tell "never heard from the issuer" from a
// refusal; a non-2xx answer is returned as data (StatusCode + Body).
func (e *HTTPExchanger) Exchange(form map[string]string) (*ExchangeResult, error) {
	target := e.URL
	if target == "" {
		target = OIDCTokenURL
	}
	timeout := e.Timeout
	if timeout <= 0 {
		timeout = RefreshTimeout
	}
	// trust_env=False in the legacy client: the only proxy ever used is the
	// account's own exit, never an environment variable. A Transport with a
	// nil Proxy function ignores HTTP_PROXY and friends by construction.
	tr := &http.Transport{}
	if e.Proxy != "" {
		parsed, err := url.Parse(e.Proxy)
		if err != nil {
			return nil, err
		}
		tr.Proxy = http.ProxyURL(parsed)
	}
	client := &http.Client{Timeout: timeout, Transport: tr}
	values := url.Values{}
	for key, value := range form {
		values.Set(key, value)
	}
	request, err := http.NewRequest("POST", target, strings.NewReader(values.Encode()))
	if err != nil {
		return nil, err
	}
	request.Header.Set("content-type", "application/x-www-form-urlencoded")
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	result := &ExchangeResult{StatusCode: response.StatusCode, Body: raw}
	if response.StatusCode < 400 {
		var payload map[string]any
		if json.Unmarshal(raw, &payload) == nil {
			result.Payload = payload
		}
	}
	return result, nil
}
