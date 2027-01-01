package apikeys

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Prefix is legacy keys.PREFIX: every console-minted key starts with it.
const Prefix = "hub-"

// APIKey is one console-minted runtime key (legacy api/keys.py ApiKey).
type APIKey struct {
	ID        string  `json:"id"`
	Label     string  `json:"label"`
	Key       string  `json:"key"`
	CreatedAt float64 `json:"created_at"`
	Enabled   bool    `json:"enabled"`
}

// Masked is the console-safe form: short keys unchanged, otherwise the first
// eight and last four characters joined by a real ellipsis (U+2026).
func (k APIKey) Masked() string {
	runes := []rune(k.Key)
	if len(runes) <= 12 {
		return k.Key
	}
	return string(runes[:8]) + "…" + string(runes[len(runes)-4:])
}

// ToDict mirrors ApiKey.to_dict(reveal=...): plaintext key is omitted unless
// reveal is true, masked is always present.
func (k APIKey) ToDict(reveal bool) map[string]any {
	data := map[string]any{
		"id":         k.ID,
		"label":      k.Label,
		"created_at": k.CreatedAt,
		"enabled":    k.Enabled,
		"masked":     k.Masked(),
	}
	if reveal {
		data["key"] = k.Key
	}
	return data
}

// KeyStore is the thread-safe file-backed key list (legacy api/keys.py
// KeyStore): plaintext stored as-is because this is a loopback-only gateway
// whose owner needs to copy a key into a client, and the console only ever
// shows a masked form afterwards.
type KeyStore struct {
	mu   sync.Mutex
	path string
	keys []APIKey
}

// NewKeyStore builds the store and reads the named file. A missing, unreadable
// or malformed file is an empty store, matching KeyStore.load.
func NewKeyStore(path string) *KeyStore {
	store := &KeyStore{path: path}
	store.Reload()
	return store
}

// Reload replaces the in-memory list with the file's contents. Entries whose
// key is missing/falsy are skipped; a root that is not a JSON array is empty.
func (s *KeyStore) Reload() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys = []APIKey{}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var root any
	if err := decoder.Decode(&root); err != nil {
		return
	}
	items, ok := root.([]any)
	if !ok {
		return
	}
	loaded := make([]APIKey, 0, len(items))
	for _, item := range items {
		object, ok := item.(map[string]any)
		if !ok {
			continue
		}
		rawKey, exists := object["key"]
		if !exists || !pyTruthy(rawKey) {
			continue
		}
		id := tokenHex(6)
		if value, present := object["id"]; present && pyTruthy(value) {
			id = pyString(value)
		}
		label := ""
		if value, present := object["label"]; present && pyTruthy(value) {
			label = pyString(value)
		}
		createdAt := 0.0
		if value, present := object["created_at"]; present && pyTruthy(value) {
			createdAt = pyFloat(value)
		}
		enabled := true
		if value, present := object["enabled"]; present {
			enabled = pyTruthy(value)
		}
		loaded = append(loaded, APIKey{
			ID:        id,
			Label:     label,
			Key:       pyString(rawKey),
			CreatedAt: createdAt,
			Enabled:   enabled,
		})
	}
	s.keys = loaded
}

func (s *KeyStore) saveLocked() {
	keys := s.keys
	if keys == nil {
		keys = []APIKey{}
	}
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", " ")
	if err := encoder.Encode(keys); err != nil {
		return
	}
	raw := bytes.TrimSuffix(buffer.Bytes(), []byte("\n"))
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return
	}
	_ = os.WriteFile(s.path, raw, 0o644)
}

// List returns a copy of the key slice (legacy list() returns list(self._keys)).
func (s *KeyStore) List() []APIKey {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]APIKey, len(s.keys))
	copy(out, s.keys)
	return out
}

// Create mints a key; blank labels become "未命名". The plaintext is only
// stored as-is and returned once by the caller with reveal=true.
func (s *KeyStore) Create(label string) APIKey {
	trimmed := strings.TrimSpace(label)
	if trimmed == "" {
		trimmed = "未命名"
	}
	key := APIKey{
		ID:        tokenHex(6),
		Label:     trimmed,
		Key:       Prefix + tokenURLSafe(24),
		CreatedAt: float64(time.Now().UnixNano()) / 1e9,
		Enabled:   true,
	}
	s.mu.Lock()
	s.keys = append(s.keys, key)
	s.saveLocked()
	s.mu.Unlock()
	return key
}

// Revoke removes the key with keyID, reporting whether anything changed.
func (s *KeyStore) Revoke(keyID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	before := len(s.keys)
	kept := make([]APIKey, 0, len(s.keys))
	for _, key := range s.keys {
		if key.ID != keyID {
			kept = append(kept, key)
		}
	}
	changed := len(kept) != before
	s.keys = kept
	if changed {
		s.saveLocked()
	}
	return changed
}

// Matches returns the enabled key equal to token in constant time, or nil.
func (s *KeyStore) Matches(token string) *APIKey {
	if token == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for index := range s.keys {
		key := s.keys[index]
		if key.Enabled && subtle.ConstantTimeCompare([]byte(key.Key), []byte(token)) == 1 {
			copied := key
			return &copied
		}
	}
	return nil
}

func tokenHex(n int) string {
	buffer := make([]byte, n)
	if _, err := rand.Read(buffer); err != nil {
		now := uint64(time.Now().UnixNano())
		for index := range buffer {
			buffer[index] = byte(now >> uint((index%8)*8))
		}
	}
	return hex.EncodeToString(buffer)
}

func tokenURLSafe(n int) string {
	buffer := make([]byte, n)
	if _, err := rand.Read(buffer); err != nil {
		now := uint64(time.Now().UnixNano())
		for index := range buffer {
			buffer[index] = byte(now >> uint((index%8)*8))
		}
	}
	return base64.RawURLEncoding.EncodeToString(buffer)
}

func pyTruthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case json.Number:
		if parsed, err := strconv.ParseFloat(string(typed), 64); err == nil {
			return parsed != 0 && !math.IsNaN(parsed)
		}
		return string(typed) != ""
	case float64:
		return typed != 0
	case []any:
		return len(typed) > 0
	case map[string]any:
		return len(typed) > 0
	}
	return true
}

func pyString(value any) string {
	switch typed := value.(type) {
	case nil:
		return "None"
	case string:
		return typed
	case json.Number:
		return string(typed)
	case bool:
		if typed {
			return "True"
		}
		return "False"
	case float64:
		return strconv.FormatFloat(typed, 'g', -1, 64)
	}
	return ""
}

func pyFloat(value any) float64 {
	switch typed := value.(type) {
	case json.Number:
		parsed, err := strconv.ParseFloat(string(typed), 64)
		if err == nil {
			return parsed
		}
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		if err == nil {
			return parsed
		}
	case float64:
		return typed
	case bool:
		if typed {
			return 1
		}
		return 0
	}
	return 0
}
