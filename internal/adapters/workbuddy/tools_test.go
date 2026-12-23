// Package workbuddy — P8 tools tests. The eleven cleaning cases port
// test_workbuddy_tools.py lines 13-119 verbatim; the asset cases use a
// temp fixture (the verbatim asset is local-only, not in the public repo).
package workbuddy_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
)

func toolRow(params map[string]any) map[string]any {
	return map[string]any{
		"type": "function",
		"function": map[string]any{
			"name": "f", "parameters": params,
		},
	}
}

// $schema is dropped.
func TestDollarSchemaIsDropped(t *testing.T) {
	params := map[string]any{"$schema": "x", "type": "object"}
	tools, stats := workbuddy.CleanToolSchemas([]any{toolRow(params)})
	if stats.DroppedKeys != 1 {
		t.Fatalf("dropped_keys = %d, want 1", stats.DroppedKeys)
	}
	cleaned := tools.([]any)[0].(map[string]any)["function"].(map[string]any)["parameters"].(map[string]any)
	if _, has := cleaned["$schema"]; has {
		t.Fatal("$schema survived")
	}
	if cleaned["type"] != "object" {
		t.Fatalf("type = %v", cleaned["type"])
	}
}

// A draft-04 boolean exclusiveMinimum is dropped.
func TestDraft4BooleanExclusiveIsDropped(t *testing.T) {
	params := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"a": map[string]any{"type": "number", "exclusiveMinimum": true, "minimum": 0},
		},
	}
	tools, stats := workbuddy.CleanToolSchemas([]any{toolRow(params)})
	if stats.DroppedDraft4 != 1 {
		t.Fatalf("dropped_draft4 = %d, want 1", stats.DroppedDraft4)
	}
	prop := tools.([]any)[0].(map[string]any)["function"].(map[string]any)["parameters"].(map[string]any)["properties"].(map[string]any)["a"].(map[string]any)
	if _, has := prop["exclusiveMinimum"]; has {
		t.Fatal("exclusiveMinimum survived")
	}
	if prop["minimum"] != 0 {
		t.Fatalf("minimum = %v", prop["minimum"])
	}
}

// A numeric exclusiveMinimum is valid JSON Schema — do not touch it.
func TestNumericExclusiveIsKept(t *testing.T) {
	params := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"a": map[string]any{"exclusiveMinimum": 0},
		},
	}
	tools, stats := workbuddy.CleanToolSchemas([]any{toolRow(params)})
	if stats.DroppedDraft4 != 0 {
		t.Fatalf("dropped_draft4 = %d, want 0", stats.DroppedDraft4)
	}
	prop := tools.([]any)[0].(map[string]any)["function"].(map[string]any)["parameters"].(map[string]any)["properties"].(map[string]any)["a"].(map[string]any)
	if prop["exclusiveMinimum"] != 0 {
		t.Fatalf("exclusiveMinimum = %v", prop["exclusiveMinimum"])
	}
}

// Nested schemas are cleaned.
func TestNestedSchemasAreCleaned(t *testing.T) {
	params := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"outer": map[string]any{"type": "object", "properties": map[string]any{"$schema": "y"}},
		},
	}
	_, stats := workbuddy.CleanToolSchemas([]any{toolRow(params)})
	if stats.DroppedKeys != 1 {
		t.Fatalf("dropped_keys = %d, want 1", stats.DroppedKeys)
	}
}

// The input is never mutated.
func TestToolSchemaInputIsNotMutated(t *testing.T) {
	original := toolRow(map[string]any{"$schema": "x"})
	_, _ = workbuddy.CleanToolSchemas([]any{original})
	if _, has := original["function"].(map[string]any)["parameters"].(map[string]any)["$schema"]; !has {
		t.Fatal("the input parameter object was mutated")
	}
}

