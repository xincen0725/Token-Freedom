package zcode_test

import (
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
)

// Legacy test_quota_returns_the_console_shape: available/remaining/
// total/unit/plan — the old ok-only envelope rendered 不可用 for a
// healthy account, so the shape is pinned.
func TestQuotaReturnsTheConsoleShape(t *testing.T) {
	quota := zcode.ShapeQuota(map[string]any{
		"code": 0.0,
		"data": map[string]any{
			"balances": []any{
				map[string]any{
					"show_name":       "GLM-5.4",
					"capabilities":    []any{"model:glm-5.4"},
					"total_units":     3000000.0,
					"used_units":      0.0,
					"remaining_units": 3000000.0,
					"plan_id":         "zcode-v3-start-plan-0817",
				},
			},
			"plans": []any{
				map[string]any{
					"plan_id": "zcode-v3-start-plan-0817",
					"name":    "免费 GLM 旗舰模型体验",
					"status":  "active",
					"ends_at": 1796227199.0,
				},
			},
		},
	})
	if !quota.Available {
		t.Fatal("a healthy account must read available")
	}
	if quota.Remaining != 3000000 || quota.Total != 3000000 {
		t.Errorf("numbers: %+v", quota)
	}
	if quota.Unit != "tokens" {
		t.Errorf("unit: %s", quota.Unit)
	}
	if quota.Plan != "免费 GLM 旗舰模型体验" {
		t.Errorf("plan: %s", quota.Plan)
	}
	if len(quota.Balances) != 1 || quota.Balances[0].Capability != "glm-5.4" {
		t.Errorf("balances: %+v", quota.Balances)
	}
}

// A 0/negative remaining falls back to the arithmetic, never a negative
// balance on the card.
func TestQuotaRemainingFallsBackToArithmetic(t *testing.T) {
	quota := zcode.ShapeQuota(map[string]any{
		"data": map[string]any{
			"balances": []any{
				map[string]any{"total_units": 100.0, "used_units": 30.0, "remaining_units": 0.0},
				map[string]any{"total_units": 50.0, "used_units": 60.0, "remaining_units": 0.0},
			},
		},
	})
	if quota.Remaining != 70 {
		t.Errorf("remaining: %d", quota.Remaining)
	}
}

// A payload without data reads unavailable with the reason, never a
// crash.
func TestQuotaWithoutDataSaysSo(t *testing.T) {
	quota := zcode.ShapeQuota(map[string]any{"code": 0.0})
	if quota.Available || quota.Reason == "" {
		t.Errorf("no data: %+v", quota)
	}
}
