package orca_test

import (
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/orca"
)

// The credit row is the headline: 2026-12-09 the plan switched to per-
// credit, and reading the old per-request row reported a healthy 1000
// remaining while every call answered 10070100.
func TestBillingResultReadsTheCreditRow(t *testing.T) {
	result := orca.BillingResultOf(map[string]any{
		"roleType": "trial",
		"usageStats": []any{
			map[string]any{
				"feature": "ai_credits", "quotaLimit": 1000, "quotaUsed": 1025,
				"quotaStartDate": "2026-12-01T00:00:00Z",
				"quotaEndDate":   "2027-01-01T00:00:00Z",
			},
			map[string]any{
				"feature": "hunyuan_ai", "quotaLimit": 1000, "quotaUsed": 0,
				"quotaStartDate": "2026-12-01T00:00:00Z",
				"quotaEndDate":   "2027-01-01T00:00:00Z",
			},
		},
	})
	if !result.Available {
		t.Fatalf("available: %+v", result)
	}
	if result.Unit != "积分/月" {
		t.Errorf("unit: %s", result.Unit)
	}
	if result.Used != 1025 || result.Total != 1000 || result.Remaining != -25 {
		t.Errorf("numbers: %+v", result)
	}
	if !result.Exceeded {
		t.Error("1025/1000 must read exceeded")
	}
	// The credit row's counter lags: never read as reliable.
	if result.UsedIsReliable {
		t.Error("the credit counter is known unreliable")
	}
	// The window rides even though the credit row's own dates are a
	// zero-length placeholder.
	if result.PeriodEnd == 0 {
		t.Error("period must ride")
	}
}

// Without a credit row the old per-request row serves, and its counter
// reads reliable.
func TestBillingResultFallsBackToHunyuan(t *testing.T) {
	result := orca.BillingResultOf(map[string]any{
		"usageStats": []any{
			map[string]any{
				"feature": "hunyuan_ai", "quotaLimit": 1000, "quotaUsed": 0,
			},
		},
	})
	if !result.Available || result.Unit != "次/月" {
		t.Fatalf("fallback: %+v", result)
	}
	if !result.UsedIsReliable {
		t.Error("the per-request counter was measured reliable")
	}
}

// The other feature rows ride as parts, with the label table.
func TestBillingPartsCarryEveryFeature(t *testing.T) {
	result := orca.BillingResultOf(map[string]any{
		"usageStats": []any{
			map[string]any{"feature": "ai_credits", "quotaLimit": 10, "quotaUsed": 2},
			map[string]any{"feature": "session_share", "quotaLimit": 5, "quotaUsed": 1},
			map[string]any{"feature": "unknown_row", "quotaLimit": 7, "quotaUsed": 0},
			map[string]any{"feature": "secret", "quotaLimit": -1, "quotaUsed": 0},
		},
	})
	if len(result.Parts) != 4 {
		t.Fatalf("parts: %+v", result.Parts)
	}
	if result.Parts[1].Name != "会话分享" {
		t.Errorf("label: %v", result.Parts[1])
	}
	if result.Parts[2].Name != "unknown_row" {
		t.Errorf("unknown feature keeps its wire name: %v", result.Parts[2])
	}
	if result.Parts[3].Remaining != -1 {
		t.Errorf("unlimited must read -1: %v", result.Parts[3])
	}
}

// An error node or a missing usageStats block reads unavailable with
// the reason, never a crash.
func TestBillingResultRefusals(t *testing.T) {
	errResult := orca.BillingResultOf(map[string]any{
		"Error": map[string]any{"Code": "NoAuth", "Message": "session dead"},
	})
	if errResult.Available || !strings.Contains(errResult.Reason, "NoAuth") {
		t.Errorf("error node: %+v", errResult)
	}
	empty := orca.BillingResultOf(map[string]any{"usageStats": []any{}})
	if empty.Available || !strings.Contains(empty.Reason, "usageStats") {
		t.Errorf("empty stats: %+v", empty)
	}
	bad := orca.BillingResultOf("not-a-node")
	if bad.Available {
		t.Errorf("bad node: %+v", bad)
	}
}
