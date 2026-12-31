// Package vibe — P7 renewal slice: the upstream failure vocabulary, the
// retry-after floor, the two budget pools, and the single-use refresh
// decision tree (legacy providers/vibe_native.py lines 882-935,
// 1530-1700, 2681-2899; vibe_login.py lines 432-522).
package vibe

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// RetryableStatuses mirrors the legacy frozen set: only these HTTP
// answers may be re-approached.
var RetryableStatuses = map[int]bool{408: true, 409: true, 425: true, 429: true, 500: true, 502: true, 503: true, 504: true, 520: true, 529: true}

// RenewAlternateExitsMax bounds exit rotation: each exit sees the
// single-use token at most once.
const RenewAlternateExitsMax = 4

// RetryAfterSeconds ports _retry_after_seconds: the 429 wait, floored at
// 1 s. Retry-After: 0 made the budget test always-true and the client
// retry forever (4157 attempts measured); a wrong-but-positive value
// beats no brake at all.
func RetryAfterSeconds(raw any) float64 {
	var value float64
	switch typed := raw.(type) {
	case float64:
		value = typed
	case int:
		value = float64(typed)
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		if err != nil {
			return 1.0
		}
		value = parsed
	default:
		return 1.0
	}
	if value > 0 {
		return value
	}
	return 1.0
}

// UpstreamFailure is the classified error in the gateway's vocabulary:
// legacy classify_error's ApiError subclass, with its HTTP envelope
// (status/code/type/headers) filled in to match the legacy classes.
type UpstreamFailure struct {
	Kind       string // unauthorized | no_capacity | invalid_request | rate_limited | upstream
	Message    string
	Headers    map[string]string
	StatusCode int
	Code       string
	ErrorType  string
	// Retryable mirrors the verdict the legacy class carried.
	Retryable bool
}

