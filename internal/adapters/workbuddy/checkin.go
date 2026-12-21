// Package workbuddy — P7 check-in slice: the two-realm billing check-in
// (legacy providers/workbuddy_checkin.py lines 37-196).
package workbuddy

import (
	"fmt"
	"strconv"
	"strings"
)

// Check-in wire constants, per realm.
const (
	CheckinPath       = "/v2/billing/meter/daily-checkin"
	CheckinStatusPath = "/v2/billing/meter/checkin-activity-status"

	CNBillingBase = "https://www.codebuddy.cn"
	CNOrigin      = "https://www.codebuddy.cn"
	CNBillingUA   = "WorkBuddy/5.11.3"

	IntlBillingBase = "https://www.workbuddy.ai"
	IntlOrigin      = "https://www.workbuddy.ai"
	IntlBillingUA   = "WorkBuddy/5.12.5"
)

// Hint tables, verbatim from the legacy module.
var (
	pendingHints = []string{"处理中", "请勿重复操作", "系统繁忙", "稍后再试"}
	alreadyHints = []string{"已签到"}
	failureHints = []string{"失败"}
	// alreadyCodes: 10001 is what the server actually sends for a
	// repeated claim; 1001 is the client parser's own table. Both mean
	// "today is done".
	alreadyCodes = map[string]bool{"1001": true, "10001": true}
	// deniedCodes: 1002 = not eligible, 1003 = event ended — hard
	// failures retrying will not change.
	deniedCodes = map[string]bool{"1002": true, "1003": true}
)

// BillingHost picks the billing origin this realm's endpoints live on.
func BillingHost(realm string) string {
	if realm == "intl" {
		return IntlBillingBase
	}
	return CNBillingBase
}

// BillingOrigin mirrors the realm's Origin/Referer host.
func BillingOrigin(realm string) string {
	if realm == "intl" {
		return IntlOrigin
	}
	return CNOrigin
}

// BillingUserAgent mirrors the realm's desktop UA.
func BillingUserAgent(realm string) string {
	if realm == "intl" {
		return IntlBillingUA
	}
	return CNBillingUA
}

// CheckinAccount is the credential surface the billing endpoint needs.
type CheckinAccount struct {
	UID         string
	Realm       string
	Domain      string
	AccessToken string
}

// CheckinHeaders rebuilds the billing identity: no X-Agent-* / X-IDE-*
// family.
func CheckinHeaders(account CheckinAccount) map[string]string {
	domain := account.Domain
	if domain == "" {
		domain = "copilot.tencent.com"
	}
	return map[string]string{
		"Content-Type":     "application/json",
		"Accept":           "application/json, text/plain, */*",
		"X-Requested-With": "XMLHttpRequest",
		"User-Agent":       BillingUserAgent(account.Realm),
		"Origin":           BillingOrigin(account.Realm),
		"Referer":          BillingOrigin(account.Realm) + "/",
		"Authorization":    "Bearer " + account.AccessToken,
		"X-User-Id":        account.UID,
		"X-Domain":         domain,
	}
}

// ClassifyCheckin ports _classify: paid-digit wire codes beat message
// hints; code 0 means "checked"; anything unrecognised is a failure.
func ClassifyCheckin(code any, message string) string {
	text := message
	raw := strings.TrimSpace(stringOfCW(code))
	if alreadyCodes[raw] {
		return "already"
	}
	if deniedCodes[raw] {
		return "failure"
	}
	if containsHint(text, alreadyHints) {
		return "already"
	}
	if containsHint(text, pendingHints) {
		return "pending"
	}
	if containsHint(text, failureHints) {
		return "failure"
	}
	if raw != "" {
		if number, err := strconv.Atoi(raw); err == nil && number == 0 {
			return "checked"
		}
	}
	return "failure"
}

func containsHint(text string, hints []string) bool {
	for _, hint := range hints {
		if strings.Contains(text, hint) {
			return true
		}
	}
	return false
}

func stringOfCW(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	if number, ok := value.(float64); ok {
		return strconv.FormatFloat(number, 'f', -1, 64)
	}
	return ""
}

// CheckinOutcome is one account's check-in result.
type CheckinOutcome struct {
	OK    bool
	State string
	Code  any
	Msg   string
	Error string
}

