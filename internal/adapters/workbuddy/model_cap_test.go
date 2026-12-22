// Package workbuddy — P8 model-cap tests. The reset-instant, quota-wall,
// model-daily-limit, retry-after, persistence and panel cases port
// test_workbuddy_stability.py lines 504-723 verbatim.
package workbuddy_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
)

func accountFor(t *testing.T) *workbuddy.AccountFields {
	t.Helper()
	return &workbuddy.AccountFields{
		UID: "a", Domain: "www.workbuddy.ai", Realm: "intl",
		AccessToken: "tok", Enabled: true, ModelQuota: map[string]map[string]any{},
	}
}

// The reset instant is read from the resetAt field, and only while it is
// still ahead of us.
func TestTheResetInstantIsReadFromTheResetAtField(t *testing.T) {
	now := float64(time.Now().Unix())
	future := int(now) + 3600
	raw := []byte(`{"code":6004,"msg":"usage exceeds frequency limit","resetAt":` +
		strconv.Itoa(future) + `}`)
	if got := workbuddy.ResetEpoch(raw, now); got != float64(future) {
		t.Fatalf("reset epoch = %v, want %v", got, future)
	}
	// A stale instant is not a wait.
	past := int(now) - 10
	stale := []byte(`{"code":6004,"resetAt":` + strconv.Itoa(past) + `}`)
	if got := workbuddy.ResetEpoch(stale, now); got != 0 {
		t.Fatalf("stale reset epoch = %v, want 0", got)
	}
	// Milliseconds are converted.
	millis := []byte(`{"data":{"resetAt":` + strconv.Itoa((future)*1000) + `}}`)
	if got := workbuddy.ResetEpoch(millis, now); got != float64(future) {
		t.Fatalf("millisecond reset epoch = %v, want %v", got, future)
	}
	// The snake_case spelling and the wrapped error/detail holders work too.
	snake := []byte(`{"error":{"reset_at":"` + strconv.Itoa(future) + `"}}`)
	if got := workbuddy.ResetEpoch(snake, now); got != float64(future) {
		t.Fatalf("snake reset epoch = %v, want %v", got, future)
	}
}

// The English wall-clock wording: "will reset at YYYY-MM-DD HH:MM:SS UTC+8".
func TestTheResetInstantIsReadFromTheEnglishWallClock(t *testing.T) {
	now := float64(time.Now().Unix())
	future := time.Unix(int64(now)+7200+8*3600, 0).UTC()
	stamp := future.Format("2006-01-02 15:04:05")
	raw := []byte(`{"code":6004,"msg":"your usage will reset at ` + stamp + ` UTC+8"}`)
	parsed := workbuddy.ResetEpoch(raw, now)
	want := float64(future.Unix()) - 8*3600
	if parsed < want-1 || parsed > want+1 {
		t.Fatalf("parsed = %v, want %v (±1)", parsed, want)
	}
}

// The Chinese wording with the same wall clock.
func TestTheResetInstantIsReadFromTheChineseWording(t *testing.T) {
	now := float64(time.Now().Unix())
	future := time.Unix(int64(now)+10800+8*3600, 0).UTC()
	stamp := future.Format("2006-01-02 15:04:05")
	raw := []byte(`{"code":6004,"msg":"您的使用量已超出频率限制，将在 ` + stamp + ` UTC+8 重置"}`)
	parsed := workbuddy.ResetEpoch(raw, now)
	want := float64(future.Unix()) - 8*3600
	if parsed < want-1 || parsed > want+1 {
		t.Fatalf("parsed = %v, want %v (±1)", parsed, want)
	}
	// A negative offset with minutes is handled the same way.
	future = time.Unix(int64(now)+7200-5*3600-30*60, 0).UTC()
	stamp = future.Format("2006-01-02 15:04:05")
	raw = []byte(`{"code":6004,"msg":"reset at ` + stamp + ` UTC-05:30"}`)
	parsed = workbuddy.ResetEpoch(raw, now)
	want = float64(future.Unix()) + 5*3600 + 30*60
	if parsed < want-1 || parsed > want+1 {
		t.Fatalf("negative-offset parse = %v, want %v (±1)", parsed, want)
	}
}

// No invented time: the caller falls back to its own estimate.
func TestABodyWithoutAResetInstantSaysSo(t *testing.T) {
	now := float64(time.Now().Unix())
	if got := workbuddy.ResetEpoch([]byte(`{"code":6004,"msg":"too many requests"}`), now); got != 0 {
		t.Fatalf("reset epoch = %v, want 0", got)
	}
	if got := workbuddy.ResetEpoch([]byte("not json at all"), now); got != 0 {
		t.Fatalf("unparseable body = %v, want 0", got)
	}
}