// Object arguments are serialised.
func TestObjectArgumentsAreSerialised(t *testing.T) {
	messages := []any{map[string]any{
		"role": "assistant",
		"tool_calls": []any{map[string]any{
			"function": map[string]any{"arguments": map[string]any{"a": 1}},
		}},
	}}
	stats := workbuddy.CleanToolArguments(messages)
	if stats.Serialised != 1 {
		t.Fatalf("serialised = %d, want 1", stats.Serialised)
	}
	got := messages[0].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)["function"].(map[string]any)["arguments"]
	if got != `{"a": 1}` {
		t.Fatalf("arguments = %v", got)
	}
}

// An empty string becomes "{}".
func TestEmptyArgumentsBecomeEmptyObject(t *testing.T) {
	messages := []any{map[string]any{
		"role": "assistant",
		"tool_calls": []any{map[string]any{
			"function": map[string]any{"arguments": ""},
		}},
	}}
	stats := workbuddy.CleanToolArguments(messages)
	got := messages[0].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)["function"].(map[string]any)["arguments"]
	if got != "{}" {
		t.Fatalf("arguments = %v, want {}", got)
	}
	if stats.Serialised != 1 {
		t.Fatalf("serialised = %d, want 1", stats.Serialised)
	}
}

// Unparseable arguments are reset and counted.
func TestUnparseableArgumentsAreResetAndCounted(t *testing.T) {
	messages := []any{map[string]any{
		"role": "assistant",
		"tool_calls": []any{map[string]any{
			"function": map[string]any{"arguments": "{broken"},
		}},
	}}
	stats := workbuddy.CleanToolArguments(messages)
	if stats.Reset != 1 {
		t.Fatalf("reset = %d, want 1", stats.Reset)
	}
	got := messages[0].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)["function"].(map[string]any)["arguments"]
	if got != "{}" {
		t.Fatalf("arguments = %v, want {}", got)
	}
}

// Valid arguments are left alone.
func TestValidArgumentsAreLeftAlone(t *testing.T) {
	messages := []any{map[string]any{
		"role": "assistant",
		"tool_calls": []any{map[string]any{
			"function": map[string]any{"arguments": `{"a": 1}`},
		}},
	}}
	stats := workbuddy.CleanToolArguments(messages)
	if stats.Serialised != 0 || stats.Reset != 0 {
		t.Fatalf("stats = %+v, want zero", stats)
	}
}

// Non-assistant rows are ignored.
func TestNonAssistantRowsAreIgnored(t *testing.T) {
	messages := []any{map[string]any{
		"role": "tool",
		"tool_calls": []any{map[string]any{
			"function": map[string]any{"arguments": ""},
		}},
	}}
	stats := workbuddy.CleanToolArguments(messages)
	if stats.Serialised != 0 || stats.Reset != 0 {
		t.Fatalf("stats = %+v, want zero", stats)
	}
}

// The upstream only accepts ^[A-Za-z0-9_-]{1,64}$ and rejects the whole
// request by path tools[N].function.name otherwise.
func TestFilterToolNamesDropsWhatTheUpstreamCannotName(t *testing.T) {
	tools := []any{
		map[string]any{"type": "function", "function": map[string]any{"name": "read"}},
		map[string]any{"type": "function", "function": map[string]any{"name": "mcp.tool"}},
		map[string]any{"type": "function", "function": map[string]any{"name": "read"}},
		map[string]any{"type": "function", "function": map[string]any{"name": ""}},
	}
	kept, dropped := workbuddy.FilterToolNames(tools)
	keptList := kept.([]any)
	names := []string{}
	for _, tool := range keptList {
		names = append(names, tool.(map[string]any)["function"].(map[string]any)["name"].(string))
	}
	if len(names) != 1 || names[0] != "read" {
		t.Fatalf("kept = %v, want [read]", names)
	}
	want := []string{"mcp.tool", "read <dup>", "<empty>"}
	if len(dropped) != len(want) {
		t.Fatalf("dropped = %v, want %v", dropped, want)
	}
	for index := range want {
		if dropped[index] != want[index] {
			t.Fatalf("dropped = %v, want %v", dropped, want)
		}
	}
}

