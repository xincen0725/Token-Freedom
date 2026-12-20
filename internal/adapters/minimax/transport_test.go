package minimax_test

import (
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/minimax"
)

// accountFixture mirrors the legacy _account fixture (en site).
func accountFixture(site string) minimax.Account {
	base := "https://agent.minimax.io"
	if site == "cn" {
		base = "https://agent.minimax.cn"
	}
	return minimax.Account{
		UID:         "u1",
		AccessToken: "mmoat_x",
		AgentBase:   base,
		Enabled:     true,
	}
}

// Legacy test_headers_carry_the_placeholder_not_a_real_key, ported.
func TestHeadersCarryThePlaceholderNotARealKey(t *testing.T) {
	headers := minimax.Headers(accountFixture("en"), "mvs_s", "turn-1")
	if headers["x-api-key"] != "sk-xxx" {
		t.Errorf("x-api-key must be the placeholder: %s", headers["x-api-key"])
	}
	if headers["authorization"] != "Bearer mmoat_x" {
		t.Errorf("authorization: %s", headers["authorization"])
	}
	if headers["anthropic-version"] != "2023-06-01" {
		t.Errorf("anthropic-version: %s", headers["anthropic-version"])
	}
	if headers["x-mavis-agent-id"] != "main" {
		t.Errorf("agent-id: %s", headers["x-mavis-agent-id"])
	}
	if headers["x-mavis-session-id"] != "mvs_s" {
		t.Errorf("session-id: %s", headers["x-mavis-session-id"])
	}
	if headers["x-mavis-turn-id"] != "turn-1" {
		t.Errorf("turn-id: %s", headers["x-mavis-turn-id"])
	}
	if headers["x-mavis-turn-phase"] != "initial" {
		t.Errorf("turn-phase: %s", headers["x-mavis-turn-phase"])
	}
}

// Legacy test_messages_url_stays_on_the_io_host, ported.
func TestMessagesURLStaysOnTheIOHost(t *testing.T) {
	url := minimax.MessagesURL(accountFixture("en"))
	if url != "https://agent.minimax.io/mavis/api/v1/llm/v1/messages" {
		t.Errorf("en url: %s", url)
	}
	cn := minimax.MessagesURL(accountFixture("cn"))
	if !strings.HasPrefix(cn, "https://agent.minimax.cn/") {
		t.Errorf("cn url: %s", cn)
	}
}

// Legacy test_a_307_is_reported_as_a_region_redirect, ported — note
// names cause and fix, not just the status.
func TestA307IsReportedAsARegionRedirect(t *testing.T) {
	note := minimax.RedirectNote(307, "https://agent.minimaxi.com/mavis/api/v1/llm/v1/messages")
	if note == "" {
		t.Fatal("307 must produce a note")
	}
	if !strings.Contains(note, "307") {
		t.Errorf("note must name the status: %s", note)
	}
	if !strings.Contains(note, "minimaxi.com") {
		t.Errorf("note must name the target: %s", note)
	}
	if !strings.Contains(note, "overseas") {
		t.Errorf("note must name the fix: %s", note)
	}
}

// Legacy test_a_200_or_400_is_left_alone, ported.
func TestA200Or400IsLeftAlone(t *testing.T) {
	if note := minimax.RedirectNote(200, ""); note != "" {
		t.Errorf("200 must have no note: %s", note)
	}
	if note := minimax.RedirectNote(400, ""); note != "" {
		t.Errorf("400 must have no note: %s", note)
	}
}

// Legacy test_redirect_note_survives_a_missing_location, ported.
func TestRedirectNoteSurvivesAMissingLocation(t *testing.T) {
	note := minimax.RedirectNote(302, "")
	if note == "" || !strings.Contains(note, "302") {
		t.Errorf("302 without location still explains: %q", note)
	}
}

// TestWorthRepeatingPinsTheClassKeyedRetryRule: 5xx/network retry,
// region_redirect and invalid_access_token never clear, 4xx stays put.
func TestWorthRepeatingPinsTheClassKeyedRetryRule(t *testing.T) {
	if !minimax.WorthRepeating("", "upstream_5xx") {
		t.Error("upstream 5xx must retry")
	}
	if !minimax.WorthRepeating("", "network") {
		t.Error("network must retry")
	}
	if minimax.WorthRepeating("region_redirect", "") {
		t.Error("region_redirect must not retry")
	}
	if minimax.WorthRepeating("invalid_access_token", "") {
		t.Error("invalid_access_token must not retry")
	}
	if minimax.WorthRepeating("", "client_error") {
		t.Error("client errors must not retry")
	}
}
