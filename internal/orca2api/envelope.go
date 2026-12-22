// Package orca2api — P8 envelope-peeling slice: the wire wrapper reader
// (legacy vendor/orca2api/protocol_orca.py unwrap_envelope).
//
// The two halves of this provider speak different wrappers (measured
// 2026-12-04, report §13.15.1):
//
//   - CGI — {"data": {"Response": {...}}}, failures nested as
//     data.Response.Error.{Code,Message};
//   - AI gateway (lightai.tencentcloud.com) — {"code":0,"data":…,
//     "message":"OK","error":null,"timestamp":…,"tid":…}.
//
// A gateway that only knows one of them reports "响应结构异常" on every call
// to the other half, which is indistinguishable from a real upstream fault.
// So both are peeled here and the caller gets one shape.
package orca2api

// Peeling is the one shape both wrappers peel down to. OK is false when the
// envelope carried an error, and the caller decides what to do with it — a
// quota refusal is not a bug.
type Peeling struct {
	OK      bool
	Node    any
	Code    any
	Message string
}

// UnwrapEnvelope peels whichever envelope the upstream wrapped its payload
// in. A body with neither wrapper is handed back as-is so the caller can
// still read it; a non-object is refused.
func UnwrapEnvelope(payload any) Peeling {
	dict, ok := payload.(map[string]any)
	if !ok {
		return Peeling{OK: false, Code: nil, Message: "响应不是对象"}
	}
	// AI gateway: {"code":0,"data":…}. A non-zero code is a refusal even
	// when the HTTP status said 200.
	_, hasCode := dict["code"]
	_, hasData := dict["data"]
	_, hasMessage := dict["message"]
	if hasCode && (hasData || hasMessage) {
		code := dict["code"]
		numeric, numericOK := intishAny(code)
		if numericOK && numeric != 0 {
			message := ""
			if text, ok := dict["message"].(string); ok && text != "" {
				message = text
			} else if text, ok := dict["error"].(string); ok {
				message = text
			}
			return Peeling{OK: false, Code: numeric, Message: message}
		}
		node := dict["data"]
		message := ""
		if text, ok := dict["message"].(string); ok {
			message = text
		}
		var codeOut any
		if numericOK {
			codeOut = numeric
		}
		return Peeling{OK: true, Node: node, Code: codeOut, Message: message}
	}
	// CGI: {"data":{"Response":{…}}}. Some CGI routes answer
	// {"Response": …} at the top level.
	var node any
	if data, ok := dict["data"].(map[string]any); ok {
		node = data["Response"]
	}
	if node == nil {
		node = dict["Response"]
	}
	if node == nil {
		return Peeling{OK: true, Node: dict, Code: nil, Message: ""}
	}
	if object, ok := node.(map[string]any); ok {
		if errorNode, ok := object["Error"].(map[string]any); ok {
			if code := errorNode["Code"]; truthyAny(code) {
				message := ""
				if text, ok := errorNode["Message"].(string); ok {
					message = text
				}
				return Peeling{OK: false, Node: node, Code: code, Message: message}
			}
		}
	}
	return Peeling{OK: true, Node: node, Code: nil, Message: ""}
}

// intishAny mirrors the legacy int() coercion: numbers and numeric strings
// convert, anything else reports "not a number".
func intishAny(value any) (int, bool) {
	switch typed := value.(type) {
	case float64:
		return int(typed), true
	case int:
		return typed, true
	case int64:
		return int(typed), true
	case string:
		trimmed := trimSpaces(typed)
		if trimmed == "" {
			return 0, false
		}
		negative := false
		index := 0
		if trimmed[0] == '-' || trimmed[0] == '+' {
			negative = trimmed[0] == '-'
			index = 1
		}
		if index >= len(trimmed) {
			return 0, false
		}
		out := 0
		for _, r := range trimmed[index:] {
			if r < '0' || r > '9' {
				return 0, false
			}
			out = out*10 + int(r-'0')
		}
		if negative {
			out = -out
		}
		return out, true
	}
	return 0, false
}

// truthyAny is the legacy "if error.get('Code'):" test: zero, empty string,
// nil and false are all falsey.
func truthyAny(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case float64:
		return typed != 0
	case int:
		return typed != 0
	case int64:
		return typed != 0
	}
	return true
}

func trimSpaces(text string) string {
	start := 0
	for start < len(text) && isSpaceByte(text[start]) {
		start++
	}
	end := len(text)
	for end > start && isSpaceByte(text[end-1]) {
		end--
	}
	return text[start:end]
}

func isSpaceByte(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\v' || b == '\f'
}
