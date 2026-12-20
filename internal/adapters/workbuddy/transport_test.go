package workbuddy_test

import (
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
)

func intlAccount() workbuddy.Account {
	return workbuddy.Account{
		UID:         "uid-1",
		AccessToken: "tok-1",
		Domain:      "workbuddy.ai",
		Realm:       "intl",
		Enabled:     true,
	}
}

// Legacy test_headers_carry_the_desktop_identity, ported.
func TestHeadersCarryTheDesktopIdentity(t *testing.T) {
	headers := workbuddy.Headers(intlAccount(), "")
	for _, name := range []string{
		"X-Agent-Intent", "X-Agent-Purpose", "X-Agent-Type",
		"X-IDE-Name", "X-IDE-Type", "X-IDE-Version",
		"X-Product", "User-Agent", "X-Domain", "traceparent",
	} {
		if _, ok := headers[name]; !ok {
			t.Errorf("missing %s", name)
		}
	}
	if headers["X-Product"] != "SaaS" {
		t.Errorf("X-Product: %s", headers["X-Product"])
	}
	if headers["X-IDE-Version"] != workbuddy.DesktopVersionIntl {
		t.Errorf("X-IDE-Version: %s", headers["X-IDE-Version"])
	}
	if !strings.HasPrefix(headers["User-Agent"], "WorkBuddy/") {
		t.Errorf("User-Agent: %s", headers["User-Agent"])
	}
}

// Legacy test_user_id_is_sent_raw_not_encoded, ported: the product
// config declares URLEncode, but the client sends it as-is.
func TestUserIDIsSentRawNotEncoded(t *testing.T) {
	account := intlAccount()
	account.UID = "uid with space"
	headers := workbuddy.Headers(account, "")
	if headers["X-User-Id"] != "uid with space" {
		t.Errorf("X-User-Id: %s", headers["X-User-Id"])
	}
}

// Legacy test_each_turn_gets_fresh_conversation_ids, ported.
func TestEachTurnGetsFreshConversationIDs(t *testing.T) {
	first := workbuddy.Headers(intlAccount(), "")
	second := workbuddy.Headers(intlAccount(), "")
	if first["X-Conversation-ID"] == second["X-Conversation-ID"] {
		t.Error("conversation ids must differ per unnamed session")
	}
	if first["X-Conversation-Request-ID"] != first["X-Root-Request-ID"] {
		t.Error("request/root ids must agree within a turn")
	}
}

// Legacy test_a_named_session_keeps_one_conversation_id, ported.
func TestANamedSessionKeepsOneConversationID(t *testing.T) {
	account := intlAccount()
	first := workbuddy.Headers(account, "conv-1")
	second := workbuddy.Headers(account, "conv-1")
	other := workbuddy.Headers(account, "conv-2")
	if first["X-Conversation-ID"] != second["X-Conversation-ID"] {
		t.Error("same session must present the same upstream conversation")
	}
	if first["X-Conversation-ID"] == other["X-Conversation-ID"] {
		t.Error("different sessions must not collide")
	}
	if first["X-Conversation-Request-ID"] == second["X-Conversation-Request-ID"] {
		t.Error("per-turn ids must stay fresh")
	}
}

// The two measured-46 headers deliberately NOT sent: X-Device-Token
// (no device token) and acp-connection-id (no ACP transport).
func TestHeadersOmitTheTwoUnavailableFamily(t *testing.T) {
	headers := workbuddy.Headers(intlAccount(), "")
	for _, forbidden := range []string{"X-Device-Token", "acp-connection-id"} {
		for name := range headers {
			if strings.EqualFold(name, forbidden) {
				t.Errorf("%s must not be fabricated", forbidden)
			}
		}
	}
}

// The client identity trio: version, platform, and the realm-dependent
// product (international workbuddy-ai, domestic WorkBuddy).
func TestClientProductSplitsByRealm(t *testing.T) {
	headers := workbuddy.Headers(intlAccount(), "")
	if headers["X-Client-Product"] != "workbuddy-ai" {
		t.Errorf("intl product: %s", headers["X-Client-Product"])
	}
	cn := intlAccount()
	cn.Realm = "cn"
	cn.UID = "uid-cn"
	cnHeaders := workbuddy.Headers(cn, "")
	if cnHeaders["X-Client-Product"] != "WorkBuddy" {
		t.Errorf("cn product: %s", cnHeaders["X-Client-Product"])
	}
}

// The tracing carriers must agree: traceparent, b3 and X-B3-* all carry
// the same trace id.
func TestTracingCarriersAgree(t *testing.T) {
	headers := workbuddy.Headers(intlAccount(), "")
	trace := headers["X-Trace-ID"]
	if !strings.HasPrefix(headers["traceparent"], "00-"+trace+"-") {
		t.Errorf("traceparent: %s vs trace %s", headers["traceparent"], trace)
	}
	if !strings.HasPrefix(headers["b3"], trace+"-") {
		t.Errorf("b3: %s vs trace %s", headers["b3"], trace)
	}
	if headers["X-B3-TraceId"] != trace {
		t.Errorf("X-B3-TraceId: %s vs %s", headers["X-B3-TraceId"], trace)
	}
	if !strings.Contains(headers["baggage"], "codebuddy.session_id="+headers["X-Conversation-ID"]) {
		t.Errorf("baggage must pack the session id: %s", headers["baggage"])
	}
}
