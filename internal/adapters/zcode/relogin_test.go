package zcode_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
)

// _wait_flow judgement: ready hands back the JWT; failed/expired ends
// the poll with nothing; every other status keeps waiting.
func TestFlowPollJudgement(t *testing.T) {
	ready := zcode.JudgementOfFlowPoll(map[string]any{
		"data": map[string]any{"status": "ready", "token": "jwt-new"},
	})
	if !ready.Terminal || ready.Failed || ready.Token != "jwt-new" {
		t.Errorf("ready: %+v", ready)
	}
	failed := zcode.JudgementOfFlowPoll(map[string]any{
		"data": map[string]any{"status": "failed"},
	})
	if !failed.Terminal || !failed.Failed || failed.Token != "" {
		t.Errorf("failed: %+v", failed)
	}
	expired := zcode.JudgementOfFlowPoll(map[string]any{
		"data": map[string]any{"status": "expired"},
	})
	if !expired.Terminal || !expired.Failed {
		t.Errorf("expired: %+v", expired)
	}
	waiting := zcode.JudgementOfFlowPoll(map[string]any{
		"data": map[string]any{"status": "pending"},
	})
	if waiting.Terminal {
		t.Error("pending must keep polling")
	}
	empty := zcode.JudgementOfFlowPoll(nil)
	if empty.Terminal {
		t.Error("an unreadable body keeps the poll alive")
	}
}

// Legacy test_manual_refresh_says_why_it_cannot: a failed silent
// relogin reports the re-run-script hint.
func TestFailedReloginSaysWhyItCannot(t *testing.T) {
	out := zcode.FailedReloginOutcome("acc-1", 12345)
	if out.OK {
		t.Error("must be a failure")
	}
	if !strings.Contains(out.Error, "重新运行登录脚本") {
		t.Errorf("error: %s", out.Error)
	}
	if out.PreviousExpiresAt != 12345 || out.ExpiresAt != 12345 {
		t.Errorf("expiries: %+v", out)
	}
}

// Legacy test_manual_refresh_relogs_in_and_persists: the rotated JWT is
// on disk, not just in memory.
func TestPersistTokenWritesBack(t *testing.T) {
	dir := t.TempDir()
	record := map[string]any{
		"id": "acc-1", "token": "tok-old", "device_mid": "dev",
	}
	raw, _ := json.Marshal(record)
	os.WriteFile(filepath.Join(dir, "acc_1.json"), raw, 0o644)

	if !zcode.PersistToken(dir, "acc-1", "tok-new") {
		t.Fatal("persist must land")
	}
	saved := map[string]any{}
	rawSaved, _ := os.ReadFile(filepath.Join(dir, "acc_1.json"))
	json.Unmarshal(rawSaved, &saved)
	if saved["token"] != "tok-new" {
		t.Errorf("on-disk token: %v", saved["token"])
	}
	// The other fields survive the rewrite.
	if saved["device_mid"] != "dev" {
		t.Errorf("fields: %v", saved)
	}
	// An unknown uid lands nowhere.
	if zcode.PersistToken(dir, "no-such", "x") {
		t.Error("unknown uid must not persist")
	}
	// A missing directory is a clean false.
	if zcode.PersistToken(filepath.Join(dir, "none"), "acc-1", "x") {
		t.Error("missing dir must not persist")
	}
}
