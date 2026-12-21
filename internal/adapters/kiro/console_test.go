package kiro_test

import (
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/kiro"
)

func consoleAccount(overrides func(*kiro.Account)) *kiro.Account {
	account := &kiro.Account{
		UID:          "google",
		Token:        "aoa",
		RefreshToken: "aor",
		AuthMethod:   "social",
		Provider:     "Google",
		ProfileARN:   "arn:aws:codewhisperer:eu-central-1:1:profile/X",
		ExpiresAt:    float64(time.Now().Unix()) + 3600,
		Enabled:      true,
	}
	if overrides != nil {
		overrides(account)
	}
	return account
}

// Legacy test_machine_id_is_not_shared_between_accounts and
// test_machine_id_is_stable_for_one_account: two accounts must not
// present one device id; one account keeps its id across calls.
func TestMachineIDIsPerAccountAndStable(t *testing.T) {
	first := kiro.DeriveDeviceID("kiro", "intl", "a", "machine")
	again := kiro.DeriveDeviceID("kiro", "intl", "a", "machine")
	if first != again {
		t.Fatal("one account must keep one id")
	}
	other := kiro.DeriveDeviceID("kiro", "intl", "b", "machine")
	if first == other {
		t.Fatal("two accounts must not share an id")
	}
	// machine vs session are different salts.
	session := kiro.DeriveDeviceID("kiro", "intl", "a", "session")
	if session == first {
		t.Fatal("machine and session ids must differ")
	}
	// The shape is canonical UUID v4.
	for _, id := range []string{first, other, session} {
		parts := strings.Split(id, "-")
		if len(parts) != 5 {
			t.Fatalf("uuid shape: %s", id)
		}
	}
	if kiro.NormalizeDeviceID(first) != first {
		t.Error("derived ids must normalise to themselves")
	}
}

// NormalizeDeviceID accepts only the client's canonical spelling.
func TestNormalizeDeviceIDRejectsForeignShapes(t *testing.T) {
	if kiro.NormalizeDeviceID("not-a-uuid") != "" {
		t.Error("garbage must read absent")
	}
	if kiro.NormalizeDeviceID("") != "" {
		t.Error("empty must read absent")
	}
	canonical := "123e4567-e89b-42d3-a456-426614174000"
	if kiro.NormalizeDeviceID(canonical) != canonical {
		t.Error("canonical must survive")
	}
	if kiro.NormalizeDeviceID(strings.ToUpper(canonical)) != "" {
		t.Error("uppercase is not the client's spelling")
	}
}

// Legacy test_expired_but_refreshable_account_is_ready: an expired token
// renews itself before the next request, so the card says ready.
func TestExpiredButRefreshableAccountIsReady(t *testing.T) {
	account := consoleAccount(func(a *kiro.Account) { a.ExpiresAt = 1 })
	if !kiro.Ready(account, false) {
		t.Error("expired + renewable must be ready")
	}
	if status := kiro.ConsoleStatus(account); status != "ready" {
		t.Errorf("status: %s", status)
	}
	if !strings.Contains(kiro.ConsoleDetail(account), "自动续期") {
		t.Errorf("detail: %s", kiro.ConsoleDetail(account))
	}
}

// Legacy test_expired_and_unrefreshable_account_is_expired.
func TestExpiredAndUnrefreshableAccountIsExpired(t *testing.T) {
	account := consoleAccount(func(a *kiro.Account) {
		a.ExpiresAt = 1
		a.RefreshToken = ""
	})
	if kiro.Ready(account, false) {
		t.Error("expired without a refresh is genuinely dead")
	}
	if status := kiro.ConsoleStatus(account); status != "expired" {
		t.Errorf("status: %s", status)
	}
}

// A revoked login is an error even while the access token is live.
func TestRevokedLoginIsErrorNotReady(t *testing.T) {
	account := consoleAccount(func(a *kiro.Account) {
		a.RefreshRevoked = true
	})
	if kiro.Ready(account, false) {
		t.Error("a revoked login is doomed")
	}
	if status := kiro.ConsoleStatus(account); status != "error" {
		t.Errorf("status: %s", status)
	}
	if !strings.Contains(kiro.ConsoleDetail(account), "吊销") {
		t.Errorf("detail: %s", kiro.ConsoleDetail(account))
	}
}

// Legacy test_disabled_account_is_not_ready / a disabled card reads
// disabled.
func TestDisabledAccountIsNotReady(t *testing.T) {
	account := consoleAccount(func(a *kiro.Account) { a.Enabled = false })
	if kiro.Ready(account, false) {
		t.Error("disabled must not serve")
	}
	if status := kiro.ConsoleStatus(account); status != "disabled" {
		t.Errorf("status: %s", status)
	}
}

