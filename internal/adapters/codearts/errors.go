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

// ChatFailure is the classified chat-edge failure.
type ChatFailure struct {
	Kind       string // pool_busy | forbidden | unauthorized | invalid_request | rate_limited | upstream
	Code       string
	Message    string
	RetryAfter float64
}

func (f *ChatFailure) Error() string { return f.Message }

// ClassifyError ports classify_error: the upstream reports business
// failures as HTTP 200 with an error_code, so the HTTP status alone is
// not trustworthy. When a code is present it wins; its last three digits
// name the real status.
func ClassifyError(statusCode int, payload any) *ChatFailure {
	code := ""
	message := ""
	switch typed := payload.(type) {
	case map[string]any:
		code = firstNonEmptyC(stringOfC(typed["error_code"]), stringOfC(typed["code"]))
		message = firstNonEmptyC(stringOfC(typed["error_msg"]), stringOfC(typed["message"]))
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
	text := strings.Trim(strings.TrimSpace(code+": "+message), ": ")
	if text == "" {
		text = "HTTP " + itoaC(statusCode)
	}
	failure := &ChatFailure{Code: code, Message: text}
	switch {
	case code == "TM.00001041":
		// Concurrency ceiling. Transient: the account is fine, the seat
		// is not free. Reporting it as an account failure would park a
		// healthy login.
		failure.Kind = "pool_busy"
		failure.RetryAfter = 5.0
		if len(message) > 120 {
			message = message[:120]
		}
		failure.Message = "CodeArts 并发会话已满（每账号 3 个）：" + message
	case code == "TM.00001005":
		failure.Kind = "forbidden"
		if len(message) > 160 {
			message = message[:160]
		}
		failure.Message = "CodeArts 账号无权访问该功能（未购买套餐）：" + message
	case credentialCodes[code]:
		failure.Kind = "unauthorized"
		if len(message) > 160 {
			message = message[:160]
		}
		failure.Message = "CodeArts 登录态已失效，请重新登录 CodeArts Agent。（" + code + "：" + message + "）"
	case code == "APIG.0101":
		// The endpoint was unpublished — not a permission problem;
		// retrying or swapping accounts changes nothing.
		failure.Kind = "invalid_request"
		if len(message) > 160 {
			message = message[:160]
		}
		failure.Message = "CodeArts 端点未发布（上游已下线该 API）：" + message
	case clientCodes[code]:
		failure.Kind = "invalid_request"
		if len(text) > 300 {
			text = text[:300]
		}
		failure.Message = "CodeArts 拒绝该请求：" + text
	case effective == 429:
		failure.Kind = "rate_limited"
		if len(text) > 200 {
			text = text[:200]
		}
		failure.Message = "CodeArts 限流：" + text
	case effective >= 500:
		failure.Kind = "upstream"
		if len(text) > 300 {
			text = text[:300]
		}
		failure.Message = "CodeArts 上游故障：" + text
	case effective >= 400:
		failure.Kind = "invalid_request"
		if len(text) > 300 {
			text = text[:300]
		}
		failure.Message = "CodeArts 上游拒绝：" + text
	default:
		failure.Kind = "upstream"
		if len(text) > 300 {
			text = text[:300]
		}
		failure.Message = "CodeArts 上游返回异常：" + text
	}
	return failure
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
