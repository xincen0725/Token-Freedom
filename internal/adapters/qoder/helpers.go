package qoder

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
)

// small shared leaf helpers; no wire logic lives here.

func jsonUnmarshal(data []byte, target any) error { return json.Unmarshal(data, target) }

// jsonQuoteUnicode matches legacy json.dumps(value, ensure_ascii=False)
// for scalar values: a JSON string with non-ASCII left alone and no HTML
// escaping.
func jsonQuoteUnicode(value any) string {
	if text, ok := value.(string); ok {
		var buffer bytes.Buffer
		encoder := json.NewEncoder(&buffer)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(text); err != nil {
			return `""`
		}
		return strings.TrimSuffix(buffer.String(), "\n")
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return "null"
	}
	return string(raw)
}

// toNumber converts a loose JSON number shape (float64/int/int64/string)
// to float64.
func toNumber(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		if err != nil {
			return 0, false
		}
		return parsed, true
	}
	return 0, false
}

func asString(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case nil:
		return ""
	default:
		raw, err := json.Marshal(typed)
		if err != nil {
			return ""
		}
		return strings.Trim(string(raw), `"`)
	}
}

func allDigits(text string) bool {
	if text == "" {
		return false
	}
	for _, r := range text {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func parseIntSafe(text string) int {
	value, err := strconv.Atoi(text)
	if err != nil {
		return 0
	}
	return value
}

func truthyOf(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		return typed == "true" || typed == "1"
	case float64:
		return typed != 0
	default:
		return value != nil
	}
}
