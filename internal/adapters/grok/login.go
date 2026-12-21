// Package grok — P7 login slice: OAuth2 authorize URL building, PKCE
// S256, and the operator paste parsing (legacy
// providers/grok_native.py lines 719-858, 885-906).
package grok

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/url"
	"strings"
)

// OAuth2 public-client constants (config.rs:380 client id, :16-29
// scopes, :152 referrer, protocol.rs:335 PKCE method). Exercised live:
// authorize -> code -> token all returned 200.
const (
	Scopes            = "openid profile email offline_access grok-cli:access api:access conversations:read conversations:write workspaces:read workspaces:write"
	LoginRedirectPort = 56121
	loginRedirectPath = "/callback"
)

// ExtractParam pulls one query parameter out of whatever the operator
// pasted: a full callback URL, a bare query string, or a raw value.
func ExtractParam(pasted, name string) string {
	text := strings.TrimSpace(pasted)
	if text == "" {
		return ""
	}
	query := ""
	switch {
	case strings.Contains(text, "://"):
		parsed, err := url.Parse(text)
		if err != nil {
			return ""
		}
		query = parsed.RawQuery
	case strings.Contains(text, "?"):
		query = text[strings.Index(text, "?")+1:]
	case strings.Contains(text, "="):
		query = text
	default:
		return ""
	}
	values, err := url.ParseQuery(query)
	if err != nil {
		return ""
	}
	rows := values[name]
	if len(rows) == 0 {
		return ""
	}
	return rows[0]
}

// ExtractCode pulls the code from a callback URL, or the raw string
// when it is one (the browser fails to connect, the code is in the
// address bar).
func ExtractCode(pasted string) string {
	if extracted := ExtractParam(pasted, "code"); extracted != "" {
		return extracted
	}
	text := strings.TrimSpace(pasted)
	if text != "" && !strings.Contains(text, "=") &&
		!strings.Contains(text, "://") && !strings.Contains(text, "?") {
		return text
	}
	return ""
}

// LoginURL builds the authorize URL. PKCE S256, public client; the
// challenge rides the URL, never the verifier.
func LoginURL(state, nonce, challenge string, port int) string {
	if port == 0 {
		port = LoginRedirectPort
	}
	redirect := fmt.Sprintf("http://127.0.0.1:%d%s", port, loginRedirectPath)
	query := url.Values{}
	query.Set("response_type", "code")
	query.Set("client_id", ClientID)
	query.Set("redirect_uri", redirect)
	query.Set("scope", Scopes)
	query.Set("code_challenge", challenge)
	query.Set("code_challenge_method", "S256")
	query.Set("state", state)
	query.Set("nonce", nonce)
	query.Set("referrer", "grok-build")
	return OIDCIssuer + "/oauth2/authorize?" + query.Encode()
}

// PKCEPair returns (verifier, challenge) for PKCE S256. The verifier
// never leaves this process.
func PKCEPair() (string, string) {
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	verifier := base64.RawURLEncoding.EncodeToString(raw)
	digest := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(digest[:])
	return verifier, challenge
}

// NewLogin builds everything needed to start a sign-in, plus what to
// keep locally.
func NewLogin(port int) map[string]string {
	verifier, challenge := PKCEPair()
	state := uuid4Hex()
	nonce := uuid4Hex()
	if port == 0 {
		port = LoginRedirectPort
	}
	return map[string]string{
		"url":          LoginURL(state, nonce, challenge, port),
		"state":        state,
		"nonce":        nonce,
		"verifier":     verifier,
		"redirect_uri": fmt.Sprintf("http://127.0.0.1:%d%s", port, loginRedirectPath),
	}
}

// CodeExchangeError is the typed failure for the token round trip.
type CodeExchangeError struct {
	Status  int
	Message string
}

func (e *CodeExchangeError) Error() string { return e.Message }

// CodeExchanger is the authorization_code seam.
type CodeExchanger interface {
	ExchangeCode(code, verifier, redirectURI string) (map[string]any, *CodeExchangeError)
}

// CodeForm factors the form body so an HTTP transport and a fake share
// it.
func CodeForm(code, verifier, redirectURI string) map[string]string {
	redirect := redirectURI
	if redirect == "" {
		redirect = fmt.Sprintf("http://127.0.0.1:%d%s", LoginRedirectPort, loginRedirectPath)
	}
	return map[string]string{
		"grant_type":    "authorization_code",
		"code":          code,
		"client_id":     ClientID,
		"code_verifier": verifier,
		"redirect_uri":  redirect,
	}
}

// SaveLogin persists a freshly authorised account and returns it. The
// caller passes the same proxy it used for the exchange so the account
// starts on a path already proven to work.
func SaveLogin(pool *Pool, payload map[string]any, proxy string) (Account, error) {
	account := AccountFromToken(payload, "")
	if account.AgentID == "" {
		// A stable per-account device id. Measured: the server does not
		// validate this at all, so it only has to be stable.
		account.AgentID = uuid4()
	}
	if proxy != "" {
		account.Proxy = proxy
	}
	if err := pool.Upsert(account); err != nil {
		return account, err
	}
	return account, nil
}

// uuid4 is the standard 36-char hyphenated form the legacy
// str(uuid.uuid4()) produces.
func uuid4() string {
	raw := make([]byte, 16)
	_, _ = rand.Read(raw)
	raw[6] = (raw[6] & 0x0F) | 0x40
	raw[8] = (raw[8] & 0x3F) | 0x80
	hexed := hexEncodeBytes(raw)
	return hexed[0:8] + "-" + hexed[8:12] + "-" + hexed[12:16] + "-" +
		hexed[16:20] + "-" + hexed[20:32]
}

func hexEncodeBytes(raw []byte) string {
	const alphabet = "0123456789abcdef"
	out := make([]byte, len(raw)*2)
	for index, value := range raw {
		out[index*2] = alphabet[value>>4]
		out[index*2+1] = alphabet[value&0x0F]
	}
	return string(out)
}
