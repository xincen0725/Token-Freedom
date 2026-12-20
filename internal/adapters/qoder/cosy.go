// Package qoder — P6 direct-slice addition: the COSY signing session
// and the fingerprint headers (legacy providers/qoder_native.py
// CosySession, lines 313-418). Pinned constants from the master report
// (26_qoder_archive: COSY_VERSION 1.1.75, client type 5, UA undici).
package qoder

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"net/url"
	"runtime"
	"sort"
	"strings"
	"time"
)

// Wire constants from the legacy adapter (protocol constants, not secrets).
const (
	CosyVersion     = "1.1.75"
	CosyClientType  = "5"
	CosyUserAgent   = "undici"
	DesktopVersion  = "0.4.8"
	DefaultUserType = "personal_standard"

	// CHATPath is the SSE endpoint, hash-before-body.
	CHATPath = "/algo/api/v2/service/pro/sse/agent_chat_generation?FetchKeys=llm_model_result&AgentId=agent_common&Encode=1"
)

// ServerPublicKey is the RSA-1024 public key the official client ships.
// It wraps the per-session AES key exactly as the desktop client does.
const serverPublicPEM = `-----BEGIN PUBLIC KEY-----
MIGfMA0GCSqGSIb3DQEBAQUAA4GNADCBiQKBgQDA8iMH5c02LilrsERw9t6Pv5Nc
4k6Pz1EaDicBMpdpxKduSZu5OANqUq8er4GM95omAGIOPOh+Nx0spthYA2BqGz+l
6HRkPJ7S236FZz73In/KVuLnwI8JJ2CbuJap8kvheCCZpmAWpb/cPx/3Vr/J6I17
XcW+ML9FoCI6AOvOzwIDAQAB
-----END PUBLIC KEY-----`

// CosyAccount is the credential surface the signing session needs —
// uid-derived machine identity plus the OAuth fields sealed into info.
type CosyAccount struct {
	UID              string
	Nickname         string
	AccessToken      string
	RefreshToken     string
	OrganizationID   string
	OrganizationName string
	UserType         string
	MachineID        string
}

// CosySession mirrors legacy CosySession: a per-account, per-rotation
// signing session. cosy_key is the RSA-wrapped AES temp key; info is the
// AES-CBC-sealed identity block.
type CosySession struct {
	Account   CosyAccount
	MachineID string
	Token     string
	Type      string
	Hostname  string
	TempKey   []byte
	CosyKey   string
	Info      string
}

