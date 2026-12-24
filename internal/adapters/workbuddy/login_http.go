// Package workbuddy — P8 login-transport slice: the production HTTP round
// trip behind the login face's LoginTransport seam, plus the pool's
// one-token-refresh callback (legacy _refresh / _refresh_locked wiring).
package workbuddy

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"sort"
	"time"
)

// DefaultLoginTimeout is the login face's read budget when none is given
// (legacy workbuddy_login start_login timeout default 30 s).
const DefaultLoginTimeout = 30 * time.Second

// HTTPLoginTransport performs the real HTTP round trip: query params are
// sorted and encoded, headers applied, the body marshalled as JSON when
// non-nil. A transport failure answers status -1 with the error text; any
// HTTP status is passed through with the decoded JSON payload (nil when the
// body is not JSON).
func HTTPLoginTransport(timeout time.Duration) LoginTransport {
	if timeout <= 0 {
		timeout = DefaultLoginTimeout
	}
	client := &http.Client{Timeout: timeout}
	return func(method, target string, params map[string]string, headers map[string]string, body map[string]any) (int, any, error) {
		if len(params) > 0 {
			values := url.Values{}
			keys := make([]string, 0, len(params))
			for key := range params {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				values.Set(key, params[key])
			}
			target += "?" + values.Encode()
		}
		var reader io.Reader
		if body != nil {
			raw, err := json.Marshal(body)
			if err != nil {
				return -1, nil, err
			}
			reader = bytes.NewReader(raw)
		}
		request, err := http.NewRequest(method, target, reader)
		if err != nil {
			return -1, nil, err
		}
		names := make([]string, 0, len(headers))
		for name := range headers {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			request.Header.Set(name, headers[name])
		}
		if body != nil && request.Header.Get("Content-Type") == "" {
			request.Header.Set("Content-Type", "application/json")
		}
		response, err := client.Do(request)
		if err != nil {
			return -1, nil, err
		}
		defer response.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
		if err != nil {
			return -1, nil, err
		}
		var payload any
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &payload)
		}
		return response.StatusCode, payload, nil
	}
}

// PoolRefresh builds the pool's one-token-refresh callback: serialised per
// account through the gate (single flight, so two 401s never spend the same
// rotating refresh token twice), it re-checks the expiry, exchanges the
// refresh token and folds the outcome onto the live account.
//
// now nil reads the wall clock; transport nil makes every exchange fail as
// "传输未配置" (the account state is left alone).
func PoolRefresh(gate *RefreshGate, transport LoginTransport, now func() float64) func(*AccountFields) bool {
	if gate == nil {
		gate = NewRefreshGate()
	}
	if now == nil {
		now = func() float64 { return float64(time.Now().Unix()) }
	}
	return func(account *AccountFields) bool {
		if account == nil {
			return false
		}
		uid := account.UID
		return gate.RefreshOne(uid, account, now(), func() bool {
			outcome := RefreshToken(account.Realm, account.UID, account.Domain, account.RefreshToken, account.EnterpriseID, transport)
			return ApplyRefreshOutcome(account, outcome)
		})
	}
}
