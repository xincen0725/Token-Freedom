package qoder_test

import (
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/qoder"
)

// Legacy test_next_window_is_ten_utc8.
func TestNextWindowIsTenUTC8(t *testing.T) {
	utc8 := time.FixedZone("UTC+8", 8*3600)
	before := time.Date(2026, 11, 29, 3, 5, 0, 0, utc8)
	window := qoder.NextWindow(before)
	if window.Hour() != 10 || window.Minute() != 0 {
		t.Errorf("window: %v", window)
	}
	if window.Day() != before.Day() {
		t.Errorf("same-day window expected: %v vs %v", window, before)
	}
	after := time.Date(2026, 11, 29, 11, 0, 0, 0, utc8)
	if got := qoder.NextWindow(after); got.Day() != 30 {
		t.Errorf("next day: %v", got)
	}
}

// Legacy test_run_checkin_claims_claimable_credits.
func TestRunCheckinClaimsClaimableCredits(t *testing.T) {
	fetcher := &fakeFetcher{
		payload: map[string]any{
			"showCampaign": true,
			"campaigns": []any{
				map[string]any{
					"campaignId":  "c-1",
					"campaignKey": "act-daily",
					"claimStatus": "CLAIMABLE",
					"actionType":  "CLAIM_BENEFIT",
					"benefit":     map[string]any{"kind": "CREDITS", "amount": 100},
					"placements":  []any{map[string]any{"content": map[string]any{"zh": map[string]any{"title": "每天领 100 Credits"}}}},
				},
				map[string]any{
					"campaignId":  "c-2",
					"claimStatus": "CLAIMED",
					"actionType":  "CLAIM_BENEFIT",
					"benefit":     map[string]any{"kind": "CREDITS", "amount": 100},
				},
			},
		},
	}
	account := qoder.CosyAccount{UID: "u1", AccessToken: "tok"}
	result := qoder.RunCheckin(account, "", fetcher, fakeComponent("tok"), false)
	if len(fetcher.claimed) != 1 || fetcher.claimed[0] != "c-1" {
		t.Errorf("claimed ids: %v", fetcher.claimed)
	}
	if result.Earned != 100 {
		t.Errorf("earned: %d", result.Earned)
	}
	if len(result.Claimed) != 1 || result.Claimed[0] != "每天领 100 Credits" {
		t.Errorf("claimed names: %v", result.Claimed)
	}
	if !result.OK {
		t.Errorf("ok: %+v", result)
	}
}

// Legacy test_run_checkin_tries_without_an_identity: an already-
// registered account sees the list with no cosy-* headers, so a missing
// identity must not short-circuit the attempt. An empty list means
// "hidden", not "nothing to claim".
func TestRunCheckinTriesWithoutAnIdentity(t *testing.T) {
	fetcher := &fakeFetcher{
		payload: map[string]any{"showCampaign": true, "campaigns": []any{}},
	}
	account := qoder.CosyAccount{UID: "u1", AccessToken: "tok"}
	result := qoder.RunCheckin(account, "", fetcher, nil, false)
	if result.OK {
		t.Error("an empty list with no identity must not read as success")
	}
	if result.Identity != "absent" {
		t.Errorf("identity: %s", result.Identity)
	}
	if !strings.Contains(result.Message, "机器身份") {
		t.Errorf("message: %s", result.Message)
	}
}

// Legacy test_run_checkin_warns_when_absent_identity_sees_only_claimed:
// a forged or absent identity sees claimed rows only; saying "already
// claimed" without the caveat would read as success.
func TestRunCheckinWarnsWhenAbsentIdentitySeesOnlyClaimed(t *testing.T) {
	fetcher := &fakeFetcher{
		payload: map[string]any{
			"showCampaign": true,
			"campaigns": []any{
				map[string]any{
					"campaignId":  "c1",
					"name":        "限时福利",
					"claimStatus": "CLAIMED",
					"actionType":  "VIEW_DETAILS",
				},
			},
		},
	}
	account := qoder.CosyAccount{UID: "u1", AccessToken: "tok"}
	result := qoder.RunCheckin(account, "", fetcher, nil, false)
	if !result.OK {
		t.Errorf("ok: %+v", result)
	}
	if !strings.Contains(result.Message, "已领取") ||
		!strings.Contains(result.Message, "机器身份") {
		t.Errorf("message: %s", result.Message)
	}
}

// Legacy test_run_checkin_reports_missing_identity_when_server_hides.
func TestRunCheckinReportsMissingIdentityWhenServerHides(t *testing.T) {
	fetcher := &fakeFetcher{
		payload: map[string]any{"showCampaign": false},
	}
	account := qoder.CosyAccount{UID: "u1", AccessToken: "tok"}
	result := qoder.RunCheckin(account, "", fetcher, nil, false)
	if result.OK {
		t.Error("hidden campaigns must fail")
	}
	if !strings.Contains(result.Message, "机器身份") {
		t.Errorf("message: %s", result.Message)
	}
}

// Desktop headers only carry the cosy-machine* trio for a REAL identity;
// the server treats a derived set as a non-official client and hides
// claimable activities.
func TestDesktopHeadersOnlyCarryRealIdentity(t *testing.T) {
	account := qoder.CosyAccount{UID: "u1", AccessToken: "tok"}
	real := qoder.MachineIdentity{Token: "t", MachineType: "5", MachineCode: "m", Source: "runtime-info"}
	headers := qoder.DesktopHeaders(account, real)
	if headers["cosy-machinetoken"] != "t" || headers["cosy-machineid"] != "m" ||
		headers["cosy-machinetype"] != "5" {
		t.Errorf("headers: %v", headers)
	}
	absent := qoder.MachineIdentity{Source: "absent"}
	headers = qoder.DesktopHeaders(account, absent)
	for _, key := range []string{"cosy-machineid", "cosy-machinetoken", "cosy-machinetype"} {
		if _, ok := headers[key]; ok {
			t.Errorf("%s must not ride without a real identity", key)
		}
	}
}

func fakeComponent(token string) qoder.ComponentRunner {
	return func(exe, env, stdin string) (string, error) {
		return `{"machineToken":"` + token + `","machineType":"5","machineCode":"m"}`, nil
	}
}

type fakeFetcher struct {
	payload  map[string]any
	claimed  []string
	errFetch string
}

func (f *fakeFetcher) FetchCampaigns(headers map[string]string) (map[string]any, string) {
	if f.errFetch != "" {
		return nil, f.errFetch
	}
	return f.payload, ""
}

func (f *fakeFetcher) ClaimCampaign(id string, headers map[string]string) (bool, string) {
	f.claimed = append(f.claimed, id)
	return true, "CLAIMED"
}
