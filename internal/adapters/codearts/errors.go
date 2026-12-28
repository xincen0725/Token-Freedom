// Package codearts — P7 error vocabulary slice: the STS renew mapper and
// the chat-edge classifier (legacy providers/codearts_native.py lines
// 769-898).
package codearts

import (
	"encoding/json"
	"strconv"
	"strings"
)

// RenewFailure distinguishes the three renew-outcome classes.
type RenewFailure struct {
	Kind           string // unauthorized | invalid_request | upstream
	Code           string
	Message        string
	UpstreamStatus int
}

func (f *RenewFailure) Error() string { return f.Message }

// RenewError ports _renew_error: STS5.1806 deserves its own message —
// it means the token was already spent, which happens when the IDE and
// the gateway renew at the same time. Reporting it as a generic 502
// sends the operator looking for a network fault that is not there.
func RenewError(statusCode int, text string) *RenewFailure {
	code := ""
	message := text
	var payload map[string]any
	if json.Unmarshal([]byte(text), &payload) == nil {
		code = stringOfC(payload["error_code"])
		if raw := stringOfC(payload["error_msg"]); raw != "" {
			message = raw
		}
	}
	lower := strings.ToLower(message)
	if code == "STS5.1806" || code == "STS5.1804" || code == "invalid_grant" ||
		strings.Contains(lower, "refresh token") {
		display := code
		if display == "" {
			display = "invalid_grant"
		}
		if len(message) > 160 {
			message = message[:160]
		}
		return &RenewFailure{
			Kind: "unauthorized",
			Code: code,
			Message: "CodeArts 登录态已失效，请重新登录 CodeArts Agent。（" +
				display + "：" + message + "）",
		}
	}
	if strings.HasPrefix(code, "APIG.") {
		return &RenewFailure{
			Kind: "unauthorized",
			Code: code,
			Message: "CodeArts 签名校验失败（" + code +
				"）。检查 AK/SK 与系统时间。",
		}
	}
	if len(message) > 200 {
		message = message[:200]
	}
	return &RenewFailure{
		Kind: "upstream", Code: code, UpstreamStatus: 502,
		Message: "codearts renew: HTTP " + itoaC(statusCode) + " " + code + " " + message,
	}
}

// credentialCodes means the credential is gone; only a human can fix
// these. APIG.0101 is NOT here: it means the endpoint was unpublished,
// a server-side removal, not a credential problem.
var credentialCodes = map[string]bool{
	"APIG.0301":           true,
	"APIG.0303":           true,
	"STS5.1804":           true,
	"STS5.1806":           true,
	"ENCRYPT_KEY_EXPIRED": true,
}

// clientCodes mean the caller's request is wrong: the account must not
// be marked failed and the turn must not be retried elsewhere.
var clientCodes = map[string]bool{
	"InferHub.001001005.400":       true,
	"InferHub.001001011.406":       true,
	"InferHub.4004.200":            true,
	"InferHub.ModelArts.81011.403": true,
}

// ChatFailure is the classified chat-edge failure. Beyond Kind/Message/
// RetryAfter (the adapter-facing view) it carries the legacy ApiError
// envelope the HTTP layer renders: status, code, error type and headers.
type ChatFailure struct {
	Kind       string // pool_busy | forbidden | unauthorized | invalid_request | rate_limited | upstream
	Code       string
	Message    string
	StatusCode int
	ErrorType  string
	Headers    map[string]string
	RetryAfter float64
}

func (f *ChatFailure) Error() string { return f.Message }

// upstreamError converts the classified failure into the typed adapter
// error. The retry/cooldown verdict stays nil (Decision): legacy
// classify_error returns bare ApiError objects with no decision, so the
// route executor rebuilds one from the code through decision_for_code.
func (f *ChatFailure) upstreamError() *UpstreamError {
	return &UpstreamError{
		Status: f.StatusCode, Code: f.Code, Type: f.ErrorType,
		Message: f.Message, Headers: f.Headers,
	}
}