// A noted quota wall writes the model cap with the stated instant and the
// account-level cooldown follows the reset time.
func TestAQuotaWallUsesTheUpstreamResetTime(t *testing.T) {
	account := accountFor(t)
	now := float64(time.Now().Unix())
	reset := now + 120
	account.ModelQuota["deepseek-v4.1-flash"] = map[string]any{
		"percent": 90.0, "reset_at": reset,
	}
	account.NoteFailure(workbuddy.FailureDecisionView{
		Action: "quota_reset", Code: "quota_exhausted", PlatformCode: "6004",
	}, "wall", "workbuddy/deepseek-v4.1-flash", 0, 0, now, "")
	if !(account.CooldownUntil-now > 100 && account.CooldownUntil-now <= 125) {
		t.Fatalf("cooldown = %.0fs, want about 120", account.CooldownUntil-now)
	}
	if account.ModelQuota["deepseek-v4.1-flash"]["percent"] != 100 {
		t.Fatalf("percent = %v, want 100", account.ModelQuota["deepseek-v4.1-flash"]["percent"])
	}
}

// 6004 is model-scoped: the account keeps serving its other models.
func TestAModelDailyLimitDoesNotParkTheWholeAccount(t *testing.T) {
	account := accountFor(t)
	now := float64(time.Now().Unix())
	account.NoteFailure(workbuddy.FailureDecisionView{
		Action: "quota_reset", Code: "model_daily_limit", PlatformCode: "6004",
	}, "wall", "workbuddy/deepseek-v4.1-flash", 0, 0, now, "")
	if account.CooldownUntil != 0 {
		t.Fatalf("cooldown = %v, want 0 (the account stays in the pool)", account.CooldownUntil)
	}
	if account.ModelQuota["deepseek-v4.1-flash"]["percent"] != 100 {
		t.Fatalf("percent = %v, want 100", account.ModelQuota["deepseek-v4.1-flash"]["percent"])
	}
	if account.ModelExhausted("workbuddy/glm-5.3", now) {
		t.Fatal("a different model was marked exhausted")
	}
	if !account.ModelExhausted("workbuddy/deepseek-v4.1-flash", now) {
		t.Fatal("the walled model was not marked exhausted")
	}
	// An estimated reset is recorded as estimated (local midnight).
	if source := account.ModelQuota["deepseek-v4.1-flash"]["reset_source"]; source != "estimated" {
		t.Fatalf("reset_source = %v, want estimated", source)
	}
}

// Retry-After overrides the default cooldown.
func TestRetryAfterOverridesTheDefaultCooldown(t *testing.T) {
	account := accountFor(t)
	now := float64(time.Now().Unix())
	account.NoteFailure(workbuddy.FailureDecisionView{
		Action: "cooldown", CooldownSeconds: 60, Code: "rate_limited",
	}, "slow down", "", 300, 0, now, "")
	if account.CooldownUntil-now < 290 {
		t.Fatalf("cooldown = %.0fs, want about 300", account.CooldownUntil-now)
	}
}

// A stated cap survives a reload; a guessed midnight does not.
func TestAStatedCapSurvivesAReloadAndAGuessDoesNot(t *testing.T) {
	dir := accountsDir(t)
	writeAccountFile(t, dir, "acct", goodPayload("acct", nil))
	now := float64(time.Now().Unix())
	account := &workbuddy.AccountFields{
		UID: "acct", Domain: "www.workbuddy.ai", Realm: "intl",
		AccessToken: "tok", Enabled: true, ModelQuota: map[string]map[string]any{},
	}
	reset := now + 3600
	account.NoteFailure(workbuddy.FailureDecisionView{
		Action: "quota_reset", Code: "model_daily_limit", PlatformCode: "6004",
	}, "wall", "glm-5.3", 0, reset, now, dir)
	reloaded := workbuddy.LoadAccountsWithState(dir, "", func(text string) string { return text })[0]
	quota := reloaded.ModelQuota["glm-5.3"]
	if quota["percent"] != 100 {
		t.Fatalf("percent = %v", quota["percent"])
	}
	if got, _ := quota["reset_at"].(float64); got < reset-1 || got > reset+1 {
		t.Fatalf("reset_at = %v, want %v", got, reset)
	}
	if quota["reset_source"] != "upstream" {
		t.Fatalf("reset_source = %v", quota["reset_source"])
	}
	if !reloaded.ModelExhausted("glm-5.3", now) {
		t.Fatal("the reloaded cap did not mark the model exhausted")
	}
	// A guessed reset writes nothing to the state file.
	guessed := &workbuddy.AccountFields{
		UID: "acct", Domain: "www.workbuddy.ai", Realm: "intl",
		AccessToken: "tok", Enabled: true, ModelQuota: map[string]map[string]any{},
	}
	guessed.NoteFailure(workbuddy.FailureDecisionView{
		Action: "quota_reset", Code: "model_daily_limit", PlatformCode: "6004",
	}, "wall", "kimi-k3", 0, 0, now, dir)
	if guessed.ModelQuota["kimi-k3"]["reset_source"] != "estimated" {
		t.Fatalf("reset_source = %v, want estimated", guessed.ModelQuota["kimi-k3"]["reset_source"])
	}
	reloaded = workbuddy.LoadAccountsWithState(dir, "", func(text string) string { return text })[0]
	if _, ok := reloaded.ModelQuota["kimi-k3"]; ok {
		t.Fatal("a guessed midnight was persisted")
	}
}

