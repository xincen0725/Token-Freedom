package sidecar

import "encoding/json"

// Str converts a JSON-ish value to its string form; absent -> "".
func Str(value any) string {
	text, _ := value.(string)
	return text
}

// Obj converts a JSON-ish value to an object; absent -> nil.
func Obj(value any) map[string]any {
	object, _ := value.(map[string]any)
	return object
}

// ParseJSON decodes a byte body into a map; a scalar returns nil.
func ParseJSON(body []byte) map[string]any {
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil
	}
	return payload
}
