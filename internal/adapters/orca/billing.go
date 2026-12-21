// Package orca — P7 billing slice: the DescribeUserBillingStatus
// response shaper (legacy providers/orca_native.py lines 110-201).
package orca

import (
	"strings"
	"time"
)

// BillingPart is one usageStats row.
type BillingPart struct {
	Name      string
	Feature   string
	Total     int
	Used      int
	Remaining int
}

var billingLabels = map[string]string{
	"ai_credits":    "AI 积分",
	"hunyuan_ai":    "AI 对话（旧·按次）",
	"session_share": "会话分享",
	"secret":        "密钥",
	"space":         "空间",
}

// BillingResult is the console quota shape.
type BillingResult struct {
	Available bool
	Reason    string
	Unit      string
	Plan      string
	Total     int
	Used      int
	Remaining int
	// UsedIsReliable: the credit row's quotaUsed lags badly — it read 0
	// while the console showed 1025 spent (measured 2026-12-13).
	// Callers must treat 10070100 from a real call as the authoritative
	// exhaustion signal, not this counter.
	UsedIsReliable bool
	Parts          []BillingPart
	Exceeded       bool
	PeriodStart    int64
	PeriodEnd      int64
	DetailURL      string
}

// BillingResultOf ports _billing_result: usageStats -> the console
// shape. 2026-12-09 the plan switched from per-request to per-credit:
// ai_credits is the number to show; hunyuan_ai keeps the old per-
// request counter (still capped at 1000, still reading 0).
func BillingResultOf(node any) BillingResult {
	body, ok := node.(map[string]any)
	if !ok {
		return BillingResult{Available: false, Reason: "响应结构异常"}
	}
	if errNode, ok := body["Error"].(map[string]any); ok && stringOfO(errNode["Code"]) != "" {
		return BillingResult{
			Available: false,
			Reason:    strings.TrimSpace(stringOfO(errNode["Code"]) + ": " + stringOfO(errNode["Message"])),
		}
	}
	stats, ok := body["usageStats"].([]any)
	if !ok || len(stats) == 0 {
		return BillingResult{Available: false, Reason: "响应里没有 usageStats"}
	}
	parts := []BillingPart{}
	var periodStart, periodEnd int64
	for _, rawRow := range stats {
		row, ok := rawRow.(map[string]any)
		if !ok {
			continue
		}
		limit := intOfO(row["quotaLimit"])
		used := intOfO(row["quotaUsed"])
		feature := stringOfO(row["feature"])
		remaining := -1
		if limit >= 0 {
			remaining = limit - used
		}
		label := billingLabels[feature]
		if label == "" {
			label = feature
		}
		parts = append(parts, BillingPart{
			Name: label, Feature: feature,
			Total: limit, Used: used, Remaining: remaining,
		})
		if feature == "ai_credits" || feature == "hunyuan_ai" {
			// The window comes from hunyuan_ai even when ai_credits
			// carries the number: the credit row's dates are a zero-
			// length placeholder, and trusting it made a just-recorded
			// exhaustion expire on the spot.
			start := orcaIsoEpoch(row["quotaStartDate"])
			end := orcaIsoEpoch(row["quotaEndDate"])
			if feature == "hunyuan_ai" || periodEnd == 0 {
				periodStart, periodEnd = start, end
			}
		}
	}
	var creditRow *BillingPart
	for index := range parts {
		if parts[index].Feature == "ai_credits" {
			creditRow = &parts[index]
		}
	}
	main := creditRow
	if main == nil {
		for index := range parts {
			if parts[index].Feature == "hunyuan_ai" {
				main = &parts[index]
				break
			}
		}
	}
	if main == nil {
		main = &parts[0]
	}
	return BillingResult{
		Available:      true,
		Unit:           mapValueUnit(creditRow != nil),
		Plan:           stringOfO(body["roleType"]),
		Total:          main.Total,
		Used:           main.Used,
		Remaining:      main.Remaining,
		UsedIsReliable: creditRow == nil,
		Parts:          parts,
		Exceeded:       main.Total >= 0 && main.Used >= main.Total,
		PeriodStart:    periodStart,
		PeriodEnd:      periodEnd,
		DetailURL:      "https://orcaterm.ai/terminal",
	}
}

func mapValueUnit(credits bool) string {
	if credits {
		return "积分/月"
	}
	return "次/月"
}

// orcaIsoEpoch ports _iso_epoch: ISO datetime -> epoch seconds; a bare
// failure reads 0.
func orcaIsoEpoch(value any) int64 {
	text := stringOfO(value)
	if text == "" {
		return 0
	}
	normalized := strings.Replace(text, "Z", "+00:00", 1)
	parsed, err := time.Parse(time.RFC3339, normalized)
	if err != nil {
		return 0
	}
	return parsed.Unix()
}
