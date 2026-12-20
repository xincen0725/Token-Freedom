package minimax

import (
	"encoding/json"
	"strconv"
	"strings"
)

// small shared leaf helpers; no wire logic lives here.

func asString(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case nil:
		return ""
	default:
		return strings.TrimSpace(toString(value))
	}
}

func toString(value any) string {
	if value == nil {
		return ""
	}
	switch typed := value.(type) {
	case string:
		return typed
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	case bool:
		if typed {
			return "true"
		}
		return "false"
	default:
		raw, err := json.Marshal(typed)
		if err != nil {
			return ""
		}
		return string(raw)
	}
}

func stringsTrimSpace(text string) string { return strings.TrimSpace(text) }

func jsonUnmarshal(data []byte, target any) error { return json.Unmarshal(data, target) }

// intValue mirrors the legacy _as_int: None/bool -> 0, float-tolerant.
func intValue(value any) int {
	if value == nil {
		return 0
	}
	switch typed := value.(type) {
	case bool:
		return 0
	case int:
		return typed
	case int64:
		return int(typed)
	case float64:
		return int(typed)
	case string:
		if number, err := strconv.ParseFloat(strings.TrimSpace(typed), 64); err == nil {
			return int(number)
		}
	}
	return 0
}
