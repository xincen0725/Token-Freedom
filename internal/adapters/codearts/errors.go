// Package codearts — P7 error vocabulary slice: the STS renew mapper and
// the chat-edge classifier (legacy providers/codearts_native.py lines
// 769-898).
package codearts

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// RenewFailure distinguishes the three renew-outcome classes. Beyond the
// adapter-facing Kind/Message it carries the classified gateway envelope
// (Status/Code/ErrorType) the renew route renders: clock/DPoP rejections
// are 502 upstream_error, a dead refresh token is 401 invalid_api_key
// authentication_error.
type RenewFailure struct {
	Kind           string // unauthorized | invalid_request | upstream
	Code           string
	Message        string
	UpstreamStatus int
	Status         int
	ErrorType      string
}

func (f *RenewFailure) Error() string { return f.Message }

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

// Credit-wall constants ported from legacy providers/codearts_native.py
// (Upstream v2.8.9 #243/#245).
const (
	// CreditCooldownSeconds is the first rung of the credit cooldown ladder.
	// CodeArts bills by the day; retrying a spent account 60 s later earns
	// the same 400 again, while discarding it forever loses an account that
	// refills on its own.
	CreditCooldownSeconds = 600.0
	// CreditCooldownCapSeconds is where the doubling ladder stops.
	CreditCooldownCapSeconds = 3600.0
	// CreditStreakCap keeps the ladder from growing past the cap by
	// arithmetic.
	CreditStreakCap = 6
)

// CreditProbeCap is how many spent accounts one turn may probe before
// giving up. A variable so tests can shrink it; production reads the legacy
// value 4.
var CreditProbeCap = 4

// Seat-budget constants from legacy providers/codearts_native.py
// (_stream_one: `await asyncio.wait_for(seat.acquire(), timeout=5.0)`).
const (
	// SeatWaitSeconds is how long a turn waits for one of the account's
	// MaxSessions seats before answering PoolBusy. The upstream counts
	// sessions by user-session-id and allows 3; the adapter keeps one in
	// reserve for a console probe.
	SeatWaitSeconds = 5.0
)

// SeatBusyMessage is the legacy PoolBusy text raised when the wait for a
// seat runs out: f"CodeArts 账号并发已满（{MAX_SESSIONS}/{MAX_SESSIONS}），请稍后重试".
func SeatBusyMessage() string {
	n := strconv.Itoa(MaxSessions)
	return "CodeArts 账号并发已满（" + n + "/" + n + "），请稍后重试"
}

// PoolBusyError builds legacy errors.PoolBusy: 429 pool_busy rate_limit_error
// with Retry-After rounded UP and never below one
// (`max(1, int(-(-retry_after // 1)))`). Like every adapter-layer error it
// carries no Decision: the route neither retries it nor cools a provider on
// it, and presents it as 502 pool_busy upstream_error.
func PoolBusyError(message string, retryAfter float64) *UpstreamError {
	wait := int(math.Ceil(retryAfter))
	if wait < 1 {
		wait = 1
	}
	return &UpstreamError{
		Status: 429, Code: "pool_busy", Type: "rate_limit_error", Message: message,
		Headers: map[string]string{"Retry-After": strconv.Itoa(wait)},
	}
}

// CreditExhaustedMarkers are the message fragments that mean the account has
// no credits left (lower-cased substring match). The vendor reports a spent
// balance as HTTP 400 or 402 (or as an SSE error frame), never as a 429.
var CreditExhaustedMarkers = []string{
	"tm.00001050",
	"credit_exhausted",
	"积分已耗尽",
	"积分不足",
	"credit exhausted",
	"credits exhausted",
	"insufficient credit",
}

// IsCreditExhausted ports is_credit_exhausted: whether this upstream message
// says the account has no credits left.
func IsCreditExhausted(message string) bool {
	low := strings.ToLower(message)
	for _, marker := range CreditExhaustedMarkers {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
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

// UpstreamError converts a renew failure into the shared typed error: the
// gateway envelope (401 invalid_api_key / 502 upstream_error), Decision nil.
func (f *RenewFailure) UpstreamError() *UpstreamError {
	status := f.Status
	if status == 0 {
		if f.Kind == "unauthorized" {
			status = 401
		} else {
			status = 502
		}
	}
	code := f.Code
	if code == "" {
		if f.Kind == "unauthorized" {
			code = "invalid_api_key"
		} else {
			code = "upstream_error"
		}
	}
	errorType := f.ErrorType
	if errorType == "" {
		if f.Kind == "unauthorized" {
			errorType = "authentication_error"
		} else {
			errorType = "upstream_error"
		}
	}
	return &UpstreamError{Status: status, Code: code, Type: errorType, Message: f.Message}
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
//	credit markers      -> RateLimited    429 credit_exhausted + Retry-After: 600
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
	case IsCreditExhausted(code + " " + message):
		// A spent balance dressed as HTTP 400 / 402, or as an SSE error
		// frame. Filing it as InvalidRequest told the caller its request was
		// wrong and left the account in rotation, so every following turn
		// paid the same round trip. The account is parked for a growing
		// cooldown instead (legacy errors.RateLimited retry_after=600).
		failure.Kind, failure.Code, failure.StatusCode, failure.ErrorType = "rate_limited", "credit_exhausted", 429, "rate_limit_error"
		failure.RetryAfter = CreditCooldownSeconds
		failure.Headers = map[string]string{"Retry-After": strconv.Itoa(int(CreditCooldownSeconds))}
		failure.Message = "CodeArts 积分已耗尽：" + truncRunes(text, 200)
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
