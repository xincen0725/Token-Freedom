// Package workbuddy — daily activity loop/tick and manual runs (legacy
// providers/workbuddy_native.py _activity_loop / _activity_tick /
// _log_activity / daily_activity, lines 1314-1471 and 1850-1929).
package workbuddy

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
)

// ActivityHour mirrors legacy workbuddy_native.ACTIVITY_HOUR: the loop and
// tick use this fixed local hour (legacy has not wired
// daily_activity_hour here despite storing the setting).
const ActivityHour = 1

// SecondsUntilHourLocal mirrors legacy _seconds_until(hour, now=...): at
// least 60 seconds to the next hour:00 local time.
func SecondsUntilHourLocal(hour int, now time.Time) float64 {
	if hour < 0 {
		hour = 0
	}
	if hour > 23 {
		hour = 23
	}
	target := time.Date(now.Year(), now.Month(), now.Day(), hour, 0, 0, 0, now.Location())
	if !target.After(now) {
		target = target.AddDate(0, 0, 1)
	}
	seconds := target.Sub(now).Seconds()
	if seconds < 60 {
		return 60
	}
	return seconds
}

// ActivityAccountRun is the account shape the daily loop and manual run need.
type ActivityAccountRun struct {
	UID         string
	Realm       string
	Email       string
	Nickname    string
	AccessToken string
	Ready       bool
	AccountsDir string
}

// ActivityRunner is the owner of the activity loop: legacy methods on
// WorkBuddyClient (runtime_settings, platform enabled check, accounts list,
// activity execution and log writing).
type ActivityRunner struct {
	// Accounts returns the current account list (legacy self.accounts).
	Accounts func() []ActivityAccountRun
	// RuntimeSettings returns the live settings store (nil = none).
	RuntimeSettings func() *runtimesettings.Settings
	// RunAccount executes DailyActivity for one account.
	RunAccount func(account ActivityAccount, prompt, model string, waitSeconds float64) map[string]any
	// Now returns local time (nil = time.Now).
	Now func() time.Time
}

func (a *ActivityRunner) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now().In(time.Local)
}

func (a *ActivityRunner) accountsDirFor(account ActivityAccountRun) string {
	if account.AccountsDir != "" {
		return account.AccountsDir
	}
	return AccountsDir()
}

// PlatformEnabled mirrors legacy _platform_enabled: nil settings means on.
func (a *ActivityRunner) PlatformEnabled() bool {
	if a.RuntimeSettings == nil {
		return true
	}
	settings := a.RuntimeSettings()
	if settings == nil {
		return true
	}
	return settings.IsPlatformEnabled("workbuddy")
}

// Label mirrors legacy account.email or account.nickname or account.uid.
func activityLabel(account ActivityAccountRun) string {
	if account.Email != "" {
		return account.Email
	}
	if account.Nickname != "" {
		return account.Nickname
	}
	return account.UID
}

func anyOr(first, second any) any {
	switch typed := first.(type) {
	case nil:
		return second
	case string:
		if typed != "" {
			return typed
		}
		return second
	case bool:
		if typed {
			return typed
		}
		return second
	case int:
		if typed != 0 {
			return typed
		}
		return second
	case float64:
		if typed != 0 {
			return typed
		}
		return second
	}
	return first
}

func pyTruthyValue(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case int:
		return typed != 0
	case float64:
		return typed != 0
	}
	return true
}

// LogActivity mirrors legacy _log_activity: one implementation for both the
// scheduled loop and the manual button so every run lands in the same history
// file. message is cut to 400 runes (legacy message[:400]); record failures
// only warn and never fail the run.
func (a *ActivityRunner) LogActivity(account ActivityAccountRun, result map[string]any, model, trigger string) {
	ok, _ := result["ok"].(bool)
	label := activityLabel(account)
	status := pyTruthyValue(anyOr(result["status"], nil))
	statusText := "completed"
	if status {
		statusText = fmt.Sprint(result["status"])
	}
	chunks := anyOr(result["chunks"], 0)
	elapsed := anyOr(result["elapsed_ms"], 0)
	var message string
	if ok {
		message = fmt.Sprintf("每日活跃对话成功完成（网页通道 %s：%v 段输出，%v ms）", statusText, chunks, elapsed)
	} else {
		phase := fmt.Sprint(anyOr(result["phase"], "run"))
		detail := result["error"]
		if !pyTruthyValue(detail) {
			detail = result["message"]
		}
		if !pyTruthyValue(detail) {
			detail = "未知错误"
		}
		message = fmt.Sprintf("每日活跃失败（%s）：%v", phase, detail)
	}
	if runes := []rune(message); len(runes) > 400 {
		message = string(runes[:400])
	}
	modelUsed := result["model"]
	if !pyTruthyValue(modelUsed) {
		modelUsed = model
	}
	extra := map[string]any{
		"phase":      anyOr(result["phase"], ""),
		"chunks":     anyOr(result["chunks"], 0),
		"elapsed_ms": anyOr(result["elapsed_ms"], 0),
		"model":      modelUsed,
		"trigger":    trigger,
	}
	RecordActivity(ActivityLogPath(a.accountsDirFor(account)), account.UID, label, "intl_activity", ok, message, extra, time.Time{})
}

