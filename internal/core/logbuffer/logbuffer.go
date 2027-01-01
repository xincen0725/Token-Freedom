// Package logbuffer ports the in-memory console log window from legacy
// logging.py: RingBufferHandler (the last 500 records) and recent_logs
// (newest last, optional exact level filter). Human-facing timestamps are
// Beijing time, matching legacy BEIJING = UTC+8.
package logbuffer

import (
	"strings"
	"sync"
	"time"
)

// DefaultCapacity is legacy RingBufferHandler's default capacity.
const DefaultCapacity = 500

const warningRank = 30

// skipNames are legacy RingBufferHandler.SKIP: INFO and below from these
// loggers are dropped so console polling and httpx chatter cannot bury real
// warnings. WARNING and above still get through.
var skipNames = map[string]bool{
	"uvicorn.access": true,
	"httpx":          true,
	"httpcore":       true,
}

var beijing = time.FixedZone("UTC+8", 8*60*60)

// Entry is one console log row (legacy records dict keys at/level/name/message).
type Entry struct {
	At      string `json:"at"`
	Level   string `json:"level"`
	Name    string `json:"name"`
	Message string `json:"message"`
}

// Ring is a bounded, concurrency-safe log ring (legacy RingBufferHandler).
type Ring struct {
	mu       sync.Mutex
	capacity int
	entries  []Entry
}

// NewRing builds a ring keeping at most capacity records.
func NewRing(capacity int) *Ring {
	if capacity < 0 {
		capacity = 0
	}
	return &Ring{capacity: capacity, entries: []Entry{}}
}

// Default is the process-wide buffer the console reads when a server has no
// explicit ring wired.
var Default = NewRing(DefaultCapacity)

// Emit appends one record, applying legacy emit's logger skip first.
func (r *Ring) Emit(level, name, message string, at time.Time) {
	if r == nil {
		return
	}
	normalizedLevel := strings.ToUpper(strings.TrimSpace(level))
	if normalizedLevel == "" {
		normalizedLevel = "INFO"
	}
	if skipNames[name] && levelRank(normalizedLevel) < warningRank {
		return
	}
	entry := Entry{
		At:      at.In(beijing).Format("15:04:05"),
		Level:   normalizedLevel,
		Name:    name,
		Message: message,
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.capacity <= 0 {
		return
	}
	r.entries = append(r.entries, entry)
	if len(r.entries) > r.capacity {
		r.entries = append([]Entry{}, r.entries[len(r.entries)-r.capacity:]...)
	}
}

// Records returns a copy of every stored record, oldest first.
func (r *Ring) Records() []Entry {
	if r == nil {
		return []Entry{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Entry, len(r.entries))
	copy(out, r.entries)
	return out
}

// RecentLogs mirrors logging.recent_logs(limit=200, level="") exactly:
//
//	wanted = level.upper().strip()
//	rows = [row for row in records if row.level == wanted] (when wanted)
//	return rows[-max(1, min(limit, len(records) or 1)):]
//
// Note the slice bound is computed from the unfiltered buffer size, so an
// empty/short buffer clamps limit to at least one and at most the buffer size.
func (r *Ring) RecentLogs(limit int, level string) []Entry {
	records := r.Records()
	wanted := strings.ToUpper(strings.TrimSpace(level))
	rows := records
	if wanted != "" {
		rows = make([]Entry, 0, len(records))
		for _, row := range records {
			if row.Level == wanted {
				rows = append(rows, row)
			}
		}
	}
	total := len(records)
	if total == 0 {
		total = 1
	}
	bound := limit
	if bound > total {
		bound = total
	}
	if bound < 1 {
		bound = 1
	}
	start := len(rows) - bound
	if start < 0 {
		start = 0
	}
	out := make([]Entry, len(rows)-start)
	copy(out, rows[start:])
	if out == nil {
		return []Entry{}
	}
	return out
}

func levelRank(level string) int {
	switch strings.ToUpper(level) {
	case "CRITICAL", "FATAL":
		return 50
	case "ERROR":
		return 40
	case "WARNING", "WARN":
		return 30
	case "INFO":
		return 20
	case "DEBUG":
		return 10
	}
	return 0
}

// LogWriter adapts a standard-library log stream into ring records. It is
// installed beside stderr in main so the console panel sees the gateway's own
// log lines; standard log timestamps are stripped because Entry.At already
// carries the Beijing clock, and access lines are tagged uvicorn.access so
// the ring's INFO filter drops them like legacy uvicorn.access records.
type LogWriter struct {
	Ring *Ring
	Name string
}

func (w LogWriter) Write(p []byte) (int, error) {
	line := strings.TrimSpace(string(p))
	if line == "" {
		return len(p), nil
	}
	message := stripStdTimestamp(line)
	name := w.Name
	if name == "" {
		name = "apihub"
	}
	if looksLikeAccessLine(message) {
		name = "uvicorn.access"
	}
	ring := w.Ring
	if ring == nil {
		ring = Default
	}
	ring.Emit("INFO", name, message, time.Now())
	return len(p), nil
}

func stripStdTimestamp(line string) string {
	if len(line) >= 20 && line[4] == '/' && line[7] == '/' && line[10] == ' ' &&
		line[13] == ':' && line[16] == ':' && line[19] == ' ' {
		return line[20:]
	}
	return line
}

func looksLikeAccessLine(message string) bool {
	for _, method := range []string{"GET ", "POST ", "DELETE ", "PUT ", "PATCH ", "OPTIONS ", "HEAD "} {
		if strings.HasPrefix(message, method) {
			return strings.Contains(message, " in ") && strings.HasSuffix(message, "s")
		}
	}
	return false
}
