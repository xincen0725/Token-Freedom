// Package workbuddy — P8 state-ledger tests. The ban/enable/label/egress
// cases port test_workbuddy_stability.py (lines 76-118) and
// test_workbuddy_native.py (lines 112-128 and 480-513); the model-cap and
// activity-day cases cover legacy workbuddy_state.py lines 162-266.
package workbuddy_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
)

func accountsDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "accounts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	return dir
}

// A ban survives a restart: a fresh load must not resurrect the account.
func TestABanSurvivesARestart(t *testing.T) {
	dir := accountsDir(t)
	writeAccountFile(t, dir, "a", goodPayload("a", nil))
	if err := workbuddy.SetBan(dir, "a", "账号存在异常行为"); err != nil {
		t.Fatalf("set ban: %v", err)
	}
	stored := workbuddy.LoadState(dir)
	if stored["a"]["banned"] != "账号存在异常行为" {
		t.Fatalf("stored = %v", stored["a"])
	}
	// The loader re-applies the verdict, and the account is not ready.
	rows := workbuddy.LoadAccountRecords(dir, "", func(text string) string { return text })
	workbuddy.ApplyStoredState(&rows[0], stored["a"])
	if rows[0].Enabled {
		t.Fatal("a banned account stayed enabled")
	}
	if !strings.HasPrefix(rows[0].DisabledReason, "banned:") {
		t.Fatalf("disabled reason = %q", rows[0].DisabledReason)
	}
	// The reason is clipped to 200 characters including the prefix.
	long := strings.Repeat("x", 400)
	if err := workbuddy.SetBan(dir, "a", long); err != nil {
		t.Fatalf("set ban: %v", err)
	}
	rows = workbuddy.LoadAccountRecords(dir, "", func(text string) string { return text })
	workbuddy.ApplyStoredState(&rows[0], workbuddy.LoadState(dir)["a"])
	if len(rows[0].DisabledReason) != 200 {
		t.Fatalf("reason length = %d, want 200", len(rows[0].DisabledReason))
	}
}

// Enabling clears the stored ban: the operator's click is the override the
// ban was waiting for.
func TestEnablingClearsTheStoredBan(t *testing.T) {
	dir := accountsDir(t)
	if err := workbuddy.SetBan(dir, "acct", "banned for testing"); err != nil {
		t.Fatalf("set ban: %v", err)
	}
	if err := workbuddy.SetEnabled(dir, "acct", true); err != nil {
		t.Fatalf("set enabled: %v", err)
	}
	entry := workbuddy.LoadState(dir)["acct"]
	if _, ok := entry["banned"]; ok {
		t.Fatalf("the ban survived enabling: %v", entry)
	}
	if _, ok := entry["banned_at"]; ok {
		t.Fatalf("banned_at survived enabling: %v", entry)
	}
	if entry["enabled"] != true {
		t.Fatalf("enabled = %v", entry["enabled"])
	}
}

// Disabling leaves the ban alone — the account is out either way, and a
// later re-enable must not resurrect the ban.
func TestDisablingLeavesTheBanAlone(t *testing.T) {
	dir := accountsDir(t)
	if err := workbuddy.SetBan(dir, "acct", "upstream said no"); err != nil {
		t.Fatalf("set ban: %v", err)
	}
	if err := workbuddy.SetEnabled(dir, "acct", false); err != nil {
		t.Fatalf("set enabled: %v", err)
	}
	entry := workbuddy.LoadState(dir)["acct"]
	if entry["banned"] != "upstream said no" {
		t.Fatalf("disabling dropped the ban: %v", entry)
	}
	if entry["enabled"] != false {
		t.Fatalf("enabled = %v", entry["enabled"])
	}
}

