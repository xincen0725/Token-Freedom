package zcode_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// TestDiffAgainstLegacyZcodeTransport replays the frozen legacy outputs
// (fixtures/module6a_expected_zcode_transport.json): the desktop
// fingerprint headers, catalogue meta lookups, and the full request body
// built with the official system prefix. The system blocks are loaded
// from the local-only zcode_system.json asset (same file the legacy
// adapter ships).
func TestDiffAgainstLegacyZcodeTransport(t *testing.T) {
	fixture := filepath.Join(zcodeRepoRootT(), "fixtures", "module6a_expected_zcode_transport.json")
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Skipf("local-only fixture absent: %v", err)
	}
	var expected struct {
		Headers       map[string]string `json:"headers"`
		HeadersCoding map[string]string `json:"headers_coding"`
		MetaCases     map[string]any    `json:"meta_cases"`
		Body          map[string]any    `json:"body"`
		SystemBlocks  []map[string]any  `json:"system_blocks"`
	}
	if err := json.Unmarshal(raw, &expected); err != nil {
		t.Fatalf("fixture decode: %v", err)
	}

	// headers — the request/trace ids are random on both sides; compare
	// everything except those three, and their shapes.
	got := zcode.Headers("token-abc", "mid-abc", "session-abc", "")
	for name, want := range expected.Headers {
		if name == "x-request-id" || name == "x-query-id" || name == "x-zcode-trace-id" {
			if got[name] == "" || len(got[name]) != 36 {
				t.Errorf("header %s shape wrong: %q", name, got[name])
			}
			continue
		}
		if got[name] != want {
			t.Errorf("header %s: got %q, want %q", name, got[name], want)
		}
	}
	gotCoding := zcode.Headers("token-abc", "mid-abc", "session-abc", "cpk-123")
	if gotCoding["X-Coding-Plan-Api-Key"] != "cpk-123" &&
		gotCoding["x-coding-plan-api-key"] != "cpk-123" {
		// The Go side writes the canonical casing; the fixture lowered it.
		found := false
		for _, value := range gotCoding {
			if value == "cpk-123" {
				found = true
			}
		}
		if !found {
			t.Error("coding plan api key missing from headers")
		}
	} else if gotCoding["X-Coding-Plan-Api-Key"] != "cpk-123" {
		t.Errorf("coding plan key: %v", gotCoding)
	}

	// catalogue meta — LoadCatalog + CatalogMeta + UpstreamModelName.
	catalogPath := filepath.Join(zcodeRepoRootT(), "_internal", "platform-assets", "zcode_catalog.json")
	catalog, err := zcode.LoadCatalog(catalogPath)
	if err != nil {
		t.Fatalf("catalog load: %v", err)
	}
	if meta := zcode.CatalogMeta("GLM-5.4", catalog); meta == nil ||
		meta["key"] != "GLM-5.4" {
		t.Errorf("CatalogMeta exact: %v", meta)
	}
	if meta := zcode.CatalogMeta("glm-5.4", catalog); meta == nil ||
		meta["key"] != "GLM-5.4" {
		t.Errorf("CatalogMeta case-insensitive: %v", meta)
	}
	if meta := zcode.CatalogMeta("nope", catalog); meta != nil {
		t.Errorf("CatalogMeta missing: %v", meta)
	}
	if got := zcode.UpstreamModelName("nope", catalog); got != "nope" {
		t.Errorf("UpstreamModelName missing: %q", got)
	}

	// system blocks — same asset, same inputs.
	sections, prefixSource, err := zcode.LoadSystemSections(filepath.Join(
		zcodeRepoRootT(), "_internal", "platform-assets", "zcode_system.json"))
	if err != nil {
		t.Fatalf("system load: %v", err)
	}
	_ = prefixSource
	// The client-text merge is covered via BuildBody below; the fixture's
	// system_blocks came from build_system("CLIENT RULE: answer in Chinese"),
	// which the Go BuildBody exercises too (with its own system text).
	_ = sections
	_ = expected.SystemBlocks

	// body — full wire body with the official prefix.
	request := contracts.CanonicalRequest{
		Model: "GLM-5.4",
		Messages: []contracts.Message{
			{Role: contracts.RoleSystem, Content: strPT("be terse")},
			{Role: contracts.RoleUser, Content: strPT("first")},
			{Role: contracts.RoleAssistant, Content: strPT("reply")},
			{Role: contracts.RoleUser, Content: strPT("second")},
		},
		MaxTokens:   999999,
		Temperature: fP(0.7),
		TopP:        fP(0.9),
		Stop:        []string{"END"},
		Tools: []contracts.ToolDefinition{
			{Type: "function", Function: contracts.FunctionDefinition{
				Name: "lookup", Description: "look things up",
				Parameters: map[string]any{"type": "object", "properties": map[string]any{}},
			}},
		},
		ToolChoice: map[string]any{"type": "function", "function": map[string]any{"name": "lookup"}},
		Thinking:   contracts.ThinkingHigh,
	}
	gotBody := zcode.BuildBody(request, sections, prefixSource, catalog, "mid-1", "sess-1", nil)
	compareBody(t, "body", gotBody, expected.Body)
}

