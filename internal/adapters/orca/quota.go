// Package orca — P8 quota-pool slice: the DescribeUserBillingStatus HTTP
// face and its two transports (legacy providers/orca_native.py lines
// 2856-2960 for the cookie console path, 3068-3115 for the OAuth bearer
// fallback).
//
// Measured 2026-11-29: the console path is POST https://orcaterm.ai/cgi/api
// with {"action":"DescribeUserBillingStatus","data":{}} and the account's
// web-session cookies; the reply carries usageStats, one row per feature
// (hunyuan_ai is the AI quota; -1 means unlimited). An OAuth-only account
// has no ot_session and cannot answer it — but api.orcaterm.ai accepts the
// bearer and answers the same question. The action must ride in the body;
// in the query string the upstream ignores it.
package orca

import (
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/xincen0725/token-freedom/internal/orca2api"
)

// QuotaConsoleURL is the CGI endpoint the web session talks to.
const QuotaConsoleURL = "https://orcaterm.ai/cgi/api"

// QuotaBearerHost is the OAuth-only host that accepts a Bearer token.
const QuotaBearerHost = "https://api.orcaterm.ai/cgi/api"

// QuotaAction is the action name both transports carry, in the body.
const QuotaAction = "DescribeUserBillingStatus"

// QuotaDetailURL is where a console-only account is told to look.
const QuotaDetailURL = "https://orcaterm.ai/terminal"

// QuotaReading is the answer one quota probe produces. Available=false is
// a normal state (an OAuth-only account, a dead exit, a refusal) and
// always carries a human reason.
type QuotaReading struct {
	Available bool
	Reason    string
	// DetailURL is set when the honest answer is "look in the console".
	DetailURL string
	// Result is the shaped billing reading when Available.
	Result BillingResult
}

// QuotaPost is the transport both probes share: headers and a JSON body in,
// raw bytes out. The egress slot and the account's own connection belong to
// the caller, so this stays pure.
type QuotaPost func(url string, headers map[string]string, body map[string]any) ([]byte, error)

// cookieHeaders are the console path's headers: the web session, and the
// CSRF slot deliberately empty (the desktop sends it empty too).
func cookieHeaders(cookieHeader, seqID string) map[string]string {
	return map[string]string{
		"Cookie":       cookieHeader,
		"Content-Type": "application/json",
		"Accept":       "application/json",
		"Origin":       "https://orcaterm.ai",
		"Referer":      "https://orcaterm.ai/terminal",
		"x-referer":    "https://orcaterm.ai/terminal",
		"x-csrfcode":   "",
		"x-seqid":      seqID,
	}
}

// bearerHeaders are the OAuth path's headers: the bearer plus the product
// and referer pair the gateway wants.
func bearerHeaders(token, seqID string) map[string]string {
	return map[string]string{
		"Authorization": "Bearer " + token,
		"x-product":     "orcaterm",
		"Content-Type":  "application/json",
		"Accept":        "application/json",
		"X-SeqId":       seqID,
		"X-Referer":     "https://orcaterm.ai/terminal",
		"Origin":        "https://orcaterm.ai",
	}
}

// quotaBody is the request body both transports send.
func quotaBody() map[string]any {
	return map[string]any{"action": QuotaAction, "data": map[string]any{}}
}

// BearerQuotaURL builds the OAuth path's URL with the uin/ownerUin pair.
func BearerQuotaURL(uid string) string {
	return QuotaBearerHost + "?action=" + QuotaAction + "&uin=" + uid + "&ownerUin=" + uid
}

// QuotaFromCookieConsole asks the web-session console for the billing
// status. A dead exit and a network failure are reported, never raised: the
// caller treats a failure as "this path is unavailable".
func QuotaFromCookieConsole(account *Account, seqID string, post QuotaPost) QuotaReading {
	if !HasWebSession(account.Cookies) {
		return QuotaReading{
			Available: false,
			Reason:    "该账号只有 OAuth 令牌，额度需网页会话；请在网页端查看",
			DetailURL: QuotaDetailURL,
		}
	}
	if post == nil {
		return QuotaReading{Available: false, Reason: "出口池未配置，无法发起额度查询"}
	}
	raw, err := post(QuotaConsoleURL, cookieHeaders(account.CookieHeader(), seqID), quotaBody())
	if err != nil {
		return QuotaReading{Available: false, Reason: err.Error()}
	}
	return quotaFromRaw(raw)
}

