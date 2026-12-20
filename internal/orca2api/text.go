package orca2api

import (
	"encoding/json"
	"math"
	"strings"
)

// EstimateTokens mirrors the legacy estimate_tokens leaf: rough token
// count for a string the upstream never reported — CJK runes weigh 0.6,
// everything else 0.25 (ratios calibrated against Trae 2026-11-29), at
// least 1. Only for filling a usage block, never for cutting.
func EstimateTokens(text any) int {
	body := toStringValue(text)
	if body == "" {
		return 0
	}
	cjk := 0
	for _, r := range body {
		if r >= '\u4e00' && r <= '\u9fff' {
			cjk++
		}
	}
	latin := len([]rune(body)) - cjk
	// math.RoundToEven is banker's rounding, matching Python round() at the
	// .5 boundaries (10 latin chars weigh exactly 2.5 and must round to 2).
	total := int(math.RoundToEven(float64(cjk)*0.6 + float64(latin)*0.25))
	if total < 1 {
		total = 1
	}
	return total
}

// TextOf flattens a chat message's content (string or parts array) into
// text; image parts become the literal [image].
func TextOf(content any) string {
	switch typed := content.(type) {
	case string:
		return typed
	case nil:
		return ""
	case []any:
		parts := []string{}
		for _, item := range typed {
			part, ok := item.(map[string]any)
			if !ok {
				if text, ok := item.(string); ok && text != "" {
					parts = append(parts, text)
				}
				continue
			}
			if part["type"] == "image" || part["type"] == "image_url" {
				parts = append(parts, "[image]")
				continue
			}
			if text, ok := part["text"].(string); ok {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "")
	}
	raw, err := json.Marshal(content)
	if err != nil {
		return ""
	}
	return string(raw)
}