// ClassifyError ports classify_error: the upstream reports business
// failures as HTTP 200 with an error_code, so the HTTP status alone is
// not trustworthy. When a code is present it wins; its last three digits
// name the real status. The returned envelope follows the legacy error
// classes:
//
//	TM.00001041         -> PoolBusy       429 pool_busy        + Retry-After: 5
//	TM.00001005         -> Forbidden      403 forbidden
//	credential codes    -> Unauthorized   401 invalid_api_key
//	APIG.0101           -> InvalidRequest 400 endpoint_removed
//	client codes        -> InvalidRequest 400 invalid_request
//	effective 429       -> RateLimited    429 rate_limited
//	effective >= 500    -> UpstreamError  502 upstream_error
//	effective >= 400    -> InvalidRequest 400 invalid_request
//	otherwise           -> UpstreamError  502 upstream_error
func ClassifyError(statusCode int, payload any) *ChatFailure {
	code := ""
	message := ""
	switch typed := payload.(type) {
	case map[string]any:
		// str(payload.get("error_code") or payload.get("code") or ""):
		// missing or falsy fields fall back to the next, finally to "".
		code = truthyStringC(typed["error_code"], typed["code"])
		message = truthyStringC(typed["error_msg"], typed["message"])
	case string:
		message = typed
	}
	effective := statusCode
	if code != "" {
		if fromCode := statusFromCode(code); fromCode != 0 {
			effective = fromCode
		} else if statusCode < 400 {
			effective = 400
		}
	}
	text := strings.Trim(code+": "+message, ": ")
	if text == "" {
		text = "HTTP " + itoaC(statusCode)
	}
	failure := &ChatFailure{
		Kind: "upstream", Code: "upstream_error", StatusCode: 502, ErrorType: "upstream_error",
	}
	switch {
	case code == "TM.00001041":
		// Concurrency ceiling. Transient: the account is fine, the seat
		// is not free. Reporting it as an account failure would park a
		// healthy login.
		failure.Kind, failure.Code, failure.StatusCode, failure.ErrorType = "pool_busy", "pool_busy", 429, "rate_limit_error"
		failure.RetryAfter = 5.0
		failure.Headers = map[string]string{"Retry-After": "5"}
		failure.Message = "CodeArts 并发会话已满（每账号 3 个）：" + truncRunes(message, 120)
	case code == "TM.00001005":
		failure.Kind, failure.Code, failure.StatusCode, failure.ErrorType = "forbidden", "forbidden", 403, "permission_error"
		failure.Message = "CodeArts 账号无权访问该功能（未购买套餐）：" + truncRunes(message, 160)
	case credentialCodes[code]:
		failure.Kind, failure.Code, failure.StatusCode, failure.ErrorType = "unauthorized", "invalid_api_key", 401, "authentication_error"
		failure.Message = "CodeArts 登录态已失效，请重新登录 CodeArts Agent。（" + code + "：" + truncRunes(message, 160) + "）"
	case code == "APIG.0101":
		// The endpoint was unpublished — not a permission problem;
		// retrying or swapping accounts changes nothing.
		failure.Kind, failure.Code, failure.StatusCode, failure.ErrorType = "invalid_request", "endpoint_removed", 400, "invalid_request_error"
		failure.Message = "CodeArts 端点未发布（上游已下线该 API）：" + truncRunes(message, 160)
	case clientCodes[code]:
		failure.Kind, failure.Code, failure.StatusCode, failure.ErrorType = "invalid_request", "invalid_request", 400, "invalid_request_error"
		failure.Message = "CodeArts 拒绝该请求：" + truncRunes(text, 300)
	case effective == 429:
		failure.Kind, failure.Code, failure.StatusCode, failure.ErrorType = "rate_limited", "rate_limited", 429, "rate_limit_error"
		failure.Message = "CodeArts 限流：" + truncRunes(text, 200)
	case effective >= 500:
		failure.Kind = "upstream"
		failure.Message = "CodeArts 上游故障：" + truncRunes(text, 300)
	case effective >= 400:
		failure.Kind, failure.Code, failure.StatusCode, failure.ErrorType = "invalid_request", "invalid_request", 400, "invalid_request_error"
		failure.Message = "CodeArts 上游拒绝：" + truncRunes(text, 300)
	default:
		failure.Kind = "upstream"
		failure.Message = "CodeArts 上游返回异常：" + truncRunes(text, 300)
	}
	return failure
}

// truncRunes keeps the first n characters, matching Python's s[:n] on
// decoded text (byte slicing would cut a multi-byte rune in half).
func truncRunes(text string, n int) string {
	runes := []rune(text)
	if len(runes) <= n {
		return text
	}
	return string(runes[:n])
}

// truthyOr mirrors Python's `a or b`: the first truthy value, else b.
func truthyOr(first, second any) any {
	if pyTruthyC(first) {
		return first
	}
	return second
}

// truthyStringC is str(a or b or ""): an all-falsy pair is the empty string,
// never the string "None".
func truthyStringC(first, second any) string {
	value := truthyOr(first, second)
	if !pyTruthyC(value) {
		return ""
	}
	return pyStrC(value)
}

// pyTruthyC mirrors Python truthiness for decoded JSON values.
func pyTruthyC(value any) bool {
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
	case json.Number:
		if parsed, err := typed.Float64(); err == nil {
			return parsed != 0
		}
		return typed != ""
	case []any:
		return len(typed) > 0
	case map[string]any:
		return len(typed) > 0
	}
	return true
}

// pyStrC mirrors Python str() on decoded JSON values (None -> "None",
// bools -> True/False, ASCII strings unrepr'd).
func pyStrC(value any) string {
	switch typed := value.(type) {
	case nil:
		return "None"
	case string:
		return typed
	case bool:
		if typed {
			return "True"
		}
		return "False"
	case float64:
		return strconv.FormatFloat(typed, 'g', -1, 64)
	case json.Number:
		return typed.String()
	case []any, map[string]any:
		raw, _ := json.Marshal(typed)
		return strings.ReplaceAll(string(raw), ",", ", ")
	}
	return ""
}

// statusFromCode ports _status_from_code: the last dot segment of a
// compound code is the real HTTP status.
func statusFromCode(code string) int {
	text := strings.TrimSpace(code)
	if text == "" {
		return 0
	}
	digits := true
	for _, r := range text {
		if r < '0' || r > '9' {
			digits = false
			break
		}
	}
	if digits {
		number, _ := strconv.Atoi(text)
		if number >= 400 && number <= 599 {
			return number
		}
		return 0
	}
	if dot := strings.LastIndex(text, "."); dot >= 0 {
		tail := text[dot+1:]
		if number, err := strconv.Atoi(tail); err == nil && number >= 400 && number <= 599 {
			return number
		}
	}
	return 0
}

func stringOfC(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

func firstNonEmptyC(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func itoaC(value int) string {
	return strconv.Itoa(value)
}
