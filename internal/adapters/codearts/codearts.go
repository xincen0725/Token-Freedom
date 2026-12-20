// Package codearts ports the CodeArts native adapter's signing pure
// functions (legacy providers/codearts_native.py): SDK-HMAC-SHA256
// request signing and the ES256 DPoP proof. Credential storage and the
// runtime flow stay out; these functions are the replayable core.
package codearts

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"net/url"
	"sort"
	"strings"
	"time"
)

const safeChars = "-._~"

// EncSegment percent-encodes one path segment, keeping only the SDK's
// safe set.
func EncSegment(segment string) string {
	encoder := &url.URL{Path: segment}
	// url.URL.String() would re-escape; encode run by run instead.
	var out strings.Builder
	for _, r := range segment {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			strings.ContainsRune(safeChars, r) {
			out.WriteRune(r)
			continue
		}
		for _, b := range []byte(string(r)) {
			out.WriteString("%" + strings.ToUpper(hex.EncodeToString([]byte{b})))
		}
	}
	_ = encoder
	return out.String()
}

// CanonicalURI percent-encodes each segment and forces a trailing slash.
// Measured: the signature is computed over /a/b/c/ while the request is
// sent to /a/b/c — skipping the slash answers APIG.0301.
func CanonicalURI(path string) string {
	parts := strings.Split(path, "/")
	encoded := make([]string, len(parts))
	for index, part := range parts {
		encoded[index] = EncSegment(part)
	}
	out := strings.Join(encoded, "/")
	if !strings.HasSuffix(out, "/") {
		out += "/"
	}
	return out
}

// SDKDate renders YYYYMMDDTHHMMSSZ in UTC.
func SDKDate(moment time.Time) string {
	return moment.UTC().Format("20060102T150405Z")
}

// CanonicalHeaders builds the header block and the sorted signed-names
// list. Values are lower-cased names, CR/LF folded to spaces, stripped.
func CanonicalHeaders(headers map[string]string) (string, string) {
	lowered := map[string]string{}
	for name, value := range headers {
		lowered[strings.ToLower(name)] = value
	}
	names := make([]string, 0, len(lowered))
	for name := range lowered {
		names = append(names, name)
	}
	sort.Strings(names)
	var block strings.Builder
	for _, name := range names {
		value := strings.ReplaceAll(strings.ReplaceAll(lowered[name], "\r", " "), "\n", " ")
		block.WriteString(name + ":" + strings.TrimSpace(value) + "\n")
	}
	return block.String(), strings.Join(names, ";")
}

// SigningAccount carries the credentials SignRequest reads.
type SigningAccount struct {
	AccessKey     string
	SecretKey     string
	SecurityToken string
}

// SignRequest produces the SDK-HMAC-SHA256 headers to send, verbatim.
// Four measured rules: canonical path gets a trailing slash and the
// request does not; the payload hash is the real body's SHA-256 (never
// UNSIGNED-PAYLOAD); SignedHeaders matches the headers actually sent;
// x-sdk-content-sha256 must not be signed.
func SignRequest(account SigningAccount, method, rawURL string, body []byte, contentType, when string) map[string]string {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Host == "" {
		return nil
	}
	host := parsed.Host
	path := parsed.Path
	if path == "" {
		path = "/"
	}
	query := parsed.RawQuery
	stamp := when
	if stamp == "" {
		stamp = SDKDate(time.Now())
	}
	sum := sha256.Sum256(body)
	payloadHash := hex.EncodeToString(sum[:])

	toSign := map[string]string{
		"Host":       host,
		"X-Sdk-Date": stamp,
	}
	// A permanent-key account has no token; signing an empty one breaks
	// the signature with APIG.0301.
	if account.SecurityToken != "" {
		toSign["X-Security-Token"] = account.SecurityToken
	}
	if contentType != "" {
		toSign["Content-Type"] = contentType
	}
	block, signedNames := CanonicalHeaders(toSign)

	canonicalRequest := strings.Join([]string{
		strings.ToUpper(method), CanonicalURI(path), query, block, signedNames, payloadHash,
	}, "\n")
	canonicalSum := sha256.Sum256([]byte(canonicalRequest))
	stringToSign := strings.Join([]string{
		"SDK-HMAC-SHA256", stamp, hex.EncodeToString(canonicalSum[:]),
	}, "\n")
	mac := hmac.New(sha256.New, []byte(account.SecretKey))
	_, _ = mac.Write([]byte(stringToSign))
	signature := hex.EncodeToString(mac.Sum(nil))

	headers := map[string]string{
		"Host":       host,
		"X-Sdk-Date": stamp,
		"Authorization": "SDK-HMAC-SHA256 Access=" + account.AccessKey +
			", SignedHeaders=" + signedNames + ", Signature=" + signature,
	}
	if account.SecurityToken != "" {
		headers["X-Security-Token"] = account.SecurityToken
	}
	if contentType != "" {
		headers["Content-Type"] = contentType
	}
	return headers
}

