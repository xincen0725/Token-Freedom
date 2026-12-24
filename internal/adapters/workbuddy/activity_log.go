// Package workbuddy — P8 activity-log slice: the append-only log of
// daily-activity runs (legacy providers/workbuddy_activity_log.py).
//
// activity_day only remembers *that* today ran; it cannot answer "why did
// yesterday fail" or "which account has been failing for three days". This
// file keeps the run's own evidence -- phase, chunk count, elapsed, error --
// so the console can show a history instead of a single date.
//
// Bounded on read (last 2000 lines) rather than rotated on write: an activity
// runs once per account per day, so the file grows by a handful of lines a
// day and rewriting it would risk losing the tail on a crash.
package workbuddy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ActivityLogMaxLines is the read bound (legacy MAX_LINES).
const ActivityLogMaxLines = 2000

// ActivityTasks maps the task codes to their display labels.
var ActivityTasks = map[string]string{
	"intl_activity": "国际活跃",
	"cn_checkin":    "国内签到",
}

// ActivityLogPath is data/workbuddy/activity.jsonl, beside the account
// directory: accounts_dir().parent / "activity.jsonl".
func ActivityLogPath(accountsDir string) string {
	return filepath.Join(filepath.Dir(filepath.Clean(accountsDir)), "activity.jsonl")
}

// RecordActivity appends one run. It never fails the caller: a logging
// failure must not turn an activity run into an error, so write errors are
// swallowed exactly as the legacy OSError handler does.
//
// extra is merged into the row after the fixed fields (it may add new keys or
// override them, the way dict.update does).
func RecordActivity(path, uid, label, task string, ok bool, message string, extra map[string]any, now time.Time) {
	if now.IsZero() {
		now = time.Now()
	}
	if label == "" {
		label = uid
	}
	if len([]rune(message)) > 500 {
		message = string([]rune(message)[:500])
	}
	taskLabel := task
	if mapped, present := ActivityTasks[task]; present {
		taskLabel = mapped
	}
	row := map[string]any{
		"at":         now.Unix(),
		"at_local":   now.Format("2006-01-02 15:04:05"),
		"uid":        uid,
		"label":      label,
		"task":       task,
		"task_label": taskLabel,
		"ok":         ok,
		"message":    message,
	}
	for key, value := range extra {
		row[key] = value
	}
	if path == "" {
		return
	}
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return
		}
	}
	encoded, err := json.Marshal(row)
	if err != nil {
		return
	}
	handle, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer handle.Close()
	_, _ = handle.Write(append(encoded, '\n'))
}

// ReadActivityLog reads the last ActivityLogMaxLines lines, skipping lines
// that are not JSON objects.
func ReadActivityLog(path string) []map[string]any {
	raw, err := os.ReadFile(path)
	if err != nil {
		return []map[string]any{}
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	// splitlines() in Python drops the final newline's empty tail; keep the
	// same count so the read bound is exactly ActivityLogMaxLines rows.
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > ActivityLogMaxLines {
		lines = lines[len(lines)-ActivityLogMaxLines:]
	}
	rows := []map[string]any{}
	for _, line := range lines {
		var decoded any
		if json.Unmarshal([]byte(line), &decoded) != nil {
			continue
		}
		if object, ok := decoded.(map[string]any); ok {
			rows = append(rows, object)
		}
	}
	return rows
}

// activitySince turns a range key (1d/7d/30d, default 7) into the cutoff
// instant: now - days * 86400.
func activitySince(rangeKey string, now float64) float64 {
	days := 7.0
	switch rangeKey {
	case "1d":
		days = 1
	case "30d":
		days = 30
	}
	return now - days*86400
}

// ActivityRows returns the newest-first filtered rows and the total count
// before filtering. rangeKey is 1d/7d/30d; account, task and result narrow
// the list (result "ok" keeps ok rows, "fail" keeps failed ones). limit is
// clamped to 1..1000.
func ActivityRows(path, rangeKey, account, task, result string, limit int, now float64) ([]map[string]any, int) {
	all := ReadActivityLog(path)
	total := len(all)
	since := activitySince(rangeKey, now)
	bounded := limit
	if bounded < 1 {
		bounded = 1
	}
	if bounded > 1000 {
		bounded = 1000
	}
	out := []map[string]any{}
	for index := len(all) - 1; index >= 0; index-- {
		row := all[index]
		if int(floatOfW(row["at"])) < int(since) {
			continue
		}
		if account != "" && stringOfW(row["uid"]) != account {
			continue
		}
		if task != "" && stringOfW(row["task"]) != task {
			continue
		}
		ok, _ := row["ok"].(bool)
		if result == "ok" && !ok {
			continue
		}
		if result == "fail" && ok {
			continue
		}
		out = append(out, row)
		if len(out) >= bounded {
			break
		}
	}
	return out, total
}
