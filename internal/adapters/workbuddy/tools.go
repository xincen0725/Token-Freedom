// Package workbuddy — P8 tools slice: tool schema and argument hygiene
// (legacy providers/workbuddy_tools.py lines 1-216).
//
// Two distinct failure modes, both measured on the sidecar:
//
//  1. Schema shape. tools[].function.parameters is forwarded to the upstream
//     as JSON Schema. A $schema key or a draft-04 style boolean
//     exclusiveMinimum makes some upstreams reject the whole request. The
//     fix is to remove the keys, never to rewrite the constraint into a
//     different meaning — a silently weakened schema is worse than a
//     rejected request.
//
//  2. Argument deserialisation. assistant.tool_calls[].function.arguments
//     must be a JSON string. A client that streams a truncated call, or one
//     that stores it as an object, produces something the upstream cannot
//     parse and the turn dies with 400 (tool parameter errors, 10015
//     family).
//
// Both functions report what they touched so the caller can log it.
package workbuddy

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"sync"
)

// DropKeys are removed from every parameter object. $schema is a
// document-level annotation the upstream does not need; the two exclusives
// are removed only when they are booleans (draft-04), because a numeric one
// is valid and meaningful.
var DropKeys = []string{"$schema"}

// Draft4ExclusiveKeys are removed only in their boolean form.
var Draft4ExclusiveKeys = []string{"exclusiveMinimum", "exclusiveMaximum"}

// ToolNameRE: the upstream's Go validator accepts only this shape for a
// function name. Anything else rejects the whole request by path
// tools[N].function.name (code 11133), so an unusable entry is dropped
// rather than forwarded.
var ToolNameRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// SchemaStats counts what clean_tool_schemas removed.
type SchemaStats struct {
	DroppedKeys   int
	DroppedDraft4 int
}

