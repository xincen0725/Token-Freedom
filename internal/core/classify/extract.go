package classify

import (
	"encoding/json"
	"strconv"
	"strings"
)

// ExtractCode pulls a business code out of a JSON error body, one of the
// envelopes seen in practice ({"code":...}, {"error":{"code":...}},
// {"ResponseMetadata":{"Error":{"Code":...}}}, workbuddy {"data":{"code":...}},
// minimax statusInfo/base_resp).
func ExtractCode(body any) string {
	if body == nil {
		return ""
	}
	data, ok := asMap(body)
	if !ok {
		return ""
	}
	candidates := []any{}
	candidates = append(candidates, data["code"])
	if err, ok := data["error"].(map[string]any); ok {
		candidates = append(candidates, err["code"], err["type"])
	}
	if payload, ok := data["data"].(map[string]any); ok {
		candidates = append(candidates, payload["code"])
	}
	if meta, ok := data["ResponseMetadata"].(map[string]any); ok {
		if nested, ok := meta["Error"].(map[string]any); ok {
			candidates = append(candidates, nested["Code"])
		}
	}
	for _, holderName := range []string{"statusInfo", "base_resp"} {
		key := "code"
		if holderName == "base_resp" {
			key = "status_code"
		}
		if holder, ok := data[holderName].(map[string]any); ok {
			candidates = append(candidates, holder[key])
		}
	}
	for _, v := range candidates {
		switch t := v.(type) {
		case string:
			if t != "" && t != "0" {
				return t
			}
		case float64:
			if t != 0 {
				return jsonNumber(t)
			}
		case int:
			if t != 0 {
				return strconv.Itoa(t)
			}
		}
	}
	return ""
}

func jsonNumber(f float64) string {
	// float64 round-trip of an integer code ("10605" not "10605.000000").
	if f == float64(int64(f)) {
		return trimFloat(f)
	}
	return strings.TrimRight(strings.TrimRight(trimFloat(f), "0"), ".")
}

func trimFloat(f float64) string {
	raw, _ := json.Marshal(f)
	return string(raw)
}

// ExtractEventstreamCode reads the AWS eventstream exception headers
// (:exception-type first, :error-code second, identifier-shaped
// :error-message last).
func ExtractEventstreamCode(headers map[string]string) string {
	if headers == nil {
		return ""
	}
	for _, key := range []string{":exception-type", ":error-code", ":error-message"} {
		value, ok := headers[key]
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		if key == ":error-message" && (value == "" || strings.ContainsAny(value, " ")) {
			continue
		}
		if value != "" {
			return value
		}
	}
	return ""
}

// ExtractMessage pulls the human-readable message out of a JSON error body;
// never raises.
func ExtractMessage(body any) string {
	if body == nil {
		return ""
	}
	data, ok := asMap(body)
	if !ok {
		return ""
	}
	candidates := []any{data["msg"], data["message"], data["detail"]}
	switch item := data["error"].(type) {
	case map[string]any:
		candidates = append(candidates, item["message"])
	case string:
		candidates = append(candidates, item)
	}
	if payload, ok := data["data"].(map[string]any); ok {
		candidates = append(candidates, payload["msg"], payload["message"])
	}
	for _, v := range candidates {
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// LooksLikeHTML reports whether a 4xx body is really a gateway HTML error
// page (ZCode's aliyun rejection), which must land on risk control.
func LooksLikeHTML(body any) bool {
	if body == nil {
		return false
	}
	var text string
	switch v := body.(type) {
	case string:
		text = v
	case []byte:
		text = string(v)
	default:
		return false
	}
	head := strings.ToLower(text)
	if len(head) > 2048 {
		head = head[:2048]
	}
	return strings.Contains(head, "<!doctype") ||
		strings.Contains(head, "<html") ||
		strings.Contains(head, "errors.aliyun.com")
}

// asMap normalizes bytes/string/dict inputs to map[string]any.
func asMap(body any) (map[string]any, bool) {
	switch v := body.(type) {
	case map[string]any:
		return v, true
	case []byte:
		var out map[string]any
		if err := json.Unmarshal(v, &out); err != nil {
			return nil, false
		}
		return out, true
	case string:
		var out map[string]any
		if err := json.Unmarshal([]byte(v), &out); err != nil {
			return nil, false
		}
		return out, true
	default:
		return nil, false
	}
}
