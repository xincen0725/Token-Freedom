package codearts_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/codearts"
)

// TestDiffAgainstLegacyCodearts replays the frozen legacy outputs
// (fixtures/module5g_expected_codearts.json): canonical URIs, SDK dates,
// header canonicalisation, deterministic signed requests and a
// cross-language DPoP proof the Go side verifies.
func TestDiffAgainstLegacyCodearts(t *testing.T) {
	fixture := filepath.Join(codeartsRepoRoot(), "fixtures", "module5g_expected_codearts.json")
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Skipf("local-only fixture absent: %v", err)
	}
	var expected struct {
		URIs            map[string]string `json:"uris"`
		Dates           map[string]string `json:"dates"`
		Headers         map[string][]any  `json:"headers"`
		SignedNoToken   map[string]string `json:"signed_no_token"`
		SignedWithToken map[string]string `json:"signed_with_token"`
		DPoP            map[string]any    `json:"dpop"`
	}
	if err := json.Unmarshal(raw, &expected); err != nil {
		t.Fatalf("fixture decode: %v", err)
	}

	// uris
	uriCases := map[string]string{
		"plain": "/a/b/c", "deep": "/v1/users/me/profile",
		"spaces_raw": "/path with/space here", "chinese": "/目录/文件",
		"already_slash": "/already/", "root": "/",
	}
	for name, want := range expected.URIs {
		if got := codearts.CanonicalURI(uriCases[name]); got != want {
			t.Errorf("uri %s: got %q, want %q", name, got, want)
		}
	}

	// dates
	if got := codearts.SDKDate(time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)); got != expected.Dates["fixed"] {
		t.Errorf("sdk_date: got %q, want %q", got, expected.Dates["fixed"])
	}

	// headers
	headerCases := map[string]map[string]string{
		"simple":        {"Host": "host.example", "X-Sdk-Date": "20261220T120000Z"},
		"unsorted_crlf": {"Z-Last": "with\r\nfeed", "A-First": "  padded  ", "Host": "h"},
	}
	for name, want := range expected.Headers {
		block, signed := codearts.CanonicalHeaders(headerCases[name])
		if block != want[0] || signed != want[1] {
			t.Errorf("headers %s:\n go: (%q, %q)\npy: (%q, %q)",
				name, block, signed, want[0], want[1])
		}
	}

	// signed requests (deterministic stamp)
	noToken := codearts.SignRequest(
		codearts.SigningAccount{AccessKey: "AKIDEXAMPLE", SecretKey: "secret-example"},
		"POST", "https://codearts.example/v1/models",
		[]byte(`{"model":"m1"}`), "application/json", "20261220T120000Z",
	)
	compareHeaderMap(t, noToken, expected.SignedNoToken, "signed_no_token")

	withToken := codearts.SignRequest(
		codearts.SigningAccount{
			AccessKey: "AKIDEXAMPLE2", SecretKey: "secret2", SecurityToken: "temp-token",
		},
		"GET", "https://codearts.example/path/sub?q=1", nil, "", "20261220T120001Z",
	)
	compareHeaderMap(t, withToken, expected.SignedWithToken, "signed_with_token")

	// cross-language DPoP: verify the legacy-produced proof
	proof := expected.DPoP["proof"].(string)
	publicJWK, _ := expected.DPoP["public_jwk"].(map[string]any)
	if !codearts.VerifyDPoPProof(publicJWK, proof) {
		t.Fatal("legacy DPoP proof failed verification on the Go side")
	}
	// and the Go side must be able to produce its own verifiable proof.
	pair := codearts.GenerateDPoPKeypair(nil)
	if pair.PublicJWK == nil || pair.PrivateJWK == nil {
		t.Fatal("keypair generation failed")
	}
	ownProof := codearts.DPoPProof(pair, "POST", "https://codearts.example/v1/chat", 1797765419, "test-jti")
	if ownProof == "" || !codearts.VerifyDPoPProof(pair.PublicJWK, ownProof) {
		t.Fatal("Go-produced DPoP proof failed round-trip verification")
	}
}

func compareHeaderMap(t *testing.T, got, want map[string]string, label string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s header count: got %d, want %d", label, len(got), len(want))
	}
	for name, wantValue := range want {
		if got[name] != wantValue {
			t.Errorf("%s %s: got %q, want %q", label, name, got[name], wantValue)
		}
	}
	_ = reflect.DeepEqual
}

func codeartsRepoRoot() string {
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
