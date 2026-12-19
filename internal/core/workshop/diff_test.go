// Package workshop_test replays the legacy workbuddy_history.repair
// reference set (`fixtures/module7_expected_repair.json`, local-only).
package workshop_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/workshop"
)

func TestDiffRepairAgainstLegacy(t *testing.T) {
	fixture := filepath.Join(repoRoot(), "fixtures", "module7_expected_repair.json")
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Skipf("local-only fixture absent: %v", err)
	}
	var cases []struct {
		Input  []map[string]any `json:"input"`
		Output []map[string]any `json:"output"`
		Stats  struct {
			OrphanResults  int `json:"orphan_results"`
			MissingResults int `json:"missing_results"`
			DuplicateIDs   int `json:"duplicate_ids"`
			RenamedCalls   int `json:"renamed_calls"`
		} `json:"stats"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("fixture decode: %v", err)
	}
	for index, c := range cases {
		got, stats := workshop.Repair(normalizeRows(c.Input))
		if !jsonEqual(got, c.Output) {
			t.Errorf("case %d rows differ:\n go: %s\npython: %s",
				index, mustJSON(got), mustJSON(c.Output))
		}
		if stats.OrphanResults != c.Stats.OrphanResults ||
			stats.MissingResults != c.Stats.MissingResults ||
			stats.DuplicateIDs != c.Stats.DuplicateIDs ||
			stats.RenamedCalls != c.Stats.RenamedCalls {
			t.Errorf("case %d stats differ: go=%+v python=%+v", index, stats, c.Stats)
		}
	}
}

// normalizeRows converts JSON-decoded rows ([]any tool_calls) into the
// native-built shape the API surface hands over ([]map[string]any).
func normalizeRows(rows []map[string]any) []map[string]any {
	for _, row := range rows {
		if raw, ok := row["tool_calls"].([]any); ok {
			calls := make([]map[string]any, 0, len(raw))
			for _, item := range raw {
				if call, ok := item.(map[string]any); ok {
					calls = append(calls, call)
				}
			}
			row["tool_calls"] = calls
		}
	}
	return rows
}

func jsonEqual(got, want any) bool {
	return reflect.DeepEqual(toJSONShape(got), toJSONShape(want))
}

// toJSONShape converts native []map[string]any into the []any shape JSON
// uses, recursively, so both sides marshal identically.
func toJSONShape(value any) any {
	switch typed := value.(type) {
	case []map[string]any:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = toJSONShape(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = toJSONShape(item)
		}
		return out
	}
	return value
}

func mustJSON(value any) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

func repoRoot() string {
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
