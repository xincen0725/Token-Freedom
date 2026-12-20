// Package workbuddy — P6 direct-slice addition: the desktop client's
// full header set (legacy providers/workbuddy_native.py lines 805-824,
// 2731-2841, 4333-4341).
package workbuddy

import (
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"fmt"

	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
)

// Desktop identity constants from the legacy adapter. The upstream
// rejects a bare Authorization + X-User-Id with HTTP 400 / code 11128
// ("This call failed channel verification") — measured 2026-12-01, so
// the X-Agent-* / X-IDE-* family and the trace headers are what the
// channel check looks at.
const (
	DesktopVersionIntl = "5.11.7"
	DesktopCLIVersion  = "2.176.0"
	DesktopUAIntl      = "WorkBuddy/" + DesktopVersionIntl + " workbuddy-ai/" + DesktopVersionIntl + " CLI/" + DesktopCLIVersion

	CHATPath            = "/v2/chat/completions"
	DefaultSystemPrompt = "You are a helpful assistant."
)

// Account is the credential surface the wire path needs.
type Account struct {
	UID         string
	AccessToken string
	Domain      string
	Realm       string
	Enabled     bool
}

// clientProduct mirrors _client_product: realm-dependent —
// international is workbuddy-ai, domestic is WorkBuddy.
func clientProduct(account Account) string {
	if account.Realm == "cn" {
		return "WorkBuddy"
	}
	return "workbuddy-ai"
}

// ConversationID derives the stable conversation id from
// (account, session key): two accounts or two conversations never
// collide. No session key falls back to a fresh UUIDv4, which is what
// the client does too. Kept in the same v4 shape the legacy uuid5 feed
// produces.
func ConversationID(uid, sessionKey string) string {
	if sessionKey == "" {
		return zcode.UUIDv4()
	}
	sum := md5.Sum([]byte(uid + ":conversation:" + sessionKey))
	hexed := hex.EncodeToString(sum[:])
	hexed = hexed[:12] + "5" + hexed[13:16] + "8" + hexed[17:]
	return hexed[0:8] + "-" + hexed[8:12] + "-" + hexed[12:16] + "-" + hexed[16:20] + "-" + hexed[20:32]
}

// Headers rebuilds the desktop client's full header set for one chat
// turn: the X-Agent-*/X-IDE-* family, the client identity trio, the
// tracing triple (traceparent/b3 both agree), and OpenTelemetry
// baggage. Two of the measured 46 are deliberately NOT sent —
// X-Device-Token (the account has none) and acp-connection-id (an ACP
// transport the gateway does not run).
func Headers(account Account, sessionKey string) map[string]string {
	conversation := ConversationID(account.UID, sessionKey)
	turnID := uuidHex()
	messageID := uuidHex()
	trace := uuidHex()
	span := uuidHex()
	return map[string]string{
		"X-Agent-Intent":            "craft",
		"X-Agent-Purpose":           "conversation",
		"X-Agent-Type":              "main",
		"X-Agent-Runtime":           "local-agent",
		"X-IDE-Name":                "WorkBuddy",
		"X-IDE-Type":                "WorkBuddy",
		"X-IDE-Version":             DesktopVersionIntl,
		"X-Private-Data":            "true",
		"X-Product":                 "SaaS",
		"X-Domain":                  account.Domain,
		"User-Agent":                DesktopUAIntl,
		"X-User-Id":                 account.UID,
		"Authorization":             "Bearer " + account.AccessToken,
		"X-Client-Version":          DesktopVersionIntl,
		"X-Client-Platform":         "windows",
		"X-Client-Product":          clientProduct(account),
		"X-Requested-With":          "XMLHttpRequest",
		"X-Conversation-ID":         conversation,
		"X-Conversation-Request-ID": turnID,
		"X-Root-Request-ID":         turnID,
		"X-Conversation-Message-ID": messageID,
		"X-Request-ID":              messageID,
		"X-Trace-ID":                trace,
		"traceparent":               fmt.Sprintf("00-%s-%s-01", trace, span),
		"b3":                        fmt.Sprintf("%s-%s-1", trace, span),
		"baggage": fmt.Sprintf(
			"buddyId=,buddyName=,codebuddy.session_id=%s,codebuddy.conversation_request_id=%s",
			conversation, turnID,
		),
		"X-B3-TraceId":      trace,
		"X-B3-SpanId":       span,
		"X-B3-ParentSpanId": span,
		"X-B3-Sampled":      "1",
		"Content-Type":      "application/json; charset=utf-8",
		"Accept":            "text/event-stream",
	}
}

// uuidHex mirrors _uuid7().hex: 32 hex chars.
func uuidHex() string {
	return hexLower(randomBytes(16))
}

func hexLower(raw []byte) string {
	const alphabet = "0123456789abcdef"
	out := make([]byte, len(raw)*2)
	for index, value := range raw {
		out[index*2] = alphabet[value>>4]
		out[index*2+1] = alphabet[value&0x0F]
	}
	return string(out)
}

func randomBytes(count int) []byte {
	out := make([]byte, count)
	_, _ = rand.Read(out)
	return out
}