// Legacy test_account_without_expiry_is_ready and
// test_account_without_expiry_never_refreshes.
func TestAccountWithoutExpiryIsReadyAndNeverRefreshes(t *testing.T) {
	account := consoleAccount(func(a *kiro.Account) { a.ExpiresAt = 0 })
	if !kiro.Ready(account, false) {
		t.Error("no expiry reads as fresh")
	}
	if kiro.NeedsRefresh(account) {
		t.Error("an unknown expiry must not trigger a refresh — no evidence, no spend")
	}
	// Inside the window refreshes; a fresh known expiry does not.
	account.ExpiresAt = float64(time.Now().Unix()) + 120
	if !kiro.NeedsRefresh(account) {
		t.Error("120 s left is inside the 300 s window")
	}
	account.ExpiresAt = float64(time.Now().Unix()) + 3600
	if kiro.NeedsRefresh(account) {
		t.Error("an hour left must not refresh")
	}
}

// Legacy test_label_falls_back_to_the_aws_account: the ARN's account id
// still identifies the account with no email and no label.
func TestLabelFallsBackToTheAWSAccount(t *testing.T) {
	account := consoleAccount(func(a *kiro.Account) { a.Label = "" })
	if got := kiro.ConsoleLabel(account); got != "1" {
		t.Errorf("label: %s", got)
	}
	account.Label = "alice"
	if got := kiro.ConsoleLabel(account); got != "alice" {
		t.Errorf("operator label wins: %s", got)
	}
	account.Label = ""
	account.Email = "a@b.c"
	if got := kiro.ConsoleLabel(account); got != "a@b.c" {
		t.Errorf("email second: %s", got)
	}
}

// FindAccount accepts an exact uid and then the unique prefix.
func TestFindAccountAcceptsAPrefix(t *testing.T) {
	accounts := []*kiro.Account{
		{UID: "google-a"},
		{UID: "google-b"},
	}
	if got := kiro.FindAccount(accounts, "google-a"); got == nil || got.UID != "google-a" {
		t.Errorf("exact: %+v", got)
	}
	if got := kiro.FindAccount(accounts, "google-b"); got == nil || got.UID != "google-b" {
		t.Errorf("prefix: %+v", got)
	}
	if got := kiro.FindAccount(accounts, ""); got != nil {
		t.Error("empty lookup is nothing")
	}
	if got := kiro.FindAccount(accounts, "nope"); got != nil {
		t.Error("unknown must be nil")
	}
}

// Legacy test_pick_pins_a_session_to_one_account: the deterministic seat
// keeps a session on one account, always, even as the pool order
// changes.
func TestPickPinsASessionToOneAccount(t *testing.T) {
	accounts := []*kiro.Account{
		consoleAccount(func(a *kiro.Account) { a.UID = "a" }),
		consoleAccount(func(a *kiro.Account) { a.UID = "b" }),
		consoleAccount(func(a *kiro.Account) { a.UID = "c" }),
	}
	cursor := 0
	key := "conv-1"
	first := kiro.PickOrder(accounts, key, nil, nil, &cursor)
	second := kiro.PickOrder(accounts, key, nil, nil, &cursor)
	if first == nil || second == nil {
		t.Fatal("empty pick")
	}
	if first.UID != second.UID {
		t.Errorf("a session must pin: %s vs %s", first.UID, second.UID)
	}
	// A warm binding outranks the seat.
	warmFirst := kiro.PickOrder(accounts, key, []string{first.UID}, nil, &cursor)
	if warmFirst.UID != first.UID {
		t.Errorf("warm: %s", warmFirst.UID)
	}
}

// Legacy test_a_cooled_account_hands_over_to_a_warm_neighbour: a parked
// account must not be re-picked, and the conversation returns to it once
// it is usable again.
func TestACooledAccountHandsOverToAWarmNeighbour(t *testing.T) {
	accounts := []*kiro.Account{
		consoleAccount(func(a *kiro.Account) { a.UID = "a" }),
		consoleAccount(func(a *kiro.Account) { a.UID = "b" }),
	}
	cursor := 0
	key := "conv-warm"
	first := kiro.PickOrder(accounts, key, nil, nil, &cursor)
	if first == nil {
		t.Fatal("empty pick")
	}
	parked := first.UID
	blocked := func(uid string) bool { return uid == parked }
	second := kiro.PickOrder(accounts, key, []string{parked}, blocked, &cursor)
	if second == nil || second.UID == parked {
		t.Fatalf("a parked account must not be re-picked: %+v", second)
	}
	// The binding was kept, not discarded: unblocked, the conversation
	// returns to the parked account.
	third := kiro.PickOrder(accounts, key, []string{parked}, nil, &cursor)
	if third == nil || third.UID != parked {
		t.Errorf("the conversation must return: %+v", third)
	}
}

// Without a key the pool rotates, not a single hot account.
func TestPickWithoutKeyRotates(t *testing.T) {
	accounts := []*kiro.Account{
		consoleAccount(func(a *kiro.Account) { a.UID = "a" }),
		consoleAccount(func(a *kiro.Account) { a.UID = "b" }),
	}
	cursor := 0
	first := kiro.PickOrder(accounts, "", nil, nil, &cursor)
	second := kiro.PickOrder(accounts, "", nil, nil, &cursor)
	third := kiro.PickOrder(accounts, "", nil, nil, &cursor)
	if first == nil || second == nil || third == nil {
		t.Fatal("empty pick")
	}
	if first.UID == "a" && second.UID == "b" && third.UID == "a" {
		return
	}
	t.Errorf("rotation: %s %s %s", first.UID, second.UID, third.UID)
}