// DPoPKeyPair is one persisted P-256 key in JWK form.
type DPoPKeyPair struct {
	PrivateJWK map[string]any
	PublicJWK  map[string]any
}

// b64u is the unpadded urlsafe alphabet.
func b64u(raw []byte) string { return base64.RawURLEncoding.EncodeToString(raw) }

func b64uDecode(text string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(text)
}

// GenerateDPoPKeypair makes a fresh P-256 key in JWK form, the shape the
// client persists.
func GenerateDPoPKeypair(now func() []byte) DPoPKeyPair {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return DPoPKeyPair{}
	}
	x := key.PublicKey.X.Bytes()
	y := key.PublicKey.Y.Bytes()
	d := key.D.Bytes()
	padded := func(raw []byte) string {
		out := make([]byte, 32)
		copy(out[32-len(raw):], raw)
		return b64u(out)
	}
	publicJWK := map[string]any{
		"kty": "EC", "crv": "P-256",
		"x": padded(x), "y": padded(y),
	}
	privateJWK := map[string]any{"kty": "EC", "crv": "P-256",
		"x": padded(x), "y": padded(y), "d": padded(d)}
	_ = now
	return DPoPKeyPair{PrivateJWK: privateJWK, PublicJWK: publicJWK}
}

// DPoPProof builds an ES256 dpop+jwt proving possession of the account's
// key. Claims are exactly htm/htu/iat/jti — no ath and no nonce, because
// the client implements neither.
func DPoPProof(pair DPoPKeyPair, method, targetURL string, issuedAt int64, jti string) string {
	d, err := b64uDecode(mustString(pair.PrivateJWK["d"]))
	if err != nil {
		return ""
	}
	key := new(ecdsa.PrivateKey)
	key.PublicKey.Curve = elliptic.P256()
	key.D = new(big.Int).SetBytes(d)
	key.PublicKey.X, key.PublicKey.Y = elliptic.P256().ScalarBaseMult(d)

	header := map[string]any{"alg": "ES256", "typ": "dpop+jwt", "jwk": pair.PublicJWK}
	payload := map[string]any{
		"htm": strings.ToUpper(method), "htu": targetURL,
		"iat": issuedAt, "jti": jti,
	}
	headerJSON, _ := json.Marshal(header)
	payloadJSON, _ := json.Marshal(payload)
	signingInput := b64u(headerJSON) + "." + b64u(payloadJSON)
	sum := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, key, sum[:])
	if err != nil {
		return ""
	}
	signature := make([]byte, 64)
	copy(signature[32-len(r.Bytes()):], r.Bytes())
	copy(signature[64-len(s.Bytes()):], s.Bytes())
	return signingInput + "." + b64u(signature)
}

// VerifyDPoPProof checks one proof against a public JWK — the test-side
// mirror that proves the signature round-trips without a second library.
func VerifyDPoPProof(publicJWK map[string]any, proof string) bool {
	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		return false
	}
	xRaw, err1 := b64uDecode(mustString(publicJWK["x"]))
	yRaw, err2 := b64uDecode(mustString(publicJWK["y"]))
	rawSig, err3 := b64uDecode(parts[2])
	if err1 != nil || err2 != nil || err3 != nil || len(rawSig) != 64 {
		return false
	}
	x := new(big.Int).SetBytes(xRaw)
	y := new(big.Int).SetBytes(yRaw)
	publicKey := &ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r := new(big.Int).SetBytes(rawSig[:32])
	s := new(big.Int).SetBytes(rawSig[32:])
	valid := ecdsa.Verify(publicKey, sum[:], r, s)
	_ = subtle.ConstantTimeCompare // re-export guard: verification must stay constant-time at the caller
	return valid
}

func mustString(value any) string {
	text, _ := value.(string)
	return text
}
