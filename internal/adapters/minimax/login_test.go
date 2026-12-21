package minimax_test

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/minimax"
)

// The signature formula stays pinned byte-for-byte: both digests are
// recomputed with the same inputs the legacy function gets.
func TestSignHeadersMatchTheCapturedFormula(t *testing.T) {
	path := "/mavis/api/v1/models"
	body := "{}"
	nowMs := int64(1766000000123)
	headers := minimax.SignHeaders(path, body, nowMs)

	second := nowMs / 1000
	inner := md5.Sum([]byte(itoa(nowMs)))
	expectedYY := md5.Sum([]byte(
		quoteAll(path) + "_" + body + hex.EncodeToString(inner[:]) + "ooui",
	))
	if headers["yy"] != hex.EncodeToString(expectedYY[:]) {
		t.Errorf("yy: %s vs %s", headers["yy"], hex.EncodeToString(expectedYY[:]))
	}
	if headers["x-timestamp"] != itoa(second) {
		t.Errorf("x-timestamp: %s", headers["x-timestamp"])
	}
	stamp := md5.Sum([]byte(itoa(second) + "I*7Cf%WZ#S&%1RlZJ&C2"))
	if headers["x-signature"] != hex.EncodeToString(stamp[:]) {
		t.Errorf("x-signature: %s vs %s", headers["x-signature"], hex.EncodeToString(stamp[:]))
	}
}

func itoa(value int64) string {
	if value == 0 {
		return "0"
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	return digits
}

// quoteAll mirrors urllib.parse.quote(text, safe="").
func quoteAll(text string) string {
	const upper = "0123456789ABCDEF"
	out := make([]byte, 0, len(text)*3)
	for index := 0; index < len(text); index++ {
		ch := text[index]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') ||
			(ch >= '0' && ch <= '9') || ch == '_' || ch == '.' ||
			ch == '-' || ch == '~' {
			out = append(out, ch)
			continue
		}
		out = append(out, '%', upper[ch>>4], upper[ch&0x0F])
	}
	return string(out)
}

// GET and POST do not share the body sentinel: the wrong one yields 400
// invalid signature before authentication is attempted.
func TestBodySentinelsSplitByMethod(t *testing.T) {
	if minimax.EmptyBody == "" || minimax.EmptyPostBody != "" {
		t.Error("GET signs {}, POST with no body signs empty string")
	}
	// The two must produce different digests for the same path.
	getSig := minimax.SignHeaders("/mavis/api/v1/models", minimax.EmptyBody, 1766000000123)
	postSig := minimax.SignHeaders("/mavis/api/v1/models", minimax.EmptyPostBody, 1766000000123)
	if getSig["yy"] == postSig["yy"] {
		t.Error("sentinels must not collapse into one digest")
	}
}

// Legacy: yy covers path + query + body, so it changes when any of the
// three move.
func TestYYCoversPathQueryAndBody(t *testing.T) {
	base := minimax.SignHeaders("/mavis/api/v1/models?x=1", "{}", 1766000000123)
	otherPath := minimax.SignHeaders("/mavis/api/v1/models?x=2", "{}", 1766000000123)
	if base["yy"] == otherPath["yy"] {
		t.Error("yy must change with the query")
	}
	otherBody := minimax.SignHeaders("/mavis/api/v1/models?x=1", `{"a":1}`, 1766000000123)
	if base["yy"] == otherBody["yy"] {
		t.Error("yy must change with the body")
	}
}

// Legacy test_headers_never_carry_hardware_fingerprint_fields: the
// clustering keys belong to diagnostics, never the chat request.
func TestHeadersNeverCarryHardwareFingerprintFields(t *testing.T) {
	headers := minimax.Headers(minimax.Account{UID: "u", AccessToken: "t"}, "mvs_s", "turn-1")
	blob := strings.ToLower(jsonView(headers))
	for _, field := range []string{"cpu_arch", "cpu_model", "manufacturer", "device_memory", "cpu_core_num"} {
		if strings.Contains(blob, field) {
			t.Errorf("%q must not ride the chat request", field)
		}
	}
}

func jsonView(value any) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

// ApplyTokenResponse keeps the current refresh token when the response
// omits one — dropping it would strand the account.
func TestApplyTokenResponseKeepsRotatedOnly(t *testing.T) {
	account := &minimax.Account{
		AccessToken: "old-at", RefreshToken: "old-rt", ExpiresAt: 1,
	}
	minimax.ApplyTokenResponse(account, map[string]any{
		"access_token": "new-at", "expires_in": 72000,
	}, 1000)
	if account.AccessToken != "new-at" {
		t.Errorf("access: %s", account.AccessToken)
	}
	if account.RefreshToken != "old-rt" {
		t.Errorf("refresh must survive a partial response: %s", account.RefreshToken)
	}
	if account.ExpiresAt != 1000+72000 {
		t.Errorf("expiry: %v", account.ExpiresAt)
	}
	minimax.ApplyTokenResponse(account, map[string]any{
		"refresh_token": "new-rt", "expires_in": nil,
	}, 2000)
	if account.RefreshToken != "new-rt" {
		t.Errorf("rotated: %s", account.RefreshToken)
	}
	if account.ExpiresAt != 2000+43200 {
		t.Errorf("expiry default: %v", account.ExpiresAt)
	}
}

// PKCE: the verifier must survive to the poll and never equal the
// challenge.
func TestMakePKCE(t *testing.T) {
	verifier, challenge := minimax.MakePKCE()
	if verifier == "" || challenge == "" {
		t.Fatal("empty pair")
	}
	if verifier == challenge {
		t.Error("verifier and challenge must differ")
	}
	if strings.Contains(challenge, "=") {
		t.Error("challenge must be unpadded urlsafe")
	}
}
