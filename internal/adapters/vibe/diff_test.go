package vibe_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/vibe"
)

// TestDiffAgainstLegacyVibe replays the frozen legacy outputs
// (fixtures/module5f_expected_vibe.json): expiry recovery, JWT claims,
// client-id recovery, PKCE shape, pasted-param extraction, bundle
// unwrapping, safeStorage detection and account mapping. vibe has no
// golden stream sample; this battery was constructed and run through the
// legacy implementation.
func TestDiffAgainstLegacyVibe(t *testing.T) {
	fixture := filepath.Join(vibeRepoRoot(), "fixtures", "module5f_expected_vibe.json")
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Skipf("local-only fixture absent: %v", err)
	}
	var expected struct {
		Expiry      map[string]float64        `json:"expiry"`
		Claims      map[string]map[string]any `json:"claims"`
		ClientID    map[string][]any          `json:"client_id"`
		PKCEShape   map[string]any            `json:"pkce_shape"`
		Extract     map[string]string         `json:"extract"`
		Unwrap      map[string]any            `json:"unwrap"`
		Storage     map[string]bool           `json:"storage"`
		Account     map[string]any            `json:"account"`
		AccountFlat map[string]any            `json:"account_flat"`
	}
	if err := json.Unmarshal(raw, &expected); err != nil {
		t.Fatalf("fixture decode: %v", err)
	}

	expiryJWT := jwtWithBody(`{"exp": 1750000000, "sub": "s1", "aud": "aud-a"}`)

	// expiry
	expiryCases := map[string]map[string]any{
		"explicit":     {"expires_at": 1700000000.5, "access_token": expiryJWT},
		"expiresAt":    {"expiresAt": 1700000001.0, "access_token": expiryJWT},
		"jwt_exp":      {"access_token": expiryJWT},
		"id_token_exp": {"id_token": jwtWithBody(`{"exp": 1750000007}`)},
		"neither":      {"accessToken": "short"},
	}
	for name, want := range expected.Expiry {
		if got := vibe.ExpiresAt(expiryCases[name]); got != want {
			t.Errorf("expiry %s: got %v, want %v", name, got, want)
		}
	}

	// claims
	claimsJWT := jwtWithBody(`{"sub": "subject-1", "email": "a@b.c", "org_id": "org-1", "workspace_id": "ws-1", "aud": ["first-aud", "second-aud"]}`)
	if got := vibe.ClaimsOf(claimsJWT); !reflect.DeepEqual(normAny(got), normAny(expected.Claims["full"])) {
		t.Errorf("claims full:\n go: %s\npy: %s", jsonView(got), jsonView(expected.Claims["full"]))
	}
	if got := vibe.ClaimsOf("not-a-jwt"); !reflect.DeepEqual(normAny(got), normAny(expected.Claims["bad"])) {
		t.Errorf("claims bad: %v", got)
	}
	if got := vibe.ClaimsOf(jwtWithBody(`["just", "a", "list"]`)); !reflect.DeepEqual(normAny(got), normAny(expected.Claims["non_dict"])) {
		t.Errorf("claims non_dict: %v", got)
	}

	// client id
	clientCases := map[string]string{
		"known": jwtWithBody(`{"aud": "known-aud"}`),
		"list":  jwtWithBody(`{"aud": ["list-aud"]}`),
		"guess": jwtWithBody(`{"sub": "no aud"}`),
	}
	for name, wantPair := range expected.ClientID {
		aud, known := vibe.ClientIDFor(clientCases[name])
		if aud != wantPair[0] || known != wantPair[1] {
			t.Errorf("client_id %s: got (%q, %v), want (%q, %v)",
				name, aud, known, wantPair[0], wantPair[1])
		}
	}

	// pkce shape
	verifier, challenge := vibe.PKCEPair()
	charsetOK := true
	for _, r := range verifier {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' ||
			r == '-' || r == '_') {
			charsetOK = false
		}
	}
	sum := sha256.Sum256([]byte(verifier))
	wantChallenge := base64.RawURLEncoding.EncodeToString(sum[:]) == challenge
	if charsetOK != true || wantChallenge != true || len(verifier) != 64 {
		t.Errorf("pkce shape: charset=%v match=%v len=%d", charsetOK, wantChallenge, len(verifier))
	}

	// extract
	extractCases := map[string]struct{ input, kind string }{
		"full_callback": {"https://vibe.example/cb?code=CALLBACK-CODE&state=x", "code"},
		"bare_query":    {"?code=QUERY-CODE&other=1", "code"},
		"raw":           {"RAWCODE", "code"},
		"plain_param":   {"https://x/cb?code=A&state=B", "state"},
		"none":          {"https://x/cb", "code"},
	}
	for name, want := range expected.Extract {
		got := vibe.ExtractParam(extractCases[name].input, extractCases[name].kind)
		if extractCases[name].kind == "code" && name != "plain_param" && name != "none" {
			// code extraction falls back to the raw string when the param
			// is absent; the fixture used _extract_code for those rows.
			got = vibe.ExtractCode(extractCases[name].input)
		}
		if got != want {
			t.Errorf("extract %s: got %q, want %q", name, got, want)
		}
	}

	// unwrap
	unwrapCases := map[string]any{
		"bare":           map[string]any{"access_token": "t1"},
		"cli_str":        map[string]any{"version": float64(1), "entries": map[string]any{"cli-oidc:v1:tokens": `{"access_token":"t2"}`}},
		"cli_dict":       map[string]any{"version": float64(1), "entries": map[string]any{"cli-oidc:v1:tokens": map[string]any{"accessToken": "t3"}}},
		"console_export": map[string]any{"tokens": map[string]any{"access_token": "t4", "refresh_token": "r4"}},
		"junk":           "not-a-dict",
	}
	for name, want := range expected.Unwrap {
		got := vibe.Unwrap(unwrapCases[name])
		if !reflect.DeepEqual(normAny(got), normAny(want)) {
			t.Errorf("unwrap %s:\n go: %s\npy: %s", name, jsonView(got), jsonView(want))
		}
	}

	// storage
	storageCases := map[string]any{
		"ciphertext":  map[string]any{"tokens": stringsRepeat("x", 80), "version": float64(2)},
		"jwt_style":   map[string]any{"tokens": "a.b.c"},
		"flag":        map[string]any{"encrypted": true},
		"json_string": map[string]any{"tokens": `{"access_token":"t"}`},
		"plain":       map[string]any{"tokens": map[string]any{"access_token": "t"}},
	}
	for name, want := range expected.Storage {
		if got := vibe.SafeStorageBlob(storageCases[name]); got != want {
			t.Errorf("storage %s: got %v, want %v", name, got, want)
		}
	}

	// account
	claimsJWT2 := jwtWithBody(`{"sub": "subject-1", "email": "a@b.c", "org_id": "org-1", "workspace_id": "ws-1", "aud": ["first-aud", "second-aud"]}`)
	accountBundle := map[string]any{
		"id_token": claimsJWT2, "access_token": expiryJWT, "refresh_token": "r1",
		"tenant":             map[string]any{"organization_id": "tenant-org", "workspace_id": "tenant-ws"},
		"label":              "my vibe",
		"enabled":            false,
		"expires_at":         float64(1700000000),
		"egress_id":          "e1",
		"refresh_revoked":    true,
		"refresh_revoked_at": float64(1699999999),
	}
	got := vibe.AccountFromBundle(accountBundle)
	compareAccount(t, got, expected.Account, "account")

	flatBundle := map[string]any{
		"idToken": claimsJWT2, "accessToken": "flat-access", "refreshToken": "flat-refresh",
		"org_id": "flat-org", "workspace_id": "flat-ws", "email": "flat@b.c",
	}
	gotFlat := vibe.AccountFromBundle(flatBundle)
	compareAccount(t, gotFlat, expected.AccountFlat, "account_flat")
}

