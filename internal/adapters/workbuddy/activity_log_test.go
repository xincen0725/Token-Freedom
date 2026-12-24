// Package workbuddy — P8 activity-log tests: ports the legacy
// test_workbuddy_native.py activity-log case plus the read bound and the
// never-raises contract.
package workbuddy_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
)

func TestActivityLogRecordsAndFilters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "activity.jsonl")
	now := time.Now()
	workbuddy.RecordActivity(path, "u1", "a@x.com", "intl_activity", true, "ok 1", map[string]any{"chunks": 3}, now)
	workbuddy.RecordActivity(path, "u2", "b@x.com", "intl_activity", false, "boom", nil, now)
	workbuddy.RecordActivity(path, "u1", "a@x.com", "cn_checkin", true, "sign", nil, now)

	rows, total := workbuddy.ActivityRows(path, "7d", "", "", "", 200, float64(now.Unix())+10)
	if total != 3 {
		t.Fatalf("total = %d, want 3", total)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(rows))
	}
	if rows[0]["uid"] != "u1" || rows[1]["uid"] != "u2" || rows[2]["uid"] != "u1" {
		t.Fatalf("order = %v %v %v (newest first)", rows[0]["uid"], rows[1]["uid"], rows[2]["uid"])
	}
	if rows[0]["task_label"] != "国内签到" {
		t.Fatalf("task_label = %v, want 国内签到", rows[0]["task_label"])
	}
	if rows[2]["chunks"] != float64(3) {
		t.Fatalf("extra field chunks = %v", rows[2]["chunks"])
	}

	onlyU1, _ := workbuddy.ActivityRows(path, "7d", "u1", "", "", 200, float64(now.Unix())+10)
	if len(onlyU1) != 2 {
		t.Fatalf("account filter rows = %d, want 2", len(onlyU1))
	}
	failed, _ := workbuddy.ActivityRows(path, "7d", "", "", "fail", 200, float64(now.Unix())+10)
	if len(failed) != 1 || failed[0]["uid"] != "u2" {
		t.Fatalf("fail filter = %v", failed)
	}
	intl, _ := workbuddy.ActivityRows(path, "7d", "", "intl_activity", "", 200, float64(now.Unix())+10)
	if len(intl) != 2 {
		t.Fatalf("task filter rows = %d, want 2", len(intl))
	}
	okOnly, _ := workbuddy.ActivityRows(path, "7d", "", "", "ok", 200, float64(now.Unix())+10)
	if len(okOnly) != 2 {
		t.Fatalf("ok filter rows = %d, want 2", len(okOnly))
	}
}

func TestActivityLogRowShape(t *testing.T) {
	path := filepath.Join(t.TempDir(), "activity.jsonl")
	now := time.Date(2026, 12, 23, 9, 8, 7, 0, time.FixedZone("CST", 8*3600))
	workbuddy.RecordActivity(path, "u1", "", "intl_activity", true, strings.Repeat("x", 600), nil, now)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var row map[string]any
	if err := json.Unmarshal(raw, &row); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if row["label"] != "u1" {
		t.Fatalf("an empty label falls back to uid: %v", row["label"])
	}
	if row["at_local"] != "2026-12-23 09:08:07" {
		t.Fatalf("at_local = %v", row["at_local"])
	}
	if row["at"] != float64(now.Unix()) {
		t.Fatalf("at = %v", row["at"])
	}
	if row["task_label"] != "国际活跃" {
		t.Fatalf("task_label = %v", row["task_label"])
	}
	if len([]rune(row["message"].(string))) != 500 {
		t.Fatalf("message runes = %d, want clipped to 500", len([]rune(row["message"].(string))))
	}
}

func TestActivityLogIsCreatedNextToTheAccountsDirectory(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "data", "workbuddy", "accounts")
	path := workbuddy.ActivityLogPath(dir)
	if path != filepath.Join(root, "data", "workbuddy", "activity.jsonl") {
		t.Fatalf("activity path = %s", path)
	}
	// The parent directory is created on write.
	workbuddy.RecordActivity(path, "u1", "a@x.com", "cn_checkin", true, "sign", nil, time.Now())
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("activity log not written: %v", err)
	}
}

func TestActivityLogReadIsBoundedToTheLastTwoThousandLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "activity.jsonl")
	now := time.Now()
	for i := 0; i < workbuddy.ActivityLogMaxLines+25; i++ {
		workbuddy.RecordActivity(path, "u", "a@x.com", "cn_checkin", true, "run", nil, now)
	}
	all := workbuddy.ReadActivityLog(path)
	if len(all) != workbuddy.ActivityLogMaxLines {
		t.Fatalf("rows = %d, want %d", len(all), workbuddy.ActivityLogMaxLines)
	}
}

func TestActivityLogSkipsBrokenLinesAndSurvivesMissingFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "activity.jsonl")
	body := `{"at": 1, "uid": "u1"}` + "\nnot-json\n" + `"a string"` + "\n" + `{"at": 2, "uid": "u2"}` + "\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	rows := workbuddy.ReadActivityLog(path)
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	if missing := workbuddy.ReadActivityLog(filepath.Join(t.TempDir(), "nope.jsonl")); len(missing) != 0 {
		t.Fatalf("missing file rows = %d", len(missing))
	}
	// A write against an unwritable path must not panic the run.
	workbuddy.RecordActivity(filepath.Join(t.TempDir(), "no-such-dir-file"), "u1", "", "x", true, "m", nil, time.Now())
}

func TestActivityRowsHonoursTheTimeRangeAndLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "activity.jsonl")
	now := 1_800_000_000.0
	old := now - 10*86400
	workbuddy.RecordActivity(path, "u1", "", "cn_checkin", true, "old", nil, time.Unix(int64(old), 0))
	workbuddy.RecordActivity(path, "u1", "", "cn_checkin", true, "new", nil, time.Unix(int64(now-60), 0))
	workbuddy.RecordActivity(path, "u1", "", "cn_checkin", true, "newer", nil, time.Unix(int64(now-10), 0))

	seven, total := workbuddy.ActivityRows(path, "7d", "", "", "", 200, now)
	if total != 3 || len(seven) != 2 {
		t.Fatalf("7d rows = %d, total = %d, want 2/3", len(seven), total)
	}
	thirty, _ := workbuddy.ActivityRows(path, "30d", "", "", "", 200, now)
	if len(thirty) != 3 {
		t.Fatalf("30d rows = %d, want 3", len(thirty))
	}
	oneDay, _ := workbuddy.ActivityRows(path, "1d", "", "", "", 200, now)
	if len(oneDay) != 2 {
		t.Fatalf("1d rows = %d, want 2", len(oneDay))
	}
	limited, _ := workbuddy.ActivityRows(path, "7d", "", "", "", 1, now)
	if len(limited) != 1 || limited[0]["message"] != "newer" {
		t.Fatalf("limit 1 = %v", limited)
	}
	zero, _ := workbuddy.ActivityRows(path, "7d", "", "", "", 0, now)
	if len(zero) != 1 || zero[0]["message"] != "newer" {
		t.Fatalf("limit 0 must clamp to 1: %v", zero)
	}
	unknownRange, _ := workbuddy.ActivityRows(path, "weird", "", "", "", 200, now)
	if len(unknownRange) != 2 {
		t.Fatalf("unknown range falls back to 7d: %d rows", len(unknownRange))
	}
}