// ClassifyError ports classify_error: one upstream failure mapped onto
// the gateway vocabulary. The tenant headers are checked first because
// their absence is reported upstream as 401 "Invalid API Key" — a
// message that names the token and hides the real cause.
//
// The legacy envelope per status:
//
//	400 -> InvalidRequest    400 invalid_request invalid_request_error
//	401 -> Unauthorized      401 invalid_api_key authentication_error
//	402 -> NoCapacity        503 no_capacity   server_error
//	403 -> Unauthorized      401 invalid_api_key authentication_error
//	404 -> InvalidRequest    400 invalid_request invalid_request_error
//	422 -> InvalidRequest    400 invalid_request invalid_request_error
//	429 -> RateLimited       429 rate_limited   rate_limit_error + Retry-After
//	else -> UpstreamError    502 upstream_error upstream_error
func ClassifyError(statusCode int, payload any, headers map[string]string) UpstreamFailure {
	body, ok := payload.(map[string]any)
	if !ok {
		body = map[string]any{}
	}
	// Legacy expression: str(body.get("message") or (body.get("error") or
	// {}).get("message") if isinstance(body.get("error"), dict) else
	// body.get("message") or ""). Truthiness is decided before str(), so a
	// None/0/False message falls through to the nested value (or to "None"
	// when the error field is a dict with no message either).
	var raw any
	if _, isDict := body["error"].(map[string]any); isDict {
		if pyTruthy(body["message"]) {
			raw = body["message"]
		} else if inner, ok := body["error"].(map[string]any); ok {
			raw = inner["message"]
		}
	} else if pyTruthy(body["message"]) {
		raw = body["message"]
	} else {
		raw = ""
	}
	// Code extraction is only used in messages: str(body.get("code") or "")
	// falling back to str(error.get("code") or "") when error is a dict.
	code := ""
	if pyTruthy(body["code"]) {
		code = pyStrV(body["code"])
	} else if inner, ok := body["error"].(map[string]any); ok && pyTruthy(inner["code"]) {
		code = pyStrV(inner["code"])
	}
	message := pyStrV(raw)
	detail := message
	if detail == "" {
		// json.dumps(body, ensure_ascii=False)[:300]: Python's default
		// separators are ", " and ": "; decoded Go maps lose key order and
		// marshal alphabetically, which is the one visible difference.
		detail = truncRunesV(pyJSONDumps(body), 300)
	}
	failure := UpstreamFailure{
		Kind: "upstream", StatusCode: 502, Code: "upstream_error", ErrorType: "upstream_error",
	}
	switch statusCode {
	case 400:
		// Upstream 400 is a persistent parameter error (including 3054
		// sampling conflicts): a client-request problem, not a retryable 5xx
		// that switching accounts would fix (vibe 3.2.9 completion.py:289-296).
		failure.Kind = "invalid_request"
		failure.StatusCode, failure.Code, failure.ErrorType = 400, "invalid_request", "invalid_request_error"
		failure.Message = "vibe 400 请求参数无效（采样/字段不被上游接受）：" + detail
	case 401:
		failure.Kind = "unauthorized"
		failure.StatusCode, failure.Code, failure.ErrorType = 401, "invalid_api_key", "authentication_error"
		failure.Message = "vibe 401：若凭据是新刷的，先查 x-external-organization-id / " +
			"x-external-workspace-id 是否缺失（上游文案会误报成 Invalid API Key）：" + detail
	case 402:
		failure.Kind = "no_capacity"
		// 503, not 402: a dead budget is NoCapacity in the legacy class.
		failure.StatusCode, failure.Code, failure.ErrorType = 503, "no_capacity", "server_error"
		label := code
		if label == "" {
			label = "model_billing_denied"
		}
		failure.Message = "vibe 402 额度墙（" + label + "）：该组织/工作区的 api_budget 为 0，" +
			"换号或换工作区，改模型无用：" + detail
	case 403:
		if code == "1910" {
			// Two different walls share 403 and they need opposite advice:
			// 1910 tier_not_allowed means this model is above the plan. The
			// account is fine; the model has to change. Anything else is
			// treated as the login itself being refused.
			failure.Kind = "forbidden"
			failure.StatusCode, failure.Code, failure.ErrorType = 403, "forbidden", "permission_error"
			failure.Message = "vibe 403 模型超套餐（tier_not_allowed）：这个号不能调该模型，换模型而不是换号：" + detail
			break
		}
		failure.Kind = "unauthorized"
		failure.StatusCode, failure.Code, failure.ErrorType = 401, "invalid_api_key", "authentication_error"
		failure.Message = "vibe 403 权益墙（model_unauthorized）：" + detail
	case 404:
		failure.Kind = "invalid_request"
		failure.StatusCode, failure.Code, failure.ErrorType = 400, "invalid_request", "invalid_request_error"
		failure.Message = "vibe 404 模型名错（invalid_model）：" + detail
	case 422:
		failure.Kind = "invalid_request"
		failure.StatusCode, failure.Code, failure.ErrorType = 400, "invalid_request", "invalid_request_error"
		failure.Message = "vibe 422 上下文过大（completion_context_too_large）：压缩上下文，不要换号：" + detail
	case 429:
		failure.Kind = "rate_limited"
		failure.StatusCode, failure.Code, failure.ErrorType = 429, "rate_limited", "rate_limit_error"
		wait := RetryAfterSeconds(headerLookup(headers, "retry-after"))
		failure.Message = "vibe 429 限流（completion_rate_limited）：" + detail
		failure.Headers = map[string]string{"Retry-After": formatG(wait)}
	default:
		failure.Message = "vibe " + itoaV(statusCode) + "：" + detail
	}
	return failure
}

// upstreamError converts the classified failure into the typed adapter
// error. Retry/cooldown verdicts deliberately stay nil (Decision): legacy
// classify_error returns bare ApiError objects with no decision, so the
// route executor rebuilds one from the code through decision_for_code.
func (f UpstreamFailure) upstreamError() *UpstreamError {
	return &UpstreamError{
		Status: f.StatusCode, Code: f.Code, Type: f.ErrorType,
		Message: f.Message, Retryable: f.Retryable, Headers: f.Headers,
	}
}

