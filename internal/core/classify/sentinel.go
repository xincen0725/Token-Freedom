package classify

import (
	"encoding/json"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	DEGRADED_COOLDOWN_SECONDS  = 45
	DegradedRetryWindowSeconds = 300
)

var (
	degradedMu    sync.Mutex
	degradedSince = map[string]float64{}
)

var quotaExhaustedCodes = map[string]bool{
	"insufficient_quota":         true,
	"quota_exceeded":             true,
	"billing_hard_limit_reached": true,
	"insufficient_balance":       true,
	"credit_exhausted":           true,
}

var quotaExhaustedPhrases = []string{
	"included free usage",
	"rolling 24-hour window",
	"used all your",
	"points for this period",
	"insufficient quota",
	"insufficient balance",
	"exceeded your current quota",
	"credit balance",
	"daily usage limit",
	"per day (beijing time)",
	"resets at",
	"余额不足",
	"额度已用尽",
	"额度已用完",
	"已达额度上限",
	"每天（北京时间）",
	"每天(北京时间)",
}

// quotaExhaustedHint reports whether the error body says the credential is
// out of balance (read from words, because vendors disagree on the status).
func quotaExhaustedHint(body any) bool {
	if body == nil {
		return false
	}
	code := strings.ToLower(strings.TrimSpace(ExtractCode(body)))
	if code != "" && quotaExhaustedCodes[code] {
		return true
	}
	text := bodyText(body)
	lowered := strings.ToLower(text)
	for _, phrase := range quotaExhaustedPhrases {
		if strings.Contains(lowered, phrase) {
			return true
		}
	}
	return false
}

var functionIDPattern = regexp.MustCompile(`(?i)Function id '([0-9a-fA-F-]{8,})'`)

func functionDegraded(body any) bool {
	if body == nil {
		return false
	}
	return strings.Contains(strings.ToLower(bodyText(body)), "degraded function cannot be invoked")
}

// degradedLongEnough tracks the first DEGRADED sighting per function id and
// answers true once the window has passed (legacy degraded_long_enough_to_stop_retrying).
func degradedLongEnough(body any) bool {
	id := degradedFunctionID(body)
	if id == "" {
		return false
	}
	now := float64(time.Now().Unix())
	degradedMu.Lock()
	defer degradedMu.Unlock()
	first, ok := degradedSince[id]
	if !ok {
		degradedSince[id] = now
		return false
	}
	return (now - first) >= DegradedRetryWindowSeconds
}

func degradedFunctionID(body any) string {
	match := functionIDPattern.FindStringSubmatch(bodyText(body))
	if match == nil {
		return ""
	}
	return match[1]
}

var zcodeQueueStates = map[string]bool{
	"queued": true, "ready": true, "active": true, "expired": true,
	"settled": true, "not_found": true,
}

func queueWaitSeconds(body any, platform string) *int {
	if platform != "zcode" || body == nil {
		return nil
	}
	data, ok := asMap(body)
	if !ok {
		return nil
	}
	payload := data
	if nested, ok := data["data"].(map[string]any); ok {
		payload = nested
	}
	_, hasNext := payload["next_take_at"]
	_, canTake := payload["can_take_number"]
	if !hasNext && !canTake {
		return nil
	}
	state, _ := payload["state"].(string)
	if state == "" {
		state, _ = payload["queue_state"].(string)
	}
	if state != "" && !zcodeQueueStates[state] && !hasNext {
		return nil
	}
	if next, ok := payload["next_take_at"].(float64); ok && next > 0 {
		stamp := next
		if stamp > 1e11 {
			stamp /= 1000.0
		}
		wait := int(stamp - float64(time.Now().Unix()))
		if wait > 0 {
			wait = max(5, min(wait, 600))
			return &wait
		}
		return iptr(5)
	}
	return iptr(30)
}

var zcodeBanMarkers = []string{
	"已被停用", "违规使用", "账号被封", "账号被停",
	"account has been suspended", "account is suspended",
	"violating", "violation",
}

func zcode3012IsBan(message string) bool {
	lowered := strings.ToLower(message)
	for _, marker := range zcodeBanMarkers {
		if strings.Contains(lowered, strings.ToLower(marker)) {
			return true
		}
	}
	return false
}

func bodyText(body any) string {
	switch v := body.(type) {
	case string:
		return v
	case []byte:
		return string(v)
	case map[string]any:
		// Compact JSON re-serialisation keeps Extract* semantics.
		if raw, err := json.Marshal(v); err == nil {
			return string(raw)
		}
		return ""
	default:
		return ""
	}
}
