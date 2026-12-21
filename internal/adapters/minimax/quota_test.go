package minimax_test

import (
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/minimax"
)

// Legacy test_quota_reads_the_details_array.
func TestQuotaReadsTheDetailsArray(t *testing.T) {
	shaped := minimax.ShapeQuota(map[string]any{
		"details": []any{
			map[string]any{
				"credit_type":      2,
				"granted_amount":   "400.00",
				"remaining_amount": "387.01",
				"consumed_amount":  "12.99",
				"expire_at_ms":     1798819200000,
			},
		},
		"total_count": 1,
	}, 0)
	if !shaped.OK || !shaped.Available {
		t.Fatalf("shaped: %+v", shaped)
	}
	if shaped.Remaining != 387.01 {
		t.Errorf("remaining: %v", shaped.Remaining)
	}
	if shaped.Granted != 400.0 || shaped.Total != 400.0 {
		t.Errorf("granted/total: %v / %v", shaped.Granted, shaped.Total)
	}
	if shaped.Pools[0].Consumed != 12.99 {
		t.Errorf("consumed: %v", shaped.Pools[0].Consumed)
	}
	if shaped.Used != 12.99 {
		t.Errorf("used: %v", shaped.Used)
	}
}

// Legacy test_quota_without_recognisable_fields_says_so.
func TestQuotaWithoutRecognisableFieldsSaysSo(t *testing.T) {
	shaped := minimax.ShapeQuota(map[string]any{"data": map[string]any{"something_else": 1}}, 0)
	if shaped.Available {
		t.Error("must be unavailable")
	}
	if len(shaped.RawKeys) == 0 {
		t.Error("raw_keys must survive")
	}
}

// Legacy test_quota_sums_multiple_pools.
func TestQuotaSumsMultiplePools(t *testing.T) {
	shaped := minimax.ShapeQuota(map[string]any{
		"details": []any{
			map[string]any{"credit_type": 1, "remaining_amount": "100.50"},
			map[string]any{"credit_type": 2, "remaining_amount": "20.25"},
		},
	}, 0)
	if shaped.Remaining != 120.75 {
		t.Errorf("remaining: %v", shaped.Remaining)
	}
	if len(shaped.Pools) != 2 {
		t.Errorf("pools: %d", len(shaped.Pools))
	}
}

// Legacy test_quota_with_empty_details_says_so.
func TestQuotaWithEmptyDetailsSaysSo(t *testing.T) {
	shaped := minimax.ShapeQuota(map[string]any{"details": []any{}, "total_count": 0}, 0)
	if shaped.Available {
		t.Error("empty details must be unavailable")
	}
}

// Legacy test_purchased_and_free_pools_are_named_apart.
func TestPurchasedAndFreePoolsAreNamedApart(t *testing.T) {
	shaped := minimax.ShapeQuota(map[string]any{
		"details": []any{
			map[string]any{"credit_type": 1, "granted_amount": "100", "remaining_amount": "100"},
			map[string]any{"credit_type": 2, "granted_amount": "400", "remaining_amount": "400"},
		},
	}, 0)
	names := map[string]bool{}
	for _, part := range shaped.Parts {
		names[part.Name] = true
	}
	if !names["购买积分"] || !names["签到积分"] {
		t.Errorf("names: %v", names)
	}
}

// Legacy test_unknown_credit_type_still_renders_readably.
func TestUnknownCreditTypeStillRendersReadably(t *testing.T) {
	shaped := minimax.ShapeQuota(map[string]any{
		"details": []any{
			map[string]any{"credit_type": 9, "granted_amount": "5", "remaining_amount": "5"},
		},
	}, 0)
	if shaped.Parts[0].Name != "积分（类型 9）" {
		t.Errorf("name: %s", shaped.Parts[0].Name)
	}
}

// Legacy test_part_status_tracks_balance_and_expiry. Day = 86400 s; the
// clock is pinned so the day counts do not rot.
func TestPartStatusTracksBalanceAndExpiry(t *testing.T) {
	now := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	nowSeconds := float64(now.Unix())
	day := 86400
	shaped := minimax.ShapeQuota(map[string]any{
		"details": []any{
			// Spent out.
			map[string]any{"credit_type": 2, "granted_amount": "10", "remaining_amount": "0"},
			// Two days left: warning window.
			map[string]any{
				"credit_type": 2, "granted_amount": "10",
				"remaining_amount": "10",
				"expire_at_ms":     int(nowSeconds)*1000 + 2*day*1000,
			},
			// Already past its expiry.
			map[string]any{
				"credit_type": 2, "granted_amount": "10",
				"remaining_amount": "10",
				"expire_at_ms":     int(nowSeconds)*1000 - day*1000,
			},
			// Comfortably live.
			map[string]any{
				"credit_type": 2, "granted_amount": "10",
				"remaining_amount": "10",
				"expire_at_ms":     int(nowSeconds)*1000 + 30*day*1000,
			},
		},
	}, nowSeconds)
	statuses := map[string]bool{}
	for _, part := range shaped.Parts {
		statuses[part.Status] = true
	}
	if !statuses["used_up"] || !statuses["expiring"] || !statuses["expired"] || !statuses["active"] {
		t.Errorf("statuses: %v", statuses)
	}
	// The two-day pool carries 剩 2 天 (ceil of exactly 2.0).
	for _, part := range shaped.Parts {
		if part.Status == "expiring" {
			if part.ExpiresInDays == nil || *part.ExpiresInDays != 2 {
				t.Errorf("expiring days: %v", part.ExpiresInDays)
			}
		}
	}
}

// Legacy test_quota_marks_unreachable_windows_unavailable_not_zero.
func TestQuotaMarksUnreachableWindowsUnavailableNotZero(t *testing.T) {
	windows := minimax.UnreachableWindows()
	if windows["five_hour"].Available || windows["weekly"].Available {
		t.Error("cookie-gated windows must be unavailable")
	}
	if len(windows["five_hour"].Reason) == 0 {
		t.Error("the reason must carry the cookie note")
	}
}

// A NaN amount is absent, never reported as 0.
func TestQuotaSurvivesAWonkyAmount(t *testing.T) {
	if _, ok := minimax.AsFloatQuotaString("nan"); ok {
		t.Error("nan must be absent")
	}
}
