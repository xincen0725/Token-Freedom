package zcode

import (
	"strings"
	"time"
)

// small shared leaves the transport face needs.

func timeNow() time.Time { return time.Now() }

func lowercase(text string) string { return strings.ToLower(text) }

func trimSpace(text string) string { return strings.TrimSpace(text) }

func intValue(value any) int {
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case int:
		return typed
	case int64:
		return int(typed)
	}
	return 0
}