// QuotaFromBearer asks the AI-gateway host with the account's OAuth token.
// It is never tried for the console question — the console wants uin+skey —
// but api.orcaterm.ai accepts the bearer and answers the same question.
func QuotaFromBearer(token, uid, seqID string, post QuotaPost) QuotaReading {
	if strings.TrimSpace(token) == "" {
		return QuotaReading{Available: false, Reason: "账号没有 OAuth 令牌"}
	}
	if post == nil {
		return QuotaReading{Available: false, Reason: "出口池未配置，无法发起额度查询"}
	}
	raw, err := post(BearerQuotaURL(uid), bearerHeaders(token, seqID), quotaBody())
	if err != nil {
		return QuotaReading{Available: false, Reason: err.Error()}
	}
	return quotaFromRaw(raw)
}

// QuotaFromAccount is the whole decision the adapter makes: try the bearer
// first when the account carries an OAuth token (OAuth accounts cannot use
// the console surface at all), then fall back to the cookie console, and
// only then report why neither answered.
func QuotaFromAccount(account *Account, seqID string, post QuotaPost) QuotaReading {
	token := strings.TrimSpace(account.Cookies["access_token"])
	if token != "" {
		uid := stringOfO(DecodeJWTClaims(token)["userId"])
		if reading := QuotaFromBearer(token, uid, seqID, post); reading.Available {
			return reading
		}
	}
	if !HasWebSession(account.Cookies) {
		return QuotaReading{
			Available: false,
			Reason:    "该账号只有 OAuth 令牌，额度需网页会话；请在网页端查看",
			DetailURL: QuotaDetailURL,
		}
	}
	return QuotaFromCookieConsole(account, seqID, post)
}

// quotaFromRaw peels the envelope and shapes the reading. Both wrappers,
// one shape: this route is CGI, but the same helper is used on the
// AI-gateway side, and a route that silently assumed one envelope reported
// "响应结构异常" on the other (report §13.15.1).
func quotaFromRaw(raw []byte) QuotaReading {
	var payload any
	if json.Unmarshal(raw, &payload) != nil {
		return QuotaReading{Available: false, Reason: "invalid json"}
	}
	peeled := orca2api.UnwrapEnvelope(payload)
	if !peeled.OK {
		reason := strings.Trim(strings.TrimSpace(codeText(peeled.Code)+": "+peeled.Message), ": ")
		if reason == "" {
			reason = "响应结构异常"
		}
		return QuotaReading{Available: false, Reason: reason}
	}
	result := BillingResultOf(peeled.Node)
	if !result.Available {
		return QuotaReading{Available: false, Reason: result.Reason}
	}
	return QuotaReading{Available: true, Result: result}
}

// codeText stringifies the envelope code the way the legacy f-string did:
// an int code ("40001") and a string code ("AuthFailure") both render.
func codeText(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	case float64:
		return strconv.Itoa(int(typed))
	}
	return ""
}

// DecodeJWTClaims reads a JWT payload without verifying it. Kept here
// because the bearer quota path needs userId out of the token, and the
// signature is not what this asks.
func DecodeJWTClaims(token string) map[string]any {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return map[string]any{}
	}
	seg := parts[1]
	if pad := (4 - len(seg)%4) % 4; pad > 0 {
		seg += strings.Repeat("=", pad)
	}
	raw, err := base64.URLEncoding.DecodeString(seg)
	if err != nil {
		return map[string]any{}
	}
	var claims map[string]any
	if json.Unmarshal(raw, &claims) != nil {
		return map[string]any{}
	}
	return claims
}