// NewCosySession builds identity and seals the block; the temp key is a
// random 16 ASCII bytes (128-bit AES key), key == IV as the client uses.
func NewCosySession(account CosyAccount) (*CosySession, error) {
	session := &CosySession{Account: account}
	uid := account.UID
	if account.MachineID != "" {
		session.MachineID = account.MachineID
	} else {
		session.MachineID = DeriveID(uid, "machine")
	}
	session.Token = DeriveMachineToken(uid)
	session.Type = DeriveMachineType(uid)
	session.Hostname = MachineHostname(uid)
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	session.TempKey = []byte(hex.EncodeToString(raw)[:16])
	block, _ := pem.Decode([]byte(serverPublicPEM))
	if block == nil {
		return nil, fmt.Errorf("server public key pem decode failed")
	}
	public, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	rsaKey, ok := public.(*rsa.PublicKey)
	if !ok {
		return nil, fmt.Errorf("server public key is not rsa")
	}
	wrapped, err := rsa.EncryptPKCS1v15(rand.Reader, rsaKey, session.TempKey)
	if err != nil {
		return nil, err
	}
	session.CosyKey = base64.StdEncoding.EncodeToString(wrapped)
	identity := map[string]any{
		"name":                 account.Nickname,
		"aid":                  uid,
		"uid":                  uid,
		"yx_uid":               "",
		"organization_id":      account.OrganizationID,
		"organization_name":    account.OrganizationName,
		"user_type":            orDefault(account.UserType, DefaultUserType),
		"security_oauth_token": account.AccessToken,
		"refresh_token":        account.RefreshToken,
	}
	plain := JSONSortedCompact(identity)
	// AES-128-CBC PKCS#7 padding, key == iv.
	padLen := 16 - len(plain)%16
	padded := make([]byte, len(plain)+padLen)
	copy(padded, plain)
	for index := len(plain); index < len(padded); index++ {
		padded[index] = byte(padLen)
	}
	cipherBlock, err := aes.NewCipher(session.TempKey)
	if err != nil {
		return nil, err
	}
	sealed := make([]byte, len(padded))
	cipher.NewCBCEncrypter(cipherBlock, session.TempKey).CryptBlocks(sealed, padded)
	session.Info = base64.StdEncoding.EncodeToString(sealed)
	return session, nil
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// Bearer returns (payload_b64, date, bearer) covering body and path, the
// exact legacy shape.
func (s *CosySession) Bearer(body string, rawURL string) (string, string, string) {
	parsed, err := url.Parse(rawURL)
	path := "/"
	if err == nil && parsed.Path != "" {
		path = parsed.Path
	}
	if strings.HasPrefix(path, "/algo") {
		path = strings.TrimPrefix(path, "/algo")
	}
	payload := map[string]any{
		"cosyVersion": CosyVersion,
		"ideVersion":  "",
		"info":        s.Info,
		"requestId":   uuidHex(),
		"version":     "v1",
	}
	payloadB64 := base64.StdEncoding.EncodeToString(JSONSortedCompact(payload))
	date := fmt.Sprintf("%d", time.Now().Unix())
	raw := strings.Join([]string{payloadB64, s.CosyKey, date, body, path}, "\n")
	sum := md5.Sum([]byte(raw))
	sig := hex.EncodeToString(sum[:])
	return payloadB64, date, "Bearer COSY." + payloadB64 + "." + sig
}

// Headers is the full fingerprint: every header the legacy adapter sends.
// model_key adds the model-target headers when a catalogue key is known.
func (s *CosySession) Headers(body string, rawURL string, modelKey string) map[string]string {
	_, date, bearer := s.Bearer(body, rawURL)
	headers := map[string]string{
		"cosy-data-policy":      "agree",
		"content-type":          "application/json",
		"cosy-business-product": "cli",
		"cosy-business-type":    "agent",
		"cosy-scene":            "assistant",
		"cosy-clienttype":       CosyClientType,
		"cosy-date":             date,
		"cosy-user":             s.Account.UID,
		"cosy-key":              s.CosyKey,
		"accept":                "text/event-stream",
		"authorization":         bearer,
		"accept-encoding":       "identity",
		"cosy-version":          CosyVersion,
		"cosy-machineid":        s.MachineID,
		"cosy-machinetoken":     s.Token,
		"cosy-machinetype":      s.Type,
		// No cosy-clientip: the official client never sends one; the
		// negative result is recorded in the legacy ledger (dim §9).
		"login-version":        "v2",
		"user-agent":           CosyUserAgent,
		"cosy-machineos":       "x86_64_win32",
		"cosy-machinehostname": s.Hostname,
		"cache-control":        "no-cache",
		"x-request-id":         uuidHex(),
	}
	if runtime.GOOS != "windows" {
		headers["cosy-machineos"] = "x86_64_linux"
	}
	if modelKey != "" {
		headers["x-model-key"] = modelKey
		headers["x-model-source"] = "system"
	}
	return headers
}

// uuidHex is the legacy x-request-id: random uuid hex without dashes.
func uuidHex() string {
	raw := make([]byte, 16)
	_, _ = rand.Read(raw)
	raw[6] = (raw[6] & 0x0F) | 0x40
	raw[8] = (raw[8] & 0x3F) | 0x80
	return hex.EncodeToString(raw)
}

// sortedKeys keeps the sort dependency explicit (shared with
// JSONSortedCompact's callers).
func sortedKeys(mapping map[string]any) []string {
	keys := make([]string, 0, len(mapping))
	for key := range mapping {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

var _ = sha256.Sum256
