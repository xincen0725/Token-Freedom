// Package minimax — P7 check-in slice: the daily state machine, the
// per-account claim pass, and the append-only log (legacy
// providers/minimax_checkin.py lines 38-484).
package minimax

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Day-status enum, from the client's own panel values.
const (
	DayUpcoming  = 1
	DayClaimable = 2
	DayClaimed   = 3
	DayDisabled  = 4
	// ClaimAlready is claim_result=2: the day was already claimed and
	// the response still echoes that day's points. Counting it as newly
	// earned would inflate every repeat claim.
	ClaimAlready = 2
)

// The window opens at 00:00 UTC+8, but a pass at 00:00:30 can race the
// server's own rollover, so the first attempt waits a little.
const (
	windowHour   = 0
	windowMinute = 5
)

var utc8 = time.FixedZone("UTC+8", 8*3600)

func utc8Now() time.Time {
	return time.Now().In(utc8)
}

func checkinStatePath(dataDir string) string {
	// Under a checkin/ subdirectory, never beside the account records:
	// the account loader reads every *.json in the data directory.
	return filepath.Join(dataDir, "checkin", "state.json")
}

func checkinLogPath(dataDir string) string {
	return filepath.Join(dataDir, "checkin", "log.jsonl")
}

// CheckinResult is one day's outcome across every account.
type CheckinResult struct {
	OK      bool
	Message string
	Claimed []string
	Already []string
	Failed  []string
	Earned  int
	NextAt  string
}

// AsRecord is the console-visible shape.
func (r CheckinResult) AsRecord() map[string]any {
	return map[string]any{
		"ok":      r.OK,
		"message": r.Message,
		"claimed": r.Claimed,
		"already": r.Already,
		"failed":  r.Failed,
		"earned":  r.Earned,
		"next_at": r.NextAt,
	}
}

// LoadCheckinState reads the state file; missing or corrupt is an empty
// state, not an error.
func LoadCheckinState(dataDir string) map[string]any {
	raw, err := os.ReadFile(checkinStatePath(dataDir))
	if err != nil {
		return map[string]any{}
	}
	var payload map[string]any
	if json.Unmarshal(raw, &payload) != nil {
		return map[string]any{}
	}
	return payload
}