// The asset loads and caches; a missing file degrades to an empty list.
func TestToolAssetLoadsAndDegrades(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tools.json")
	asset := map[string]any{
		"tools": []any{
			map[string]any{"name": "READ", "status": "verbatim", "input_schema": map[string]any{
				"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}},
			}},
		},
	}
	raw, _ := json.Marshal(asset)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	loaded := workbuddy.LoadToolSchemas(path, true)
	if len(loaded) != 1 {
		t.Fatalf("loaded = %d, want 1", len(loaded))
	}
	// The second call hands back the cached slice.
	again := workbuddy.LoadToolSchemas(path, false)
	if len(again) != 1 {
		t.Fatalf("cached = %d, want 1", len(again))
	}
	// Lookup is exact and returns nil when absent.
	if workbuddy.ToolSchema("READ", path) == nil {
		t.Fatal("READ not found")
	}
	if workbuddy.ToolSchema("read", path) != nil {
		t.Fatal("lowercase read resolved")
	}
	if workbuddy.ToolSchema("NOT_A_TOOL", path) != nil {
		t.Fatal("absent tool resolved")
	}
	// A missing asset degrades to [].
	missing := workbuddy.LoadToolSchemas(filepath.Join(dir, "nope.json"), true)
	if len(missing) != 0 {
		t.Fatalf("missing asset loaded %d tools", len(missing))
	}
	if workbuddy.ToolSchema("READ", filepath.Join(dir, "nope.json")) != nil {
		t.Fatal("a missing asset still resolved a tool")
	}
}

// A required field not declared in properties, or a defaulted field marked
// required, is a broken definition; check it on the local asset when present.
func TestLocalToolsAssetShape(t *testing.T) {
	path := filepath.Join("..", "..", "..", "_internal", "platform-assets", "workbuddy_tools.json")
	if _, err := os.Stat(path); err != nil {
		t.Skip("local workbuddy_tools.json asset not present")
	}
	loaded := workbuddy.LoadToolSchemas(path, true)
	if len(loaded) != 21 {
		t.Fatalf("asset tools = %d, want 21", len(loaded))
	}
	for _, tool := range loaded {
		name, _ := tool["name"].(string)
		if name == "" {
			t.Fatal("an asset tool has no name")
		}
		if tool["status"] != "verbatim" {
			t.Fatalf("%s status = %v", name, tool["status"])
		}
		schema, _ := tool["input_schema"].(map[string]any)
		if schema["type"] != "object" {
			t.Fatalf("%s schema type = %v", name, schema["type"])
		}
		props, _ := schema["properties"].(map[string]any)
		if props == nil {
			t.Fatalf("%s properties missing", name)
		}
		if required, isList := schema["required"].([]any); isList {
			for _, field := range required {
				if _, has := props[field.(string)]; !has {
					t.Fatalf("%s: required %v not in properties", name, field)
				}
			}
		}
	}
	glob := workbuddy.ToolSchema("GLOB", path)
	if glob == nil {
		t.Fatal("GLOB not found")
	}
	required := glob["input_schema"].(map[string]any)["required"].([]any)
	if len(required) != 1 || required[0] != "pattern" {
		t.Fatalf("GLOB required = %v, want [pattern]", required)
	}
	globProps := glob["input_schema"].(map[string]any)["properties"].(map[string]any)
	limit, _ := globProps["limit"].(map[string]any)
	if limit == nil || limit["default"] != 100.0 {
		t.Fatalf("GLOB.limit = %v, want default 100", limit)
	}
	blob := mustJSON(glob)
	if strings.Contains(strings.ToLower(blob), "_optional") {
		t.Fatal("asset carries _optional bookkeeping")
	}
	if strings.Contains(strings.ToLower(blob), "_unknown_modifier") {
		t.Fatal("asset carries _unknown_modifier bookkeeping")
	}
}

func mustJSON(value any) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}