// Disable is remembered across a restart.
func TestDisableIsRemembered(t *testing.T) {
	dir := accountsDir(t)
	writeAccountFile(t, dir, "a", goodPayload("a", nil))
	if err := workbuddy.SetEnabled(dir, "a", false); err != nil {
		t.Fatalf("set enabled: %v", err)
	}
	rows := workbuddy.LoadAccountRecords(dir, "", func(text string) string { return text })
	workbuddy.ApplyStoredState(&rows[0], workbuddy.LoadState(dir)["a"])
	if rows[0].Enabled {
		t.Fatal("the disable was forgotten")
	}
	// An entry with no enabled key leaves the credential file's choice.
	writeAccountFile(t, dir, "b", goodPayload("b", nil))
	rows = workbuddy.LoadAccountRecords(dir, "", func(text string) string { return text })
	var b workbuddy.AccountFields
	for _, row := range rows {
		if row.UID == "b" {
			b = row
		}
	}
	workbuddy.ApplyStoredState(&b, map[string]any{"label": "kept"})
	if !b.Enabled {
		t.Fatal("an absent enabled key disabled the account")
	}
	if b.Label != "kept" {
		t.Fatalf("label = %q", b.Label)
	}
}

// A rename lives in the gateway's state file and is re-applied at load.
func TestARenameInTheStateFileSurvivesARestart(t *testing.T) {
	dir := accountsDir(t)
	writeAccountFile(t, dir, "acct", goodPayload("acct", nil))
	cleaned, err := workbuddy.SetLabel(dir, "acct", "  tingyuju9009@gmail.com  ")
	if err != nil || cleaned != "tingyuju9009@gmail.com" {
		t.Fatalf("label = %q err=%v", cleaned, err)
	}
	if got := workbuddy.LabelOf(dir, "acct"); got != "tingyuju9009@gmail.com" {
		t.Fatalf("label_of = %q", got)
	}
	rows := workbuddy.LoadAccountRecords(dir, "", func(text string) string { return text })
	workbuddy.ApplyStoredState(&rows[0], workbuddy.LoadState(dir)["acct"])
	if rows[0].Label != "tingyuju9009@gmail.com" {
		t.Fatalf("label after load = %q", rows[0].Label)
	}
	// The label is clipped to 120 characters and an empty value clears it.
	if _, err := workbuddy.SetLabel(dir, "acct", strings.Repeat("y", 200)); err != nil {
		t.Fatalf("set label: %v", err)
	}
	if got := workbuddy.LabelOf(dir, "acct"); len(got) != 120 {
		t.Fatalf("label length = %d, want 120", len(got))
	}
	if _, err := workbuddy.SetLabel(dir, "acct", "  "); err != nil {
		t.Fatalf("clear label: %v", err)
	}
	if got := workbuddy.LabelOf(dir, "acct"); got != "" {
		t.Fatalf("label = %q, want empty", got)
	}
}

// The exit binding lives in the state file and is re-applied at load.
func TestTheEgressBindingIsRemembered(t *testing.T) {
	dir := accountsDir(t)
	writeAccountFile(t, dir, "acct", goodPayload("acct", map[string]any{"egressId": "from-file"}))
	if _, err := workbuddy.SetEgress(dir, "acct", "  sg-01 "); err != nil {
		t.Fatalf("set egress: %v", err)
	}
	if got := workbuddy.EgressOf(dir, "acct"); got != "sg-01" {
		t.Fatalf("egress = %q", got)
	}
	rows := workbuddy.LoadAccountRecords(dir, "", func(text string) string { return text })
	workbuddy.ApplyStoredState(&rows[0], workbuddy.LoadState(dir)["acct"])
	if rows[0].EgressID != "sg-01" {
		t.Fatalf("egress after load = %q, want the stored binding", rows[0].EgressID)
	}
	// An empty binding removes the key; the file's own declaration stays.
	if _, err := workbuddy.SetEgress(dir, "acct", ""); err != nil {
		t.Fatalf("clear egress: %v", err)
	}
	if entry := workbuddy.LoadState(dir)["acct"]; entry["egress_id"] != nil {
		t.Fatalf("egress_id = %v", entry["egress_id"])
	}
}