// headerLookup reads one header name case-insensitively (the wire casing
// from net/http is canonical "Retry-After", legacy httpx.Headers is CI too).
func headerLookup(headers map[string]string, name string) any {
	for key, value := range headers {
		if strings.EqualFold(key, name) {
			return value
		}
	}
	return nil
}

// truncRunesV keeps the first n characters (Python str[:n]).
func truncRunesV(text string, n int) string {
	runes := []rune(text)
	if len(runes) <= n {
		return text
	}
	return string(runes[:n])
}

// pyJSONDumps mirrors json.dumps(body, ensure_ascii=False) for a decoded
// JSON object: Python's default separators are ", " and ": ", non-ASCII is
// kept raw, and HTML characters are not escaped.
func pyJSONDumps(value any) string {
	var builder strings.Builder
	encoder := json.NewEncoder(&builder)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return ""
	}
	compact := strings.TrimSuffix(builder.String(), "\n")
	var out strings.Builder
	inString := false
	escaped := false
	for _, r := range compact {
		if inString {
			out.WriteRune(r)
			if escaped {
				escaped = false
			} else if r == '\\' {
				escaped = true
			} else if r == '"' {
				inString = false
			}
			continue
		}
		switch r {
		case '"':
			inString = true
			out.WriteRune(r)
		case ',', ':':
			out.WriteRune(r)
			out.WriteByte(' ')
		default:
			out.WriteRune(r)
		}
	}
	return out.String()
}

// pyTruthy mirrors Python's truthiness for the values a decoded JSON body
// can hold (None, bool, number, str, list, dict).
func pyTruthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case float64:
		return typed != 0
	case float32:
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

// pyStrV mirrors Python str() on the JSON scalars the legacy message
// expression may hand it: None -> "None", bools -> True/False, numbers via
// their JSON spelling, strings verbatim.
func pyStrV(value any) string {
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
		return formatG(typed)
	case json.Number:
		return typed.String()
	}
	raw, _ := json.Marshal(value)
	return string(raw)
}

func formatG(value float64) string {
	text := strconv.FormatFloat(value, 'g', -1, 64)
	return text
}

