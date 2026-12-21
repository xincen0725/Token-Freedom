// Package zcode — P7 quota slice: the billing snapshot shaper, the
// console quota contract (legacy providers/zcode_native.py lines
// 2324-2422).
package zcode

// QuotaBalance is one entitlement row.
type QuotaBalance struct {
	Model      string
	Capability string
	Total      int
	Used       int
	Remaining  int
	PlanID     string
}

// QuotaPlan is one plan row.
type QuotaPlan struct {
	PlanID string
	Name   string
	Status string
	EndsAt int64
}

// QuotaSnapshot is the console quota contract:
// available/remaining/total/unit — quotaText() prints 不可用 without
// them. The unit is tokens: every balance row is a token-metered
// entitlement, never credits or money.
type QuotaSnapshot struct {
	OK             bool
	Available      bool
	Reason         string
	Unit           string
	Plan           string
	Total          int
	Used           int
	Remaining      int
	ExtraRemaining int
	Exceeded       bool
	Plans          []QuotaPlan
	Balances       []QuotaBalance
}

// ShapeQuota maps a billing payload onto the console shape. A
// remaining_units of 0 or less falls back to the arithmetic
// max(0, total-used) — the upstream sometimes reports 0 remaining while
// the totals say otherwise.
func ShapeQuota(payload map[string]any) QuotaSnapshot {
	data, ok := payload["data"].(map[string]any)
	if !ok {
		return QuotaSnapshot{OK: false, Available: false, Reason: "额度接口无数据"}
	}
	balances := []QuotaBalance{}
	if rows, ok := data["balances"].([]any); ok {
		for _, rawRow := range rows {
			row, ok := rawRow.(map[string]any)
			if !ok {
				continue
			}
			total := intOfZ(row["total_units"])
			used := intOfZ(row["used_units"])
			remaining := intOfZ(row["remaining_units"])
			if remaining <= 0 {
				remaining = total - used
				if remaining < 0 {
					remaining = 0
				}
			}
			capability := ""
			if caps, ok := row["capabilities"].([]any); ok {
				for _, rawCap := range caps {
					text, _ := rawCap.(string)
					if len(text) > 6 && text[:6] == "model:" {
						capability = text[6:]
						break
					}
				}
			}
			balances = append(balances, QuotaBalance{
				Model:      stringOfZ(row["show_name"]),
				Capability: capability,
				Total:      total,
				Used:       used,
				Remaining:  remaining,
				PlanID:     stringOfZ(row["plan_id"]),
			})
		}
	}
	plans := []QuotaPlan{}
	if rows, ok := data["plans"].([]any); ok {
		for _, rawRow := range rows {
			row, ok := rawRow.(map[string]any)
			if !ok {
				continue
			}
			plans = append(plans, QuotaPlan{
				PlanID: stringOfZ(row["plan_id"]),
				Name:   stringOfZ(row["name"]),
				Status: stringOfZ(row["status"]),
				EndsAt: int64(intOfZ(row["ends_at"])),
			})
		}
	}
	planName := ""
	for _, plan := range plans {
		if plan.Name != "" {
			planName = plan.Name
			break
		}
	}
	total, used, remaining := 0, 0, 0
	for _, row := range balances {
		total += row.Total
		used += row.Used
		remaining += row.Remaining
	}
	return QuotaSnapshot{
		OK:             true,
		Available:      true,
		Unit:           "tokens",
		Plan:           planName,
		Total:          total,
		Used:           used,
		Remaining:      remaining,
		ExtraRemaining: remaining,
		Exceeded:       false,
		Plans:          plans,
		Balances:       balances,
	}
}

func intOfZ(value any) int {
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case int:
		return typed
	case int64:
		return int(typed)
	case string:
		var out int
		for _, r := range typed {
			if r < '0' || r > '9' {
				break
			}
			out = out*10 + int(r-'0')
		}
		return out
	}
	return 0
}