// The reserve override keeps three states distinct across a round trip
// through the state file (the guards package tests the in-memory store).
func TestTheStateFileReserveOverrideKeepsThreeStatesDistinct(t *testing.T) {
	dir := accountsDir(t)
	own := 12.5
	stored, err := workbuddy.SetReserveOverride(dir, "acct", &own)
	if err != nil || stored == nil || *stored != 12.5 {
		t.Fatalf("stored = %v err=%v", stored, err)
	}
	if got := workbuddy.ReserveOverrideOf(dir, "acct"); got == nil || *got != 12.5 {
		t.Fatalf("read back = %v", got)
	}
	zero := 0.0
	stored, err = workbuddy.SetReserveOverride(dir, "acct", &zero)
	if err != nil || stored == nil || *stored != 0.0 {
		t.Fatalf("zero = %v err=%v", stored, err)
	}
	if got := workbuddy.ReserveOverrideOf(dir, "acct"); got == nil || *got != 0.0 {
		t.Fatalf("zero read back = %v", got)
	}
	stored, err = workbuddy.SetReserveOverride(dir, "acct", nil)
	if err != nil || stored != nil {
		t.Fatalf("clear = %v err=%v", stored, err)
	}
	if got := workbuddy.ReserveOverrideOf(dir, "acct"); got != nil {
		t.Fatalf("cleared read back = %v", got)
	}
}

// A negative floor would mean "keep spending after zero" — refused.
func TestTheStateFileRefusesANegativeReserveOverride(t *testing.T) {
	dir := accountsDir(t)
	negative := -1.0
	if _, err := workbuddy.SetReserveOverride(dir, "acct", &negative); err == nil {
		t.Fatal("a negative floor was accepted")
	}
	if got := workbuddy.ReserveOverrideOf(dir, "acct"); got != nil {
		t.Fatalf("a refused value was stored: %v", *got)
	}
}

// The stored override reaches the loaded account, and explicit zero must
// not collapse into "inherit".
func TestTheReserveOverrideReachesTheLoadedAccount(t *testing.T) {
	dir := accountsDir(t)
	writeAccountFile(t, dir, "acct", goodPayload("acct", nil))
	zero := 0.0
	if _, err := workbuddy.SetReserveOverride(dir, "acct", &zero); err != nil {
		t.Fatalf("set override: %v", err)
	}
	rows := workbuddy.LoadAccountRecords(dir, "", func(text string) string { return text })
	workbuddy.ApplyStoredState(&rows[0], workbuddy.LoadState(dir)["acct"])
	if rows[0].ReserveCreditsOverride == nil {
		t.Fatal("an explicit zero was read as inherit")
	}
	if *rows[0].ReserveCreditsOverride != 0 {
		t.Fatalf("override = %v, want 0", *rows[0].ReserveCreditsOverride)
	}
	// An unreadable stored value leaves the account inheriting rather than
	// guessing a floor.
	rows = workbuddy.LoadAccountRecords(dir, "", func(text string) string { return text })
	workbuddy.ApplyStoredState(&rows[0], map[string]any{"reserve_credits_override": "not a number"})
	if rows[0].ReserveCreditsOverride != nil {
		t.Fatalf("override = %v, want inherit", *rows[0].ReserveCreditsOverride)
	}
}

