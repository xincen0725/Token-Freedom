package kiro_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/kiro"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

func testAccount(mutate func(*kiro.Account)) *kiro.Account {
	account := &kiro.Account{
		UID:        "u-1",
		Token:      "tok",
		ProfileARN: "arn:aws:profile:us-east-1:123456789012:abc",
		Region:     "us-east-1",
		Enabled:    true,
	}
	if mutate != nil {
		mutate(account)
	}
	return account
}

// Helper to build a canonical request.
func request(model string, messages ...contracts.Message) *contracts.CanonicalRequest {
	return &contracts.CanonicalRequest{Model: model, Messages: messages}
}

func userMessage(text string) contracts.Message {
	return contracts.Message{Role: contracts.RoleUser, Content: &text}
}

func systemMessage(text string) contracts.Message {
	return contracts.Message{Role: contracts.RoleSystem, Content: &text}
}

// -- account model ---------------------------------------------------------

func TestLoadTokenFileReadsTheClientFields(t *testing.T) {
	rawJSON := `{"accessToken":"token","refreshToken":"refresh","profileArn":"arn:aws:profile:us-east-1:123456789012:abc","expiresAt":"2027-01-02T00:00:00Z","authMethod":"social","provider":"Google"}`
	dir := t.TempDir()
	path := filepath.Join(dir, "kiro-auth-token.json")
	os.WriteFile(path, []byte(rawJSON), 0o644)
	account := kiro.LoadTokenFile(path)
	if account == nil {
		t.Fatal("account must load")
	}
	if account.Token != "token" || account.RefreshToken != "refresh" {
		t.Errorf("account = %+v", account)
	}
	if account.ProfileARN == "" || account.AuthMethod != "social" {
		t.Errorf("fields = %+v", account)
	}
}

func TestRegionAndAWSAccountFromARN(t *testing.T) {
	if got := kiro.RegionFromARN("arn:aws:profile:us-east-1:123456789012:x"); got != "us-east-1" {
		t.Errorf("region = %q", got)
	}
	if got := kiro.AWSAccountFromARN("arn:aws:profile:us-east-1:123456789012:x"); got != "123456789012" {
		t.Errorf("aws account = %q", got)
	}
}

func TestJWTClaimWithoutSignatureVerification(t *testing.T) {
	payload, _ := json.Marshal(map[string]any{"email": "a@b.c", "sub": "sub-1"})
	encoded := encodeSegment(payload)
	token := "h." + encoded + ".s"
	if got := kiro.JWTClaim(token, "email"); got != "a@b.c" {
		t.Errorf("email = %q", got)
	}
	if got := kiro.JWTClaim("notajwt", "email"); got != "" {
		t.Errorf("garbage claim = %q", got)
	}
}

func encodeSegment(raw []byte) string {
	const table = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	out := []byte{}
	for i := 0; i < len(raw); i += 3 {
		out = append(out, table[raw[i]>>2])
		if i+1 >= len(raw) {
			out = append(out, table[(raw[i]&0x3)<<4], '=', '=')
			continue
		}
		out = append(out, table[(raw[i]&0x3)<<4|raw[i+1]>>4])
		if i+2 >= len(raw) {
			out = append(out, table[(raw[i+1]&0xf)<<2], '=')
			continue
		}
		out = append(out, table[(raw[i+1]&0xf)<<2|raw[i+2]>>6], table[raw[i+2]&0x3f])
	}
	return string(out)
}

func TestFindProfileARNRecurses(t *testing.T) {
	payload := map[string]any{
		"a": "not-an-arn",
		"b": map[string]any{"c": []any{"arn:aws:profile/ap-southeast-1/1/xyz"}},
	}
	if got := kiro.FindProfileARN(payload); got != "arn:aws:profile/ap-southeast-1/1/xyz" {
		t.Errorf("arn = %q", got)
	}
}

func TestLoadAccountsReadsADirectory(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.json"), []byte(`{"accessToken":"t1"}`), 0o644)
	os.WriteFile(filepath.Join(dir, "b.json"), []byte(`{"accessToken":"t2"}`), 0o644)
	os.WriteFile(filepath.Join(dir, "broken.json"), []byte("{bad"), 0o644)
	accounts := kiro.LoadAccounts(dir)
	if len(accounts) != 2 {
		t.Errorf("accounts = %d", len(accounts))
	}
}

// -- headers ---------------------------------------------------------------

func TestHeadersCarryTheDerivedMachineID(t *testing.T) {
	headers := kiro.Headers(testAccount(nil), "machine-1")
	if headers["x-kiro-machineid"] != "machine-1" {
		t.Errorf("machineid = %q", headers["x-kiro-machineid"])
	}
	if headers["Accept"] != kiro.Eventstream {
		t.Errorf("accept = %q", headers["Accept"])
	}
}

func TestSSOOIDCAccountOmitsTokenType(t *testing.T) {
	headers := kiro.Headers(testAccount(func(a *kiro.Account) {
		a.AuthMethod = "IdC"
		a.Provider = "BuilderId"
	}), "m")
	if _, ok := headers["x-kiro-token-type"]; ok {
		t.Error("SSO_OIDC must omit the header")
	}
	if kiro.SignInKind(testAccount(func(a *kiro.Account) {
		a.AuthMethod = "IdC"
		a.Provider = "BuilderId"
	})) != "Builder ID" {
		t.Error("BuilderId label")
	}
}