// ActivityTick mirrors legacy _activity_tick: switch must be on and the
// platform enabled; fixed ACTIVITY_HOUR gate; each ready intl account that has
// not run today runs one DailyActivity, persists the activity day on success
// and logs the attempt.
func (a *ActivityRunner) ActivityTick(ctx context.Context) {
	if a.RuntimeSettings == nil {
		return
	}
	settings := a.RuntimeSettings()
	if settings == nil {
		return
	}
	if !settings.DailyActivityEnabled {
		return
	}
	if !a.PlatformEnabled() {
		return
	}
	hour := ActivityHour
	now := a.now()
	if now.Hour() < hour {
		return
	}
	today := now.Format("2006-01-02")
	model := settings.DailyActivityModel
	if a.Accounts == nil {
		return
	}
	for _, account := range a.Accounts() {
		if !account.Ready || account.Realm != "intl" {
			continue
		}
		if ActivityDay(a.accountsDirFor(account), account.UID) == today {
			continue
		}
		label := activityLabel(account)
		var result map[string]any
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					RecordActivity(ActivityLogPath(a.accountsDirFor(account)), account.UID, label, "intl_activity", false,
						truncateRunes(fmt.Sprintf("每日活跃异常：%v", recovered), 300),
						map[string]any{"phase": "exception"}, time.Time{})
					result = nil
				}
			}()
			run := a.RunAccount
			if run == nil {
				run = DailyActivity
			}
			effectiveModel := model
			if effectiveModel == "" {
				effectiveModel = ActivityDefaultModel
			}
			result = run(ActivityAccount{UID: account.UID, AccessToken: account.AccessToken}, ActivityDefaultPrompt, effectiveModel, ActivityDefaultTurnSecond)
		}()
		if result == nil {
			continue
		}
		ok, _ := result["ok"].(bool)
		if ok {
			if err := SetActivityDay(a.accountsDirFor(account), account.UID, today); err != nil {
				log.Printf("workbuddy activity date not persisted: %v", err)
			}
			log.Printf("workbuddy daily activity ok for %s (%s)", account.UID, today)
		} else {
			reason := anyOr(result["message"], nil)
			if reason == nil {
				reason = anyOr(result["error"], result)
			}
			log.Printf("workbuddy daily activity rejected for %s: %v", account.UID, reason)
		}
		a.LogActivity(account, result, model, "scheduled")
	}
}

// ActivityLoop mirrors legacy _activity_loop: sleep to the next ACTIVITY_HOUR
// (never runs at startup), then tick once; a failing tick never kills the
// loop. Stops when ctx is cancelled.
func (a *ActivityRunner) ActivityLoop(ctx context.Context) {
	log.Printf("workbuddy daily-activity loop started (once a day at %02d:00)", ActivityHour)
	sleep := func(seconds float64) bool {
		timer := time.NewTimer(time.Duration(seconds * float64(time.Second)))
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return true
		}
	}
	for {
		if !sleep(SecondsUntilHourLocal(ActivityHour, a.now())) {
			return
		}
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					log.Printf("workbuddy daily-activity tick failed: %v", recovered)
				}
			}()
			a.ActivityTick(ctx)
		}()
	}
}

// DailyActivityRun mirrors legacy WorkBuddyClient.daily_activity(uid=""):
// operator-clicked web activity for one uid, or for every ready intl account.
// Deliberately does not write activity_day (the timer still runs that day);
// each run is logged with trigger="manual" and returns a summary map.
// FindAccount mirrors legacy WorkBuddyClient._find: uid or nickname; not
// found answers found=false (legacy raises NoCapacity).
func (a *ActivityRunner) FindAccount(accountID string) (ActivityAccountRun, bool) {
	for _, account := range a.accountsList() {
		if account.UID == accountID || account.Nickname == accountID {
			return account, true
		}
	}
	return ActivityAccountRun{}, false
}

// DailyActivityRun mirrors legacy WorkBuddyClient.daily_activity(uid=""):
// run the web activity for one account (uid or nickname) or every intl account
// in self.accounts (legacy manual path does not filter by ready). Does not
// write activity_day; each run is logged with trigger="manual".
func (a *ActivityRunner) DailyActivityRun(uid string) map[string]any {
	targets := []ActivityAccountRun{}
	if uid != "" {
		if found, ok := a.FindAccount(uid); ok {
			targets = append(targets, found)
		}
	} else {
		for _, account := range a.accountsList() {
			if account.Realm == "intl" {
				targets = append(targets, account)
			}
		}
	}
	if len(targets) == 0 {
		return map[string]any{"ok": false, "results": []map[string]any{}, "message": "没有国际版账号可跑活跃"}
	}
	model := ""
	if a.RuntimeSettings != nil {
		if settings := a.RuntimeSettings(); settings != nil {
			model = settings.DailyActivityModel
		}
	}
	effectiveModel := model
	if effectiveModel == "" {
		effectiveModel = ActivityDefaultModel
	}
	results := []map[string]any{}
	run := a.RunAccount
	if run == nil {
		run = DailyActivity
	}
	for _, account := range targets {
		outcome := run(ActivityAccount{UID: account.UID, AccessToken: account.AccessToken}, ActivityDefaultPrompt, effectiveModel, ActivityDefaultTurnSecond)
		row := map[string]any{"uid": account.UID}
		for key, value := range outcome {
			row[key] = value
		}
		results = append(results, row)
		a.LogActivity(account, outcome, model, "manual")
	}
	okAll := true
	okCount := 0
	for _, row := range results {
		rowOK, _ := row["ok"].(bool)
		if !rowOK {
			okAll = false
		} else {
			okCount++
		}
	}
	return map[string]any{
		"ok":      okAll,
		"results": results,
		"message": fmt.Sprintf("活跃 %d/%d", okCount, len(results)),
	}
}

func (a *ActivityRunner) accountsList() []ActivityAccountRun {
	if a.Accounts == nil {
		return nil
	}
	return a.Accounts()
}

func truncateRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) > limit {
		return string(runes[:limit])
	}
	return text
}