// A model cap is written with its reset instant and dropped on write once
// it has expired — but an expired cap read back still carries its anchor.
func TestModelCapsStoreDropsExpiredOnWriteAndKeepsTheAnchorOnRead(t *testing.T) {
	dir := accountsDir(t)
	now := 1_700_000_000.0
	if err := workbuddy.SetModelCap(dir, "acct", "glm-5.3", now+600, now); err != nil {
		t.Fatalf("set cap: %v", err)
	}
	caps := workbuddy.ModelCaps(dir, "acct")
	if caps["glm-5.3"] != now+600 {
		t.Fatalf("caps = %v", caps)
	}
	// A cap whose reset is already in the past is refused at write.
	if err := workbuddy.SetModelCap(dir, "acct", "old-model", now-10, now); err != nil {
		t.Fatalf("set expired cap: %v", err)
	}
	if _, ok := workbuddy.ModelCaps(dir, "acct")["old-model"]; ok {
		t.Fatal("an already-expired cap was written")
	}
	// Writing a new cap drops the ones that have expired since.
	later := now + 700
	if err := workbuddy.SetModelCap(dir, "acct", "kimi-k3", later+600, later); err != nil {
		t.Fatalf("set later cap: %v", err)
	}
	caps = workbuddy.ModelCaps(dir, "acct")
	if _, ok := caps["glm-5.3"]; ok {
		t.Fatalf("the expired cap survived a later write: %v", caps)
	}
	if caps["kimi-k3"] != later+600 {
		t.Fatalf("caps = %v", caps)
	}
	// The re-armed account view carries percent 100 and the upstream source.
	writeAccountFile(t, dir, "acct", goodPayload("acct", nil))
	rows := workbuddy.LoadAccountRecords(dir, "", func(text string) string { return text })
	workbuddy.ApplyStoredState(&rows[0], workbuddy.LoadState(dir)["acct"])
	quota := rows[0].ModelQuota["kimi-k3"]
	if quota["percent"] != 100 || quota["reset_at"] != later+600 || quota["reset_source"] != "upstream" {
		t.Fatalf("model quota = %v", quota)
	}
}

// A successful request clears one model's cap, and an empty cap map drops
// the whole key.
func TestClearModelCapDropsOneModelAndThenTheMap(t *testing.T) {
	dir := accountsDir(t)
	now := 1_700_000_000.0
	if err := workbuddy.SetModelCap(dir, "acct", "glm-5.3", now+600, now); err != nil {
		t.Fatalf("set cap: %v", err)
	}
	if err := workbuddy.SetModelCap(dir, "acct", "kimi-k3", now+600, now); err != nil {
		t.Fatalf("set cap: %v", err)
	}
	if err := workbuddy.ClearModelCap(dir, "acct", "glm-5.3"); err != nil {
		t.Fatalf("clear cap: %v", err)
	}
	caps := workbuddy.ModelCaps(dir, "acct")
	if _, ok := caps["glm-5.3"]; ok {
		t.Fatalf("the cleared cap is still there: %v", caps)
	}
	if _, ok := caps["kimi-k3"]; !ok {
		t.Fatalf("the wrong cap was cleared: %v", caps)
	}
	if err := workbuddy.ClearModelCap(dir, "acct", "kimi-k3"); err != nil {
		t.Fatalf("clear cap: %v", err)
	}
	entry := workbuddy.LoadState(dir)["acct"]
	if _, ok := entry["model_caps"]; ok {
		t.Fatalf("an empty model_caps map was left in the state file: %v", entry)
	}
	// Clearing an unknown model or unknown account is a no-op, not an error.
	if err := workbuddy.ClearModelCap(dir, "ghost", "m"); err != nil {
		t.Fatalf("clear on unknown account: %v", err)
	}
	if err := workbuddy.ClearModelCap(dir, "acct", "unknown-model"); err != nil {
		t.Fatalf("clear on unknown model: %v", err)
	}
}

// The activity day round-trips as a local date string.
func TestActivityDayRoundTrips(t *testing.T) {
	dir := accountsDir(t)
	if got := workbuddy.ActivityDay(dir, "acct"); got != "" {
		t.Fatalf("activity day = %q, want empty", got)
	}
	if err := workbuddy.SetActivityDay(dir, "acct", "2026-12-23"); err != nil {
		t.Fatalf("set activity day: %v", err)
	}
	if got := workbuddy.ActivityDay(dir, "acct"); got != "2026-12-23" {
		t.Fatalf("activity day = %q", got)
	}
}

// ClearState drops one account's whole record, and clearing an unknown
// account leaves the file untouched.
func TestClearStateDropsOneRecord(t *testing.T) {
	dir := accountsDir(t)
	if _, err := workbuddy.SetLabel(dir, "acct", "kept"); err != nil {
		t.Fatalf("set label: %v", err)
	}
	if _, err := workbuddy.SetLabel(dir, "other", "kept"); err != nil {
		t.Fatalf("set label: %v", err)
	}
	if err := workbuddy.ClearState(dir, "acct"); err != nil {
		t.Fatalf("clear: %v", err)
	}
	state := workbuddy.LoadState(dir)
	if _, ok := state["acct"]; ok {
		t.Fatalf("acct survived clear: %v", state)
	}
	if state["other"]["label"] != "kept" {
		t.Fatalf("other was dropped: %v", state)
	}
	if err := workbuddy.ClearState(dir, "ghost"); err != nil {
		t.Fatalf("clear on unknown account: %v", err)
	}
}

