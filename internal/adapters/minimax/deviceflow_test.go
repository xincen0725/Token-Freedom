package minimax_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/minimax"
)

type fakeStarter struct {
	site  string
	proxy string
}

func (f *fakeStarter) StartDeviceFlow(site, proxy string) (map[string]any, *minimax.RefreshError) {
	f.site = site
	f.proxy = proxy
	return map[string]any{
		"device_code":               "dev-1",
		"user_code":                 "DYBU-WW4K",
		"verification_uri":          "https://account.minimax.io/device",
		"verification_uri_complete": "https://account.minimax.io/device?code=DYBU",
		"expires_in":                300,
		"interval":                  3,
		"codeVerifier":              "ver-1",
	}, nil
}

// Legacy test_login_start_hands_back_a_device_code.
func TestLoginStartHandsBackADeviceCode(t *testing.T) {
	starter := &fakeStarter{}
	result, err := minimax.LoginStart(starter, "en", "", "")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if result.Kind != "device" {
		t.Errorf("kind: %s", result.Kind)
	}
	if result.UserCode != "DYBU-WW4K" {
		t.Errorf("user code: %s", result.UserCode)
	}
	if result.URL != "https://account.minimax.io/device?code=DYBU" {
		t.Errorf("url: %s", result.URL)
	}
	if result.Interval != 3.0 {
		t.Errorf("interval: %v", result.Interval)
	}
	if result.Handle.DeviceCode != "dev-1" || result.Handle.Verifier != "ver-1" {
		t.Errorf("handle: %+v", result.Handle)
	}
	if starter.site != "en" {
		t.Errorf("site: %s", starter.site)
	}
}

type fakePoller struct {
	deviceCode string
	verifier   string
	site       string
	payload    map[string]any
	verdict    string
}

func (f *fakePoller) PollDeviceToken(deviceCode, verifier, site, proxy string) (map[string]any, *minimax.RefreshError) {
	f.deviceCode = deviceCode
	f.verifier = verifier
	f.site = site
	if f.verdict != "" {
		return nil, &minimax.RefreshError{Code: f.verdict, Message: f.verdict}
	}
	return f.payload, nil
}

func identityFetcher(account *minimax.AccountRecord) (string, string) {
	_ = account
	return "584443535943192583", "a@b.c"
}

// Legacy test_login_poll_writes_the_account_once_authorized.
func TestLoginPollWritesTheAccountOnceAuthorized(t *testing.T) {
	dir := t.TempDir()
	poller := &fakePoller{payload: map[string]any{
		"access_token":  "mmoat_new",
		"refresh_token": "mmort_new",
		"expires_in":    43200,
	}}
	result, err := minimax.LoginPoll(poller, identityFetcher, dir, minimax.LoginHandle{
		DeviceCode: "dev-1", Verifier: "ver-1", Site: "en",
	})
	if err != nil {
		t.Fatalf("poll: %v", err)
	}
	if result.State != "done" {
		t.Fatalf("state: %s", result.State)
	}
	if result.AccountID != "mcode-en-584443535943192583" {
		t.Errorf("account: %s", result.AccountID)
	}
	if poller.deviceCode != "dev-1" || poller.verifier != "ver-1" || poller.site != "en" {
		t.Errorf("poller args: %+v", poller)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "mcode-en-584443535943192583.json"))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var written map[string]any
	json.Unmarshal(raw, &written)
	if written["accessToken"] != "mmoat_new" {
		t.Errorf("accessToken: %v", written["accessToken"])
	}
	if written["realUserId"] != "584443535943192583" {
		t.Errorf("realUserId: %v", written["realUserId"])
	}
}

// Legacy test_login_poll_keeps_waiting_while_the_human_types.
func TestLoginPollKeepsWaitingWhileTheHumanTypes(t *testing.T) {
	poller := &fakePoller{verdict: "authorization_pending"}
	result, err := minimax.LoginPoll(poller, nil, t.TempDir(), minimax.LoginHandle{
		DeviceCode: "d", Verifier: "v", Site: "en",
	})
	if err != nil {
		t.Fatalf("poll: %v", err)
	}
	if result.State != "pending" {
		t.Errorf("state: %s", result.State)
	}
}

// slow_down is the same expected-wait family.
func TestLoginPollSlowDownIsStillPending(t *testing.T) {
	poller := &fakePoller{verdict: "slow_down"}
	result, _ := minimax.LoginPoll(poller, nil, t.TempDir(), minimax.LoginHandle{})
	if result.State != "pending" {
		t.Errorf("state: %s", result.State)
	}
}

// Anything else is a real failure, never a crash.
func TestLoginPollRealFailure(t *testing.T) {
	poller := &fakePoller{verdict: "access_denied"}
	result, _ := minimax.LoginPoll(poller, nil, t.TempDir(), minimax.LoginHandle{})
	if result.State != "failed" {
		t.Errorf("state: %s", result.State)
	}
}

// A device code with no user_code fails up front.
func TestLoginStartRejectsIncompletePayload(t *testing.T) {
	broken := &brokenStarter{}
	_, err := minimax.LoginStart(broken, "en", "", "")
	if err == nil || !strings.Contains(err.Error(), "device_code") {
		t.Fatalf("err: %v", err)
	}
}

type brokenStarter struct{}

func (b *brokenStarter) StartDeviceFlow(site, proxy string) (map[string]any, *minimax.RefreshError) {
	return map[string]any{"device_code": "dev-1"}, nil
}
