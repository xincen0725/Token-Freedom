package kiro

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// CatalogRow maps one List-Available-Models model to a catalogue row. Field
// names stay the upstream's so capability consumers recognise them.
func CatalogRow(entry map[string]any) map[string]any {
	tokenLimits, _ := entry["tokenLimits"].(map[string]any)
	if tokenLimits == nil {
		tokenLimits = map[string]any{}
	}
	caching, _ := entry["promptCaching"].(map[string]any)
	if caching == nil {
		caching = map[string]any{}
	}
	inputs := []string{}
	if raw, ok := entry["supportedInputTypes"].([]any); ok {
		for _, v := range raw {
			inputs = append(inputs, stringsUpper(asStr(v)))
		}
	}
	id := asStr(entry["modelId"])
	display := firstNonEmpty(asStr(entry["modelName"]), id)
	row := map[string]any{
		"id":                    id,
		"display_name":          display,
		"context_window":        asFloatPtr(tokenLimits["maxInputTokens"]),
		"max_output_tokens":     asFloatPtr(tokenLimits["maxOutputTokens"]),
		"supportsImages":        containsString(inputs, "IMAGE"),
		"supportsPromptCaching": caching["supportsPromptCaching"] == true,
		"rate_multiplier":       entry["rateMultiplier"],
		"rate_unit":             entry["rateUnit"],
		"input_types":           inputs,
		"verified":              true,
	}
	if v := caching["maximumCacheCheckpointsPerRequest"]; v != nil {
		row["cache_checkpoints"] = asFloatPtr(v)
	}
	if v := caching["minimumTokensPerCacheCheckpoint"]; v != nil {
		row["cache_min_tokens"] = asFloatPtr(v)
	}
	if row["rate_multiplier"] != nil {
		if f, ok := toFloat(row["rate_multiplier"]); ok {
			row["price_factor"] = f
		}
	}
	if row["supportsPromptCaching"] == true {
		row["availability"] = "transient"
	} else {
		row["availability"] = "stable"
	}
	return row
}

func stringsUpper(s string) string {
	out := make([]byte, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		out[i] = c
	}
	return string(out)
}

func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func toFloat(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		return t, true
	case int:
		return float64(t), true
	default:
		return 0, false
	}
}

func asFloatPtr(v any) any {
	if f, ok := toFloat(v); ok {
		return f
	}
	return nil
}

// ParseCatalog converts a List-Available-Models response into rows, marking
// the default model.
func ParseCatalog(payload map[string]any) []map[string]any {
	models, _ := payload["models"].([]any)
	rows := []map[string]any{}
	for _, entryRaw := range models {
		entry, ok := entryRaw.(map[string]any)
		if !ok {
			continue
		}
		row := CatalogRow(entry)
		if asStr(row["id"]) != "" {
			rows = append(rows, row)
		}
	}
	defaultModel := ""
	if def, ok := payload["defaultModel"].(map[string]any); ok {
		defaultModel = asStr(def["modelId"])
	}
	for _, row := range rows {
		if defaultModel != "" && asStr(row["id"]) == defaultModel {
			row["default"] = true
		}
	}
	return rows
}

// LoadCatalog reads the static snapshot — last resort only.
func LoadCatalog(snapshotPath string) []map[string]any {
	raw, err := os.ReadFile(snapshotPath)
	if err != nil {
		return nil
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil
	}
	models, _ := data["models"].([]any)
	out := []map[string]any{}
	for _, m := range models {
		if row, ok := m.(map[string]any); ok {
			out = append(out, row)
		}
	}
	return out
}

// CatalogMeta looks a model up in the cache then the snapshot (per model, not
// per file).
func CatalogMeta(model string, cachePath, snapshotPath string) map[string]any {
	for _, entry := range CatalogCacheRead(cachePath) {
		if asStr(entry["id"]) == model {
			return entry
		}
	}
	for _, entry := range LoadCatalog(snapshotPath) {
		if asStr(entry["id"]) == model {
			return entry
		}
	}
	return nil
}

// CatalogCacheRead returns rows from the last successful fetch, or nil when
// never fetched (nil and empty differ: never-fetched falls through to the
// snapshot, a real zero-model answer must not be second-guessed).
func CatalogCacheRead(path string) []map[string]any {
	if path == "" {
		path = filepath.Join("data", "kiro_catalog_cache.json")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil
	}
	rows, ok := data["models"].([]any)
	if !ok {
		return nil
	}
	out := []map[string]any{}
	for _, r := range rows {
		if row, ok := r.(map[string]any); ok {
			out = append(out, row)
		}
	}
	return out
}