// A missing or corrupt state file reads as empty — never as a failure.
func TestAMissingStateFileReadsAsEmpty(t *testing.T) {
	dir := accountsDir(t)
	if got := workbuddy.LoadState(dir); len(got) != 0 {
		t.Fatalf("state = %v", got)
	}
	if got := workbuddy.LabelOf(dir, "acct"); got != "" {
		t.Fatalf("label = %q", got)
	}
	path := workbuddy.StatePath(dir)
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if got := workbuddy.LoadState(dir); len(got) != 0 {
		t.Fatalf("corrupt state = %v", got)
	}
	// A wrong top-level shape is also empty.
	if err := os.WriteFile(path, []byte(`{"accounts": []}`), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if got := workbuddy.LoadState(dir); len(got) != 0 {
		t.Fatalf("wrong-shape state = %v", got)
	}
}

// LoadAccountsWithState is the legacy load_accounts: every reader sees the
// stored bans and overrides without calling the overlay step itself.
func TestLoadAccountsWithStateAppliesEveryStoredOverlay(t *testing.T) {
	dir := accountsDir(t)
	writeAccountFile(t, dir, "acct", goodPayload("acct", nil))
	writeAccountFile(t, dir, "banned", goodPayload("banned", nil))
	if err := workbuddy.SetBan(dir, "banned", "账号存在异常行为"); err != nil {
		t.Fatalf("set ban: %v", err)
	}
	if _, err := workbuddy.SetLabel(dir, "acct", "me@example.com"); err != nil {
		t.Fatalf("set label: %v", err)
	}
	if _, err := workbuddy.SetEgress(dir, "acct", "sg-01"); err != nil {
		t.Fatalf("set egress: %v", err)
	}
	now := float64(1_700_000_000)
	if _, err := workbuddy.SetReserveOverride(dir, "acct", ptrFloat(0)); err != nil {
		t.Fatalf("set override: %v", err)
	}
	if err := workbuddy.SetModelCap(dir, "acct", "glm-5.3", now+600, now); err != nil {
		t.Fatalf("set cap: %v", err)
	}
	rows := workbuddy.LoadAccountsWithState(dir, "", func(text string) string { return text })
	byUID := map[string]workbuddy.AccountFields{}
	for _, row := range rows {
		byUID[row.UID] = row
	}
	acct := byUID["acct"]
	if acct.Label != "me@example.com" || acct.EgressID != "sg-01" {
		t.Fatalf("overlays = %+v", acct)
	}
	if acct.ReserveCreditsOverride == nil || *acct.ReserveCreditsOverride != 0 {
		t.Fatalf("floor = %v, want an explicit zero", acct.ReserveCreditsOverride)
	}
	if acct.ModelQuota["glm-5.3"]["reset_at"] != now+600 {
		t.Fatalf("model quota = %v", acct.ModelQuota)
	}
	banned := byUID["banned"]
	if banned.Enabled || !strings.HasPrefix(banned.DisabledReason, "banned:") {
		t.Fatalf("banned = %+v", banned)
	}
}

func ptrFloat(value float64) *float64 { return &value }

// The state file is JSON beside the accounts directory, and a write leaves
// no temp file behind.
func TestTheStateFileSitsBesideTheAccountsDirectory(t *testing.T) {
	dir := accountsDir(t)
	if _, err := workbuddy.SetLabel(dir, "acct", "x"); err != nil {
		t.Fatalf("set label: %v", err)
	}
	path := workbuddy.StatePath(dir)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		t.Fatalf("state is not json: %s", raw)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatalf("a temp file was left behind: %s", entry.Name())
		}
	}
}
