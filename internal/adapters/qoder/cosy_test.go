package qoder_test

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/qoder"
)

// testAccount mirrors the legacy _account fixture: the fields the signing
// session consumes.
func testAccount() qoder.CosyAccount {
	return qoder.CosyAccount{
		UID:          "uid-001",
		Nickname:     "tester",
		AccessToken:  "access-123",
		RefreshToken: "refresh-123",
	}
}

// Legacy test_cosy_session_builds_wrapped_key_and_identity, ported 1:1.
func TestCosySessionBuildsWrappedKeyAndIdentity(t *testing.T) {
	session, err := qoder.NewCosySession(testAccount())
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	// cosy_key is base64 of an RSA-1024 ciphertext (128 bytes).
	wrapped, err := base64.StdEncoding.DecodeString(session.CosyKey)
	if err != nil {
		t.Fatalf("cosy_key b64: %v", err)
	}
	if len(wrapped) != 128 {
		t.Errorf("cosy_key decoded len: %d", len(wrapped))
	}
	// info decrypts with temp_key (AES-CBC, key == iv, PKCS#7).
	sealed, err := base64.StdEncoding.DecodeString(session.Info)
	if err != nil {
		t.Fatalf("info b64: %v", err)
	}
	block, err := aes.NewCipher(session.TempKey)
	if err != nil {
		t.Fatalf("aes: %v", err)
	}
	plain := make([]byte, len(sealed))
	cipher.NewCBCDecrypter(block, session.TempKey).CryptBlocks(plain, sealed)
	if len(plain) == 0 {
		t.Fatal("empty plaintext")
	}
	pad := int(plain[len(plain)-1])
	if pad == 0 || pad > 16 || pad > len(plain) {
		t.Fatalf("bad pkcs7 pad: %d", pad)
	}
	var identity map[string]any
	if err := json.Unmarshal(plain[:len(plain)-pad], &identity); err != nil {
		t.Fatalf("identity json: %v", err)
	}
	if identity["uid"] != "uid-001" {
		t.Errorf("identity uid: %v", identity["uid"])
	}
	if identity["security_oauth_token"] != "access-123" {
		t.Errorf("identity token: %v", identity["security_oauth_token"])
	}
}

// Legacy test_bearer_is_cosy_payload_signature, ported 1:1.
func TestBearerIsCosyPayloadSignature(t *testing.T) {
	session, err := qoder.NewCosySession(testAccount())
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	body := `{"probe":1}`
	rawURL := "https://api3.qoder.sh/algo/api/v2/service/pro/sse/agent_chat_generation?Encode=1"
	payloadB64, date, bearer := session.Bearer(body, rawURL)
	if !strings.HasPrefix(bearer, "Bearer COSY.") {
		t.Fatalf("bearer prefix: %s", bearer)
	}
	parts := strings.Split(bearer[len("Bearer COSY."):], ".")
	if len(parts) != 2 {
		t.Fatalf("bearer parts: %v", parts)
	}
	if parts[0] != payloadB64 {
		t.Errorf("payload: %s != %s", parts[0], payloadB64)
	}
	// The signature is md5 over the exact signed lines (path without
	// /algo, no query).
	path := "/api/v2/service/pro/sse/agent_chat_generation"
	sum := md5.Sum([]byte(strings.Join([]string{payloadB64, session.CosyKey, date, body, path}, "\n")))
	expected := hex.EncodeToString(sum[:])
	if parts[1] != expected {
		t.Errorf("sig: %s != %s", parts[1], expected)
	}
}

// Legacy test_headers_carry_cosy_set, ported 1:1.
func TestHeadersCarryCosySet(t *testing.T) {
	session, err := qoder.NewCosySession(testAccount())
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	headers := session.Headers("{}", "https://api3.qoder.sh/algo/x", "qfmodel")
	for _, key := range []string{
		"authorization", "cosy-key", "cosy-machineid",
		"cosy-machinetoken", "cosy-machinetype", "cosy-clienttype",
		"cosy-version", "x-model-key",
	} {
		if _, ok := headers[key]; !ok {
			t.Errorf("missing header %s", key)
		}
	}
	if headers["cosy-clienttype"] != "5" {
		t.Errorf("clienttype: %s", headers["cosy-clienttype"])
	}
	if headers["x-model-key"] != "qfmodel" {
		t.Errorf("x-model-key: %s", headers["x-model-key"])
	}
	if headers["x-model-source"] != "system" {
		t.Errorf("x-model-source: %s", headers["x-model-source"])
	}
}
