package renewal

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestIsTerminalTransientWinsOverTerminal ports the legacy rule: a
// string carrying both markers must be retryable.
func TestIsTerminalTransientWinsOverTerminal(t *testing.T) {
	cases := []struct {
		text string
		want bool
	}{
		{"invalid_grant", true},
		{`{"error":"invalid_grant"}`, true},
		{"Refresh token has been revoked", true},
		{"invalid_token", false},
		{"token expired", false},
		{"unauthorized", false},
		{"network: invalid_grant", false},
		{"timeout while reading", false},
		{"", false},
	}
	for _, test := range cases {
		if got := IsTerminal(test.text); got != test.want {
			t.Errorf("IsTerminal(%q) = %v, want %v", test.text, got, test.want)
		}
	}
}

// TestVerdictLifecycle covers mark/clear/renewable/serviceable.
func TestVerdictLifecycle(t *testing.T) {
	account := &Account{RefreshToken: "rt"}
	if !Renewable(account) {
		t.Error("unrevoked account must be renewable")
	}
	MarkRevoked(account, 1000)
	if !account.RefreshRevoked || account.RefreshRevokedAt != 1000 {
		t.Fatalf("mark: %+v", account)
	}
	// Inside the cool-off the account is not renewable.
	account.RefreshRevokedAt = float64(time.Now().UnixNano())/1e9 - 100
	if Renewable(account) {
		t.Error("recently revoked account must not be renewable yet")
	}
	// After the cool-off it is.
	account.RefreshRevokedAt = float64(time.Now().UnixNano())/1e9 - RevokeRetryAfter - 1
	if !Renewable(account) {
		t.Error("cooled-off account must be renewable again")
	}
	ClearRevoked(account)
	if account.RefreshRevoked || account.RefreshRevokedAt != 0 {
		t.Fatalf("clear: %+v", account)
	}
}

// TestServiceable ports the round-robin rule: unexpired serves; expired
// serves only with a live refresh token.
func TestServiceable(t *testing.T) {
	far := &Account{ExpiresAt: float64(time.Now().UnixNano())/1e9 + 3600}
	if !Serviceable(far) {
		t.Error("unexpired must serve")
	}
	historic := &Account{ExpiresAt: 1000, RefreshToken: "rt"}
	if !Serviceable(historic) {
		t.Error("expired with a refresh token must serve")
	}
	dead := &Account{ExpiresAt: 1000}
	if Serviceable(dead) {
		t.Error("expired without a refresh token must not serve")
	}
	revoked := &Account{ExpiresAt: 1000, RefreshToken: "rt", RefreshRevoked: true}
	if Serviceable(revoked) {
		t.Error("revoked must not serve")
	}
}

// TestStoreNoteFailureOnlyRecordsTerminal ports the no-op-on-transient
// rule.
func TestStoreNoteFailureOnlyRecordsTerminal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "verdicts.json")
	store := NewStore(path)
	if store.NoteFailure("trae", "u1", "timeout") {
		t.Error("transient must not record")
	}
	if store.Blocked("trae", "u1") {
		t.Error("no verdict recorded")
	}
	if !store.NoteFailure("trae", "u1", "invalid_grant") {
		t.Error("terminal must record")
	}
	if !store.Blocked("trae", "u1") {
		t.Error("recorded verdict must block")
	}
	if store.Reason("trae", "u1") == "" {
		t.Error("reason must name the fix")
	}
	if store.RetryIn("trae", "u1") <= 0 {
		t.Error("retry must be in the future")
	}
	// Reload from disk survives.
	reloaded := NewStore(path)
	if !reloaded.Blocked("trae", "u1") {
		t.Error("verdict must survive a reload")
	}
}

// TestStoreSuccessDropsVerdict ports note_success.
func TestStoreSuccessDropsVerdict(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "v.json"))
	store.RecordVerdict("vibe", "a1", "Refresh token has been revoked")
	if !store.Blocked("vibe", "a1") {
		t.Fatal("verdict did not land")
	}
	store.NoteSuccess("vibe", "a1")
	if store.Blocked("vibe", "a1") {
		t.Error("success must clear the verdict")
	}
}

// TestNeedsAttention gates on expired or revoked, with the cool-off
// blocking a second attempt.
func TestNeedsAttention(t *testing.T) {
	store := NewStore(filepath.Join(t.TempDir(), "v.json"))
	expired := &Account{UID: "e1", Expired: true}
	if !store.NeedsAttention(expired, "") {
		t.Error("expired needs attention")
	}
	revoked := &Account{UID: "r1", RefreshRevoked: true}
	if !store.NeedsAttention(revoked, "") {
		t.Error("revoked needs attention")
	}
	store.RecordVerdict("qoder", "r1", "invalid_grant")
	if store.NeedsAttention(revoked, "qoder") {
		t.Error("a standing verdict must block the attempt")
	}
	if store.NeedsAttention(&Account{UID: "n1"}, "") {
		t.Error("healthy accounts need no attention")
	}
}

var _ = os.Getenv