// CheckinResponse is an HTTP answer.
type CheckinResponse struct {
	Status  int
	Payload map[string]any
	Headers map[string][]string
}

// CheckinPost is the seam: POST url with headers and an empty JSON body.
type CheckinPost func(url string, headers map[string]string) CheckinResponse

// CheckinRunsToday runs today's check-in for one account (cn or intl).
func CheckinRunsToday(account CheckinAccount, post CheckinPost) CheckinOutcome {
	if account.Realm != "cn" && account.Realm != "intl" {
		return CheckinOutcome{
			OK: false, State: "unsupported",
			Error: fmt.Sprintf("未知 realm %q：签到只有国内版与国际版两个端点", account.Realm),
		}
	}
	url := BillingHost(account.Realm) + CheckinPath
	response := post(url, CheckinHeaders(account))
	payload := response.Payload
	if payload == nil {
		payload = map[string]any{}
	}
	code := payload["code"]
	message := stringOfCW(payload["msg"])
	state := ClassifyCheckin(code, message)
	// A 400 that says "already checked in" is the day being done, not a
	// failure — R-10S measured exactly this shape.
	if response.Status == 400 && state == "already" {
		return CheckinOutcome{OK: true, State: state, Code: code, Msg: message}
	}
	if response.Status >= 400 && state != "already" && state != "checked" {
		errorState := state
		if errorState == "failure" {
			errorState = "http_error"
		}
		reason := message
		if reason == "" {
			reason = "HTTP " + itoaCW(response.Status)
		}
		return CheckinOutcome{OK: false, State: errorState, Code: code, Error: reason}
	}
	if state == "checked" || state == "already" {
		return CheckinOutcome{OK: true, State: state, Code: code, Msg: message}
	}
	reason := message
	if reason == "" {
		reason = "签到未成功"
	}
	return CheckinOutcome{OK: false, State: state, Code: code, Error: reason}
}

// CheckinStatusOutcome is the activity-status answer with its rate
// budget.
type CheckinStatusOutcome struct {
	OK        bool
	State     string
	Data      any
	Error     string
	RateLimit RateBudget
}

// RateBudget is the published rate window, when there is one.
type RateBudget struct {
	Limit     *int
	Remaining *int
}

// CheckinStatus reads the activity status (POST with an empty JSON body
// on both builds). The rate-limit fields ride along.
func CheckinStatus(account CheckinAccount, post CheckinPost) CheckinStatusOutcome {
	if account.Realm != "cn" && account.Realm != "intl" {
		return CheckinStatusOutcome{OK: false, State: "unsupported", Error: "未知 realm"}
	}
	url := BillingHost(account.Realm) + CheckinStatusPath
	response := post(url, CheckinHeaders(account))
	code := 1.0
	if raw, ok := response.Payload["code"].(float64); ok {
		code = raw
	}
	return CheckinStatusOutcome{
		OK:    code == 0,
		State: "checked",
		Data:  response.Payload["data"],
		RateLimit: RateBudget{
			Limit:     headerNumber(response.Headers["X-RateLimit-Limit"]),
			Remaining: headerNumber(response.Headers["X-RateLimit-Remaining"]),
		},
	}
}

// HeaderNumber ports _header_number: a whole non-negative number or
// nothing.
func headerNumber(values []string) *int {
	if len(values) == 0 {
		return nil
	}
	raw := strings.TrimSpace(values[0])
	if raw == "" {
		return nil
	}
	number, err := strconv.ParseFloat(raw, 64)
	if err != nil || number < 0 || number != float64(int(number)) {
		return nil
	}
	value := int(number)
	return &value
}

func itoaCW(value int) string {
	return strconv.Itoa(value)
}

// RunCheckinEveryone runs the pass across accounts; one realm failing
// must not swallow the other realm's result.
func RunCheckinEveryone(accounts []CheckinAccount, post CheckinPost) (ok bool, results []CheckinOutcome) {
	allOK := true
	for _, account := range accounts {
		outcome := CheckinRunsToday(account, post)
		if !outcome.OK {
			allOK = false
		}
		results = append(results, outcome)
	}
	return allOK, results
}
