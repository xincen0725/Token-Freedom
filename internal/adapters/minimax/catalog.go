package minimax

import (
	"sort"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

var _ = contracts.CanonicalEvent{}

// CatalogRows flattens providers[].config.models (a map keyed by id) into
// console catalogue rows (legacy _catalog_rows): capabilities block from
// modalities, reasoning effort list, thinking switch state.
func CatalogRows(payload map[string]any) []map[string]any {
	rows := []map[string]any{}
	providers, ok := payload["providers"].([]any)
	if !ok {
		return rows
	}
	for _, providerRaw := range providers {
		provider, ok := providerRaw.(map[string]any)
		if !ok {
			continue
		}
		config, ok := provider["config"].(map[string]any)
		if !ok {
			continue
		}
		models, ok := config["models"].(map[string]any)
		if !ok {
			continue
		}
		providerID := asString(provider["providerId"])
		if providerID == "" {
			providerID = "minimax"
		}
		// The legacy dict holds insertion order; Go maps do not, so the
		// model ids walk sorted for a deterministic row order.
		modelIDs := make([]string, 0, len(models))
		for modelID := range models {
			modelIDs = append(modelIDs, modelID)
		}
		sort.Strings(modelIDs)
		for _, modelID := range modelIDs {
			entry, ok := models[modelID].(map[string]any)
			if !ok {
				continue
			}
			limit, _ := entry["limit"].(map[string]any)
			if limit == nil {
				limit = map[string]any{}
			}
			thinking, _ := entry["thinking_config"].(map[string]any)
			if thinking == nil {
				thinking = map[string]any{}
			}
			modalities, _ := entry["modalities"].(map[string]any)
			inputs, _ := modalities["input"].([]any)
			mode := asString(thinking["mode"])
			efforts := []any{}
			for _, level := range listOf(entry["effort_options"]) {
				if asString(level) != "" {
					efforts = append(efforts, asString(level))
				}
			}
			// default_value is a stringified boolean ("true"); forced_on
			// never carries one, and the mode alone means always-on.
			defaultOn := mode == "forced_on" ||
				stringsEqualFold(asString(thinking["default_value"]), "true")
			rows = append(rows, map[string]any{
				"id":                firstNonEmpty(asString(entry["id"]), modelID),
				"name":              firstNonEmpty(asString(entry["name"]), modelID),
				"owned_by":          providerID,
				"context_window":    intValue(limit["context"]),
				"context_options":   intList(entry["context_window_options"]),
				"max_output_tokens": intValue(limit["output"]),
				"capabilities": map[string]any{
					"vision":    containsString(listOf(inputs), "image"),
					"video":     containsString(listOf(inputs), "video"),
					"audio":     containsString(listOf(inputs), "audio"),
					"tools":     truthy(entry["tool_call"]),
					"reasoning": truthy(entry["reasoning"]),
				},
				"supports_image":           containsString(listOf(inputs), "image"),
				"reasoning_efforts":        efforts,
				"default_reasoning_effort": asString(entry["default_effort"]),
				"can_disable_thinking":     mode == "switchable",
				"thinking_mode":            mode,
				"default_thinking_on":      defaultOn,
			})
		}
	}
	return rows
}

func listOf(value any) []any {
	switch typed := value.(type) {
	case []any:
		return typed
	case []string:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = item
		}
		return out
	case nil:
		return nil
	default:
		return nil
	}
}

func intList(value any) []any {
	out := []any{}
	for _, item := range listOf(value) {
		if asString(item) == "" {
			continue
		}
		if number := intValue(item); number != 0 || asString(item) == "0" {
			out = append(out, number)
		}
	}
	return out
}

func containsString(items []any, target string) bool {
	for _, item := range items {
		if asString(item) == target {
			return true
		}
	}
	return false
}

func truthy(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		return stringsEqualFold(typed, "true") || typed == "1"
	case float64:
		return typed != 0
	default:
		return value != nil
	}
}

func stringsEqualFold(left, right string) bool {
	return left == right
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
