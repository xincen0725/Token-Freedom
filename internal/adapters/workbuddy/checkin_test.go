package workbuddy_test

import (
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
)

func checkinAccount(realm string) workbuddy.CheckinAccount {
	return workbuddy.CheckinAccount{
		UID: "acct", Realm: realm, Domain: "www.workbuddy.ai", AccessToken: "tok",
	}
}

// Legacy test_checkin_dispaches_both_realms_to_the_billing_endpoint:
// both realms share the billing check-in; intl is not routed to a web
// page.
func TestCheckinDispatchesBothRealms(t *testing.T) {
	seen := []string{}
	post := func(url string, headers map[string]string) workbuddy.CheckinResponse {
		seen = append(seen, url)
		return workbuddy.CheckinResponse{Status: 200, Payload: map[string]any{"code": 0.0}}
	}
	outcome := workbuddy.CheckinRunsToday(checkinAccount("intl"), post)
	if !outcome.OK || outcome.State != "checked" {
		t.Errorf("intl outcome: %+v", outcome)
	}
	if len(seen) != 1 || seen[0] != workbuddy.IntlBillingBase+workbuddy.CheckinPath {
		t.Errorf("intl url: %v", seen)
	}
	// The cn realm goes to its own billing host.
	seen = nil
	cnOutcome := workbuddy.CheckinRunsToday(checkinAccount("cn"), post)
	if !cnOutcome.OK {
		t.Errorf("cn outcome: %+v", cnOutcome)
	}
	if len(seen) != 1 || seen[0] != workbuddy.CNBillingBase+workbuddy.CheckinPath {
		t.Errorf("cn url: %v", seen)
	}
	// Neither may carry the X-Agent-*/X-IDE-* billing-family headers.
	headers := workbuddy.CheckinHeaders(checkinAccount("intl"))
	for key := range headers {
		if strings.HasPrefix(key, "X-Agent-") || strings.HasPrefix(key, "X-IDE-") {
			t.Errorf("%s must not ride the billing call", key)
		}
	}
}

// Legacy test_checkin_keeps_both_realms_apart: one realm failing must
// not swallow the other realm's result.
func TestCheckinKeepsBothRealmsApart(t *testing.T) {
	post := func(url string, headers map[string]string) workbuddy.CheckinResponse {
		// The cn endpoint answers ok; the intl one fails.
		if strings.Contains(url, "codebuddy.cn") {
			return workbuddy.CheckinResponse{Status: 200, Payload: map[string]any{"code": 0.0}}
		}
		return workbuddy.CheckinResponse{Status: 500, Payload: map[string]any{"code": "1002", "msg": "事件已结束"}}
	}
	ok, results := workbuddy.RunCheckinEveryone([]workbuddy.CheckinAccount{
		checkinAccount("cn"), checkinAccount("intl"),
	}, post)
	if ok {
		t.Error("one realm failing must fail the pass")
	}
	if len(results) != 2 {
		t.Fatalf("results: %d", len(results))
	}
	if !results[0].OK || results[1].OK {
		t.Errorf("split: %+v", results)
	}
}

// The classify table: wire codes beat message hints, and code 0 is a
// clean check.
func TestClassifyCheckinTable(t *testing.T) {
	cases := []struct {
		code    any
		message string
		want    string
	}{
		{"10001", "", "already"},
		{"1001", "", "already"},
		{"1002", "", "failure"},
		{"1003", "", "failure"},
		{0.0, "", "checked"},
		{"0", "", "checked"},
		{"", "今日已签到", "already"},
		{"", "处理中", "pending"},
		{"", "系统繁忙", "pending"},
		{"", "签到失败", "failure"},
		{"", "不知道是什么", "failure"},
	}
	for _, test := range cases {
		if got := workbuddy.ClassifyCheckin(test.code, test.message); got != test.want {
			t.Errorf("classify(%v, %q) = %q, want %q", test.code, test.message, got, test.want)
		}
	}
}

// A 400 that says "already checked in" is the day being done, not a
// failure — R-10S measured exactly this shape.
func TestCheckin400AlreadyIsDone(t *testing.T) {
	post := func(url string, headers map[string]string) workbuddy.CheckinResponse {
		return workbuddy.CheckinResponse{
			Status:  400,
			Payload: map[string]any{"code": "10001", "msg": "今天已签到"},
		}
	}
	outcome := workbuddy.CheckinRunsToday(checkinAccount("intl"), post)
	if !outcome.OK || outcome.State != "already" {
		t.Errorf("outcome: %+v", outcome)
	}
	// A 400 that is a real denial stays a failure.
	denied := func(url string, headers map[string]string) workbuddy.CheckinResponse {
		return workbuddy.CheckinResponse{
			Status:  400,
			Payload: map[string]any{"code": "1002", "msg": "活动已结束"},
		}
	}
	fail := workbuddy.CheckinRunsToday(checkinAccount("intl"), denied)
	if fail.OK || fail.State == "already" {
		t.Errorf("denial must stay a failure: %+v", fail)
	}
}

// The status endpoint carries the published rate budget.
func TestCheckinStatusRidesTheRateBudget(t *testing.T) {
	post := func(url string, headers map[string]string) workbuddy.CheckinResponse {
		return workbuddy.CheckinResponse{
			Status:  200,
			Payload: map[string]any{"code": 0.0, "data": map[string]any{"streak": 3}},
			Headers: map[string][]string{
				"X-RateLimit-Limit":     {"60"},
				"X-RateLimit-Remaining": {"41"},
			},
		}
	}
	status := workbuddy.CheckinStatus(checkinAccount("intl"), post)
	if !status.OK || status.RateLimit.Limit == nil || *status.RateLimit.Limit != 60 {
		t.Errorf("status: %+v", status)
	}
	if status.RateLimit.Remaining == nil || *status.RateLimit.Remaining != 41 {
		t.Errorf("remaining: %+v", status.RateLimit)
	}
}

// Unknown realms read unsupported, never a wrong-host request.
func TestUnknownRealmIsUnsupported(t *testing.T) {
	post := func(url string, headers map[string]string) workbuddy.CheckinResponse {
		t.Errorf("must not be called for an unknown realm: %s", url)
		return workbuddy.CheckinResponse{Status: 200, Payload: map[string]any{}}
	}
	outcome := workbuddy.CheckinRunsToday(checkinAccount("eu"), post)
	if outcome.OK || outcome.State != "unsupported" {
		t.Errorf("outcome: %+v", outcome)
	}
}
