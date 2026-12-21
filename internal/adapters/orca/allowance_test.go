package orca_test

import (
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/orca"
)

// Legacy test_session_conversation_id_is_deterministic.
func TestSessionConversationIDIsDeterministic(t *testing.T) {
	messages := []any{map[string]any{"role": "user", "content": "same first turn"}}
	first := orca.SessionKey(messages, "kimi-k3")
	second := orca.SessionKey(messages, "kimi-k3")
	if first != second {
		t.Fatalf("deterministic: %s vs %s", first, second)
	}
	other := orca.SessionKey([]any{map[string]any{"role": "user", "content": "other"}}, "kimi-k3")
	if other == first {
		t.Error("a different first turn must not collide")
	}
}

// Legacy: a named session beats the first-line hash — two windows with
// the same opening sentence resolve to different keys; within one
// window the key stays sticky.
func TestSessionKeySeparatesWindowsAndStaysSticky(t *testing.T) {
	a := orca.SessionKey([]any{map[string]any{"role": "user", "content": "same prompt"}}, "hy4")
	b := orca.SessionKey([]any{map[string]any{"role": "user", "content": "same prompt"}}, "hy4")
	if a != b {
		t.Fatal("same prefix must key alike (callers split on session id before this)")
	}
	// The model participates: switching model must not reuse the cache.
	otherModel := orca.SessionKey([]any{map[string]any{"role": "user", "content": "same prompt"}}, "kimi-k3")
	if otherModel == a {
		t.Error("different models must not share a cache key")
	}
}

// Affinity binds by fingerprint, refreshes on hit, unbinds on failure,
// and stays bounded.
func TestAffinityLifecycle(t *testing.T) {
	affinity := orca.NewAffinity()
	if affinity.Lookup("s1") != "" {
		t.Error("empty table must miss")
	}
	affinity.Bind("s1", "fp-1")
	if got := affinity.Lookup("s1"); got != "fp-1" {
		t.Errorf("bound: %s", got)
	}
	// Re-binding moves the conversation.
	affinity.Bind("s1", "fp-2")
	if got := affinity.Lookup("s1"); got != "fp-2" {
		t.Errorf("rebound: %s", got)
	}
	affinity.Unbind("s1")
	if got := affinity.Lookup("s1"); got != "" {
		t.Error("unbind must drop the conversation")
	}
}

// The table never grows unbounded: when full, expired entries go first,
// then the soonest-expiring.
func TestAffinityStaysBounded(t *testing.T) {
	affinity := orca.NewAffinity()
	for index := 0; index < orca.AffinityMaxEntries+10; index++ {
		affinity.Bind("s"+string(rune('A'+index%26))+itoaO(index), "fp")
	}
	if affinity.Len() > orca.AffinityMaxEntries {
		t.Errorf("cap breached: %d", affinity.Len())
	}
}

// Web session detection: only the two ot_session spellings count.
func TestHasWebSessionSpellings(t *testing.T) {
	if orca.HasWebSession(map[string]string{"__Secure-ot_session": "x"}) != true {
		t.Error("secure spelling must count")
	}
	if orca.HasWebSession(map[string]string{"ot_session": "y"}) != true {
		t.Error("plain spelling must count")
	}
	if orca.HasWebSession(map[string]string{"cookie-mist": "z"}) {
		t.Error("no session cookie, no fallback")
	}
}

// The web-issue response envelope: Code != 0 is a refusal, a missing
// AccessToken is a refusal.
func TestParseWebIssueToken(t *testing.T) {
	token, err := orca.ParseWebIssueToken([]byte(
		`{"data":{"Response":{"Code":0,"AccessToken":"at-2h","ExpiresIn":7200}}}`,
	))
	if err != nil || token.Token != "at-2h" || token.Expires != 7200 {
		t.Errorf("token: %+v err=%v", token, err)
	}
	if _, err := orca.ParseWebIssueToken([]byte(
		`{"data":{"Response":{"Code":401,"Message":"session dead"}}}`,
	)); err == nil {
		t.Error("non-zero Code must refuse")
	}
	if _, err := orca.ParseWebIssueToken([]byte(`{"data":{"Response":{"Code":0}}}`)); err == nil {
		t.Error("missing AccessToken must refuse")
	}
}

// The measured-exhaustion record survives a process: a brand-new
// allowance store re-reads the file.
func TestASpentAllowanceSurvivesARestart(t *testing.T) {
	root := t.TempDir()
	first := orca.NewSpentAllowance(root)
	first.Note("probe-account")
	second := orca.NewSpentAllowance(root)
	if !second.Measured("probe-account", 0) {
		t.Error("a restart must still see the record")
	}
}

// A recorded exhaustion expires with the period; a fresh period clears
// it.
func TestASpentAllowanceExpiresWithThePeriod(t *testing.T) {
	root := t.TempDir()
	store := orca.NewSpentAllowance(root)
	store.Note("probe-account")
	// periodEnd in the past: the record is stale.
	if store.Measured("probe-account", 100.0) {
		t.Error("an old record with an ended period must clear")
	}
	store.Note("probe-account")
	if !store.Measured("probe-account", 9999999999.0) {
		t.Error("a live record inside its period must hold")
	}
}

// The overlay only downgrades, never upgrades, and says why.
func TestAMeasuredAllowanceOverridesTheBillingAPI(t *testing.T) {
	reading := map[string]any{
		"available": true, "total": 1000, "used": 0,
		"remaining": 1000, "exceeded": false, "used_is_reliable": true,
	}
	out := orca.Overlay("probe-account", reading, true)
	if out["remaining"] != 0 || out["exceeded"] != true || out["used"] != 1000.0 {
		t.Errorf("overlay: %v", out)
	}
	if _, ok := out["measured_exhausted"]; !ok {
		t.Error("measured flag must ride")
	}
	if out["used_is_reliable"] != false {
		t.Error("the used column is known unreliable")
	}
	// Never upgrades.
	unchanged := orca.Overlay("probe-account", reading, false)
	if unchanged["exceeded"] != false || unchanged["remaining"] != 1000 {
		t.Errorf("no-spend overlay must not touch: %v", unchanged)
	}
	// Overlay against a live stored record runs end to end.
	root := t.TempDir()
	store := orca.NewSpentAllowance(root)
	store.Note("a1")
	overlaid := orca.Overlay("a1", reading, store.Measured("a1", 9999999999.0))
	if overlaid["remaining"] != 0 {
		t.Errorf("stored overlay: %v", overlaid)
	}
}

func itoaO(value int) string {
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
