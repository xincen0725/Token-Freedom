// Package workbuddy — P7 at-rest slice: AES-GCM credential encryption
// with the `enc:v1:` tag (legacy providers/workbuddy_atrest.py).
package workbuddy

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// AtRestPrefix tags encrypted values so a plaintext file written by the
// sidecar (or an older build) still loads: decryption is only attempted
// when the tag is present.
const AtRestPrefix = "enc:v1:"

var (
	atRestOnce sync.Once
	atRestKey  []byte
	atRestErr  error
)

// AtRestKey loads (or creates once) the 32-byte key file. A missing key
// is created with owner-only permissions where the platform honours
// them; a wrong-length key is a hard error, never a guess.
func AtRestKey(keyPath string) ([]byte, error) {
	atRestOnce.Do(func() {
		raw, err := os.ReadFile(keyPath)
		if err != nil {
			if !os.IsNotExist(err) {
				atRestErr = err
				return
			}
			if dir := filepath.Dir(keyPath); dir != "." {
				if mkErr := os.MkdirAll(dir, 0o755); mkErr != nil {
					atRestErr = mkErr
					return
				}
			}
			raw = make([]byte, 32)
			if _, randErr := rand.Read(raw); randErr != nil {
				atRestErr = randErr
				return
			}
			if writeErr := os.WriteFile(keyPath, raw, 0o600); writeErr != nil {
				atRestErr = writeErr
				return
			}
		}
		if len(raw) != 32 {
			atRestErr = errors.New("credential key must be 32 bytes")
			return
		}
		atRestKey = raw
	})
	return atRestKey, atRestErr
}

// IsAtRestEncrypted reports whether the value carries the tag.
func IsAtRestEncrypted(value string) bool {
	return strings.HasPrefix(value, AtRestPrefix)
}

// AtRestEncrypt seals plaintext into enc:v1:<base64(nonce|sealed)>;
// empty and already-encrypted values pass through untouched.
func AtRestEncrypt(key []byte, value string) (string, error) {
	if value == "" || IsAtRestEncrypted(value) {
		return value, nil
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nil, nonce, []byte(value), nil)
	blob := make([]byte, 0, len(nonce)+len(sealed))
	blob = append(blob, nonce...)
	blob = append(blob, sealed...)
	return AtRestPrefix + base64.URLEncoding.EncodeToString(blob), nil
}

// AtRestDecrypt opens an enc:v1: value; anything else returns unchanged.
// A wrong key or corrupted value is a visible failure, never a silent
// empty token.
func AtRestDecrypt(key []byte, value string) (string, error) {
	if !IsAtRestEncrypted(value) {
		return value, nil
	}
	payload, err := base64.URLEncoding.DecodeString(value[len(AtRestPrefix):])
	if err != nil {
		return "", err
	}
	if len(payload) < 13 {
		return "", errors.New("credential value too short")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce, sealed := payload[:gcm.NonceSize()], payload[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, sealed, nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}