func compareAccount(t *testing.T, got vibe.AccountFields, wantMap map[string]any, label string) {
	t.Helper()
	want := func(key string) string {
		if value, ok := wantMap[key].(string); ok {
			return value
		}
		return ""
	}
	wantFloat := func(key string) float64 {
		if value, ok := wantMap[key].(float64); ok {
			return value
		}
		return 0
	}
	wantBool := func(key string) bool {
		if value, ok := wantMap[key].(bool); ok {
			return value
		}
		return false
	}
	if got.Subject != want("subject") {
		t.Errorf("%s subject: got %q, want %q", label, got.Subject, want("subject"))
	}
	if got.Email != want("email") {
		t.Errorf("%s email: got %q, want %q", label, got.Email, want("email"))
	}
	if got.OrgID != want("org_id") {
		t.Errorf("%s org_id: got %q, want %q", label, got.OrgID, want("org_id"))
	}
	if got.WorkspaceID != want("workspace_id") {
		t.Errorf("%s workspace_id: got %q, want %q", label, got.WorkspaceID, want("workspace_id"))
	}
	if got.AccessToken != want("access_token") {
		t.Errorf("%s access_token mismatch", label)
	}
	if label == "account" {
		if got.RefreshToken != want("refresh_token") {
			t.Errorf("account refresh_token mismatch")
		}
		if got.Label != want("label") {
			t.Errorf("account label: got %q, want %q", got.Label, want("label"))
		}
		if got.Enabled != wantBool("enabled") {
			t.Errorf("account enabled: got %v, want %v", got.Enabled, wantBool("enabled"))
		}
		if got.ExpiresAt != wantFloat("expires_at") {
			t.Errorf("account expires_at: got %v, want %v", got.ExpiresAt, wantFloat("expires_at"))
		}
		if got.EgressID != want("egress_id") {
			t.Errorf("account egress_id mismatch")
		}
		if got.RefreshRevoked != wantBool("refresh_revoked") {
			t.Errorf("account refresh_revoked mismatch")
		}
		if got.RefreshRevokedAt != wantFloat("refresh_revoked_at") {
			t.Errorf("account refresh_revoked_at: got %v, want %v", got.RefreshRevokedAt, wantFloat("refresh_revoked_at"))
		}
	}
}

func jwtWithBody(body string) string {
	head := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`))
	encoded := base64.RawURLEncoding.EncodeToString([]byte(body))
	return head + "." + encoded + ".sig"
}

func stringsRepeat(text string, count int) string {
	out := ""
	for range count {
		out += text
	}
	return out
}

func normAny(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		if len(typed) == 0 {
			return nil
		}
		out := map[string]any{}
		for key, item := range typed {
			out[key] = normAny(item)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = normAny(item)
		}
		return out
	case nil:
		return nil
	case int:
		return float64(typed)
	}
	return value
}

func jsonView(value any) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

func vibeRepoRoot() string {
	dir, err := os.Getwd()
	if err != nil {
		return "."
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "."
		}
		dir = parent
	}
}
