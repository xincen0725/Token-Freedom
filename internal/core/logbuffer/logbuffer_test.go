package logbuffer

import (
	"strings"
	"testing"
	"time"
)

func TestHttpxInfoNoiseIsDropped(t *testing.T) {
	ring := NewRing(10)
	ring.Emit("INFO", "httpx", "HTTP Request: GET ... 200 OK", time.Unix(0, 0))
	if len(ring.Records()) != 0 {
		t.Fatal("httpx INFO noise was kept")
	}
}

func TestHttpxWarningsStillGetThrough(t *testing.T) {
	ring := NewRing(10)
	ring.Emit("WARNING", "httpx", "retrying after timeout", time.Unix(0, 0))
	records := ring.Records()
	if len(records) != 1 || records[0].Level != "WARNING" {
		t.Fatalf("records = %+v", records)
	}
}

func TestApplicationInfoIsKept(t *testing.T) {
	ring := NewRing(10)
	ring.Emit("INFO", "apihub.route", "chat abc", time.Unix(0, 0))
	records := ring.Records()
	if len(records) != 1 || !strings.Contains(records[0].Message, "chat abc") {
		t.Fatalf("records = %+v", records)
	}
}

func TestAFloodOfInfoCannotEvictAWarningWithinCapacity(t *testing.T) {
	ring := NewRing(50)
	ring.Emit("WARNING", "apihub.route", "upstream 429", time.Unix(0, 0))
	for index := 0; index < 200; index++ {
		ring.Emit("INFO", "httpx", "HTTP Request", time.Unix(0, 0))
	}
	records := ring.Records()
	if len(records) != 1 || records[0].Level != "WARNING" {
		t.Fatalf("records = %+v", records)
	}
}

func TestSkipNamesAreExactAndWarningAndAbovePass(t *testing.T) {
	ring := NewRing(20)
	ring.Emit("INFO", "httpcore", "drop", time.Unix(0, 0))
	ring.Emit("INFO", "uvicorn.access", "drop", time.Unix(0, 0))
	ring.Emit("WARNING", "uvicorn.access", "keep warn", time.Unix(0, 0))
	ring.Emit("ERROR", "httpx", "keep err", time.Unix(0, 0))
	ring.Emit("INFO", "httpx.child", "keep child", time.Unix(0, 0))
	records := ring.Records()
	if len(records) != 3 {
		t.Fatalf("len = %d, want 3: %+v", len(records), records)
	}
	if records[0].Message != "keep warn" || records[1].Message != "keep err" || records[2].Message != "keep child" {
		t.Fatalf("records = %+v", records)
	}
}

func TestBeijingTimestampAndCapacity(t *testing.T) {
	ring := NewRing(2)
	at := time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC)
	ring.Emit("INFO", "apihub", "one", at)
	ring.Emit("INFO", "apihub", "two", at.Add(time.Second))
	ring.Emit("INFO", "apihub", "three", at.Add(2*time.Second))
	records := ring.Records()
	if len(records) != 2 {
		t.Fatalf("records = %d, want capacity 2", len(records))
	}
	if records[0].Message != "two" || records[0].At != "08:00:02" {
		t.Fatalf("oldest kept = %+v", records[0])
	}
	if records[1].Message != "three" || records[1].At != "08:00:03" {
		t.Fatalf("newest = %+v", records[1])
	}
}

func TestRecentLogsMatchesLegacySliceRules(t *testing.T) {
	ring := NewRing(50)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for index := 0; index < 5; index++ {
		ring.Emit("INFO", "apihub.x", "m"+string(rune('0'+index)), base.Add(time.Duration(index)*time.Second))
	}
	cases := []struct {
		limit int
		level string
		want  int
	}{
		{200, "", 5},
		{2, "", 2},
		{0, "", 1},
		{-5, "", 1},
		{200, "warning", 0},
		{200, " INFO ", 5},
		{2, "info", 2},
	}
	for _, tc := range cases {
		rows := ring.RecentLogs(tc.limit, tc.level)
		if len(rows) != tc.want {
			t.Fatalf("RecentLogs(%d,%q) len = %d, want %d (%+v)", tc.limit, tc.level, len(rows), tc.want, rows)
		}
	}
	rows := ring.RecentLogs(2, "")
	if rows[0].Message != "m3" || rows[1].Message != "m4" {
		t.Fatalf("last two = %+v", rows)
	}
	empty := NewRing(5)
	if rows := empty.RecentLogs(200, ""); rows == nil || len(rows) != 0 {
		t.Fatalf("empty ring = %#v, want non-nil empty slice", rows)
	}
}

func TestLogWriterStripsTimestampAndSkipsAccessInfo(t *testing.T) {
	ring := NewRing(10)
	writer := LogWriter{Ring: ring, Name: "apihub"}
	_, _ = writer.Write([]byte("2026/01/01 00:00:01 GET /api/console/logs in 0.01s\n"))
	if rows := ring.Records(); len(rows) != 0 {
		t.Fatalf("access INFO should be tagged uvicorn.access and skipped: %+v", rows)
	}
	_, _ = writer.Write([]byte("2026/01/01 00:00:01 hello world\n"))
	rows := ring.Records()
	if len(rows) != 1 || rows[0].Message != "hello world" || rows[0].Name != "apihub" {
		t.Fatalf("rows = %+v", rows)
	}
}