func cleanParameters(node any, stats *SchemaStats) any {
	switch typed := node.(type) {
	case []any:
		out := make([]any, 0, len(typed))
		for _, item := range typed {
			out = append(out, cleanParameters(item, stats))
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for key, value := range typed {
			if containsString(DropKeys, key) {
				stats.DroppedKeys++
				continue
			}
			if containsString(Draft4ExclusiveKeys, key) {
				if _, isBool := value.(bool); isBool {
					// Draft-04 boolean form: dropping it loses the constraint,
					// keeping it breaks the parse. Dropping is the honest
					// choice, and the counter makes it visible.
					stats.DroppedDraft4++
					continue
				}
			}
			out[key] = cleanParameters(value, stats)
		}
		return out
	default:
		return node
	}
}

// CleanToolSchemas strips schema keys the upstream cannot parse; the input
// is never mutated.
func CleanToolSchemas(tools any) (any, SchemaStats) {
	stats := SchemaStats{}
	list, isList := tools.([]any)
	if !isList {
		return tools, stats
	}
	out := make([]any, 0, len(list))
	for _, tool := range list {
		object, isObject := tool.(map[string]any)
		if !isObject {
			out = append(out, tool)
			continue
		}
		function, isFunction := object["function"].(map[string]any)
		if isFunction {
			if parameters, isParameters := function["parameters"].(map[string]any); isParameters {
				cleanedFunction := copyMapW(function)
				cleanedFunction["parameters"] = cleanParameters(parameters, &stats)
				copied := copyMapW(object)
				copied["function"] = cleanedFunction
				object = copied
			}
		}
		out = append(out, object)
	}
	return out, stats
}

// coerceArguments returns (json_string, changed); changed=false with an
// empty string means unfixable.
func coerceArguments(raw any) (string, bool, bool) {
	switch typed := raw.(type) {
	case string:
		text := strings.TrimSpace(typed)
		if text == "" {
			return "{}", true, true
		}
		var parsed any
		if json.Unmarshal([]byte(text), &parsed) != nil {
			return "", false, false
		}
		return text, false, true
	case map[string]any, []any:
		blob, err := marshalNoEscape(typed)
		if err != nil {
			return "", false, false
		}
		return blob, true, true
	}
	return "", false, false
}

// ToolArgumentStats counts what clean_tool_arguments fixed.
type ToolArgumentStats struct {
	Serialised int
	Reset      int
}

// CleanToolArguments makes every tool_calls[].function.arguments a valid
// JSON string (in place).
//
//   - an object/array is serialised;
//   - an empty string becomes "{}";
//   - unparseable text is left as "{}" and counted, because a half-streamed
//     argument block cannot be reconstructed — sending the broken text is
//     what triggers the upstream 400.
func CleanToolArguments(messages []any) ToolArgumentStats {
	stats := ToolArgumentStats{}
	for _, row := range messages {
		object, isObject := row.(map[string]any)
		if !isObject || object["role"] != "assistant" {
			continue
		}
		calls, isList := object["tool_calls"].([]any)
		if !isList {
			continue
		}
		for _, rawCall := range calls {
			call, isCall := rawCall.(map[string]any)
			if !isCall {
				continue
			}
			function, isFunction := call["function"].(map[string]any)
			if !isFunction {
				continue
			}
			fixed, changed, ok := coerceArguments(function["arguments"])
			if !ok {
				function["arguments"] = "{}"
				stats.Reset++
			} else if changed {
				function["arguments"] = fixed
				stats.Serialised++
			}
		}
	}
	return stats
}

// FilterToolNames drops tools the upstream cannot name; returns (kept,
// dropped).
//
// Names are dropped, never rewritten: renaming would desynchronise the
// tool_calls names the model emits from the ones the client knows.
func FilterToolNames(tools any) (any, []string) {
	list, isList := tools.([]any)
	if !isList {
		return tools, nil
	}
	kept := make([]any, 0, len(list))
	dropped := []string{}
	seen := map[string]bool{}
	for _, tool := range list {
		name := ""
		if object, isObject := tool.(map[string]any); isObject {
			if function, isFunction := object["function"].(map[string]any); isFunction {
				name = strings.TrimSpace(stringifyValue(function["name"]))
			}
		}
		if !ToolNameRE.MatchString(name) {
			if name == "" {
				dropped = append(dropped, "<empty>")
			} else {
				dropped = append(dropped, name)
			}
			continue
		}
		if seen[name] {
			dropped = append(dropped, name+" <dup>")
			continue
		}
		seen[name] = true
		kept = append(kept, tool)
	}
	return kept, dropped
}

// ToolAssetPathEnv is the env override for the verbatim tool-schema asset
// (legacy workbuddy_tools.json; local-only, never in the public repo).
const ToolAssetPathEnv = "TF_WORKBUDDY_TOOLS_ASSET"

var (
	toolSchemaMu     sync.Mutex
	toolSchemaCache  []map[string]any
	toolSchemaLoaded bool
)

// LoadToolSchemas returns the verbatim tool schemas as JSON Schema dicts.
//
// This is a read-only catalogue, not an injection source. When a real
// WorkBuddy client talks to the gateway it sends its own tools; the gateway
// only cleans them (CleanToolSchemas, FilterToolNames). The asset exists so
// third-party clients can borrow the definitions and so the console can show
// what a tool expects.
//
// A missing or unreadable file returns [] instead of raising: tool display
// is not on the request path, and a broken asset must not take the provider
// down. path is the asset location; "" reads ToolAssetPathEnv.
func LoadToolSchemas(path string, force bool) []map[string]any {
	toolSchemaMu.Lock()
	defer toolSchemaMu.Unlock()
	if toolSchemaLoaded && !force {
		return toolSchemaCache
	}
	if path == "" {
		path = os.Getenv(ToolAssetPathEnv)
	}
	toolSchemaCache = readToolSchemaAsset(path)
	toolSchemaLoaded = true
	return toolSchemaCache
}

func readToolSchemaAsset(path string) []map[string]any {
	if path == "" {
		return []map[string]any{}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return []map[string]any{}
	}
	var payload map[string]any
	if json.Unmarshal(raw, &payload) != nil {
		return []map[string]any{}
	}
	tools := []map[string]any{}
	if list, isList := payload["tools"].([]any); isList {
		for _, item := range list {
			if object, isObject := item.(map[string]any); isObject {
				tools = append(tools, object)
			}
		}
	}
	return tools
}

// ToolSchema returns one tool's entry by name (case-sensitive, as upstream
// spells it).
func ToolSchema(name string, path string) map[string]any {
	wanted := strings.TrimSpace(name)
	for _, item := range LoadToolSchemas(path, false) {
		if item["name"] == wanted {
			return item
		}
	}
	return nil
}
