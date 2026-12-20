// Package renewal ports providers/renewal.py: the terminal/transient
// verdict vocabulary, the per-account revocation record, the
// gateway-side verdict store, and the background recovery loop every
// native adapter borrows.
package renewal

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// RevokeRetryAfter is how long a "refresh token is dead" verdict is
// trusted before one more attempt is allowed. Ten minutes: a genuinely
// dead token costs almost nothing, a misread heals before the operator
// gives up.
const RevokeRetryAfter = 600.0

// TerminalMarkers are the only strings that may be read as terminal,
// matched case-insensitively as substrings. Deliberately NOT included:
// invalid_token (the ACCESS token, exactly what renewal replaces),
// expired (our clock, not a verdict), unauthorized (a symptom).
var TerminalMarkers = []string{"invalid_grant", "revoked"}

// TransientMarkers are free-text error prefixes that describe a
// transport problem rather than an answer.
var TransientMarkers = []string{
	"network", "timeout", "timed out", "connect", "connection",
	"reset", "dns", "proxy", "tls", "ssl", "eof",
	"502", "503", "504", "429",
}

// IsTerminal reports whether any of these texts says the issuer refused
// the credential for good. Transient wording wins over terminal wording:
// "network: invalid_grant" (a proxy echoing the request) must not read
// as a verdict.
func IsTerminal(texts ...string) bool {
	body := strings.ToLower(strings.Join(texts, " "))
	body = strings.TrimSpace(body)
	if body == "" {
		return false
	}
	for _, marker := range TransientMarkers {
		if strings.Contains(body, marker) {
			return false
		}
	}
	for _, marker := range TerminalMarkers {
		if strings.Contains(body, marker) {
			return true
		}
	}
	return false
}

// Account is the minimal credential surface renewal reads: expiry,
// refresh token, and the revoked pair.
type Account struct {
	RefreshToken     string
	RefreshRevoked   bool
	RefreshRevokedAt float64
	ExpiresAt        float64
	Expired          bool
	Enabled          bool
	Encrypted        bool
	UID              string
}

// MarkRevoked records the verdict with its timestamp (the timestamp is
// the expiry).
func MarkRevoked(account *Account, now float64) {
	if now == 0 {
		now = float64(time.Now().UnixNano()) / 1e9
	}
	account.RefreshRevoked = true
	account.RefreshRevokedAt = now
}

// ClearRevoked forgets the verdict (successful renewal, manual retry).
func ClearRevoked(account *Account) {
	account.RefreshRevoked = false
	account.RefreshRevokedAt = 0
}

// Renewable reports whether a renewal attempt is worth making now
// (probe semantics).
func Renewable(account *Account) bool {
	if account.RefreshToken == "" {
		return false
	}
	if !account.RefreshRevoked {
		return true
	}
	if account.RefreshRevokedAt == 0 {
		return false
	}
	return (float64(time.Now().UnixNano())/1e9 - account.RefreshRevokedAt) >= RevokeRetryAfter
}

// Serviceable reports whether this account may carry traffic now
// (round-robin semantics).
func Serviceable(account *Account) bool {
	if account.ExpiresAt == 0 || account.ExpiresAt-60.0 > float64(time.Now().UnixNano())/1e9 {
		return true
	}
	return account.RefreshToken != "" && !account.RefreshRevoked
}

// Store is the gateway-side verdict store: one JSON file keyed by
// "platform:uid", owned by the gateway. Nothing in it can break a
// token; deleting it is always safe.
type Store struct {
	mu       sync.Mutex
	verdicts map[string]Verdict
	path     string
}

// Verdict is one recorded refusal.
type Verdict struct {
	At    float64 `json:"at"`
	Error string  `json:"error"`
}

// NewStore points the store at a file and loads what is already there.
func NewStore(path string) *Store {
	store := &Store{verdicts: map[string]Verdict{}, path: path}
	if path == "" {
		return store
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return store
	}
	var payload map[string]Verdict
	if json.Unmarshal(raw, &payload) != nil {
		return store
	}
	for key, value := range payload {
		store.verdicts[key] = value
	}
	return store
}

func (s *Store) flushLocked() {
	if s.path == "" {
		return
	}
	// Renewal must never fail because bookkeeping could not be written.
	raw, err := json.MarshalIndent(s.verdicts, "", " ")
	if err != nil {
		return
	}
	dir := filepath.Dir(s.path)
	_ = os.MkdirAll(dir, 0o755)
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, s.path)
}

// NoteFailure records a refusal only if it is terminal; reports whether
// it was. Everything else is deliberately a no-op.
func (s *Store) NoteFailure(platform, uid string, texts ...string) bool {
	if platform == "" || uid == "" || !IsTerminal(texts...) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	errorText := strings.Join(texts, " ")
	if len(errorText) > 200 {
		errorText = errorText[:200]
	}
	s.verdicts[platform+":"+uid] = Verdict{
		At:    float64(time.Now().UnixNano()) / 1e9,
		Error: errorText,
	}
	s.flushLocked()
	return true
}

// RecordVerdict records a refusal the adapter has already classified as
// terminal.
func (s *Store) RecordVerdict(platform, uid, errorText string) {
	if platform == "" || uid == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(errorText) > 200 {
		errorText = errorText[:200]
	}
	s.verdicts[platform+":"+uid] = Verdict{
		At:    float64(time.Now().UnixNano()) / 1e9,
		Error: errorText,
	}
	s.flushLocked()
}

// NoteSuccess drops the verdict; a working renewal disproves an earlier
// one.
func (s *Store) NoteSuccess(platform, uid string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.verdicts[platform+":"+uid]; !exists {
		return
	}
	delete(s.verdicts, platform+":"+uid)
	s.flushLocked()
}

// Forget is the manual override alias.
func (s *Store) Forget(platform, uid string) { s.NoteSuccess(platform, uid) }

// Blocked reports whether the recorded verdict still stands (inside its
// cool-off). Once the cool-off elapses the next attempt is allowed.
func (s *Store) Blocked(platform, uid string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.verdicts[platform+":"+uid]
	if !ok || entry.At == 0 {
		return false
	}
	return (float64(time.Now().UnixNano())/1e9 - entry.At) < RevokeRetryAfter
}

// Reason is the operator-facing sentence for a standing verdict.
func (s *Store) Reason(platform, uid string) string {
	if !s.Blocked(platform, uid) {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := s.verdicts[platform+":"+uid]
	detail := entry.Error
	if detail == "" {
		return "刷新令牌已失效，需重新登录"
	}
	return "刷新令牌已失效，需重新登录（" + detail + "）"
}

// RetryIn is seconds until a standing verdict may be retried; 0 when it
// may now.
func (s *Store) RetryIn(platform, uid string) float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.verdicts[platform+":"+uid]
	if !ok || entry.At == 0 {
		return 0
	}
	elapsed := float64(time.Now().UnixNano())/1e9 - entry.At
	if elapsed >= RevokeRetryAfter {
		return 0
	}
	return RevokeRetryAfter - elapsed
}

// NeedsAttention reports whether this account is in one of the two
// states worth a renewal: expired, or carrying a revoked verdict not
// currently blocked.
func (s *Store) NeedsAttention(account *Account, platform string) bool {
	if account == nil {
		return false
	}
	if platform != "" && s.Blocked(platform, account.UID) {
		return false
	}
	return account.Expired || account.RefreshRevoked
}