// A served turn clears the cap in memory and on disk.
func TestAServedTurnClearsTheCap(t *testing.T) {
	dir := accountsDir(t)
	account := &workbuddy.AccountFields{
		UID: "acct", ModelQuota: map[string]map[string]any{},
	}
	now := float64(time.Now().Unix())
	account.NoteFailure(workbuddy.FailureDecisionView{
		Action: "quota_reset", Code: "model_daily_limit", PlatformCode: "6004",
	}, "wall", "glm-5.3", 0, now+3600, now, dir)
	if len(workbuddy.ModelCaps(dir, "acct")) == 0 {
		t.Fatal("the cap was not persisted")
	}
	account.MarkModelOK("workbuddy/glm-5.3", dir)
	if _, ok := account.ModelQuota["glm-5.3"]; ok {
		t.Fatal("the cap survived a served turn in memory")
	}
	if caps := workbuddy.ModelCaps(dir, "acct"); len(caps) != 0 {
		t.Fatalf("caps on disk = %v, want empty", caps)
	}
	// Marking an unknown model is a no-op.
	account.MarkModelOK("workbuddy/unknown", dir)
}

// An expired entry is cleared on sight.
func TestAnExpiredCeilingIsClearedOnSight(t *testing.T) {
	account := accountFor(t)
	now := float64(time.Now().Unix())
	account.ModelQuota["glm-5.3"] = map[string]any{
		"percent": 100.0, "reset_at": now - 5,
	}
	if account.ModelExhausted("glm-5.3", now) {
		t.Fatal("an expired ceiling still marked the model exhausted")
	}
	if _, ok := account.ModelQuota["glm-5.3"]; ok {
		t.Fatal("the expired entry was not cleared")
	}
	// A cap below 100 percent is not a wall.
	account.ModelQuota["kimi-k3"] = map[string]any{"percent": 87.0, "reset_at": now + 600}
	if account.ModelExhausted("kimi-k3", now) {
		t.Fatal("a 87% reading was treated as a wall")
	}
}

// A ban is persisted and the account carries the verdict.
func TestABanIsPersistedWithTheShortReason(t *testing.T) {
	dir := accountsDir(t)
	account := &workbuddy.AccountFields{UID: "acct", ModelQuota: map[string]map[string]any{}}
	now := float64(time.Now().Unix())
	long := strings.Repeat("异", 200)
	account.NoteFailure(workbuddy.FailureDecisionView{
		Action: "ban_account", Code: "risk_control", PlatformCode: "11140",
	}, long, "", 0, 0, now, dir)
	if !strings.HasPrefix(account.DisabledReason, "banned: ") {
		t.Fatalf("disabled reason = %q", account.DisabledReason)
	}
	if len(account.DisabledReason) > 200 {
		t.Fatalf("reason length = %d, want at most 200", len(account.DisabledReason))
	}
	stored := workbuddy.LoadState(dir)["acct"]
	if stored["banned"] == nil {
		t.Fatalf("the ban was not persisted: %v", stored)
	}
}

// An auth failure disables the account without a ban record.
func TestAnAuthFailureDisablesWithoutABanRecord(t *testing.T) {
	dir := accountsDir(t)
	account := &workbuddy.AccountFields{UID: "acct", ModelQuota: map[string]map[string]any{}}
	account.NoteFailure(workbuddy.FailureDecisionView{
		Action: "disable_account", Code: "auth_expired",
	}, "token expired", "", 0, 0, float64(time.Now().Unix()), dir)
	if !strings.HasPrefix(account.DisabledReason, "auth: ") {
		t.Fatalf("disabled reason = %q", account.DisabledReason)
	}
	if len(workbuddy.LoadState(dir)) != 0 {
		t.Fatal("an auth failure wrote a ban record")
	}
}

// A model wall with a stated reset writes the cap and returns without
// cooldown; a model wall with no state dir still records the model row.
func TestAModelWallAlwaysRecordsTheModelRow(t *testing.T) {
	account := accountFor(t)
	now := float64(time.Now().Unix())
	account.NoteFailure(workbuddy.FailureDecisionView{
		Action: "quota_reset", Code: "model_daily_limit", PlatformCode: "6008",
	}, "wall", "glm-5.3", 0, now+600, now, "")
	entry := account.ModelQuota["glm-5.3"]
	if entry == nil || entry["percent"] != 100 || entry["reset_source"] != "upstream" {
		t.Fatalf("entry = %v", entry)
	}
	if account.CooldownUntil != 0 {
		t.Fatalf("cooldown = %v, want 0", account.CooldownUntil)
	}
	if account.LastError != "wall" {
		t.Fatalf("last error = %q", account.LastError)
	}
}
