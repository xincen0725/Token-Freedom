package workbuddy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
)

func seedIntlAccounts(t *testing.T, dir string, uids ...string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, uid := range uids {
		row := map[string]any{
			"uid": uid, "domain": "www.workbuddy.ai", "realm": "intl",
			"accessToken": "tok-" + uid, "enabled": true,
		}
		raw, _ := json.Marshal(row)
		if err := os.WriteFile(filepath.Join(dir, uid+".json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func runnerAccounts(dir string, uids ...string) func() []ActivityAccountRun {
	return func() []ActivityAccountRun {
		fields := LoadPoolAccounts(dir, "")
		out := make([]ActivityAccountRun, 0, len(fields))
		for _, f := range fields {
			out = append(out, ActivityAccountRun{
				UID: f.UID, Realm: f.Realm, Email: f.Email, Nickname: f.Nickname,
				AccessToken: f.AccessToken, Ready: f.Enabled, AccountsDir: dir,
			})
		}
		return out
	}
}

func TestActivityTickGatesAndRecordsManualAndScheduled(t *testing.T) {
	dir := t.TempDir()
	seedIntlAccounts(t, dir, "u1", "u2")
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	runner := &ActivityRunner{
		Accounts:        runnerAccounts(dir, "u1", "u2"),
		RuntimeSettings: func() *runtimesettings.Settings { return settings },
		Now:             func() time.Time { return time.Date(2026, 12, 31, 2, 0, 0, 0, time.Local) },
	}
	ran := []string{}
	runner.RunAccount = func(account ActivityAccount, prompt, model string, wait float64) map[string]any {
		ran = append(ran, account.UID+"|"+model)
		return map[string]any{"ok": true, "status": "completed", "chunks": 2, "model": model, "elapsed_ms": 120}
	}
	// Off by default: nothing runs.
	runner.ActivityTick(t.Context())
	if len(ran) != 0 {
		t.Fatalf("ran while off: %v", ran)
	}

	settings.UpdateFrom(map[string]any{"daily_activity_enabled": true, "daily_activity_model": "hy3"})
	// Before hour gate: off.
	runner.Now = func() time.Time { return time.Date(2026, 12, 31, 0, 30, 0, 0, time.Local) }
	runner.ActivityTick(t.Context())
	if len(ran) != 0 {
		t.Fatalf("ran before ActivityHour: %v", ran)
	}

	// Platform disabled gate.
	settings.SetPlatformEnabled("workbuddy", false)
	runner.Now = func() time.Time { return time.Date(2026, 12, 31, 2, 0, 0, 0, time.Local) }
	runner.ActivityTick(t.Context())
	if len(ran) != 0 {
		t.Fatalf("ran while platform off: %v", ran)
	}
	settings.SetPlatformEnabled("workbuddy", true)

	// Runs once per account per day; second tick skips both via activity_day.
	runner.ActivityTick(t.Context())
	runner.ActivityTick(t.Context())
	if strings.Join(ran, ",") != "u1|hy3,u2|hy3" {
		t.Fatalf("scheduled runs = %v", ran)
	}
	rows, _ := ActivityRows(ActivityLogPath(dir), "1d", "", "intl_activity", "ok", 100, float64(time.Now().Unix()))
	if len(rows) != 2 {
		t.Fatalf("logged rows = %d, want 2", len(rows))
	}
	if rows[0]["trigger"] != "scheduled" {
		t.Fatalf("trigger = %v", rows[0]["trigger"])
	}

	// Manual run ignores activity_day and logs trigger=manual.
	out := runner.DailyActivityRun("u1")
	if ok, _ := out["ok"].(bool); !ok || out["message"] != "活跃 1/1" {
		t.Fatalf("manual out = %+v", out)
	}
	rows, _ = ActivityRows(ActivityLogPath(dir), "1d", "u1", "intl_activity", "", 100, float64(time.Now().Unix()))
	foundManual := false
	for _, row := range rows {
		if row["trigger"] == "manual" {
			foundManual = true
		}
	}
	if !foundManual {
		t.Fatal("manual run was not logged with trigger=manual")
	}
}

func TestDailyActivityRunManualBranches(t *testing.T) {
	dir := t.TempDir()
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	runner := &ActivityRunner{
		RuntimeSettings: func() *runtimesettings.Settings { return settings },
		Accounts: func() []ActivityAccountRun {
			return []ActivityAccountRun{
				{UID: "a1", Realm: "intl", AccessToken: "t1", AccountsDir: dir},
				{UID: "c1", Realm: "cn", AccessToken: "t2", AccountsDir: dir},
			}
		},
	}
	out := runner.DailyActivityRun("missing")
	if ok, _ := out["ok"].(bool); ok || out["message"] != "没有国际版账号可跑活跃" {
		t.Fatalf("missing uid = %+v", out)
	}
	runner.RunAccount = func(account ActivityAccount, prompt, model string, wait float64) map[string]any {
		return map[string]any{"ok": true, "status": "completed"}
	}
	emptyRealm := &ActivityRunner{Accounts: func() []ActivityAccountRun { return nil }, RuntimeSettings: func() *runtimesettings.Settings { return settings }}
	out = emptyRealm.DailyActivityRun("")
	if ok, _ := out["ok"].(bool); ok || out["message"] != "没有国际版账号可跑活跃" {
		t.Fatalf("empty intl = %+v", out)
	}
	// Unfiltered ready: manual runs not-ready intl accounts too (legacy does not check ready).
	runner.Accounts = func() []ActivityAccountRun {
		return []ActivityAccountRun{{UID: "nr", Realm: "intl", Ready: false, AccountsDir: dir}}
	}
	out = runner.DailyActivityRun("")
	if ok, _ := out["ok"].(bool); !ok || out["message"] != "活跃 1/1" {
		t.Fatalf("not-ready intl manual = %+v", out)
	}
}

func TestSecondsUntilHourLocalMatchesLegacyRule(t *testing.T) {
	now := time.Date(2026, 12, 31, 1, 0, 0, 0, time.Local)
	seconds := SecondsUntilHourLocal(1, now)
	if seconds != 24*3600 {
		t.Fatalf("seconds from 1am to next 1am = %v, want %v", seconds, 24*3600)
	}
	near := time.Date(2026, 12, 31, 0, 59, 59, 0, time.Local)
	if got := SecondsUntilHourLocal(1, near); got != 60 {
		t.Fatalf("near boundary must be at least 60s: %v", got)
	}
}