func TestSocialAccountSendsNoTokenType(t *testing.T) {
	headers := kiro.Headers(testAccount(func(a *kiro.Account) {
		a.AuthMethod = "social"
		a.Provider = "Google"
	}), "m")
	if _, ok := headers["x-kiro-token-type"]; ok {
		t.Error("social must send no token type")
	}
}

func TestExternalIDPSendsItsOwnType(t *testing.T) {
	headers := kiro.Headers(testAccount(func(a *kiro.Account) {
		a.AuthMethod = "external_idp"
		a.Provider = "ExternalIdp"
	}), "m")
	if headers["x-kiro-token-type"] != "EXTERNAL_IDP" {
		t.Errorf("token type = %q", headers["x-kiro-token-type"])
	}
}

func TestOnlySocialIsAutoRefreshable(t *testing.T) {
	if !kiro.Refreshable(testAccount(func(a *kiro.Account) {
		a.AuthMethod = "social"
		a.RefreshToken = "r"
	})) {
		t.Error("social with refresh token must be refreshable")
	}
	if kiro.Refreshable(testAccount(func(a *kiro.Account) {
		a.AuthMethod = "social"
	})) {
		t.Error("social without refresh token must not be refreshable")
	}
	if kiro.Refreshable(testAccount(func(a *kiro.Account) { a.AuthMethod = "IdC" })) {
		t.Error("IdC must not be auto-refreshable")
	}
	if kiro.Refreshable(testAccount(func(a *kiro.Account) { a.AuthMethod = "external_idp" })) {
		t.Error("external_idp must not be auto-refreshable")
	}
}

// -- body ------------------------------------------------------------------

func TestBodyCarriesProfileArnAtTopLevel(t *testing.T) {
	req := request("claude-haiku-4.5", userMessage("hi"))
	body := kiro.BuildBody(req, testAccount(nil), "")
	if !strings.HasPrefix(body["profileArn"].(string), "arn:aws:") {
		t.Errorf("profileArn = %v", body["profileArn"])
	}
}

func TestBodyPutsTheModelInTheUserMessage(t *testing.T) {
	req := request("claude-sonnet-4.5", userMessage("hi"))
	body := kiro.BuildBody(req, testAccount(nil), "")
	state := body["conversationState"].(map[string]any)
	current := state["currentMessage"].(map[string]any)["userInputMessage"].(map[string]any)
	if current["modelId"] != "claude-sonnet-4.5" ||
		current["origin"] != "AI_EDITOR" || current["content"] != "hi" {
		t.Errorf("current = %v", current)
	}
}

func TestBodyReusesTheGivenConversationID(t *testing.T) {
	req := request("claude-haiku-4.5", userMessage("hi"))
	body := kiro.BuildBody(req, testAccount(nil), "conv-9")
	state := body["conversationState"].(map[string]any)
	if state["conversationId"] != "conv-9" {
		t.Errorf("conversationId = %v", state["conversationId"])
	}
	if state["chatTriggerType"] != "MANUAL" {
		t.Errorf("trigger = %v", state["chatTriggerType"])
	}
}

func TestSystemPromptIsPrependedToTheUserTurn(t *testing.T) {
	req := request("claude-haiku-4.5", systemMessage("be terse"), userMessage("hi"))
	body := kiro.BuildBody(req, testAccount(nil), "")
	state := body["conversationState"].(map[string]any)
	current := state["currentMessage"].(map[string]any)["userInputMessage"].(map[string]any)
	content := current["content"].(string)
	if !strings.HasPrefix(content, "be terse") || !strings.HasSuffix(content, "hi") {
		t.Errorf("content = %q", content)
	}
}

func TestHistoryExcludesTheCurrentTurn(t *testing.T) {
	req := request("claude-haiku-4.5",
		userMessage("first"),
		contracts.Message{Role: contracts.RoleAssistant, Content: strPtr("reply")},
		userMessage("second"),
	)
	body := kiro.BuildBody(req, testAccount(nil), "")
	state := body["conversationState"].(map[string]any)
	history := state["history"].([]map[string]any)
	if len(history) != 2 {
		t.Errorf("history = %d", len(history))
	}
	current := state["currentMessage"].(map[string]any)["userInputMessage"].(map[string]any)
	if current["content"] != "second" {
		t.Errorf("current = %v", current["content"])
	}
}

func TestBuildBodyToolLoopKeepsResults(t *testing.T) {
	// assistant tool call + tool result + user; system must not drop the
	// toolResults context.
	toolCall := contracts.Message{
		Role:    contracts.RoleAssistant,
		Content: strPtr(""),
		ToolCalls: []contracts.ToolCall{{
			ID:       "call-1",
			Function: contracts.FunctionCall{Name: "lookup", Arguments: `{"q":"x"}`},
		}},
	}
	result := contracts.Message{Role: contracts.RoleTool, Content: strPtr("result")}
	req := request("claude-haiku-4.5", userMessage("start"), toolCall, result, userMessage("done"))
	body := kiro.BuildBody(req, testAccount(nil), "")
	state := body["conversationState"].(map[string]any)
	_ = state
	// The tool result must survive somewhere in the conversation state.
	raw, _ := json.Marshal(body)
	if !strings.Contains(string(raw), "result") {
		t.Errorf("tool result lost:\n%s", raw)
	}
	history := state["history"].([]map[string]any)
	if len(history) != 3 { // user, assistant, tool-result turn (current excluded)
		t.Errorf("history = %d", len(history))
	}
}

func strPtr(s string) *string { return &s }