// SaveCheckinState persists atomically: a crash mid-write must not lose
// the "already done today" marker, or the next tick would re-claim and
// the log fill with noise.
func SaveCheckinState(dataDir string, state map[string]any) error {
	path := checkinStatePath(dataDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// AppendCheckinLog writes one JSON line, append-only, never rewritten.
func AppendCheckinLog(dataDir string, entry map[string]any) error {
	path := checkinLogPath(dataDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = file.Write(append(raw, '\n'))
	return err
}

// ReadCheckinLog returns the most recent entries first; a corrupt line
// is skipped, not fatal.
func ReadCheckinLog(dataDir string, limit int) []map[string]any {
	if limit <= 0 {
		limit = 50
	}
	raw, err := os.ReadFile(checkinLogPath(dataDir))
	if err != nil {
		return []map[string]any{}
	}
	lines := splitLines(string(raw))
	out := []map[string]any{}
	for index := len(lines) - 1; index >= 0 && len(out) < limit; index-- {
		line := lines[index]
		if line == "" {
			continue
		}
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func splitLines(text string) []string {
	var out []string
	start := 0
	for index := 0; index <= len(text); index++ {
		if index == len(text) || text[index] == '\n' {
			line := text[start:index]
			if len(line) > 0 && line[len(line)-1] == '\r' {
				line = line[:len(line)-1]
			}
			out = append(out, line)
			start = index + 1
		}
	}
	if start < len(text) {
		out = append(out, text[start:])
	}
	return out
}

// ShouldRunToday: once per UTC+8 date, and not before the window opens.
func ShouldRunToday(state map[string]any, now time.Time) bool {
	if now.IsZero() {
		now = utc8Now()
	} else {
		now = now.In(utc8)
	}
	if now.Hour() < windowHour || (now.Hour() == windowHour && now.Minute() < windowMinute) {
		return false
	}
	return stringOfState(state["last_date"]) != now.Format("2006-01-02")
}

// MarkCheckinDone records the day as done. Only called when the pass
// actually succeeded: a failure leaves the marker alone so the next
// tick retries.
func MarkCheckinDone(state map[string]any, result CheckinResult, now time.Time) map[string]any {
	if now.IsZero() {
		now = utc8Now()
	} else {
		now = now.In(utc8)
	}
	next := map[string]any{}
	for key, value := range state {
		next[key] = value
	}
	next["last_date"] = now.Format("2006-01-02")
	next["last_run_at"] = now.Format("2006-01-02 15:04:05")
	next["last_message"] = result.Message
	next["last_ok"] = result.OK
	next["last_earned"] = result.Earned
	next["claimed"] = result.Claimed
	next["already"] = result.Already
	next["failed"] = result.Failed
	next["next_at"] = result.NextAt
	return next
}

// TodayIsDone reports whether the panel says today's slot is already
// claimed: only the day flagged is_today matters; its status is the
// authority (3 = claimed). A panel with no today entry is treated as
// "not done" so a claim is still attempted.
func TodayIsDone(panel map[string]any) bool {
	days, ok := panel["days"].([]any)
	if !ok {
		return false
	}
	for _, rawDay := range days {
		day, ok := rawDay.(map[string]any)
		if !ok || day["is_today"] != true {
			continue
		}
		status, ok := asIntQuota(day["status"])
		return ok && status == DayClaimed
	}
	return false
}

// NextCheckinWindow turns expire_at_ms into a readable UTC+8 stamp;
// absent or zero means "not reported" (guessing tomorrow misleads).
func NextCheckinWindow(expireAtMs any) string {
	stamp, ok := asIntQuota(expireAtMs)
	if !ok || stamp <= 0 {
		return ""
	}
	return time.Unix(int64(stamp)/1000, 0).In(utc8).Format("2006-01-02 15:04:05")
}

// SigninClient is the panel/claim seam the scheduler needs.
type SigninClient interface {
	// Accounts lists the account records in pool order.
	Accounts() []AccountRecord
	// SigninStatus returns the panel (ok, days...).
	SigninStatus(account AccountRecord) (map[string]any, error)
	// SigninClaim redeems today's slot.
	SigninClaim(account AccountRecord) (map[string]any, error)
}

func stringOfState(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

// RunCheckinPass claims every account, independently. One account
// failing must not stop the others. “uid“ narrows the pass to one
// account; an empty uid runs every account, which is what the scheduled
// tick wants. A single-account pass does NOT mark the day: last_date is
// one flag for the whole platform, and marking it after one account
// would make the scheduled tick skip the others.
func RunCheckinPass(client SigninClient, uid string, dataDir string, now time.Time) CheckinResult {
	if now.IsZero() {
		now = utc8Now()
	} else {
		now = now.In(utc8)
	}
	accounts := client.Accounts()
	if uid != "" {
		filtered := []AccountRecord{}
		for _, account := range accounts {
			if account.UID == uid {
				filtered = append(filtered, account)
			}
		}
		if len(filtered) == 0 {
			return CheckinResult{OK: false, Message: "没有找到账号 " + uid}
		}
		accounts = filtered
	}
	if len(accounts) == 0 {
		return CheckinResult{OK: false, Message: "没有 minimax 账号"}
	}
	result := CheckinResult{}
	for _, account := range accounts {
		accountUID := account.UID
		if accountUID == "" {
			accountUID = "?"
		}
		started := time.Now()
		panel, err := client.SigninStatus(account)
		if err != nil {
			reason := "status unavailable"
			if err.Error() != "" {
				reason = err.Error()
			}
			result.Failed = append(result.Failed, accountUID+": "+reason)
			_ = AppendCheckinLog(dataDir, logEntry(now, started, accountUID, "status", false, reason, false, 0, 0, ""))
			continue
		}
		if !boolOf(panel["ok"]) {
			reason := stringOfState(panel["reason"])
			if reason == "" {
				reason = "status unavailable"
			}
			result.Failed = append(result.Failed, accountUID+": "+reason)
			_ = AppendCheckinLog(dataDir, logEntry(now, started, accountUID, "status", false, reason, false, 0, 0, ""))
			continue
		}
		if TodayIsDone(panel) {
			result.Already = append(result.Already, accountUID)
			_ = AppendCheckinLog(dataDir, logEntry(now, started, accountUID, "status", true, "", true, 0, 0, ""))
			continue
		}
		claim, err := client.SigninClaim(account)
		if err != nil {
			result.Failed = append(result.Failed, accountUID+": "+err.Error())
			_ = AppendCheckinLog(dataDir, logEntry(now, started, accountUID, "claim", false, err.Error(), false, 0, 0, ""))
			continue
		}
		if boolOf(claim["ok"]) {
			points, _ := asIntQuota(claim["points"])
			dayNo, _ := asIntQuota(claim["day_no"])
			already := boolOf(claim["already"])
			if already {
				result.Already = append(result.Already, accountUID)
			} else {
				result.Claimed = append(result.Claimed, accountUID)
				result.Earned += points
			}
			if window := NextCheckinWindow(claim["expire_at_ms"]); window != "" && result.NextAt == "" {
				result.NextAt = window
			}
			_ = AppendCheckinLog(dataDir, logEntry(now, started, accountUID, "claim", true,
				stringOfState(claim["claim_result"]), already, points, dayNo, ""))
			continue
		}
		reason := stringOfState(claim["reason"])
		if reason == "" {
			reason = "claim refused"
		}
		result.Failed = append(result.Failed, accountUID+": "+reason)
		_ = AppendCheckinLog(dataDir, logEntry(now, started, accountUID, "claim", false, reason, false, 0, 0, ""))
	}
	// A pass counts as done when at least one account reached a
	// definite answer. "Every account failed on the same network error"
	// must stay retryable.
	result.OK = len(result.Claimed) > 0 || len(result.Already) > 0
	if result.OK {
		result.Message = "claimed=" + itoaInt(len(result.Claimed)) +
			" already=" + itoaInt(len(result.Already)) +
			" failed=" + itoaInt(len(result.Failed))
	} else {
		joined := ""
		for index, failure := range result.Failed {
			if index > 2 {
				break
			}
			if index > 0 {
				joined += "; "
			}
			joined += failure
		}
		result.Message = "全部失败: " + joined
	}
	return result
}

func logEntry(now, started time.Time, accountUID, action string, ok bool, reason string, already bool, points, dayNo int, claimResult string) map[string]any {
	entry := map[string]any{
		"at":         now.Format("2006-01-02 15:04:05"),
		"account":    accountUID,
		"action":     action,
		"ok":         ok,
		"elapsed_ms": int(time.Since(started).Milliseconds()),
	}
	if reason != "" {
		entry["reason"] = reason
	}
	if action == "claim" && ok {
		entry["already"] = already
		if points != 0 || !already {
			entry["points"] = points
			entry["day_no"] = dayNo
		}
		if claimResult != "" {
			entry["claim_result"] = claimResult
		}
	} else if action == "status" && already {
		entry["already"] = true
	}
	return entry
}

func boolOf(value any) bool {
	flag, ok := value.(bool)
	return ok && flag
}

var _ = sort.Strings
