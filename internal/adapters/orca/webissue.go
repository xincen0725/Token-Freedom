// Package orca — P7 web-session fallback slice: minting a two-hour
// access token from the operator's browser session when the refresh
// grant is dead (legacy providers/orca_login.py lines 24-104).
package orca

import (
	"encoding/json"
	"fmt"
	"strings"
)

// WebIssueAPIURL is the cgi/api endpoint.
const WebIssueAPIURL = "https://orcaterm.ai/cgi/api"

// WebIssueUserAgent is the browser UA the web session expects.
const WebIssueUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) " +
	"AppleWebKit/537.36 (KHTML, like Gecko) Chrome/152.0.0.0 Safari/537.36"

// HasWebSession: the fallback needs an __Secure-ot_session or ot_session
// cookie.
func HasWebSession(cookies map[string]string) bool {
	return cookies["__Secure-ot_session"] != "" || cookies["ot_session"] != ""
}

// WebIssuedToken is one minted fallback token.
type WebIssuedToken struct {
	Token   string
	Expires int
}

// IssueAccessTokenFromWebSession mints one access token from the web
// session: POST cgi/api with action=OAuthIssueAccessToken. It does not
// return a refresh token and does not extend the grant — it buys two
// hours, enough to keep the account serving while the operator
// re-authorises.
//
// The post function is injected; the protocol rules here are pure.
func IssueAccessTokenFromWebSession(cookies map[string]string, seqID string, post func(url string, headers map[string]string, body map[string]any) ([]byte, error)) (*WebIssuedToken, error) {
	if !HasWebSession(cookies) {
		return nil, fmt.Errorf("账号没有网页会话（ot_session），无法使用备用续期")
	}
	parts := []string{}
	for key, value := range cookies {
		if value != "" {
			parts = append(parts, key+"="+value)
		}
	}
	headers := map[string]string{
		"Cookie":       strings.Join(parts, "; "),
		"Content-Type": "application/json",
		"Accept":       "application/json",
		"Origin":       "https://orcaterm.ai",
		"Referer":      "https://orcaterm.ai/terminal",
		"x-referer":    "https://orcaterm.ai/terminal",
		"x-csrfcode":   "",
		"x-seqid":      seqID,
		"User-Agent":   WebIssueUserAgent,
	}
	raw, err := post(WebIssueAPIURL, headers, map[string]any{"action": "OAuthIssueAccessToken", "data": map[string]any{}})
	if err != nil {
		return nil, err
	}
	return ParseWebIssueToken(raw)
}

// ParseWebIssueToken extracts AccessToken/ExpiresIn out of
// {data:{Response:{...}}}, checking the envelope Code.
func ParseWebIssueToken(raw []byte) (*WebIssuedToken, error) {
	var payload map[string]any
	if json.Unmarshal(raw, &payload) != nil {
		return nil, fmt.Errorf("invalid json")
	}
	node := map[string]any{}
	if data, ok := payload["data"].(map[string]any); ok {
		if response, ok := data["Response"].(map[string]any); ok {
			node = response
		}
	}
	code := intOfO(node["Code"])
	if code != 0 {
		message := stringOfO(node["Message"])
		return nil, fmt.Errorf("%d: %s", code, strings.TrimSpace(message))
	}
	token := strings.TrimSpace(stringOfO(node["AccessToken"]))
	if token == "" {
		return nil, fmt.Errorf("响应里没有 AccessToken")
	}
	return &WebIssuedToken{Token: token, Expires: intOfO(node["ExpiresIn"])}, nil
}

func stringOfO(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

func intOfO(value any) int {
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case int:
		return typed
	case string:
		var out int
		for _, r := range typed {
			if r < '0' || r > '9' {
				break
			}
			out = out*10 + int(r-'0')
		}
		return out
	}
	return 0
}