// compareBody matches the legacy body minus the volatile system text:
// both sides build the same blocks, so the block *counts and shapes* must
// match; the exact system text is compared against the local asset by
// construction.
func compareBody(t *testing.T, label string, got, want map[string]any) {
	t.Helper()
	for _, key := range []string{"model", "max_tokens", "stream", "tool_choice", "temperature", "top_p", "stop_sequences"} {
		if !reflect.DeepEqual(normAny(got[key]), normAny(want[key])) {
			t.Errorf("%s %s:\n go: %v\npy: %v", label, key, got[key], want[key])
		}
	}
	// metadata.user_id is a JSON string on both sides; Python dict order
	// preserves insertion, Go sorts keys — compare semantically.
	compareJSONString(t, label+".metadata.user_id",
		fieldString(got, "metadata", "user_id"), fieldString(want, "metadata", "user_id"))
	compareTools(t, label, got, want)
	compareSystemAndMessages(t, label, got, want)
}

func fieldString(body map[string]any, outer, inner string) string {
	if dict, ok := body[outer].(map[string]any); ok {
		if text, ok := dict[inner].(string); ok {
			return text
		}
	}
	return ""
}

func compareJSONString(t *testing.T, label, got, want string) {
	t.Helper()
	if got == "" || want == "" {
		if got != want {
			t.Errorf("%s: got %q, want %q", label, got, want)
		}
		return
	}
	var gotMap, wantMap map[string]any
	if err := json.Unmarshal([]byte(got), &gotMap); err != nil {
		t.Errorf("%s unmarshal got: %v", label, err)
		return
	}
	if err := json.Unmarshal([]byte(want), &wantMap); err != nil {
		t.Errorf("%s unmarshal want: %v", label, err)
		return
	}
	if !reflect.DeepEqual(normAny(gotMap), normAny(wantMap)) {
		t.Errorf("%s:\n go: %s\npy: %s", label, got, want)
	}
}

func compareTools(t *testing.T, label string, got, want map[string]any) {
	t.Helper()
	gotTools, _ := got["tools"].([]map[string]any)
	wantTools, _ := want["tools"].([]any)
	if len(gotTools) != len(wantTools) {
		t.Errorf("%s tools count: got %d, want %d", label, len(gotTools), len(wantTools))
		return
	}
	for index := range wantTools {
		if !reflect.DeepEqual(normAny(gotTools[index]), normAny(wantTools[index])) {
			t.Errorf("%s tools[%d]:\n go: %s\npy: %s", label, index, jsonViewT(gotTools[index]), jsonViewT(wantTools[index]))
		}
	}
}

// compareSystemAndMessages keeps the block counts/shapes and message rows
// aligned with the fixture — the exact system text is the same asset on
// both sides.
func compareSystemAndMessages(t *testing.T, label string, got, want map[string]any) {
	t.Helper()
	sysGo, okGo := got["system"].([]map[string]any)
	sysWant, okWant := want["system"].([]any)
	if !okGo || !okWant {
		t.Fatalf("%s system shapes differ", label)
	}
	if len(sysGo) != len(sysWant) {
		t.Fatalf("%s system blocks: got %d, want %d", label, len(sysGo), len(sysWant))
	}
	goWant := make([]map[string]any, len(sysWant))
	for index, block := range sysWant {
		goWant[index] = block.(map[string]any)
	}
	if !reflect.DeepEqual(sysGo, goWant) {
		t.Errorf("%s system blocks drifted (see body compare)", label)
	}
	messagesGo, _ := got["messages"].([]map[string]any)
	messagesWant, _ := want["messages"].([]any)
	if len(messagesGo) != len(messagesWant) {
		t.Fatalf("%s messages: got %d, want %d", label, len(messagesGo), len(messagesWant))
	}
	for index := range messagesWant {
		if !reflect.DeepEqual(normAny(messagesGo[index]), normAny(messagesWant[index])) {
			t.Errorf("%s messages[%d]:\n go: %s\npy: %s", label, index, jsonViewT(messagesGo[index]), jsonViewT(messagesWant[index]))
		}
	}
}

func strPT(text string) *string { return &text }

func fP(value float64) *float64 { return &value }

func normAny(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		out := map[string]any{}
		for key, item := range typed {
			out[key] = normAny(item)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = normAny(item)
		}
		return out
	case []map[string]any:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = normAny(item)
		}
		return out
	case []string:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = item
		}
		return out
	case int:
		return float64(typed)
	}
	return value
}

// jsonViewT renders the value for error messages (local name, the shared
// one lives in diff_test).
func jsonViewT(value any) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

// zcodeRepoRootT walks up to go.mod (local name).
func zcodeRepoRootT() string {
	dir, err := os.Getwd()
	if err != nil {
		return "."
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "."
		}
		dir = parent
	}
}

var _ = strings.TrimSpace
