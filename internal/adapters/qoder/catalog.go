package qoder

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// IDE dynamic text constants (the desktop client refreshes every 15
// minutes; the cache keeps descriptions across restarts).
const (
	IDETextPath    = "/ide-text/latest?namespace=qoder-ide"
	IDETextTTLSecs = 900
	IDETextFile    = "ide-text-cache.json"
)

// ParseIDEText reads the dynamic locale table the desktop client caches:
// "modelSelector.item.<key>.{description,markdownDescription,tag,<name>}"
// entries, zh preferred with fallback to the first dict value. Port of
// parse_ide_text.
func ParseIDEText(payload map[string]any) map[string]string {
	if payload == nil {
		return map[string]string{}
	}
	locale := payload["zh"]
	table, ok := locale.(map[string]any)
	if !ok {
		for _, value := range payload {
			if dict, isDict := value.(map[string]any); isDict {
				table = dict
				break
			}
		}
	}
	out := map[string]string{}
	for key, value := range table {
		if text, isString := value.(string); isString && text != "" {
			out[key] = text
		}
	}
	return out
}

// MergeIDEText attaches the dynamic text to each catalogue entry,
// additive only — display_name is never overwritten. Port of
// merge_ide_text with the same field rules.
func MergeIDEText(catalog map[string]map[string]any, texts map[string]string) map[string]map[string]any {
	if len(texts) == 0 {
		return catalog
	}
	out := map[string]map[string]any{}
	for key, meta := range catalog {
		enriched := map[string]any{}
		for field, value := range meta {
			enriched[field] = value
		}
		prefix := "modelSelector.item." + key
		description := texts[prefix+".description"]
		if description == "" {
			description = texts[prefix+".markdownDescription"]
		}
		if description != "" {
			if _, exists := enriched["description"]; !exists {
				enriched["description"] = description
			}
		}
		if tag := texts[prefix+".tag"]; tag != "" {
			if _, exists := enriched["promo_tag"]; !exists {
				enriched["promo_tag"] = tag
			}
		}
		if name := texts[prefix]; name != "" {
			if _, exists := enriched["display_name_zh"]; !exists {
				enriched["display_name_zh"] = name
			}
		}
		out[key] = enriched
	}
	return out
}

// LoadIDEText reads the cached dynamic text, if a fetch ever succeeded.
// A corrupt cache reads empty, never fatal.
func LoadIDEText(dataDir string) map[string]string {
	if dataDir == "" {
		return map[string]string{}
	}
	raw, err := os.ReadFile(filepath.Join(dataDir, IDETextFile))
	if err != nil {
		return map[string]string{}
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return map[string]string{}
	}
	return ParseIDEText(doc)
}

// ParseUpstreamCatalog keeps the is_vl flag and merges every category —
// parse_upstream_catalog, ported 1:1. The payload carries per-locale
// model tables keyed by id; dict entries only.
func ParseUpstreamCatalog(payload map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	if payload == nil {
		return out
	}
	merge := func(section any) {
		dict, ok := section.(map[string]any)
		if !ok {
			return
		}
		categories, _ := dict["categories"].(map[string]any)
		if categories == nil {
			return
		}
		for _, catValue := range categories {
			cat, ok := catValue.(map[string]any)
			if !ok {
				continue
			}
			models, _ := cat["models"].([]any)
			for _, modelValue := range models {
				model, ok := modelValue.(map[string]any)
				if !ok {
					continue
				}
				key, ok := model["key"].(string)
				if !ok || key == "" {
					continue
				}
				out[key] = normalizeModelMeta(model)
			}
		}
	}
	for _, value := range payload {
		merge(value)
	}
	return out
}

// normalizeModelMeta flattens max_input_tokens.is_vl-bearing tier maps
// down to the scalar fields BuildBody reads.
func normalizeModelMeta(model map[string]any) map[string]any {
	out := map[string]any{}
	for key, value := range model {
		out[key] = value
	}
	if raw, ok := out["max_input_tokens"].(map[string]any); ok {
		out["max_input_tokens"] = raw["token_count"]
	}
	if raw, ok := out["is_vl"].(map[string]any); ok {
		out["is_vl"] = raw["value"]
	}
	return out
}

// CatalogSnapshot renders the merged catalogue as the model rows the
// console needs: only real models, sorted by key.
func CatalogSnapshot(catalog map[string]map[string]any) []map[string]any {
	keys := make([]string, 0, len(catalog))
	for key := range catalog {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	rows := make([]map[string]any, 0, len(keys))
	for _, key := range keys {
		rows = append(rows, catalog[key])
	}
	return rows
}

// CompactJSON mirrors json.dumps(separators=(",", ":"), ensure_ascii=False).
func CompactJSON(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(raw)
}

var _ = strings.TrimSpace