func itoaV(value int) string {
	if value == 0 {
		return "0"
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	return digits
}

func stringOfV(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

func numberOfV(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case string:
		parsed, err := strconv.ParseFloat(typed, 64)
		if err != nil {
			return 0, false
		}
		return parsed, true
	}
	return 0, false
}

// BudgetPool is one raw pool row.
type BudgetPool struct {
	Limit       any
	Used        any
	UsedPercent any
	ResetAt     string
	Currency    string
}

// ShapedQuota is the console-visible quota shape.
type ShapedQuota struct {
	OK        bool
	Available bool
	Remaining any
	Reason    string
	Pools     map[string]BudgetPool
}

// ShapeQuota ports shape_quota: two pools -> one card, both numbers
// kept. vibe_budget is the headline pool (the adapter spends it); the
// upstream names the fields initial_budget / usage_percentage, with no
// limit or used on the wire — used is derived, not guessed.
func ShapeQuota(payload any) ShapedQuota {
	body, ok := payload.(map[string]any)
	if !ok {
		return ShapedQuota{OK: false, Available: false, Reason: "额度响应不是对象"}
	}
	pools := map[string]BudgetPool{}
	for _, pair := range [][2]string{{"vibe_budget", "vibe"}, {"api_budget", "api"}} {
		key, label := pair[0], pair[1]
		raw, ok := body[key].(map[string]any)
		if !ok {
			continue
		}
		limit := raw["initial_budget"]
		if limit == nil {
			limit = raw["limit"]
		}
		percent := raw["usage_percentage"]
		if percent == nil {
			percent = raw["used_percentage"]
		}
		used := raw["used"]
		limitNumber, limitOK := numberOfV(limit)
		percentNumber, percentOK := numberOfV(percent)
		if used == nil && limitOK && percentOK {
			used = limitNumber * percentNumber / 100.0
		}
		_, usedOK := numberOfV(used)
		if !percentOK && limitOK && limitNumber > 0 && usedOK {
			usedNumber, _ := numberOfV(used)
			percent = usedNumber / limitNumber * 100.0
		}
		pools[label] = BudgetPool{
			Limit:       limit,
			Used:        used,
			UsedPercent: percent,
			ResetAt:     stringOfV(raw["reset_at"]),
			Currency:    currencyOrUSD(raw["currency"]),
		}
	}
	vibePool, hasVibe := pools["vibe"]
	if !hasVibe || vibePool.Limit == nil {
		return ShapedQuota{
			OK: false, Available: false,
			Reason: "上游未下发 vibe_budget 的 initial_budget",
		}
	}
	return ShapedQuota{OK: true, Available: true, Pools: pools}
}

func currencyOrUSD(value any) string {
	if text := stringOfV(value); text != "" {
		return text
	}
	return "USD"
}

// RetryableQuota is removed: ShapeQuota carries the pool surface.

// RefreshDecision is the outcome vocabulary of one renewal pass.
type RefreshDecision struct {
	Renewed      bool
	Verdict      string // invalid_grant/revoked/invalid_token or ""
	ClientKnown  bool
	SeenVerdicts []string
	HTTPRefusal  string // http_<status> or ""
}

// RenewTree ports the _renew decision tree without HTTP: ownership,
// per-account serialization and exits are passed in.
//
// The rules that must hold:
//   - a non-owner never spends the token;
//   - each exit sees the token at most once (rotation, never same-line retry);
//   - a verdict stops rotation; a non-verdict moves to the next exit;
//   - a wrong client_id guess must not convict the account when the
//     id_token carries no readable aud.
func RenewTree(ownsCredentials bool, exits []string, clientID string, clientKnown bool, exchange func(refreshToken, clientID, proxy string) map[string]any) RefreshDecision {
	if !ownsCredentials {
		return RefreshDecision{Renewed: false}
	}
	decision := RefreshDecision{ClientKnown: clientKnown}
	for _, proxy := range exits {
		answer := exchange("<<rotating-token>>", clientID, proxy)
		if answer == nil {
			// Fate unknown: try the next circuit exactly once. A
			// same-line retry is the bet that burned a single-use token.
			continue
		}
		errorName := stringOfV(answer["error"])
		switch {
		case errorName == "invalid_grant" || errorName == "revoked" || errorName == "invalid_token":
			if clientKnown {
				decision.Verdict = errorName
			} else {
				decision.SeenVerdicts = append(decision.SeenVerdicts, errorName)
			}
			return decision
		case strings.HasPrefix(errorName, "http_"):
			// The issuer refused for reasons that are not a token
			// verdict: rotating exits cannot change the answer.
			decision.HTTPRefusal = errorName
			return decision
		case stringOfV(answer["access_token"]) == "":
			// A 200 without a usable token: one more circuit gets a shot.
			continue
		default:
			decision.Renewed = true
			return decision
		}
	}
	return decision
}

// Account fields for the renewal/console face. The transport face keeps
// its own Account; these two views are joined by the service layer.

// QuotaDecision is the quota() verdict before the budget call: why the
// budget cannot be read, or an empty reason when it can.
func QuotaDecision(expired, renewable, hasRefresh, recentlyUsed bool) (blocked bool, reason string) {
	if expired && !renewable {
		return true, "刷新令牌已失效，需重新登录"
	}
	if expired && hasRefresh && !recentlyUsed {
		return true, "令牌已过期（该账号近期无请求，下次使用时自动续期）"
	}
	return false, ""
}

var _ = math.MaxFloat64
